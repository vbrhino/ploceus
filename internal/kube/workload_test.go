package kube_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: a workload without pods that is told to wake while it can't or needn't be, or a refusal for want of the
// RoleBinding that reads as a workload without pods.
func TestLogsWithoutAPod(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"-n beta get"*) echo 'Error from server (Forbidden): deployments.apps is forbidden' >&2; exit 1;;
  *"-n beta logs"*) echo 'Error from server (Forbidden): pods is forbidden' >&2; exit 1;;
  *"get job seed"*) ;;
  *"get job"*) exit 1;;
  *"get -o json"*) cat "` + dir + `/workloads";;
  *" logs "*) echo 'Error from server (Forbidden): pods is forbidden' >&2; exit 1;;
esac`
	workload := func(name, replicas, annotations string) string {
		return `{"kind":"Deployment","metadata":{"name":"` + name + `","annotations":{` + annotations + `}},"spec":{"replicas":` + replicas + `}}`
	}
	const slept = `"ploceus.dev/replicas":"1"`
	workloads := `{"items":[` + workload("web", "0", slept) + `,` + workload("seed", "0", slept) + `,` +
		workload("queued", "0", slept+`,"ploceus.dev/wake-requested":"x"`) + `,` + workload("starting", "1", "") + `,` +
		workload("off", "0", "") + `,` + workload("away", "0", slept+`,"ploceus.dev/replaced-by":"x"`) + `]}`
	const none = "#!/bin/sh\nexit 1\n" // nothing is started for real
	for name, text := range map[string]string{"kubectl": script, "helm": none, "docker": none, "workloads": workloads, "alpha.yaml": "", "beta.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for _, c := range []struct{ ns, name, want string }{
		{"alpha", "web", `web sleeps; "ploceus wake -n alpha" starts it`},
		{"alpha", "seed", "seed is a job without a pod: none has started yet, or it was removed; to run it anew, delete the job with kubectl and deploy its repository again"}, // the job, not the deployment
		{"alpha", "queued", `queued has no pod yet; "ploceus status -n alpha" shows how far it is`},
		{"alpha", "starting", `starting has no pod yet; "ploceus status -n alpha" shows how far it is`},
		{"alpha", "off", "off is scaled to 0, so it has no pod; set its replicas and deploy its repository again"},
		{"alpha", "away", "away runs on a laptop, so it has no pod here; its output is in the terminal of the command that replaced it"},
		{"beta", "web", "kubectl logs: Error from server (Forbidden): pods is forbidden"},
	} {
		k, err := kube.Developer(c.ns)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := k.Logs(c.name, 5); err == nil || err.Error() != c.want {
			t.Errorf("%s/%s: %v, want %s", c.ns, c.name, err, c.want)
		}
	}
}

// Catches: an empty or blank log of the run before taken for the answer, so that a crash shows no log, and the log of now
// shown instead of the one that tells why the container ended.
func TestCrashLogSkipsAnEmptyRunBefore(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *" logs empty "*--previous*) ;;
  *" logs blank "*--previous*) printf ' \n\t\n';;
  *" logs both "*--previous*) echo before;;
  *" logs none "*) ;;
  *" logs "*) echo now;;
esac`
	const none = "#!/bin/sh\nexit 1\n" // nothing is started for real
	for name, text := range map[string]string{"kubectl": script, "helm": none, "docker": none, "alpha.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	for pod, want := range map[string]string{"empty": "now\n", "blank": "now\n", "both": "before\n", "none": ""} {
		if got := k.CrashLog(pod, "c"); got != want {
			t.Errorf("%s: %q, want %q", pod, got, want)
		}
	}
}

