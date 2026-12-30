package wake

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
	"sigs.k8s.io/yaml"
)

// Catches: a node asked for while something starts, before a minute or beyond the maximum; a request dropped before the
// new node is measured or because no node is available, and one kept after it, or when nobody waits; and a round that
// measured nothing, which takes a standing request back or makes a new one.
func TestPlanRoom(t *testing.T) {
	full := wakePlan{need: 600}
	hosts := []string{"a", "b"}
	old := []node{{name: "a", host: "a"}}
	off, standing := request{}, request{up: true, mib: 1911, excluded: hosts}
	for name, c := range map[string]struct {
		now    request
		p      wakePlan
		waited time.Duration
		hosts  []string
		seen   []node
		most   int
		want   request
	}{
		"after a minute":                    {off, full, roomWait, hosts, old, 3, standing},
		"before a minute":                   {off, full, roomWait - time.Second, hosts, old, 3, off},
		"something starts":                  {off, wakePlan{need: 600, starting: true}, roomWait, hosts, old, 3, off},
		"at the maximum":                    {off, full, roomWait, hosts, old, 2, off},
		"above the maximum":                 {off, full, roomWait, hosts, old, 1, off},
		"no node known":                     {off, full, roomWait, nil, nil, 3, off},
		"nobody waits":                      {standing, wakePlan{}, roomWait, hosts, old, 3, off},
		"it stands":                         {standing, wakePlan{need: 9000, starting: true}, 0, []string{"a", "b", "c"}, old, 4, standing},
		"an unmeasured node is the last":    {standing, full, 0, []string{"a", "b", "c"}, old, 3, off},
		"no node is available":              {standing, full, roomWait, hosts, []node{{name: "none available"}}, 3, standing},
		"the new node is measured":          {standing, full, roomWait, []string{"a", "b", "c"}, []node{{name: "c", host: "c"}}, 3, off},
		"the maximum is lowered to what is": {standing, full, roomWait, hosts, old, 2, off},
		"blind, it stands":                  {standing, wakePlan{blind: true}, 0, hosts, nil, 3, standing},
		"blind, at the maximum":             {standing, wakePlan{blind: true}, 0, hosts, nil, 2, off},
		"blind, none stands":                {off, wakePlan{blind: true}, roomWait, hosts, nil, 3, off},
		"blind, nothing queued":             {standing, wakePlan{}, roomWait, hosts, nil, 3, off},
	} {
		if got := planRoom(c.now, c.p, c.waited, c.hosts, c.seen, c.most); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Catches: a minute that is counted over an earlier wait, so that the next node is asked for at once.
func TestTheMinuteStartsAgain(t *testing.T) {
	r, full, hosts := &NodeRequest{Max: 5}, wakePlan{need: 600}, []string{"a"}
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	up := func(now request, p wakePlan, s int) request { return r.next(now, p, at(s), hosts, nil) }
	up(request{}, full, 0)
	asked := up(request{}, full, 60)
	if !asked.up {
		t.Fatal("not asked after a minute")
	}
	if up(request{}, wakePlan{}, 61); up(request{}, full, 62).up {
		t.Error("asked at once after nobody had waited")
	}
	up(request{}, full, 122)
	if r.next(asked, full, at(130), []string{"a", "b"}, []node{{host: "b"}}).up || up(request{}, full, 131).up {
		t.Error("asked at once after a request was taken back")
	}
}

// Catches: a minute of waiting that a round without a measurement starts, or forgets, so that with a metrics API that
// comes and goes no node is ever asked for; and a minute that outlives a request taken back.
func TestBlindRoundsNeitherStartNorForgetTheMinute(t *testing.T) {
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	hosts, full, blind, stands := []string{"a"}, wakePlan{need: 600}, wakePlan{blind: true}, request{up: true, mib: 1911, excluded: []string{"a"}}
	// The very first round measures nothing: no node is asked for, and the minute of waiting doesn't start.
	r := &NodeRequest{Max: 5}
	if got := r.next(request{}, blind, at(0), hosts, nil); got.up || !r.since.IsZero() {
		t.Errorf("a blind first round: %+v, since %v", got, r.since)
	}
	// A blind round in the middle of a minute without room: the minute goes on.
	r = &NodeRequest{Max: 5}
	r.next(request{}, full, at(0), hosts, nil)
	if r.next(request{}, blind, at(30), hosts, nil).up {
		t.Error("a node asked for in a blind round")
	}
	if !r.next(request{}, full, at(60), hosts, nil).up {
		t.Error("not asked at 60 s, although a blind round came in between")
	}
	// A blind round once the minute of waiting has passed: it asks for nothing, and remembers the minute.
	r = &NodeRequest{Max: 5}
	r.next(request{}, full, at(0), hosts, nil)
	if r.next(request{}, blind, at(60), hosts, nil).up {
		t.Error("a node asked for by a blind round")
	}
	if !r.next(request{}, full, at(61), hosts, nil).up {
		t.Error("not asked at 61 s, after a blind round at 60 s")
	}
	// What a measured round of "nobody waits for room" took back isn't undone by a blind round.
	r = &NodeRequest{Max: 5}
	r.next(request{}, full, at(0), hosts, nil)
	r.next(request{}, wakePlan{}, at(30), hosts, nil)
	if r.next(request{}, full, at(60), hosts, nil).up {
		t.Error("asked at 60 s, after nobody waited for room at 30 s")
	}
	// A blind round that takes a standing request back starts the minute again.
	r = &NodeRequest{Max: 1, since: at(-120)}
	if got := r.next(stands, blind, at(0), hosts, nil); got.up || !r.since.IsZero() {
		t.Errorf("blind with the maximum of nodes there: %+v, since %v", got, r.since)
	}
}

// Catches: a node asked for a queue that is only slow, and a start in flight that isn't seen.
func TestOnlyRoomAsksForANode(t *testing.T) {
	big := []node{{name: "a", memTotal: 100000, cpuTotal: 8}}
	full := []node{{name: "a", memTotal: 100, memUsed: 100, cpuTotal: 8}}
	c := newCluster(2, 1)
	if p := planWake(c.work, big, 0, start); p.need != 0 || p.starting {
		t.Errorf("no slot: %+v", p)
	}
	if p := planWake(c.work, big, 4, start); p.need != 0 || !p.starting {
		t.Errorf("releases: %+v", p)
	}
	if p := planWake(c.work, full, 4, start); p.need != 1 || len(p.waiting) == 0 || p.starting {
		t.Errorf("no room, for a workload that doesn't say what it takes: %+v", p)
	}
	db := c.find("env0/Deployment/db")
	db.Metadata.Annotations = map[string]string{kube.WakingKey: start.Format(time.RFC3339), "meta.helm.sh/release-name": kube.InfraRelease}
	one := 1
	db.Spec.Replicas = &one
	if p := planWake(c.work[:2], full, 4, start); p.need != 0 || !p.starting {
		t.Errorf("waiting for infra: %+v", p)
	}
	if p := planWake(c.work[:2], full, 4, start.Add(stuckAfter)); p.starting {
		t.Errorf("a stuck start: %+v", p)
	}
}

// Catches: a service that starts without its infra, because the old pod of a StatefulSet still counts as ready; and a
// workload that such a pod, or a count made by hand, keeps waiting for ever.
func TestAWorkloadWaitsUntilItsOldPodsAreGone(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*kube.Workload)
		at     time.Duration
		held   bool
	}{
		"a pod still stops":          {func(w *kube.Workload) { w.Status.Replicas = 1 }, 0, true},
		"the sleep isn't seen yet":   {func(w *kube.Workload) { w.Metadata.Generation = 2; w.Status.ObservedGeneration = 1 }, 0, true},
		"nothing is left":            {func(*kube.Workload) {}, 0, false},
		"a pod that doesn't stop":    {func(w *kube.Workload) { w.Status.Replicas = 1 }, stuckAfter, false},
		"no time of the request":     {func(w *kube.Workload) { w.Status.Replicas = 1; w.Metadata.Annotations[kube.QueuedKey] = "x" }, 0, false},
		"a clock far ahead":          {func(w *kube.Workload) { w.Status.Replicas = 1 }, -stuckAfter, false},
		"somebody scaled it by hand": {func(w *kube.Workload) { one := 1; w.Spec.Replicas, w.Status.Replicas = &one, 1 }, 0, false},
	} {
		cl := newCluster(2, 1)
		db := cl.find("env0/Deployment/db")
		c.change(db)
		p := planWake(cl.work, nil, 1, start.Add(c.at))
		if c.held {
			if p.messages[db.ID()] != "waits until its old pods have stopped" || p.messages["env0/Deployment/app1"] != "waits for db" || len(p.release) != 1 || p.release[0].Metadata.Namespace != "env1" || p.need != 0 {
				t.Errorf("%s: %v, released %d", name, p.messages, len(p.release))
			}
		} else if len(p.release) != 1 || p.release[0].ID() != db.ID() {
			t.Errorf("%s: %v", name, p.messages)
		}
	}
}

