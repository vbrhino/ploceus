package ui

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lifetime"
)

func TestListAndUIShowAnAnnouncedDeletion(t *testing.T) {
	last, at := time.Now().Add(-16*kubetest.Day), time.Now().Add(2*kubetest.Day)
	for name, c := range map[string]struct {
		n     kube.Namespace
		data  map[string]string
		shown bool
	}{
		"announced":     {kubetest.Aged(nil, nil), map[string]string{"last": kubetest.Stamp(last), kube.DeleteAtKey: kubetest.Stamp(at)}, true},
		"not announced": {kubetest.Aged(nil, nil), map[string]string{"last": kubetest.Stamp(last)}, false},
		"out of date":   {kubetest.Aged(nil, nil), map[string]string{"last": kubetest.Stamp(time.Now()), kube.DeleteAtKey: kubetest.Stamp(at)}, false},
		"kept":          {kubetest.Aged(map[string]string{kube.KeepLabel: "true"}, nil), map[string]string{"last": kubetest.Stamp(last), kube.DeleteAtKey: kubetest.Stamp(at)}, false},
		"unreadable":    {kubetest.Aged(nil, nil), map[string]string{"last": kubetest.Stamp(last), kube.DeleteAtKey: "<b>"}, false},
	} {
		kubetest.Expiring(t, c.n, "true", c.data)
		var out strings.Builder
		if err := lifetime.List(&out); err != nil || strings.Contains(out.String(), "ploceus env extend alpha") != c.shown || !strings.HasPrefix(out.String(), "alpha\t") {
			t.Errorf("%s: err %v, list %q", name, err, out.String())
		}
		res := httptest.NewRecorder()
		(&ui{}).environments(res, nil)
		var got []environmentSummary
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got) != 1 {
			t.Fatalf("%s: %v %s", name, err, res.Body)
		}
		if c.shown && (got[0].DeleteAt != kubetest.Stamp(at) || got[0].Volumes != 2) || !c.shown && got[0].DeleteAt != "" {
			t.Errorf("%s: %+v", name, got[0])
		}
	}
}

func TestTheCatalogOfTheUIHoldsNoLocalPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir) // no logins of whoever runs the test
	file := filepath.Join(dir, "catalog.yaml")
	if err := os.WriteFile(file, []byte("repos: [{name: shop, path: shop}]"), 0o600); err != nil {
		t.Fatal(err)
	}
	saved := config.Current.Catalogs
	t.Cleanup(func() { config.Current.Catalogs = saved })
	config.Current.Catalogs = []string{file}
	res := httptest.NewRecorder()
	(&ui{}).catalog(res, nil)
	var got []deploy.Item
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got) != 1 || got[0].Name != "shop" || strings.Contains(res.Body.String(), dir) {
		t.Errorf("err %v, catalog %s", err, res.Body)
	}
}

// The view is filled object by object; what one of them adds must still be there when all are read.
func TestAnEnvironmentViewJoinsWhatItsObjectsSay(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *) echo '{"items":[
    {"kind":"Deployment","metadata":{"name":"web"},"spec":{"template":{"spec":{"containers":[{"name":"app"}]}}},"status":{"readyReplicas":1}},
    {"kind":"Deployment","metadata":{"name":"redis","annotations":{"meta.helm.sh/release-name":"infra"}},"spec":{"template":{"spec":{"containers":[{"name":"redis"}]}}}},
    {"kind":"Job","metadata":{"name":"seed"},"spec":{"template":{"spec":{"containers":[{"name":"load"}]}}},"status":{"succeeded":1}},
    {"kind":"Ingress","spec":{"rules":[{"host":"web.test","http":{"paths":[{"backend":{"service":{"name":"web"}}}]}}]}},
    {"kind":"ConfigMap","metadata":{"name":"` + kube.ReposState + `"},"data":{"shop":"{\"resources\":[\"deployment.apps/web\",\"job.batch/seed\"]}"}}]}';;