// Catches: a run not found by its id, a run taken before a workload of that name, two runs with one id taken for one,
// an ordinary Job taken by its UID, and an extra call for a name that is found.
func TestLogsByRunID(t *testing.T) {
	base := os.Getenv("PATH")
	setup := func(t *testing.T, files map[string]string) (kube.Cluster, func() string) {
		t.Helper()
		dir := t.TempDir()
		script := `#!/bin/sh
cd "` + dir + `"
echo "$*" >> calls
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json deployments,statefulsets"*) cat workloads;;
  *"get -o json jobs -l ` + kube.RunLabel + `"*) cat runs;;
  *"get -o json jobs"*) cat alljobs;;
  *" get job "*)
    rest=${*#* get job }
    name=${rest%% *}
    if [ -f "job-$name" ]; then cat "job-$name"; else exit 1; fi;;
  *" logs "*)
    if [ -f logsfail ]; then echo 'error: timed out waiting for the condition' >&2; exit 1; fi
    echo "$*";;
  *) echo "unexpected: $*" >&2; exit 1;;
esac`
		all := map[string]string{"kubectl": script, "alpha.yaml": "", "workloads": `{"items":[]}`, "runs": `{"items":[]}`, "alljobs": `{"items":[]}`}
		for name, text := range files {
			all[name] = text
		}
		for name, text := range all {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+base)
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		k, err := kube.Developer("alpha")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "calls")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return k, func() string {
			b, _ := os.ReadFile(filepath.Join(dir, "calls"))
			return string(b)
		}
	}
	const (
		runOne   = `{"metadata":{"name":"run-1","uid":"abcd1234-0001","labels":{"ploceus.dev/run":"shop"}},"spec":{"suspend":false}}`
		deploy   = `{"kind":"Deployment","metadata":{"name":"abcd1234","annotations":{}},"spec":{"replicas":1}}`
		ordinary = `{"metadata":{"name":"seed","uid":"5eed0000-0001"},"spec":{}}`
	)
	logDeployment := func(name string) string {
		return "-n alpha logs deployment/" + name + " --tail=5 --all-containers --all-pods --prefix --timestamps --pod-running-timeout=1ms\n"
	}

	// Its id gives the log of the command of a run.
	k, calls := setup(t, map[string]string{"runs": `{"items":[` + runOne + `]}`, "job-run-1": runOne})
	got, err := k.Logs("abcd1234", 5)
	want := "-n alpha logs job/run-1 --tail=5 -c " + kube.RunContainer + " --timestamps --pod-running-timeout=1ms\n"
	if err != nil || got != want {
		t.Errorf("id: %q, %v, want %q; calls %q", got, err, want, calls())
	}

	// An id of a run without a pod says what a run by name says.
	waiting := strings.Replace(runOne, `"suspend":false`, `"suspend":true`, 1)
	k, _ = setup(t, map[string]string{"runs": `{"items":[` + waiting + `]}`, "logsfail": ""})
	if got, err := k.Logs("abcd1234", 5); err == nil || got != "" || err.Error() != "this run waits, so there is no log yet" {
		t.Errorf("waiting id: %q, %v", got, err)
	}

	// Runs that can't be read are no answer about the id.
	k, calls = setup(t, map[string]string{"runs": "cut"})
	if got, err := k.Logs("abcd1234", 5); err == nil || got != "" || strings.Contains(calls(), " logs ") {
		t.Errorf("unreadable runs: %q, %v, calls %q", got, err, calls())
	}

	// A workload of that name goes first, also when the name looks like an id.
	k, calls = setup(t, map[string]string{"workloads": `{"items":[` + deploy + `]}`, "runs": `{"items":[` + runOne + `]}`, "job-run-1": runOne})
	got, err = k.Logs("abcd1234", 5)
	wantCalls := "-n alpha get -o json deployments,statefulsets\n-n alpha get job abcd1234 -o json\n" + logDeployment("abcd1234")
	if err != nil || got != logDeployment("abcd1234") || calls() != wantCalls {
		t.Errorf("workload first: %q, %v, calls %q, want %q", got, err, calls(), wantCalls)
	}

	// Two runs with one id show no log.
	other := strings.Replace(runOne, `"name":"run-1","uid":"abcd1234-0001"`, `"name":"run-2","uid":"abcd1234-0002"`, 1)
	k, calls = setup(t, map[string]string{"runs": `{"items":[` + runOne + `,` + other + `]}`})
	got, err = k.Logs("abcd1234", 5)
	if err == nil || got != "" || err.Error() != "more than one run has the id abcd1234: give logs the name of one of these Jobs: run-1, run-2" || strings.Contains(calls(), " logs ") {
		t.Errorf("two runs: %q, %v, calls %q", got, err, calls())
	}

	// An ordinary Job is not a run, also when its UID begins with the id: the labelled list leaves it out, while a list
	// without the label would answer with alljobs.
	k, calls = setup(t, map[string]string{"runs": `{"items":[` + runOne + `]}`, "alljobs": `{"items":[` + ordinary + `,` + runOne + `]}`})
	got, err = k.Logs("5eed0000", 5)
	if err != nil || got != logDeployment("5eed0000") || !strings.Contains(calls(), "-n alpha get -o json jobs -l "+kube.RunLabel+"\n") {
		t.Errorf("ordinary job: %q, %v, calls %q, want today's answer from the labelled list", got, err, calls())
	}

	// A workload found by name makes no call to list runs.
	quiet := `{"kind":"Deployment","metadata":{"name":"quiet","annotations":{}},"spec":{"replicas":1}}`
	k, calls = setup(t, map[string]string{"workloads": `{"items":[` + quiet + `]}`})
	got, err = k.Logs("quiet", 5)
	wantCalls = "-n alpha get -o json deployments,statefulsets\n-n alpha get job quiet -o json\n" + logDeployment("quiet")
	if err != nil || got != logDeployment("quiet") || calls() != wantCalls {
		t.Errorf("calls of a deployment: %q, %v, calls %q, want %q", got, err, calls(), wantCalls)
	}
}