const (
	queuedDB = `{"kind":"Deployment","metadata":{"name":"db","namespace":"env0","resourceVersion":"1","annotations":{"ploceus.dev/replicas":"1","ploceus.dev/wake-requested":"2030-01-01T09:00:00Z"}},
		"spec":{"replicas":0,"template":{"spec":{"containers":[{"name":"c","resources":{"requests":{"memory":"600Mi"}}}]}}}}`
	idle = `{"kind":"Deployment","metadata":{"name":"node-request","namespace":"ploceus-system","resourceVersion":"9"},
		"spec":{"replicas":0,"template":{"spec":{"containers":[{"name":"pause","resources":{"requests":{"cpu":"100m","memory":"1Mi"}}}]}}}}`
	// The same while a node is asked for, when only node a was there.
	up = `{"kind":"Deployment","metadata":{"name":"node-request","namespace":"ploceus-system","resourceVersion":"9"},
		"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"pause","resources":{"requests":{"memory":"1911Mi"}}}],
		"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchExpressions":[{"key":"kubernetes.io/hostname","operator":"NotIn","values":["a"]}]}]}}}}}}}`
	// A workload of a developer with the same name, which is none of the waker's business.
	decoy = `{"kind":"Deployment","metadata":{"name":"node-request","namespace":"env0"},"spec":{"replicas":1}}`
)

// fake is a cluster with node b, which a label calls host-b and on which used MiB of 1000 are taken, and node a, which
// isn't ready. patched does what the fake answers to a patch; patches gives what was asked, in order.
func fake(t *testing.T, used int, patched string, workloads ...string) (patches func() []string) {
	t.Helper()
	metrics := fmt.Sprintf(`{"items":[{"metadata":{"name":"b"},"usage":{"memory":"%dMi","cpu":"1"}}]}`, used)
	return fakeMetrics(t, "echo '"+metrics+"'", patched, workloads...)
}

// fakeMetrics is that cluster, but its metrics call runs the shell code answer instead of answering measured use.
func fakeMetrics(t *testing.T, answer, patched string, workloads ...string) (patches func() []string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("environments", `{"items":[{"metadata":{"name":"env0"}}]}`)
	write("workloads", `{"items":[`+strings.Join(workloads, ",")+`]}`)
	write("nodes", `{"items":[
		{"metadata":{"name":"b","labels":{"kubernetes.io/hostname":"host-b"}},"status":{"allocatable":{"memory":"1000Mi","cpu":"4"},"conditions":[{"type":"Ready","status":"True"}]}},
		{"metadata":{"name":"a"},"status":{"allocatable":{"memory":"1000Mi","cpu":"4"},"conditions":[{"type":"Ready","status":"False"}]}}]}`)
	write("kubectl", "#!/bin/sh\nd='"+dir+"'\ncase \"$*\" in\n*' namespaces '*) cat $d/environments;;\n*deployments,statefulsets*) cat $d/workloads;;\n*' jobs '*) echo '{\"items\":[]}';;\n*'--raw '*) "+answer+";;\n*' nodes') cat $d/nodes;;\n*' patch '*) echo \"$*\" >> $d/patches; "+patched+";;\n*) echo unknown call >&2; exit 1;;\nesac\n")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() []string {
		raw, _ := os.ReadFile(filepath.Join(dir, "patches"))
		return slices.DeleteFunc(strings.Split(string(raw), "\n"), func(l string) bool { return l == "" })
	}
}

// waited is a waker that has seen no room for two minutes.
func waited(most int, now time.Time) *NodeRequest {
	return &NodeRequest{Max: most, since: now.Add(-2 * time.Minute)}
}

