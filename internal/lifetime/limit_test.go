package lifetime

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a hang at one environment that holds the others, or that is taken for leave to delete or to put to sleep.
func TestTheJanitorGoesOnAfterAnEnvironmentThatHangs(t *testing.T) {
	old := kubetest.Stamp(time.Now().Add(-30 * kubetest.Day))
	record := func(due bool) string {
		data := `"last":"` + old + `"`
		if due {
			data += `,"delete-at":"` + kubetest.Stamp(time.Now().Add(-kubetest.Day)) + `"`
		}
		return `{"metadata":{"resourceVersion":"1"},"data":{` + data + `}}`
	}
	environment := func(name string) string {
		return `{"metadata":{"name":"` + name + `","labels":{"ploceus.dev/env":"true"}}}`
	}
	for name, c := range map[string]struct {
		due   bool // alpha is due for deletion, else for sleep
		hangs string
		nth   int // from which of those calls on it hangs
	}{
		"the record":                     {hangs: `"-n alpha get -o json configmap ploceus-activity"`, nth: 1},
		"the record before a deletion":   {due: true, hangs: `"-n alpha get -o json configmap ploceus-activity"`, nth: 2},
		"the namespace before it":        {due: true, hangs: `"get -o json namespace alpha"`, nth: 1},
		"the policy before it":           {due: true, hangs: `"-n ploceus-system get -o json configmap ploceus-policy"`, nth: 2},
		"the times of the chart":         {due: true, hangs: `"-n ploceus-system get -o json configmap ploceus-defaults"`, nth: 2},
		"the workloads before a sleep":   {hangs: `"-n alpha get -o json deployments,statefulsets"`, nth: 1},
		"the record that guards a sleep": {hangs: `"-n alpha get -o json configmap ploceus-activity"`, nth: 2},
	} {
		dir := t.TempDir()
		script := `#!/bin/sh
trap 'case "$*" in *"patch configmap ploceus-activity "*"-o json"*) echo "{}";; esac' EXIT
cd "` + dir + `"; echo "$*" >> calls
case "$*" in ` + c.hangs + `) echo x >> seen; if [ $(grep -c x seen) -ge ` + strconv.Itoa(c.nth) + ` ]; then sleep 300 & echo $! >> children; wait; fi;; esac
case "$*" in
  *"json namespaces "*) echo '{"items":[` + environment("alpha") + `,` + environment("beta") + `]}';;
  *"json configmap ploceus-policy"*) echo 'Error from server (NotFound)' >&2; exit 1;;
  *"json configmap ploceus-defaults"*) echo 'Error from server (NotFound)' >&2; exit 1;;
  "-n alpha get -o json configmap "*) cat alpha;;
  "-n beta get -o json configmap "*) cat beta;;
  *"json namespace alpha") echo '` + environment("alpha") + `';;
  *"json jobs "*) echo '{"items":[]}';;
  *"json deployments"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"web","namespace":"'"$2"'"},"spec":{"replicas":1}}]}';;
  *patch*|*delete*) ;;
  *) exit 1;;
esac`
		for file, text := range map[string]string{"kubectl": script, "alpha": record(c.due), "beta": record(false)} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Cleanup(func() {
			raw, _ := os.ReadFile(filepath.Join(dir, "children"))
			for _, line := range strings.Fields(string(raw)) {
				if pid, err := strconv.Atoi(line); err == nil {
					if child, err := os.FindProcess(pid); err == nil {
						_ = child.Kill()
					}
				}
			}
		})
		var out strings.Builder
		err := janitor(&out, kube.Cluster{Limit: 2 * time.Second})
		calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
		if err == nil || !strings.Contains(err.Error(), "alpha: ") || !kube.TimedOut(err) {
			t.Errorf("%s: %v", name, err)
		}
		for _, line := range strings.Split(string(calls), "\n") {
			slept := strings.Contains(line, "alpha") && strings.Contains(line, "patch Deployment")
			if slept || strings.Contains(line, "delete namespace") {
				t.Errorf("%s: %s", name, line)
			}
		}
		if !strings.Contains(string(calls), "-n beta patch Deployment web") {
			t.Errorf("%s: beta wasn't handled: %s%s", name, calls, out.String())
		}
	}
}

// Catches: the wait for the variables of a new environment cut off at the limit of a call, or without any.
func TestTheWaitForTheVariablesKeepsItsOwnTime(t *testing.T) {
	dir := kubetest.Hanging(t, `case "$*" in *" wait --for=condition=Ready "*) if [ -f hold ]; then hang; fi;; *"patch configmap ploceus-activity "*) echo '{}';; esac`)
	was, wait := config.Current.Variables, variablesWait
	t.Cleanup(func() { config.Current.Variables, variablesWait = was, wait })
	config.Current.Variables = map[string]string{"TOKEN": "token"}
	k := kube.Cluster{Limit: kube.RunLimit}
	wanted := func() error {
		return settle(io.Discard, k, nil, "alpha", "olga", DefaultPolicy, nil)
	}
	if err := wanted(); err != nil {
		t.Error(err)
	}
	variablesWait = time.Second
	if err := os.WriteFile(filepath.Join(dir, "hold"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The error names the limit of the wait itself, not the one of whoever asked for it.
	if err := wanted(); !kube.TimedOut(err) || !strings.Contains(err.Error(), "didn't end within "+variablesWait.String()) {
		t.Error("its own limit:", err)
	}
}