// Catches: the log of a run with the lines of its other container or a prefix, one of an ordinary job without them, and
// a run without a pod that advises to deploy, or says that the log is gone of one that hasn't written any.
func TestLogsOfARun(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"-n beta get job run"*) echo '{"metadata":{"labels":{"` + kube.RunLabel + `":"shop"}},"status":{"failed":1}}';;
  *"get job refused"*) echo '{"metadata":{"labels":{"` + kube.RunLabel + `":"shop"}},"status":{"conditions":[{"type":"Failed","status":"True"}]}}';;
  *"get job starts"*) echo '{"metadata":{"labels":{"` + kube.RunLabel + `":"shop"}},"spec":{"suspend":false},"status":{}}';;
  *"get job run"*) echo '{"metadata":{"labels":{"` + kube.RunLabel + `":"shop"}},"spec":{"suspend":false}}';;
  *"get job waits"*) echo '{"metadata":{"labels":{"` + kube.RunLabel + `":"shop"}},"spec":{"suspend":true}}';;
  *"get job seed"*) echo '{"metadata":{},"spec":{}}';;
  *"get job"*) exit 1;;
  *"-n beta logs"*) echo 'error: timed out waiting for the condition' >&2; exit 1;;
  *" logs "*) echo "$*";;
  *) echo '{"items":[]}';;
esac`
	for name, text := range map[string]string{"kubectl": script, "alpha.yaml": "", "beta.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for _, c := range []struct{ ns, name, want string }{
		{"alpha", "run", "-n alpha logs job/run --tail=5 -c run --timestamps --pod-running-timeout=1ms\n"},
		{"alpha", "seed", "-n alpha logs job/seed --tail=5 --all-containers --all-pods --prefix --timestamps --pod-running-timeout=1ms\n"},
		{"beta", "run", "the pod of this run is gone, and its log with it"},
		{"beta", "refused", "the pod of this run is gone, and its log with it"},
		{"beta", "starts", "this run has no pod yet, so there is no log yet"},
		{"beta", "waits", "this run waits, so there is no log yet"},
	} {
		k, err := kube.Developer(c.ns)
		if err != nil {
			t.Fatal(err)
		}
		got, err := k.Logs(c.name, 5)
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s %s: %q", c.ns, c.name, got)
		}
	}
}