// Catches: node names instead of hostname labels, a node that isn't ready left out, a message without what became of the
// wait, and a developer's workload taken for the placeholder.
func TestRoundAsksForANode(t *testing.T) {
	for name, c := range map[string]struct {
		most    int
		asks    bool
		message string
	}{
		"below the maximum": {3, true, "; asked for another node"},
		"at the maximum":    {2, false, "; the queue asks for no more than 2 nodes"},
		"switched off":      {0, false, "CPU"},
	} {
		patches := fake(t, 900, "", decoy, queuedDB, idle)
		if err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(c.most, start)); err != nil {
			t.Fatal(name, err)
		}
		got := patches()
		want := 1
		if c.asks {
			want = 2
			asked := `-n ploceus-system patch Deployment node-request --type=strategic -p {"metadata":{"resourceVersion":"9"},"spec":{"replicas":1,"template":{"spec":{"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchExpressions":[{"key":"kubernetes.io/hostname","operator":"NotIn","values":["a","host-b"]}]}]}}},"containers":[{"name":"pause","resources":{"requests":{"memory":"1911Mi"}}}]}}}}`
			if len(got) == 0 || got[0] != asked {
				t.Errorf("%s: %q", name, got)
			}
		}
		if len(got) != want || !strings.Contains(got[len(got)-1], c.message+`"}`) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Catches: a placeholder that is taken back after the start it holds the room of, or stays when nobody waits or the
// setting is gone, and one that is patched in every round.
func TestRoundTakesTheRequestBackBeforeAStart(t *testing.T) {
	const back = `-n ploceus-system patch Deployment node-request --type=strategic -p {"metadata":{"resourceVersion":"9"},"spec":{"replicas":0,"template":{"spec":{"affinity":null,"containers":[{"name":"pause","resources":{"requests":{"memory":"1Mi"}}}]}}}}`
	// An upgrade can reset the count, and leave either of the two other things that asking changed.
	affinityLeft := strings.NewReplacer(`"replicas":1`, `"replicas":0`, "1911Mi", "1Mi").Replace(up)
	memoryLeft := strings.Replace(idle, `"1Mi"`, `"1911Mi"`, 1)
	both := strings.Replace(up, `["a"]`, `["a","host-b"]`, 1) // every node that is there is excluded
	onlyB := strings.Replace(up, `["a"]`, `["host-b"]`, 1)    // node a, which isn't ready, joined after this was asked
	for name, c := range map[string]struct {
		used      int
		most      int
		workloads []string
		want      []string
	}{
		"the maximum is there": {900, 2, []string{queuedDB, onlyB}, []string{back, "no more than 2 nodes"}},
		"a node joined":        {0, 3, []string{queuedDB, up}, []string{back, "patch Deployment db"}},
		"a full node joined":   {900, 3, []string{queuedDB, up}, []string{back, "no node has room"}},
		"nothing is queued":    {900, 3, []string{up}, []string{back}},
		"the setting is gone":  {900, 0, []string{queuedDB, up}, []string{back, "patch Deployment db"}},
		"affinity is left":     {0, 3, []string{affinityLeft}, []string{back}},
		"memory is left":       {0, 3, []string{memoryLeft}, []string{back}},
		"it stands":            {900, 3, []string{queuedDB, both}, []string{"asked for another node"}},
		"it is as shipped":     {0, 3, []string{idle}, nil},
	} {
		patches := fake(t, c.used, "", c.workloads...)
		if err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(c.most, start)); err != nil {
			t.Fatal(name, err)
		}
		got := patches()
		if len(got) != len(c.want) {
			t.Errorf("%s: %q", name, got)
			continue
		}
		for i, want := range c.want {
			if !strings.Contains(got[i], want) {
				t.Errorf("%s: %q, want %s", name, got, want)
			}
		}
	}
}

// Catches: a placeholder that can't be patched and stops every start, a start beside a request that may still stand, and
// a chart without the placeholder that goes unnoticed.
func TestWhatARequestThatFailsHolds(t *testing.T) {
	for name, c := range map[string]struct {
		patched, said string
		starts        int
	}{
		"refused": {`case "$*" in *node-request*) echo refused >&2; exit 1;; esac`, "ploceus-system/Deployment/node-request: kubectl patch: refused", 1},
		"changed": {`case "$*" in *node-request*) echo Conflict >&2; exit 1;; esac`, "", 0},
	} {
		patches := fake(t, 0, c.patched, queuedDB, up)
		err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(3, start))
		said := ""
		if err != nil {
			said = err.Error()
		}
		if starts := strings.Count(strings.Join(patches(), "\n"), "patch Deployment db"); starts != c.starts || !strings.Contains(said, c.said) || (said == "") != (c.said == "") {
			t.Errorf("%s: %d starts, %q", name, starts, said)
		}
	}
	patches := fake(t, 900, `case "$*" in *node-request*) echo refused >&2; exit 1;; esac`, queuedDB, idle)
	err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(3, start))
	if got := patches(); err == nil || len(got) != 2 || !strings.Contains(got[1], "no node has room") || strings.Contains(got[1], "another node") {
		t.Errorf("a node that couldn't be asked for: %v %q", err, got)
	}
	fake(t, 900, "", queuedDB)
	if err = Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(3, start)); err == nil || !strings.Contains(err.Error(), "no deployment node-request in ploceus-system") {
		t.Error("without the placeholder:", err)
	}
	if err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(0, start)); err != nil {
		t.Error("switched off, without the placeholder:", err)
	}
}