esac`
	for name, text := range map[string]string{"kubectl": script, "alpha.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	req := httptest.NewRequest("GET", "/api/environments/alpha", nil)
	req.SetPathValue("ns", "alpha")
	res := httptest.NewRecorder()
	(&ui{}).environment(res, req)
	var got environmentView
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got.Workloads) != 3 {
		t.Fatalf("%v %s", err, res.Body)
	}
	redis, seed, web := got.Workloads[0], got.Workloads[1], got.Workloads[2]
	// Catches: the page not told about a missing probe, or infra or a job marked.
	if web.NoProbe != "app" || seed.NoProbe != "" || redis.NoProbe != "" {
		t.Errorf("no probe: web %q, seed %q, redis %q", web.NoProbe, seed.NoProbe, redis.NoProbe)
	}
	if seed.Phase != "Completed" || web.Ready != 1 || web.Wanted != 1 || web.Repo != "shop" || !strings.HasPrefix(web.URL, "http://web.test") {
		t.Errorf("%+v", got.Workloads)
	}
}

// Catches: a job that fails before its deploy begins hides behind an older result, or an old job hides a newer one.
func TestListJobsSaysWhetherADeployBegan(t *testing.T) {
	early, late := &job{}, &job{}
	_, _ = early.Write([]byte("unknown ref feature\n"))
	_, _ = late.Write([]byte("==> 2030-01-01T00:00:00Z Read manifest\n"))
	res := httptest.NewRecorder()
	(&ui{jobs: []*job{early, late}}).listJobs(res, nil)
	var got []struct{ Began bool }
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got) != 2 || got[0].Began || !got[1].Began {
		t.Errorf("%v: %s", err, res.Body)
	}
}

// Catches: an extra call at every refresh, none when one is needed, or a view that fails without the right to read events.
func TestEventsAreReadOnlyForWhatThePodsDoNotExplain(t *testing.T) {
	const (
		web    = `{"kind":"Deployment","metadata":{"name":"web","uid":"d1"},"status":{"readyReplicas":1}}`
		slow   = `{"kind":"Deployment","metadata":{"name":"slow","uid":"d2"}}`
		other  = `{"kind":"Deployment","metadata":{"name":"other","uid":"d3"}}`
		crash  = `{"kind":"Deployment","metadata":{"name":"crash","uid":"d4"}}`
		seed   = `{"kind":"Job","metadata":{"name":"seed","uid":"j1"},"status":{"failed":1}}`
		failed = `{"kind":"Job","metadata":{"name":"old","uid":"j2"},"status":{"failed":1,"conditions":[{"type":"Failed","status":"True"}]}}`
		seeds  = `{"kind":"Pod","metadata":{"name":"seed-2","ownerReferences":[{"uid":"j1"}]},"status":{"containerStatuses":[{"ready":true,"state":{"running":{}}}]}}`
		broke  = `{"kind":"Pod","metadata":{"name":"crash-1","ownerReferences":[{"uid":"d4"}]},"status":{"containerStatuses":[{"restartCount":1,"lastState":{"terminated":{"exitCode":2}}}]}}`
	)
	const slowNew = `{"kind":"Pod","metadata":{"name":"web-2","uid":"p1","ownerReferences":[{"uid":"d1"}]},"status":{"containerStatuses":[{"ready":false,"state":{"running":{}}}]}}`
	for name, c := range map[string]struct {
		items, events string
		calls         int
	}{
		"all explained or fine":        {strings.Join([]string{web, crash, seed, seeds, broke, failed}, ","), "", 0},
		"ready, but the new pod isn't": {web + "," + slowNew, `printf '%s' '{"items":[{"reason":"R","message":"line one\n` + strings.Repeat("x", 600) + `","involvedObject":{"uid":"p1"}}]}'`, 1},
		"two unexplained":              {web + "," + slow + "," + other, `echo '{"items":[{"reason":"R","message":"probe","involvedObject":{"uid":"d2"}}]}'`, 1},
		"events can't be read":         {web + "," + slow + "," + other, `echo forbidden >&2; exit 1`, 1},
	} {
		dir := t.TempDir()
		script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json events"*) echo "$*" >> "` + dir + `/calls"; ` + c.events + `;;
  *) echo '{"items":[` + c.items + `]}';;
esac`
		for file, text := range map[string]string{"kubectl": script, "alpha.yaml": ""} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		req := httptest.NewRequest("GET", "/api/environments/alpha", nil)
		req.SetPathValue("ns", "alpha")
		res := httptest.NewRecorder()
		(&ui{}).environment(res, req)
		var got environmentView
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got.Workloads) == 0 {
			t.Fatalf("%s: %v %s", name, err, res.Body)
		}
		calls, _ := os.ReadFile(dir + "/calls")
		if n := strings.Count(string(calls), "--field-selector=type=Warning"); n != c.calls || n != strings.Count(string(calls), "\n") {
			t.Errorf("%s: %q", name, calls)
		}
		phases, states := map[string]string{}, map[string]string{}
		for _, w := range got.Workloads {
			phases[w.Name], states[w.Name] = w.Phase, w.Trouble.State
		}
		if name == "all explained or fine" && (phases["seed"] != "Running" || phases["old"] != "Failed" || states["crash"] != "Crashing") {
			t.Errorf("%s: %v %v", name, phases, states)
		}
		if reason := got.Workloads[0].Trouble.Reason; name == "ready, but the new pod isn't" && (!strings.HasPrefix(reason, "R: line one xxx") || len(reason) > 500) {
			t.Errorf("%s: %q", name, reason)
		}
		if name == "two unexplained" && (states["slow"] != "Not ready" || states["other"] != "") {
			t.Errorf("%s: %v", name, states)
		}
	}
}

// Catches: a deploy job without a time, or not that of the cluster, so no later entry ever replaces it.
func TestADeployJobKeepsWhenItStarted(t *testing.T) {
	for name, clock := range map[string]string{"by the cluster": `printf 2030-01-01T10:00:00Z`, "cluster unreachable": `exit 1`} {
		dir := t.TempDir()
		script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *ploceus-clock*) ` + clock + `;;
esac`
		for file, text := range map[string]string{"kubectl": script, "alpha.yaml": ""} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		u := &ui{exe: "true"}
		u.start(httptest.NewRecorder(), "alpha", "shop", "deploy")
		var got []struct {
			Running bool
			Started string
		}
		kubetest.Eventually(t, "the job ends", func() bool {
			res := httptest.NewRecorder()
			u.listJobs(res, nil)
			return json.Unmarshal(res.Body.Bytes(), &got) == nil && len(got) == 1 && !got[0].Running
		})
		at, err := time.Parse(time.RFC3339, got[0].Started)
		if name == "by the cluster" && got[0].Started != "2030-01-01T09:59:55Z" || name != "by the cluster" && (err != nil || time.Since(at).Abs() > time.Minute) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
