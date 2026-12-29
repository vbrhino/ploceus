package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/view"
)

func TestListAndUIShowAnAnnouncedDeletion(t *testing.T) {
	last, at := time.Now().Add(-16*kubetest.Day), time.Now().Add(2*kubetest.Day)
	for name, c := range map[string]struct {
		n     kube.Namespace
		data  map[string]string
		shown bool
		stays string // why the list says that it can't expire
	}{
		"announced":     {kubetest.Aged(nil, nil), map[string]string{"last": kubetest.Stamp(last), kube.DeleteAtKey: kubetest.Stamp(at)}, true, ""},
		"not announced": {kubetest.Aged(nil, nil), map[string]string{"last": kubetest.Stamp(last)}, false, ""},
		"out of date":   {kubetest.Aged(nil, nil), map[string]string{"last": kubetest.Stamp(time.Now()), kube.DeleteAtKey: kubetest.Stamp(at)}, false, ""},
		"kept":          {kubetest.Aged(map[string]string{kube.KeepLabel: "true"}, nil), map[string]string{"last": kubetest.Stamp(last), kube.DeleteAtKey: kubetest.Stamp(at)}, false, ""},
		"unreadable":    {kubetest.Aged(nil, nil), map[string]string{"last": kubetest.Stamp(last), kube.DeleteAtKey: "<b>"}, false, "the time of its announced deletion can't be read"},
	} {
		kubetest.Expiring(t, c.n, "true", c.data)
		var out strings.Builder
		if err := lifetime.List(&out); err != nil || strings.Contains(out.String(), "will be deleted after") != c.shown ||
			strings.Contains(out.String(), "can't expire: "+c.stays) != (c.stays != "") || !strings.HasPrefix(out.String(), "alpha\t") {
			t.Errorf("%s: err %v, list %q", name, err, out.String())
		}
		res := ask(signed(&Service{}), "GET", "/api/environments", "")
		var got []view.Summary
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got) != 1 {
			t.Fatalf("%s: %v %s", name, err, res.Body)
		}
		if got[0].CantExpire != c.stays {
			t.Errorf("%s: can't expire %q", name, got[0].CantExpire)
		}
		if c.shown && (got[0].DeleteAt != kubetest.Stamp(at) || got[0].Volumes != 2) || !c.shown && got[0].DeleteAt != "" {
			t.Errorf("%s: %+v", name, got[0])
		}
	}
}

// Catches: a page that sends a team admin to a cluster admin for times they may set again themselves under Sleep settings, and a
// laptop sent to that page it isn't on.
func TestTheWayOutOfUnreadableTimesFitsWhereItIsShown(t *testing.T) {
	n := kubetest.Aged(nil, map[string]string{kube.DeleteAnnotation: "yesterday"})
	kubetest.Expiring(t, n, "true", map[string]string{"last": kubetest.Stamp(time.Now().Add(-16 * kubetest.Day))})
	var out strings.Builder
	if err := lifetime.List(&out); err != nil || !strings.Contains(out.String(), "can't expire: its own times can't be read; a cluster admin corrects or removes the annotations "+
		kube.SleepAnnotation+" and "+kube.DeleteAnnotation) {
		t.Errorf("err %v, list %q", err, out.String())
	}
	for where, c := range map[string]struct {
		s    *Service
		want string
	}{
		"the page of the server": {signed(&Service{}), "an admin of the team or a global admin sets them again under Sleep settings"},
		"the page of a laptop": {&Service{Laptop: &laptop{}},
			"a cluster admin corrects or removes the annotations " + kube.SleepAnnotation + " and " + kube.DeleteAnnotation},
	} {
		res := ask(c.s, "GET", "/api/environments", "")
		var got []view.Summary
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got) != 1 {
			t.Fatalf("%s: %v %s", where, err, res.Body)
		}
		if got[0].CantExpire != "its own times can't be read; "+c.want {
			t.Errorf("%s: can't expire %q", where, got[0].CantExpire)
		}
	}
}

// The view is filled object by object; what one of them adds must still be there when all are read.
func TestAnEnvironmentViewJoinsWhatItsObjectsSay(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json namespace alpha"*) echo '{"metadata":{"labels":{"` + kube.EnvLabel + `":"true"}}}';;
  *"get -o json configmaps ploceus-"*) cat "$PLOCEUS_HOME/records";;
  *) cat "$PLOCEUS_HOME/objects";;
esac`
	objects, records := kubetest.Split(t, `{"items":[
    {"kind":"Deployment","metadata":{"name":"web","annotations":{"`+kube.WakesKey+`":"[{\"at\":\"x\",\"steps\":[{\"name\":\"Starting\",\"ms\":5}]}]"}},"spec":{"template":{"spec":{"containers":[{"name":"app"}]}}},"status":{"readyReplicas":1}},
    {"kind":"Deployment","metadata":{"name":"redis","annotations":{"meta.helm.sh/release-name":"infra"}},"spec":{"template":{"spec":{"containers":[{"name":"redis"}]}}}},
    {"kind":"Job","metadata":{"name":"seed"},"spec":{"template":{"spec":{"containers":[{"name":"load"}]}}},"status":{"succeeded":1}},
    {"kind":"Ingress","spec":{"rules":[{"host":"web.test","http":{"paths":[{"backend":{"service":{"name":"web"}}}]}}]}},
    {"kind":"ConfigMap","metadata":{"name":"`+kube.TimesState+`"},"data":{"shop":"[{\"at\":\"x\",\"steps\":[{\"name\":\"Apply\",\"ms\":7}]}]"}},
    {"kind":"ConfigMap","metadata":{"name":"`+kube.ReposState+`"},"data":{"shop":"{\"resources\":[\"deployment.apps/web\",\"job.batch/seed\"]}"}}]}`)
	for name, text := range map[string]string{"kubectl": script, "alpha.yaml": "", "admin.yaml": "", "objects": objects, "records": records} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	res := ask(signed(&Service{}), "GET", "/api/environments/alpha", "")
	var got view.Environment
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got.Workloads) != 3 {
		t.Fatalf("%v %s", err, res.Body)
	}
	redis, seed, web := got.Workloads[0], got.Workloads[1], got.Workloads[2]
	// Catches: the page not told about a missing probe, or infra or a job marked.
	if web.NoProbe != "app" || seed.NoProbe != "" || redis.NoProbe != "" {
		t.Errorf("no probe: web %q, seed %q, redis %q", web.NoProbe, seed.NoProbe, redis.NoProbe)
	}
	// Catches: kept times that don't reach the page.
	if len(got.Times["shop"]) != 1 || got.Times["shop"][0].Total() != 7 || len(web.Wakes) != 1 || web.Wakes[0].Total() != 5 {
		t.Errorf("times %+v, wakes %+v", got.Times, web.Wakes)
	}
	if seed.Phase != "Completed" || web.Ready != 1 || web.Wanted != 1 || web.Repo != "shop" || !strings.HasPrefix(web.URL, "http://web.test") {
		t.Errorf("%+v", got.Workloads)
	}
}