// Catches: a ready workload whose wake is written without the time that its start took.
func TestRoundEndsTheTimeOfAStart(t *testing.T) {
	const waking = `{"kind":"Deployment","metadata":{"name":"db","namespace":"env0","annotations":{"ploceus.dev/waking":"2030-01-01T09:00:00Z",
		"ploceus.dev/wakes":"[{\"at\":\"2030-01-01T09:00:00Z\",\"steps\":[{\"name\":\"In the queue\",\"ms\":1000}]}]"}},"spec":{"replicas":1},"status":{"readyReplicas":1}}`
	patches := fake(t, 0, "", waking)
	if err := Round(kube.Cluster{}, 4, start.Add(7*time.Second), lease.Sightings{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := patches(); len(got) != 1 || !strings.Contains(got[0], `{\"name\":\"Starting\",\"ms\":7000}`) {
		t.Error(got)
	}
}

// Catches: a wake that is reported as done while the status still counts the pods of before the last change.
func TestAwaitWaitsForAStatusOfTheLastChange(t *testing.T) {
	dir := t.TempDir()
	list := func(observed int) string {
		return fmt.Sprintf(`{"items":[{"kind":"Deployment","metadata":{"name":"db","generation":2,"annotations":{"ploceus.dev/waking":"x"}},"spec":{"replicas":1},"status":{"observedGeneration":%d,"readyReplicas":1}}]}`, observed)
	}
	script := "#!/bin/sh\nif [ -e '" + dir + "/asked' ]; then echo '" + list(2) + "'; else touch '" + dir + "/asked'; echo '" + list(1) + "'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	var out strings.Builder
	if err := Await(kube.Cluster{}, &out, Everything); err != nil || !strings.HasPrefix(out.String(), "starting db\n") {
		t.Errorf("%q %v", out.String(), err)
	}
}

// Catches: a maximum that is read as something else, or a wrong one that the waker goes on with.
func TestMaxNodes(t *testing.T) {
	t.Setenv("PLOCEUS_MAX_NODES", "")
	if n, err := maxNodes(); n != 0 || err != nil {
		t.Error("unset:", n, err)
	}
	for value, want := range map[string]int{"0": 0, "5": 5, "-1": -1, "many": -1} {
		t.Setenv("PLOCEUS_MAX_NODES", value)
		n, err := maxNodes()
		if want >= 0 && (n != want || err != nil) || want < 0 && (err == nil || !strings.Contains(err.Error(), "PLOCEUS_MAX_NODES")) {
			t.Errorf("%q: %d %v", value, n, err)
		}
	}
}

// Catches: a placeholder that is shipped switched on or makes two pods in a rollout, and a take back that leaves it other
// than the chart ships it, so that installing again changes it or is refused.
func TestTheNodeRequestShipsIdle(t *testing.T) {
	raw, err := os.ReadFile("../../platform/chart/templates/ploceus.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var w kube.Workload
	var strategy struct {
		Spec struct{ Strategy struct{ Type string } }
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var found kube.Workload
		if err := yaml.Unmarshal([]byte(doc), &found); err != nil {
			t.Fatal(err)
		}
		if findPlaceholder([]kube.Workload{found}) != nil {
			w = found
			if err := yaml.Unmarshal([]byte(doc), &strategy); err != nil {
				t.Fatal(err)
			}
		}
	}
	if w.Kind == "" || w.Spec.Replicas == nil || *w.Spec.Replicas != 0 || strategy.Spec.Strategy.Type != "Recreate" {
		t.Fatalf("%+v %+v", w, strategy)
	}
	if now, shipped := standing(w); now.up || !shipped {
		t.Errorf("not taken for what ships: %+v", now)
	}
	c := w.Spec.Template.Spec.Containers[0]
	want := map[string]any{"replicas": *w.Spec.Replicas, "template": map[string]any{"spec": map[string]any{"affinity": nil,
		"containers": []any{map[string]any{"name": c.Name, "resources": map[string]any{"requests": map[string]string{"memory": c.Resources.Requests["memory"]}}}}}}}
	if got := switchTo(w, request{})["spec"]; !reflect.DeepEqual(got, want) || w.Spec.Template.Spec.Affinity != nil {
		t.Errorf("takes back to %v, ships %v", got, want)
	}
}

// autoscaled plays the queue on a cluster whose autoscaler adds a node a minute after it is asked. fresh makes that node.
// It returns what is awake in the end, the most nodes, the fullest node beyond its limit and one start, and how often a
// node was asked for.
func autoscaled(c *cluster, most int, joins bool, fresh func(mib int) node) (awake, nodes int, over float64, asked int) {
	r, placeholder := &NodeRequest{Max: most}, request{}
	var askedAt time.Time
	since := map[string]time.Time{}
	for round := range 3000 {
		now := start.Add(time.Duration(round) * 5 * time.Second)
		var hosts []string
		var measured []node
		for _, n := range c.nodes {
			hosts = append(hosts, n.host)
			if at, joined := since[n.host]; !joined || now.Sub(at) > c.unmeasured {
				measured = append(measured, n)
			}
		}
		for i := range c.work {
			if at, ok := c.took[c.work[i].ID()]; ok && now.Sub(at) >= 20*time.Second {
				c.work[i].Status.ReadyReplicas = 1
			}
		}
		p := planWake(c.work, measured, 4, now)
		next := r.next(placeholder, p, now, hosts, measured)
		if next.up && !placeholder.up {
			askedAt, asked = now, asked+1
		}
		placeholder = next
		for _, s := range p.settled {
			delete(c.find(s.ID()).Metadata.Annotations, kube.WakingKey)
		}
		for _, s := range p.release {
			w, one := c.find(s.ID()), 1
			w.Spec.Replicas = &one
			delete(w.Metadata.Annotations, kube.ReplicasKey)
			delete(w.Metadata.Annotations, kube.QueuedKey)
			w.Metadata.Annotations[kube.WakingKey] = now.Format(time.RFC3339)
			c.took[w.ID()] = now
			emptiest := &c.nodes[0]
			for i := range c.nodes {
				if slices.ContainsFunc(measured, func(n node) bool { return n.host == c.nodes[i].host }) && c.nodes[i].free() > emptiest.free() {
					emptiest = &c.nodes[i]
				}
			}
			emptiest.memUsed += c.real
		}
		// An autoscaler takes away a node on which nothing runs for a while.
		c.nodes = slices.DeleteFunc(c.nodes, func(n node) bool {
			at, joined := since[n.host]
			return c.removes > 0 && joined && n.memUsed == 0 && now.Sub(at) >= c.removes
		})
		if joins && placeholder.up && now.Sub(askedAt) >= time.Minute && !slices.ContainsFunc(c.nodes, func(n node) bool { return !slices.Contains(placeholder.excluded, n.host) }) {
			n := fresh(placeholder.mib)
			n.name = fmt.Sprintf("new%d", len(since))
			n.host = n.name
			since[n.host] = now
			c.nodes = append(c.nodes, n)
		}
		nodes = max(nodes, len(c.nodes))
		for _, n := range c.nodes {
			over = max(over, n.memUsed-math.Ceil(n.memTotal*memoryLimit)-c.real)
		}
	}
	return len(c.took), nodes, over, asked
}

// Catches: a queue and an autoscaler that wait for each other, growth without end, overload, and a new node that is just
// too small.
func TestFiftyEnvironmentsOnAFullCluster(t *testing.T) {
	cluster := func(envs int, memory float64) *cluster {
		c := newCluster(envs, 1, node{name: "a", host: "a", memTotal: memory, cpuTotal: 8})
		for i := range c.work {
			c.work[i].Spec.Template.Spec.Containers = []kube.Container{{Name: "c"}}
			c.work[i].Spec.Template.Spec.Containers[0].Resources.Requests = map[string]string{"memory": "600Mi"}
		}
		return c
	}
	big := func(int) node { return node{memTotal: 16384, cpuTotal: 8} }
	for name, c := range map[string]struct {
		envs       int
		first      float64
		most       int
		joins      bool
		fresh      func(int) node
		awake      int // 0: some still wait
		nodes      int
		askedExact int // 0: any
	}{
		"enough nodes":        {50, 16384, 8, true, big, 100, 8, 0},
		"a low maximum":       {50, 16384, 3, true, big, 0, 3, 2},
		"no node joins":       {50, 16384, 8, false, big, 0, 1, 1},
		"nodes that fit just": {10, 4096, 100, true, func(mib int) node { return node{memTotal: float64(mib), memUsed: nodeReserve, cpuTotal: 8} }, 20, 100, 0},
	} {
		awake, nodes, over, asked := autoscaled(cluster(c.envs, c.first), c.most, c.joins, c.fresh)
		if c.awake > 0 && awake != c.awake || c.awake == 0 && awake >= 2*c.envs || nodes > c.nodes || over > 0 || c.askedExact > 0 && asked != c.askedExact {
			t.Errorf("%s: %d awake, %d nodes, %.0f MiB too much, asked %d times", name, awake, nodes, over, asked)
		}
		t.Logf("%s: %d awake, %d nodes, asked %d times", name, awake, nodes, asked)
	}
}

// waits is a plan in which id waits for room for a pod of mib.
func waits(id string, mib float64) wakePlan {
	return wakePlan{need: mib, first: id, waiting: []string{id}}
}

// nowhere is a plan in which only id waits, and fits no node.
func nowhere(id string, mib float64) wakePlan {
	u := unplaced{id: id, pod: mib, count: 1}
	return wakePlan{nowhere: []unplaced{u}, queued: map[string]unplaced{id: u}}
}

func at(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }

// Catches: a node that is never asked for because those that overtake keep something starting.
func TestOvertakersDontHoldUpTheRequest(t *testing.T) {
	for name, c := range map[string]struct {
		began int
		asks  bool
	}{"started before the wait": {-30, false}, "started with it": {0, false}, "started since": {30, true}} {
		r, p := &NodeRequest{Max: 5}, waits("big", 600)
		p.starting, p.began = true, at(c.began)
		r.next(request{}, p, at(0), []string{"a"}, nil)
		if got := r.next(request{}, p, at(60), []string{"a"}, nil); got.up != c.asks {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Catches: a node asked for with the size of who waited before, or a minute that runs for the one before.
func TestTheMinuteIsThatOfTheFirstInLine(t *testing.T) {
	r, hosts := &NodeRequest{Max: 5}, []string{"a"}
	r.next(request{}, waits("small", 600), at(0), hosts, nil)
	if r.next(request{}, waits("large", 9000), at(60), hosts, nil).up {
		t.Error("asked for one that just became first")
	}
	got := r.next(request{}, waits("large", 9000), at(120), hosts, nil)
	if !got.up || got.mib != int(math.Ceil((9000+nodeReserve)/memoryLimit)) {
		t.Errorf("%+v", got)
	}
}

// Catches: a request for what no node may ever be large enough for that holds up the request of who would fit, or a
// request that is changed while it stands.
func TestARequestForWhatFitsNowhereMakesWay(t *testing.T) {
	hosts, old := []string{"a"}, []node{{name: "a", host: "a", memTotal: 4000}}
	r := &NodeRequest{Max: 5}
	r.next(request{}, nowhere("huge", 9000), at(0), hosts, old)
	standing := r.next(request{}, nowhere("huge", 9000), at(60), hosts, old)
	if !standing.up {
		t.Fatal("not asked for what fits nowhere")
	}
	p := waits("small", 600)
	p.nowhere = []unplaced{{id: "huge", pod: 9000, count: 1}}
	if got := r.next(standing, p, at(62), hosts, old); got.up {
		t.Fatalf("not taken back: %+v", got)
	}
	if got := r.next(request{}, p, at(64), hosts, old); !got.up || got.mib != int(math.Ceil((600+nodeReserve)/memoryLimit)) {
		t.Errorf("not asked in the next round: %+v", got)
	}
	// And the other way: who waited is gone, so the request for them goes, and that for what fits nowhere waits its minute.
	line := r.next(request{}, p, at(66), hosts, old)
	if got := r.next(line, nowhere("huge", 9000), at(68), hosts, old); got.up {
		t.Errorf("not taken back: %+v", got)
	}
	if r.next(request{}, nowhere("huge", 9000), at(70), hosts, old).up {
		t.Error("asked at once")
	}
}

// Catches: a restarted waker that keeps a request that nobody may answer in the way of who waits.
func TestARestartedWakerTellsARequestForNowhereByItsSize(t *testing.T) {
	old := []node{{name: "a", host: "a", memTotal: 4000}}
	for mib, stands := range map[int]bool{12000: false, int(math.Ceil((600 + nodeReserve) / memoryLimit)): true} {
		standing := request{up: true, mib: mib, excluded: []string{"a"}}
		if got := (&NodeRequest{Max: 5}).next(standing, waits("small", 600), at(0), []string{"a"}, old); got.up != stands {
			t.Errorf("%d MiB: %+v", mib, got)
		}
	}
}

// Catches: one node after the other, up to the maximum, for what none of them can take.
func TestNodesThatDontHelpAreNotAskedForAgain(t *testing.T) {
	c := newCluster(1, 0, node{name: "a", host: "a", memTotal: 4000, cpuTotal: 8})
	c.work[0].Spec.Template.Spec.Containers = []kube.Container{{Name: "c"}}
	c.work[0].Spec.Template.Spec.Containers[0].Resources.Requests = map[string]string{"memory": "9000Mi"}
	awake, nodes, _, asked := autoscaled(c, 10, true, func(int) node { return node{memTotal: 4000, cpuTotal: 8} })
	if awake != 0 || nodes != 2 || asked != 1 {
		t.Errorf("%d awake, %d nodes, asked %d times", awake, nodes, asked)
	}
	r, p := &NodeRequest{Max: 10}, nowhere("huge", 9000)
	small := []node{{name: "a", host: "a", memTotal: 4000}}
	joined := append(slices.Clone(small), node{name: "b", host: "b", memTotal: 4000})
	r.next(request{}, p, at(0), []string{"a"}, small)
	standing := r.next(request{}, p, at(60), []string{"a"}, small)
	if r.next(standing, p, at(120), []string{"a", "b"}, joined).up {
		t.Fatal("the request stands although a node joined")
	}
	if r.next(request{}, p, at(300), []string{"a", "b"}, joined).up {
		t.Error("asked again, although no node is larger")
	}
	// A node that goes and comes back is none that is larger.
	r.next(request{}, p, at(302), []string{"a", "b"}, small)
	if r.next(request{}, p, at(500), []string{"a", "b"}, joined).up {
		t.Error("asked again after a node came back")
	}
	larger := append(slices.Clone(joined), node{name: "c", host: "c", memTotal: 8000})
	r.next(request{}, p, at(600), []string{"a", "b", "c"}, larger)
	if !r.next(request{}, p, at(660), []string{"a", "b", "c"}, larger).up {
		t.Error("not asked again with a larger node")
	}
}

// Catches: a workload that fits nowhere without a word on what was done for it.
func TestRoundSaysWhatFitsNowhere(t *testing.T) {
	huge := strings.Replace(queuedDB, "600Mi", "9000Mi", 1)
	patches := fake(t, 0, "", huge, idle)
	if err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(3, start)); err != nil {
		t.Fatal(err)
	}
	got := patches()
	if len(got) != 2 || !strings.Contains(got[0], `"memory":"11793Mi"`) ||
		!strings.Contains(got[1], "db needs 9000 MiB in one pod, more than any node can give (850 MiB); use less memory or a larger node; asked for another node") {
		t.Errorf("%q", got)
	}
}

// Catches: a workload that a node didn't help, although it fits one pod at a time, keeping others from their one request.
func TestOnlyWhatWasAskedForIsGivenUp(t *testing.T) {
	r, p := &NodeRequest{Max: 10}, nowhere("many", 3000)
	p.nowhere[0].count = 3
	p.queued["many"] = p.nowhere[0]
	huge := unplaced{id: "huge", pod: 9000, count: 1}
	p.nowhere, p.queued["huge"] = append(p.nowhere, huge), huge
	small := []node{{name: "a", host: "a", memTotal: 4000}}
	joined := append(slices.Clone(small), node{name: "b", host: "b", memTotal: 3000})
	r.next(request{}, p, at(0), []string{"a"}, small)
	standing := r.next(request{}, p, at(60), []string{"a"}, small)
	if !standing.up || standing.mib != int(math.Ceil((3000+nodeReserve)/memoryLimit)) {
		t.Fatalf("%+v", standing)
	}
	r.next(standing, p, at(120), []string{"a", "b"}, joined)
	r.next(request{}, p, at(122), []string{"a", "b"}, joined)
	got := r.next(request{}, p, at(200), []string{"a", "b"}, joined)
	if !got.up || got.mib != int(math.Ceil((9000+nodeReserve)/memoryLimit)) {
		t.Errorf("not asked for the second: %+v", got)
	}
}

// Catches: a workload that stays given up on after it changed, or left the queue, so that no node is asked for when one
// would help; and another with pods as large as those no node can take getting a node asked for all the same.
func TestWhatWasGivenUpIsForgottenWithAChange(t *testing.T) {
	small := []node{{name: "a", host: "a", memTotal: 8000, cpuTotal: 8}}
	joined := append(slices.Clone(small), node{name: "b", host: "b", memTotal: 4000, cpuTotal: 8}) // no place for 5000 MiB
	plan := func(nodes []node, work ...kube.Workload) wakePlan { return planWake(work, nodes, 4, start) }
	web := queued("env0", "web", 5000, 4, start)
	web.Metadata.UID = "1"
	three := queued("env0", "web", 5000, 3, start)
	three.Metadata.UID = "1"
	less := queued("env0", "web", 4500, 4, start)
	less.Metadata.UID = "1"
	again := queued("env0", "web", 5000, 4, start)
	again.Metadata.UID = "2"
	for name, c := range map[string]struct {
		between []kube.Workload // queued in a round before
		then    kube.Workload
		asks    bool
	}{
		"unchanged":          {[]kube.Workload{web}, web, false},
		"fewer replicas":     {[]kube.Workload{three}, three, true},
		"smaller pods":       {[]kube.Workload{less}, less, true},
		"made again":         {[]kube.Workload{again}, again, true},
		"out of the queue":   {nil, web, true},
		"another, not large": {[]kube.Workload{web}, queued("env1", "other", 100, 500, start), true},
	} {
		r, hosts := &NodeRequest{Max: 10}, []string{"a", "b"}
		r.next(request{}, plan(small, web), at(0), hosts[:1], small)
		standing := r.next(request{}, plan(small, web), at(60), hosts[:1], small)
		if !standing.up || r.next(standing, plan(joined, web), at(120), hosts, joined).up {
			t.Fatalf("%s: %+v", name, standing)
		}
		r.next(request{}, plan(joined, c.between...), at(200), hosts, joined)
		r.next(request{}, plan(joined, c.then), at(202), hosts, joined)
		if got := r.next(request{}, plan(joined, c.then), at(300), hosts, joined); got.up != c.asks {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// One pod of 9000 MiB fits no node: another as large asks for none while the first waits, and does once it is gone.
	huge, other := queued("env0", "huge", 9000, 1, start), queued("env1", "other", 9000, 1, start.Add(time.Second))
	r, hosts := &NodeRequest{Max: 10}, []string{"a", "b"}
	r.next(request{}, plan(small, huge), at(0), hosts[:1], small)
	standing := r.next(request{}, plan(small, huge), at(60), hosts[:1], small)
	r.next(standing, plan(joined, huge), at(120), hosts, joined)
	r.next(request{}, plan(joined, huge, other), at(200), hosts, joined)
	if r.next(request{}, plan(joined, huge, other), at(300), hosts, joined).up {
		t.Error("asked for a pod as large")
	}
	r.next(request{}, plan(joined, other), at(302), hosts, joined)
	if !r.next(request{}, plan(joined, other), at(400), hosts, joined).up {
		t.Error("not asked once the first is gone")
	}
}

// Catches: a workload given up on for a node that was asked for another one, or for how it was before.
func TestOnlyWhatTheRequestWasForIsGivenUp(t *testing.T) {
	small := []node{{name: "a", host: "a", memTotal: 8000, cpuTotal: 8}}
	joined := append(slices.Clone(small), node{name: "b", host: "b", memTotal: 8000, cpuTotal: 8})
	huge := queued("env0", "huge", 9000, 1, start)
	for name, later := range map[string]kube.Workload{
		"another is first by then": queued("env1", "other", 20000, 1, start),
		"its pods grew":            queued("env0", "huge", 20000, 1, start),
	} {
		r, hosts := &NodeRequest{Max: 10}, []string{"a", "b"}
		r.next(request{}, planWake([]kube.Workload{huge}, small, 4, at(0)), at(0), hosts[:1], small)
		standing := r.next(request{}, planWake([]kube.Workload{huge}, small, 4, at(60)), at(60), hosts[:1], small)
		r.next(standing, planWake([]kube.Workload{later}, small, 4, at(90)), at(90), hosts[:1], small)
		r.next(standing, planWake([]kube.Workload{later}, joined, 4, at(120)), at(120), hosts, joined)
		r.next(request{}, planWake([]kube.Workload{later}, joined, 4, at(122)), at(122), hosts, joined)
		if !r.next(request{}, planWake([]kube.Workload{later}, joined, 4, at(200)), at(200), hosts, joined).up {
			t.Errorf("%s: never asked for", name)
		}
	}
}

// Catches: a start since the wait began that hides an older one, or the other way round, so that the request for a node
// waits for those who overtake, or doesn't wait for what was starting already.
func TestTheOldestStartHoldsUpTheRequest(t *testing.T) {
	full := []node{{name: "a", host: "a", memTotal: 10000, memUsed: 6000, cpuTotal: 8}}
	big := queued("env0", "big", 4000, 1, start)
	before, since := waking("env1", "before", 100, 1, at(-30)), waking("env2", "since", 100, 1, at(30))
	released := queued("env3", "released", 100, 1, at(1))
	for name, c := range map[string]struct {
		work []kube.Workload
		asks bool
	}{
		"one that started since":    {[]kube.Workload{big, since}, true},
		"one released in the round": {[]kube.Workload{big, released}, true},
		"the older one first":       {[]kube.Workload{big, before, since}, false},
		"the older one last":        {[]kube.Workload{big, since, before}, false},
		"older than the release":    {[]kube.Workload{big, before, released}, false},
	} {
		r := &NodeRequest{Max: 5}
		r.next(request{}, planWake([]kube.Workload{big}, full, 4, at(0)), at(0), []string{"a"}, full)
		if got := r.next(request{}, planWake(c.work, full, 4, at(60)), at(60), []string{"a"}, full); got.up != c.asks {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Catches: what one workload was given up for keeping others from a node although one could help them: pods as large that
// a node can give, and pods that no node gives but that are smaller.
func TestWhatWasGivenUpSpeaksOnlyForPodsAsLarge(t *testing.T) {
	small := []node{{name: "a", host: "a", memTotal: 4000}}
	joined := append(slices.Clone(small), node{name: "b", host: "b", memTotal: 2000})
	for name, c := range map[string]struct {
		first, second unplaced
		asks          bool
	}{
		"as large, fits a node":   {unplaced{id: "one", pod: 3000, count: 3}, unplaced{id: "two", pod: 3000, count: 3}, true},
		"smaller, fits none":      {unplaced{id: "one", pod: 9000, count: 1}, unplaced{id: "two", pod: 8000, count: 1}, true},
		"as large and fits none":  {unplaced{id: "one", pod: 9000, count: 1}, unplaced{id: "two", pod: 9000, count: 1}, false},
		"larger and fits no node": {unplaced{id: "one", pod: 9000, count: 1}, unplaced{id: "two", pod: 9500, count: 1}, false},
	} {
		p := wakePlan{nowhere: []unplaced{c.first, c.second}, queued: map[string]unplaced{"one": c.first, "two": c.second}}
		r, hosts := &NodeRequest{Max: 10}, []string{"a", "b"}
		r.next(request{}, p, at(0), hosts[:1], small)
		standing := r.next(request{}, p, at(60), hosts[:1], small)
		if !standing.up || r.next(standing, p, at(120), hosts, joined).up {
			t.Fatalf("%s: %+v", name, standing)
		}
		r.next(request{}, p, at(122), hosts, joined)
		if got := r.next(request{}, p, at(200), hosts, joined); got.up != c.asks {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Catches: pods that need several new nodes getting one and then none, and nodes asked for that can't be enough.
func TestPodsThatNeedSeveralNodes(t *testing.T) {
	for name, c := range map[string]struct {
		pods, most, fresh   int // fresh: MiB of a node that joins
		awake, nodes, asked int
	}{
		"two more":                    {3, 3, 4000, 1, 3, 2},
		"more than may come":          {3, 2, 4000, 0, 1, 0},
		"a count that is absurd":      {1000, 10, 4000, 0, 1, 0},
		"a node that brings no place": {3, 10, 2000, 0, 2, 1},
	} {
		cl := newCluster(1, 0, node{name: "a", host: "a", memTotal: 4000, cpuTotal: 8})
		w := queued("env0", "web", 3000, c.pods, start)
		cl.work = []kube.Workload{w}
		awake, nodes, _, asked := autoscaled(cl, c.most, true, func(int) node { return node{memTotal: float64(c.fresh), cpuTotal: 8} })
		if awake != c.awake || nodes != c.nodes || asked != c.asked {
			t.Errorf("%s: %d awake, %d nodes, asked %d times", name, awake, nodes, asked)
		}
	}
}

// Catches: a request taken back because the node that joined isn't measured yet, so that it seems no place for all can come.
func TestARequestStandsWhileItsNodeIsNotMeasured(t *testing.T) {
	small := []node{{name: "a", host: "a", memTotal: 4000, cpuTotal: 8}}
	p := planWake([]kube.Workload{queued("env0", "web", 3000, 3, start)}, small, 4, start)
	r := &NodeRequest{Max: 3}
	r.next(request{}, p, at(0), []string{"a"}, small)
	standing := r.next(request{}, p, at(60), []string{"a"}, small)
	if !standing.up || !r.next(standing, p, at(62), []string{"a", "b"}, small).up {
		t.Fatalf("%+v", standing)
	}
}

// Catches: the next node asked for at once, without the minute, when the one that joined gave all pods a place that is taken
// for now.
func TestTheNextNodeWaitsItsMinute(t *testing.T) {
	small := []node{{name: "a", host: "a", memTotal: 4000, cpuTotal: 8}}
	joined := []node{{name: "a", host: "a", memTotal: 4000, memUsed: 2000, cpuTotal: 8}, {name: "b", host: "b", memTotal: 8000, cpuTotal: 8}}
	work := []kube.Workload{queued("env0", "web", 3000, 3, start)}
	r, hosts := &NodeRequest{Max: 5}, []string{"a", "b"}
	r.next(request{}, planWake(work, small, 4, at(0)), at(0), hosts[:1], small)
	standing := r.next(request{}, planWake(work, small, 4, at(60)), at(60), hosts[:1], small)
	p := planWake(work, joined, 4, at(120))
	if !standing.up || len(p.waiting) != 1 || r.next(standing, p, at(120), hosts, joined).up {
		t.Fatalf("%+v %v", standing, p.messages)
	}
	if r.next(request{}, p, at(122), hosts, joined).up {
		t.Error("asked at once")
	}
	if !r.next(request{}, p, at(182), hosts, joined).up {
		t.Error("not asked after a minute")
	}
}

// Catches: those that wait behind the one a node is asked for and read nothing about it.
func TestRoundTellsAllWhoWaitForRoom(t *testing.T) {
	patches := fake(t, 900, "", queuedDB, strings.Replace(queuedDB, `"name":"db"`, `"name":"web"`, 1), idle)
	if err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(3, start)); err != nil {
		t.Fatal(err)
	}
	got := patches()
	if len(got) != 3 || !strings.Contains(got[1], "; asked for another node") || !strings.Contains(got[2], "; asked for another node") {
		t.Errorf("%q", got)
	}
}

// Catches: a workload that can never fit getting one node after the other for as long as it waits, as each is removed
// again while it is empty, also when a node is listed, and ends the request, before it is measured.
func TestWhatCanNeverFitIsNotAskedForAgainAfterItsNodeIsGone(t *testing.T) {
	for name, c := range map[string]struct {
		pods, mib, first, most, fresh int // first and fresh: MiB of the node there is and of one that joins
		awake, asked                  int
	}{
		"the node is smaller than the largest": {8, 3000, 16000, 2, 6000, 0, 1},
		"a pod larger than the nodes there":    {3, 9000, 8000, 2, 16000, 0, 1},
		"not the last node":                    {4, 9000, 8000, 3, 16000, 0, 1},
		"one pod that no node can give":        {1, 9000, 8000, 2, 8000, 0, 1},
		"enough nodes":                         {3, 3000, 4000, 3, 4000, 1, 2},
	} {
		for _, unmeasured := range []time.Duration{0, 5 * time.Second, 30 * time.Second, time.Minute} {
			cl := newCluster(1, 0, node{name: "a", host: "a", memTotal: float64(c.first), cpuTotal: 8})
			cl.work = []kube.Workload{queued("env0", "web", c.mib, c.pods, start)}
			cl.removes, cl.unmeasured = 10*time.Minute, unmeasured
			awake, _, _, asked := autoscaled(cl, c.most, true, func(int) node { return node{memTotal: float64(c.fresh), cpuTotal: 8} })
			if awake != c.awake || asked != c.asked {
				t.Errorf("%s, measured after %s: %d awake, asked %d times", name, unmeasured, awake, asked)
			}
		}
	}
}

// Catches: a node that didn't help and is forgotten because a round without measurements took the request back, or because
// another that joined with it was measured first.
func TestWhatJoinedIsJudgedWhenItIsMeasured(t *testing.T) {
	a, b, c := node{name: "a", host: "a", memTotal: 4000, cpuTotal: 8}, node{name: "b", host: "b", memTotal: 4000, cpuTotal: 8}, node{name: "c", host: "c", memTotal: 2000, cpuTotal: 8}
	work := []kube.Workload{queued("env0", "web", 3000, 3, start)}
	for name, between := range map[string][]node{"nothing measured": nil, "one of two measured": {a, b}} {
		r, hosts := &NodeRequest{Max: 3}, []string{"a", "b", "c"}
		round := func(now request, s int, hosts []string, measured ...node) request {
			return r.next(now, planWake(work, measured, 4, at(s)), at(s), hosts, measured)
		}
		round(request{}, 0, hosts[:1], a)
		standing := round(request{}, 60, hosts[:1], a)
		if !standing.up || round(standing, 120, hosts, between...).up {
			t.Fatalf("%s: %+v", name, standing)
		}
		round(request{}, 122, hosts, a, b, c)
		round(request{}, 800, hosts[:1], a)
		if round(request{}, 900, hosts[:1], a).up {
			t.Errorf("%s: asked again once the nodes are gone", name)
		}
	}
}

// Catches: a node that didn't help and is forgotten because another was asked for somebody else before it was measured.
func TestWhatJoinedIsJudgedAfterARequestForSomebodyElse(t *testing.T) {
	small := []node{{name: "a", host: "a", memTotal: 4000, cpuTotal: 8}}
	joined := append(slices.Clone(small), node{name: "b", host: "b", memTotal: 4000, cpuTotal: 8})
	r, hosts, huge := &NodeRequest{Max: 5}, []string{"a", "b"}, nowhere("huge", 9000)
	both := waits("small", 600)
	both.nowhere, both.queued = huge.nowhere, map[string]unplaced{"huge": huge.nowhere[0], "small": {id: "small", pod: 600, count: 1}}
	r.next(request{}, huge, at(0), hosts[:1], small)
	standing := r.next(request{}, huge, at(60), hosts[:1], small)
	if !standing.up || r.next(standing, both, at(62), hosts, small).up {
		t.Fatalf("%+v", standing)
	}
	now := r.next(request{}, both, at(64), hosts, small)
	if !now.up {
		t.Fatal("not asked for who waits")
	}
	r.next(now, both, at(66), hosts, joined)
	r.next(request{}, huge, at(68), hosts[:1], small)
	if r.next(request{}, huge, at(200), hosts[:1], small).up {
		t.Error("asked again once the node is gone")
	}
}

// Catches: a workload given up on for a node that joined after its request had made way for somebody else.
func TestANodeForSomebodyElseGivesNothingUp(t *testing.T) {
	small := []node{{name: "a", host: "a", memTotal: 4000, cpuTotal: 8}}
	joined := append(slices.Clone(small), node{name: "b", host: "b", memTotal: 4000, cpuTotal: 8})
	for name, c := range map[string]struct{ asks, left bool }{
		"it asked for a node":              {true, false},
		"it found room":                    {false, false},
		"one that joined left, unmeasured": {true, true},
	} {
		r, hosts, huge := &NodeRequest{Max: 5}, []string{"a", "b"}, nowhere("huge", 9000)
		both := waits("small", 600)
		both.nowhere, both.queued = huge.nowhere, map[string]unplaced{"huge": huge.nowhere[0], "small": {id: "small", pod: 600, count: 1}}
		r.next(request{}, huge, at(0), hosts[:1], small)
		standing := r.next(request{}, huge, at(60), hosts[:1], small)
		listed := hosts[:1]
		if c.left {
			listed = []string{"a", "left"}
		}
		if !standing.up || r.next(standing, both, at(62), listed, small).up {
			t.Fatalf("%s: %+v", name, standing)
		}
		now := request{}
		if c.asks {
			now = r.next(now, both, at(64), listed, small)
			r.next(now, both, at(66), hosts[:1], small)
		} else {
			r.next(now, huge, at(64), hosts[:1], small)
		}
		if now.up != c.asks {
			t.Fatalf("%s: %+v", name, now)
		}
		r.next(now, both, at(90), hosts, joined)
		r.next(request{}, huge, at(92), hosts, joined)
		if !r.next(request{}, huge, at(200), hosts, joined).up {
			t.Errorf("%s: never asked for again", name)
		}
	}
}

// Catches: a workload given up on because a second node that joined isn't measured yet, so that its place is missed.
func TestANodeThatIsNotMeasuredYetCanStillBringAPlace(t *testing.T) {
	small := []node{{name: "a", host: "a", memTotal: 4000, cpuTotal: 8}}
	joined := append(slices.Clone(small), node{name: "b", host: "b", memTotal: 4000, cpuTotal: 8})
	work := []kube.Workload{queued("env0", "web", 3000, 3, start)}
	r, hosts := &NodeRequest{Max: 3}, []string{"a", "b", "c"}
	r.next(request{}, planWake(work, small, 4, at(0)), at(0), hosts[:1], small)
	standing := r.next(request{}, planWake(work, small, 4, at(60)), at(60), hosts[:1], small)
	r.next(standing, planWake(work, joined, 4, at(120)), at(120), hosts, joined)
	if !standing.up || len(r.given) != 0 {
		t.Errorf("%+v %v", standing, r.given)
	}
}
