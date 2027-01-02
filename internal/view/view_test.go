package view

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/runs"
)

func read() (Environment, error) {
	k, err := kube.Developer("alpha")
	if err != nil {
		return Environment{}, err
	}
	return Read(k)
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

// belongs makes the folder of the credentials belong to the cluster at server, or to none without one.
func belongs(t *testing.T, server string) {
	t.Helper()
	if server == "" {
		return
	}
	c := kube.Choice{Server: server, Certificate: "sha256:" + strings.Repeat("a", 64), How: kube.ByAdmin,
		Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	if err := kube.WriteChoice(c); err != nil {
		t.Fatal(err)
	}
}

// kept makes the folder belong to the cluster at server as a login that kept the scheme and the port would leave it.
func kept(t *testing.T, server, scheme, port string) {
	t.Helper()
	c := kube.Choice{Server: server, Certificate: "sha256:" + strings.Repeat("a", 64), How: kube.ByAdmin,
		Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Scheme: scheme, Port: port}
	if err := kube.WriteChoice(c); err != nil {
		t.Fatal(err)
	}
}

// scheme is what the program has of PLOCEUS_SCHEME: named, so set even when that is empty, or not named at all.
func scheme(t *testing.T, given string, named bool) {
	t.Helper()
	t.Setenv("PLOCEUS_SCHEME", given)
	if !named {
		os.Unsetenv("PLOCEUS_SCHEME")
	}
}

// Catches: the port of the local cluster in the address of a service in a folder that belongs to a cluster elsewhere,
// that port gone where it means something, and no address for a service an Ingress leads to.
func TestAnAddressHasNoPortOfThisMachineElsewhere(t *testing.T) {
	const (
		ingress = `{"kind":"Ingress","metadata":{"name":"web"},"spec":{"rules":[{"host":"web-alpha.test","http":{"paths":[{"path":"/","backend":{"service":{"name":"web"}}}]}}]}}`
		serving = `{"kind":"Deployment","metadata":{"name":"web","uid":"d1"},"status":{"readyReplicas":1}}`
	)
	for name, c := range map[string]struct {
		server, port string
		named        bool
		want         string
	}{
		"without a record":        {want: "http://web-alpha.test:18088"},
		"of this machine":         {server: kubetest.HereServer, want: "http://web-alpha.test:18088"},
		"elsewhere":               {server: kubetest.ThereServer, want: "http://web-alpha.test"},
		"elsewhere, a port named": {server: kubetest.ThereServer, port: ":2", named: true, want: "http://web-alpha.test:2"},
	} {
		dir := t.TempDir()
		script := `#!/bin/sh
case "$*" in
  *"get -o json configmaps"*) echo '{"items":[]}';;
  *) echo '{"items":[` + ingress + `,` + serving + `]}';;
esac`
		for file, text := range map[string]string{"kubectl": script} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		belongs(t, c.server)
		httpPort(t, c.port, c.named)
		got, err := Read(kube.Cluster{})
		if err != nil || len(got.Workloads) != 1 || got.Workloads[0].URL != c.want {
			t.Errorf("%s: %v %+v", name, err, got.Workloads)
		}
	}
}

// Catches: the view keeping http:// before every host whatever the scheme is, and the scheme and the port of the
// settings or of the record of the folder left out of the address.
func TestTheAddressFollowsTheSchemeAndPort(t *testing.T) {
	const (
		ingress = `{"kind":"Ingress","metadata":{"name":"web"},"spec":{"rules":[{"host":"web-alpha.test","http":{"paths":[{"path":"/","backend":{"service":{"name":"web"}}}]}}]}}`
		serving = `{"kind":"Deployment","metadata":{"name":"web","uid":"d1"},"status":{"readyReplicas":1}}`
	)
	for name, c := range map[string]struct {
		server, scheme, port, keptScheme, keptPort string
		schemeNamed, portNamed                     bool
		want                                       string
	}{
		"a scheme and a port named":      {scheme: "https", schemeNamed: true, port: ":8443", portNamed: true, want: "https://web-alpha.test:8443"},
		"a record that kept both":        {server: kubetest.ThereServer, keptScheme: "https", keptPort: ":8443", want: "https://web-alpha.test:8443"},
		"a scheme named beside a record": {server: kubetest.ThereServer, keptScheme: "https", keptPort: ":8443", scheme: "http", schemeNamed: true, want: "http://web-alpha.test:8443"},
	} {
		dir := t.TempDir()
		script := `#!/bin/sh
case "$*" in
  *"get -o json configmaps"*) echo '{"items":[]}';;
  *) echo '{"items":[` + ingress + `,` + serving + `]}';;
esac`
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		if c.server != "" {
			kept(t, c.server, c.keptScheme, c.keptPort)
		}
		httpPort(t, c.port, c.portNamed)
		scheme(t, c.scheme, c.schemeNamed)
		got, err := Read(kube.Cluster{})
		if err != nil || len(got.Workloads) != 1 || got.Workloads[0].URL != c.want {
			t.Errorf("%s: %v %+v", name, err, got.Workloads)
		}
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
		got, err := read()
		if err != nil || len(got.Workloads) == 0 {
			t.Fatalf("%s: %v %+v", name, err, got)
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

// Catches: "Recovered" while a service is gone, old, asleep, away or between two crashes, or without the clock of the
// cluster; never, because of a neighbour or a service at 0; the failure or the restarts left out of the answer.
func TestADeployRecoversOnceItsServicesRunSteadily(t *testing.T) {
	const (
		clock  = `printf 2030-01-01T12:00:00Z`
		probed = `{"name":"app","readinessProbe":{}},{"name":"helper","readinessProbe":{}}`
		bare   = `{"name":"app"}`
		up     = `"replicas":1,"updatedReplicas":1,"readyReplicas":1`
		down   = `"replicas":1,"updatedReplicas":1`
	)
	workload := func(name, spec, status string) string {
		return `{"kind":"Deployment","metadata":{"name":"` + name + `","uid":"` + name + `"},"spec":{"template":{"spec":{"containers":[` + spec + `]}}},"status":{` + status + `}}`
	}
	idle := func(name, annotation string) string {
		return `{"kind":"Deployment","metadata":{"name":"` + name + `","annotations":{` + annotation + `}},"spec":{"replicas":0},"status":{}}`
	}
	pod := func(owner, list string, containers ...string) string {
		return `{"kind":"Pod","metadata":{"name":"` + owner + `-1","ownerReferences":[{"uid":"` + owner + `"}]},"status":{"` + list + `":[` + strings.Join(containers, ",") + `]}}`
	}
	started := func(name, at string, restarts, exit int) string {
		return fmt.Sprintf(`{"name":%q,"ready":true,"restartCount":%d,"state":{"running":{"startedAt":"2030-01-01T%sZ"}},"lastState":{"terminated":{"exitCode":%d}}}`, name, restarts, at, exit)
	}
	web, fresh := workload("web", probed, up), pod("web", "containerStatuses", started("app", "11:59:59", 0, 0))
	again := func(owner, at string) string { return pod(owner, "containerStatuses", started("app", at, 6, 1)) }
	both := []string{web, workload("api", probed, up)}
	for name, c := range map[string]struct {
		items    []string
		recorded string // beside web
		clock    string
		applied  bool
		want     string
		restarts string // of the first workload by name
	}{
		"new pod with probes":    {[]string{web, fresh}, "", clock, true, "recovered", ""},
		"new pod without":        {[]string{workload("web", bare, up), fresh}, "", clock, true, "failed", ""},
		"without, a minute old":  {[]string{workload("web", bare, up), pod("web", "containerStatuses", started("app", "11:59:00", 0, 0))}, "", clock, true, "recovered", ""},
		"restarted a minute ago": {[]string{web, again("web", "11:59:00")}, "", clock, true, "recovered", "6 times, last after exit code 1"},
		"between two crashes":    {[]string{web, again("web", "11:59:01")}, "", clock, true, "failed", "6 times, last after exit code 1"},
		"sidecar between two":    {[]string{web, pod("web", "initContainerStatuses", started("proxy", "11:59:01", 6, 1))}, "", clock, true, "failed", "6 times, last after exit code 1"},
		"second container last":  {[]string{web, pod("web", "containerStatuses", started("app", "11:00:00", 2, 1), started("helper", "11:59:30", 3, 7))}, "", clock, true, "failed", "3 times, last after exit code 7"},
		"first container last":   {[]string{web, pod("web", "containerStatuses", started("app", "11:59:30", 3, 7), started("helper", "11:00:00", 2, 1))}, "", clock, true, "failed", "3 times, last after exit code 7"},
		"first service last":     {append(both, again("web", "11:59:30"), again("api", "11:00:00")), "api", clock, true, "failed", "6 times, last after exit code 1"},
		"second service last":    {append(both, again("web", "11:00:00"), again("api", "11:59:30")), "api", clock, true, "failed", "6 times, last after exit code 1"},
		"waits for next time":    {[]string{workload("web", probed, down)}, "", clock, true, "failed", ""},
		"old version serves":     {[]string{workload("web", probed, `"replicas":2,"updatedReplicas":1,"readyReplicas":1`), fresh}, "", clock, true, "failed", ""},
		"other service waits":    {[]string{web, workload("api", probed, down), fresh}, "api", clock, true, "failed", ""},
		"other one is gone":      {[]string{web, fresh}, "api", clock, true, "failed", ""},
		"other one on laptop":    {[]string{web, idle("api", `"`+kube.ReplacedKey+`":"x"`), fresh}, "api", clock, true, "failed", ""},
		"other one asleep":       {[]string{web, idle("api", `"`+kube.ReplicasKey+`":"1"`), fresh}, "api", clock, true, "failed", ""},
		"other one at 0":         {[]string{web, idle("api", ""), fresh}, "api", clock, true, "recovered", ""},
		"all at 0":               {[]string{idle("web", "")}, "", clock, true, "failed", ""},
		"a neighbour is down":    {[]string{web, workload("other", probed, down), fresh}, "", clock, true, "recovered", ""},
		"not applied":            {[]string{web, fresh}, "", clock, false, "failed", ""},
		"no time":                {[]string{web, again("web", "11:00:00")}, "", "exit 1", true, "failed", "6 times, last after exit code 1"},
	} {
		dir := t.TempDir()
		recorded := `\"deployment.apps/web\"`
		if c.recorded != "" {
			recorded += `,\"deployment.apps/` + c.recorded + `\"`
		}
		record := fmt.Sprintf(`{\"ended\":\"2030-01-01T11:00:00Z\",\"applied\":%v,\"reason\":\"no luck\"}`, c.applied)
		objects := `{"items":[
 {"kind":"ConfigMap","metadata":{"name":"` + kube.ReposState + `"},"data":{"shop":"{\"resources\":[` + recorded + `]}"}},
 {"kind":"ConfigMap","metadata":{"name":"` + kube.DeploysState + `"},"data":{"shop":"` + record + `"}},
 ` + strings.Join(c.items, ",") + `]}`
		script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *ploceus-clock*) ` + c.clock + `;;
  *"get -o json configmaps ploceus-"*) cat "` + dir + `/records";;
  *"json events"*) echo '{"items":[]}';;
  *) cat "` + dir + `/objects";;
esac`
		others, records := kubetest.Split(t, objects)
		for file, text := range map[string]string{"kubectl": script, "alpha.yaml": "", "objects": others, "records": records} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		got, err := read()
		if err != nil || got.Deploys["shop"].State != c.want || got.Deploys["shop"].Reason != "no luck" || got.Workloads[0].Restarts != c.restarts {
			t.Errorf("%s: %v %+v", name, err, got)
		}
	}
}

// Catches: a call more for every environment of a list, age, last use or the date of deletion left out, and text of a
// record or a namespace that isn't a time passed on as one.
func TestAListAsksNoMoreForFiftyEnvironments(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	last := kubetest.Stamp(now.Add(-time.Hour))
	var namespaces, records []string
	for i := range 50 {
		name, created, used := fmt.Sprintf("e%02d", i), "2020-01-02T03:04:05Z", last
		if i == 1 {
			created, used = "<b>", "<b>"
		}
		namespaces = append(namespaces, `{"metadata":{"name":"`+name+`","creationTimestamp":"`+created+`"}}`)
		records = append(records, `{"metadata":{"namespace":"`+name+`"},"data":{"last":"`+used+`"}}`)
	}
	dir := t.TempDir()
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *"json namespaces "*) cat namespaces;;
  *"json configmap ploceus-policy"*) echo 'Error from server (NotFound)' >&2; exit 1;;
  *"json configmap ploceus-defaults"*) echo 'Error from server (NotFound)' >&2; exit 1;;
  *"json configmaps "*) cat records;;
  *) echo unexpected >&2; exit 1;;
esac`
	for file, text := range map[string]string{"kubectl": script, "namespaces": `{"items":[` + strings.Join(namespaces, ",") + `]}`, "records": `{"items":[` + strings.Join(records, ",") + `]}`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	list, err := Environments(kube.Cluster{})
	if err != nil || len(list) != 50 {
		t.Fatal(err, len(list))
	}
	goes := kubetest.Stamp(now.Add(-time.Hour + 7*kubetest.Day + 8*time.Hour))
	if e := list[0]; e.Created != "2020-01-02T03:04:05Z" || e.LastUse != last || e.Goes != goes {
		t.Errorf("%+v", e)
	}
	if e := list[1]; e.Created != "" || e.LastUse != "" || e.Goes != "" {
		t.Errorf("not a time: %+v", e)
	}
	// The namespaces, the policy, the times of the chart and the records.
	if calls, _ := os.ReadFile(filepath.Join(dir, "calls")); strings.Count(string(calls), "\n") != 4 {
		t.Errorf("%s", calls)
	}
}

// Catches: a run shown as a workload of the environment, its Job in what explains why the applications don't run,
// its pod taken for one of them, the run left out of "runs", that list answered as null, and an ordinary Job no
// longer being a workload.
func TestARunIsNoWorkloadOfTheEnvironment(t *testing.T) {
	const (
		web     = `{"kind":"Deployment","metadata":{"name":"web","uid":"d1"},"status":{"readyReplicas":1}}`
		serving = `{"kind":"Pod","metadata":{"name":"web-1","uid":"p1","labels":{"pod-template-hash":"a"},"ownerReferences":[{"kind":"ReplicaSet","name":"web-a","uid":"r1"}]},"status":{"containerStatuses":[{"ready":true,"state":{"running":{}}}]}}`
		run     = `{"kind":"Job","metadata":{"name":"run-1","uid":"j9","labels":{"` + kube.RunLabel + `":"shop"}},"status":{"failed":1}}`
		runPod  = `{"kind":"Pod","metadata":{"name":"run-1-x9","uid":"p9","labels":{"` + kube.RunLabel + `":"shop"},"ownerReferences":[{"kind":"Job","name":"run-1","uid":"j9"}]},
			"status":{"containerStatuses":[{"name":"run","state":{"terminated":{"exitCode":1,"startedAt":"2030-01-01T10:00:00Z","finishedAt":"2030-01-01T10:01:00Z"}}},{"name":"io","state":{"running":{}}}]}}`
		seed  = `{"kind":"Job","metadata":{"name":"seed","uid":"j1"},"status":{"failed":1,"conditions":[{"type":"Failed","status":"True"}]}}`
		seeds = `{"kind":"Pod","metadata":{"name":"seed-1","uid":"p2","ownerReferences":[{"kind":"Job","name":"seed","uid":"j1"}]},"status":{"containerStatuses":[{"restartCount":1,"lastState":{"terminated":{"exitCode":2}}}]}}`
	)
	for name, c := range map[string]struct{ objects, want string }{
		"a run beside an application": {strings.Join([]string{web, serving, run, runPod, seed, seeds}, ","), `"runs":[{"id":"j9","job":"run-1"`},
		"without one":                 {web + "," + serving, `"runs":[]`},
		// The volume of the runs of a repository is no workload; one of an application is.
		"the volume of runs": {`{"kind":"PersistentVolumeClaim","metadata":{"name":"cache","labels":{"` + kube.RunLabel + `":"shop"}},"status":{"phase":"Bound"}},` +
			`{"kind":"PersistentVolumeClaim","metadata":{"name":"data-db-0"},"status":{"phase":"Bound"}}`, `"workloads":[{"name":"data-db-0"`},
	} {
		dir := t.TempDir()
		script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json configmaps"*) echo '{"items":[]}';;
  *) echo '{"items":[` + c.objects + `]}';;
esac`
		for file, text := range map[string]string{"kubectl": script, "alpha.yaml": ""} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		got, err := read()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		names := []string{}
		for _, w := range got.Workloads {
			if w.Name == "run-1" {
				names = append(names, w.Name)
			}
		}
		if len(names) > 0 {
			t.Errorf("%s: a run stands in the workloads: %v", name, names)
		}
		raw, _ := json.Marshal(got)
		if !strings.Contains(string(raw), c.want) || strings.Contains(string(raw), "null") {
			t.Errorf("%s: %s", name, raw)
		}
		if name != "a run beside an application" {
			continue
		}
		if len(got.Runs) != 1 || got.Runs[0].State != runs.Ended || got.Runs[0].Exit == nil || *got.Runs[0].Exit != 1 {
			t.Errorf("%s: %+v", name, got.Runs)
		}
		states := map[string]string{}
		for _, w := range got.Workloads {
			states[w.Name] = w.Trouble.State
		}
		if states["web"] != "" || states["seed"] != "Crashing" {
			t.Errorf("%s: %v", name, states)
		}
		if len(got.pods) != 2 || got.full["job.batch/run-1"].Metadata.Name != "" {
			t.Errorf("%s: %d pods, full %v", name, len(got.pods), slices.Sorted(maps.Keys(got.full)))
		}
	}
}

// Catches: a list or a map answered as null, on which the form to give an environment breaks: without any record, and
// with records and workloads that lack them.
func TestAnEnvironmentAnswersNoNull(t *testing.T) {
	for name, c := range map[string]struct{ records, objects string }{
		"empty": {},
		"records and workloads without": {
			`{"metadata":{"name":"` + kube.InfraState + `"},"data":{"` + kube.InfraKey + `":"{}"}},{"metadata":{"name":"` + kube.ReposState + `"},"data":{"shop":"{}"}}`,
			`{"kind":"Deployment","metadata":{"name":"web"}}`,
		},
	} {
		dir := t.TempDir()
		script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json configmaps"*) echo '{"items":[` + c.records + `]}';;
  *) echo '{"items":[` + c.objects + `]}';;
esac`
		for file, text := range map[string]string{"kubectl": script, "alpha.yaml": ""} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		got, err := read()
		if err != nil || (c.objects != "") != (len(got.Workloads) == 1 && len(got.Repos) == 1) {
			t.Fatalf("%s: %v %+v", name, err, got)
		}
		if raw, err := json.Marshal(got); err != nil || strings.Contains(string(raw), "null") {
			t.Errorf("%s: %v %s", name, err, raw)
		}
	}
}

// Catches: a status of before shown as ready right after a wake, a service that runs dropping to 0 when the waker writes
// an annotation, and a wake that never gets ready.
func TestAWorkloadThatWakesShowsOnlyWhatServesNow(t *testing.T) {
	for name, c := range map[string]struct {
		kind                 string
		generation, observed int
		waking               bool
		want                 int
	}{
		"waking, a status of before":     {"Deployment", 3, 2, true, 0},
		"not waking, a status of before": {"Deployment", 3, 2, false, 1},
		"waking, its status seen":        {"Deployment", 3, 3, true, 1},
		"a StatefulSet that wakes":       {"StatefulSet", 3, 2, true, 0},
	} {
		annotations := ""
		if c.waking {
			annotations = `,"annotations":{"` + kube.WakingKey + `":"2030-01-01T09:00:00Z"}`
		}
		workload := fmt.Sprintf(`{"kind":"%s","metadata":{"name":"web","uid":"d1","generation":%d%s},`+
			`"spec":{"replicas":1},"status":{"observedGeneration":%d,"readyReplicas":1}}`, c.kind, c.generation, annotations, c.observed)
		dir := t.TempDir()
		script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json configmaps"*) echo '{"items":[]}';;
  *"get -o json events"*) echo '{"items":[]}';;
  *) echo '{"items":[` + workload + `]}';;
esac`
		for file, text := range map[string]string{"kubectl": script, "alpha.yaml": ""} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		got, err := read()
		if err != nil || len(got.Workloads) != 1 || got.Workloads[0].Ready != c.want {
			t.Errorf("%s: %v %+v", name, err, got.Workloads)
		}
	}
}
