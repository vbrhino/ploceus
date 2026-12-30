package kube_test

import (
	"os"
	"path/filepath"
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
