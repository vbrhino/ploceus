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
	if p := planWake(c.work, full, 4, start); p.need != 1 || p.full == "" || p.starting {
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
	write("kubectl", "#!/bin/sh\nd='"+dir+"'\ncase \"$*\" in\n*' namespaces '*) cat $d/environments;;\n*deployments,statefulsets*) cat $d/workloads;;\n*'--raw '*) "+answer+";;\n*' nodes') cat $d/nodes;;\n*' patch '*) echo \"$*\" >> $d/patches; "+patched+";;\n*) echo unknown call >&2; exit 1;;\nesac\n")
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
	for round := range 3000 {
		now := start.Add(time.Duration(round) * 5 * time.Second)
		var hosts []string
		for _, n := range c.nodes {
			hosts = append(hosts, n.host)
		}
		for i := range c.work {
			if at, ok := c.took[c.work[i].ID()]; ok && now.Sub(at) >= 20*time.Second {
				c.work[i].Status.ReadyReplicas = 1
			}
		}
		p := planWake(c.work, c.nodes, 4, now)
		next := r.next(placeholder, p, now, hosts, c.nodes)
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
				if c.nodes[i].free() > emptiest.free() {
					emptiest = &c.nodes[i]
				}
			}
			emptiest.memUsed += c.real
		}
		if joins && placeholder.up && now.Sub(askedAt) >= time.Minute && !slices.ContainsFunc(c.nodes, func(n node) bool { return !slices.Contains(placeholder.excluded, n.host) }) {
			n := fresh(placeholder.mib)
			n.name = fmt.Sprintf("new%d", len(c.nodes))
			n.host = n.name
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
