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
    {"kind":"Deployment","metadata":{"name":"web"},"status":{"readyReplicas":1}},
    {"kind":"Job","metadata":{"name":"seed"},"status":{"succeeded":1}},
    {"kind":"Ingress","spec":{"rules":[{"host":"web.test","http":{"paths":[{"backend":{"service":{"name":"web"}}}]}}]}},
    {"kind":"ConfigMap","metadata":{"name":"` + kube.ReposState + `"},"data":{"shop":"{\"resources\":[\"deployment.apps/web\"]}"}}]}';;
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
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got.Workloads) != 2 {
		t.Fatalf("%v %s", err, res.Body)
	}
	seed, web := got.Workloads[0], got.Workloads[1]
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
