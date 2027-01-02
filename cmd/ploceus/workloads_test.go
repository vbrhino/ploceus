package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// belonging is a folder of the credentials of its own that belongs to the cluster at server, or to none without one,
// with the file of the environment that fits it. It gives every call its kubectl wrote down.
func belonging(t *testing.T, server string, cases ...string) (calls func() string) {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	ca := authority("chosen")
	raw, err := json.Marshal(map[string]any{"clusters": []any{map[string]any{"cluster": map[string]any{
		"server": server, "certificate-authority-data": base64.StdEncoding.EncodeToString(ca)}}}})
	if err != nil {
		t.Fatal(err)
	}
	extra := ""
	for _, c := range cases {
		if c != "" {
			extra += "  " + c + ";;\n"
		}
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + bin + `/calls"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"config view --raw --minify --flatten -o json"*) printf '%s' '` + string(raw) + `';;
` + extra + `  *) echo '{"items":[]}';;
esac`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alpha.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if server != "" {
		certificate, err := kube.Fingerprint(ca)
		if err != nil {
			t.Fatal(err)
		}
		c := kube.Choice{Server: server, Certificate: certificate, How: kube.ByAdmin, Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
		if err := kube.WriteChoice(c); err != nil {
			t.Fatal(err)
		}
	}
	return func() string { b, _ := os.ReadFile(filepath.Join(bin, "calls")); return string(b) }
}

// httpPort is what the program has of PLOCEUS_HTTP_PORT: named, so set to port even when that is empty, or not named
// at all, which config makes the port of the local cluster.
func httpPort(t *testing.T, port string, named bool) {
	t.Helper()
	t.Setenv("PLOCEUS_HTTP_PORT", port)
	if !named {
		os.Unsetenv("PLOCEUS_HTTP_PORT") // t.Setenv puts the value back when the test ends
		port = ":18088"
	}
	was := config.HTTPPort
	config.HTTPPort = port
	t.Cleanup(func() { config.HTTPPort = was })
}

// scheme is what the program has of PLOCEUS_SCHEME: named, so set even when that is empty, or not named at all.
func scheme(t *testing.T, given string, named bool) {
	t.Helper()
	t.Setenv("PLOCEUS_SCHEME", given)
	if !named {
		os.Unsetenv("PLOCEUS_SCHEME")
	}
}

// Catches: status saying something about runs when the environment has none, saying nothing of one it has, a control
// character of a command reaching the terminal, the question about runs asked more than once, and the number of before
// shown right after a wake.
func TestStatusShowsTheRunsOfAnEnvironment(t *testing.T) {
	const pod = `{"kind":"Pod","metadata":{"name":"run-1-x9","creationTimestamp":"2030-01-01T10:00:00Z","labels":{"` + kube.RunLabel + `":"shop"},
		"ownerReferences":[{"kind":"Job","name":"run-1","uid":"abcd1234ef"}]},"status":{"containerStatuses":[
		{"name":"run","state":{"terminated":{"exitCode":1,"startedAt":"2030-01-01T10:00:00Z","finishedAt":"2030-01-01T10:01:00Z"}}},
		{"name":"io","state":{"running":{"startedAt":"2030-01-01T10:01:30Z"}}}]}}`
	// runsCase answers the one question status asks about runs.
	runsCase := func(command string, annotations ...string) string {
		by := `"` + kube.RunByKey + `":"sam"`
		if len(annotations) > 0 {
			by = annotations[0]
		}
		return `*"get -o json jobs,pods"*) echo '{"items":[
			{"kind":"Job","metadata":{"name":"run-1","uid":"abcd1234ef","creationTimestamp":"2030-01-01T09:59:00Z","labels":{"` + kube.RunLabel + `":"shop"},
			"annotations":{"` + kube.RunCommandKey + `":"` + command + `",` + by + `,"` + kube.RunRepoKey + `":"shop"}},"status":{"failed":1}},` + pod + `]}'`
	}
	// workloadCase answers the question status asks about the Deployments and StatefulSets.
	workloadCase := func(generation, observed int, waking bool) string {
		annotations := ""
		if waking {
			annotations = `,"annotations":{"` + kube.WakingKey + `":"2030-01-01T09:00:00Z"}`
		}
		return `*"get -o json deployments,statefulsets"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"web","generation":` +
			strconv.Itoa(generation) + annotations + `},"spec":{"replicas":1},"status":{"observedGeneration":` +
			strconv.Itoa(observed) + `,"readyReplicas":1}}]}'`
	}
	for name, c := range map[string]struct {
		answer   string
		has, not []string
	}{
		"without a run":  {"", nil, []string{"Runs"}},
		"one that ended": {runsCase("npm test"), []string{"Runs", "abcd1234", "ended, exit 1", "1m0s", "npm test", "sam"}, nil},
		"one that waits": {`*"get -o json jobs,pods"*) echo '{"items":[{"kind":"Job","metadata":{"name":"run-2","uid":"ffff0000aa","annotations":{"` + kube.MessageKey + `":"waits for its turn"}},"spec":{"suspend":true}}]}'`, []string{"queued: waits for its turn"}, nil},
		"one of an agent with a long name": {runsCase("make", `"`+kube.RunByKey+`":"`+strings.Repeat("n", 60)+`","`+kube.RunAgentKey+`":"true"`),
			[]string{" " + strings.Repeat("n", 37) + "…, through an agent\n"}, []string{strings.Repeat("n", 38)}},
		"one of an agent without a name": {runsCase("make", `"`+kube.RunAgentKey+`":"true"`), []string{"  an agent\n"}, []string{"through"}},
		"a command with color":           {runsCase(`make \u001b[31mred`), []string{"make [31mred"}, []string{"\x1b"}},
		"a workload that wakes":          {workloadCase(3, 2, true), []string{"Deployment/web 0/1"}, nil},
		"a workload that runs":           {workloadCase(3, 2, false), []string{"Deployment/web 1/1"}, nil},
		"a wake that is seen":            {workloadCase(3, 3, true), []string{"Deployment/web 1/1"}, nil},
	} {
		calls := belonging(t, "", c.answer)
		said, err := ploceus("status", "-n", "alpha")
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for _, want := range append(c.has, c.not...) {
			if strings.Contains(said, want) != (slices.Index(c.has, want) >= 0) {
				t.Errorf("%s: %q in %q", name, want, said)
			}
		}
		if n := strings.Count(calls(), "get -o json jobs,pods -l "+kube.RunLabel); n != 1 {
			t.Errorf("%s: %d questions about runs:\n%s", name, n, calls())
		}
	}
}

// Catches: status keeping http:// before a host whatever the scheme is, the port of the local cluster in the address
// of a service in a folder that belongs to a cluster elsewhere, that port gone where it means something, and a setting
// that is named left out of the address.
func TestStatusShowsAnAddressWithAPortOnlyWhereItMeansSomething(t *testing.T) {
	const ask = `get ingress -o jsonpath={range .items[*].spec.rules[*]}{.host}`
	for name, c := range map[string]struct {
		server, port, scheme, keptScheme, keptPort string // server: the record of the folder; kept: what the login kept
		named, schemeNamed                         bool
		want                                       string
	}{
		"without a record":          {want: "http://web-alpha.test:18088"},
		"of this machine":           {server: kubetest.HereServer, want: "http://web-alpha.test:18088"},
		"elsewhere":                 {server: kubetest.ThereServer, want: "http://web-alpha.test"},
		"elsewhere, a port named":   {server: kubetest.ThereServer, port: ":2", named: true, want: "http://web-alpha.test:2"},
		"a scheme and a port named": {scheme: "https", schemeNamed: true, port: ":8443", named: true, want: "https://web-alpha.test:8443"},
		"a record that kept both":   {server: kubetest.ThereServer, keptScheme: "https", keptPort: ":8443", want: "https://web-alpha.test:8443"},
	} {
		calls := belonging(t, c.server, `*"get ingress -o jsonpath="*) printf 'web-alpha.test\n'`)
		if c.keptScheme != "" || c.keptPort != "" {
			record, chosen, err := kube.ReadChoice()
			if err != nil || !chosen {
				t.Fatal(err)
			}
			record.Scheme, record.Port = c.keptScheme, c.keptPort
			if err := kube.WriteChoice(record); err != nil {
				t.Fatal(err)
			}
		}
		httpPort(t, c.port, c.named)
		scheme(t, c.scheme, c.schemeNamed)
		said, err := ploceus("status", "-n", "alpha")
		if err != nil || !strings.Contains(said, c.want+"\n") || !strings.Contains(calls(), ask+`{"\n"}{end}`) || strings.Contains(calls(), "http://") {
			t.Errorf("%s: %q %v, called %s", name, said, err, calls())
		}
	}
}
