package wake

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// queued is a sleeping workload that asked to wake, with one container that requests mib.
func queued(ns, name string, mib, replicas int, asked time.Time) kube.Workload {
	var w kube.Workload
	zero := 0
	w.Kind, w.Spec.Replicas = "Deployment", &zero
	w.Metadata.Namespace, w.Metadata.Name = ns, name
	w.Metadata.Annotations = map[string]string{kube.ReplicasKey: fmt.Sprint(replicas), kube.QueuedKey: asked.Format(time.RFC3339)}
	c := kube.Container{Name: "c"}
	c.Resources.Requests = map[string]string{"memory": fmt.Sprintf("%dMi", mib)}
	w.Spec.Template.Spec.Containers = []kube.Container{c}
	return w
}

func ids(p wakePlan) (found []string) {
	for _, w := range p.release {
		found = append(found, w.Metadata.Namespace+"/"+w.Metadata.Name)
	}
	return found
}

// Catches: a workload that no node can ever take and that holds up everybody behind it.
func TestWhatFitsNowhereHoldsUpNobody(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 8000, cpuTotal: 8}, {name: "b", memTotal: 8000, cpuTotal: 8}}
	for name, c := range map[string]struct {
		w    kube.Workload
		said string
	}{
		"one pod":      {queued("env0", "huge", 9000, 1, start), "huge needs 9000 MiB in one pod, more than any node can give (6800 MiB); use less memory or a larger node"},
		"all replicas": {queued("env0", "many", 5000, 3, start), "many needs 3 pods of 5000 MiB; the nodes have place for 2, even when empty; use less memory, fewer replicas or a larger node"},
	} {
		work := []kube.Workload{c.w, queued("env1", "small", 100, 1, start.Add(time.Second))}
		for at := time.Duration(0); at <= time.Hour; at += 10 * time.Second {
			p := planWake(work, nodes, 4, start.Add(at))
			if !slices.Equal(ids(p), []string{"env1/small"}) || p.messages[c.w.ID()] != c.said || p.need != 0 || len(p.waiting) != 0 || len(p.nowhere) != 1 {
				t.Fatalf("%s after %s: %v, %v", name, at, ids(p), p.messages)
			}
		}
	}
}

// Catches: replicas that are taken for one pod that has to fit on one node, and a place kept for some of them.
func TestEveryReplicaHasAPlaceOfItsOwn(t *testing.T) {
	// 2800 MiB free on each.
	half := func(name string) node { return node{name: name, memTotal: 8000, memUsed: 4000, cpuTotal: 8} }
	two := queued("env0", "two", 2048, 2, start)
	small := queued("env1", "small", 2500, 1, start.Add(time.Second))
	if p := planWake([]kube.Workload{two}, []node{half("a"), half("b")}, 4, start.Add(time.Minute)); len(p.release) != 1 {
		t.Errorf("two nodes: %v", p.messages)
	}
	p := planWake([]kube.Workload{two, small}, []node{half("a")}, 4, start.Add(time.Minute))
	if !slices.Equal(ids(p), []string{"env1/small"}) || !strings.Contains(p.messages[two.ID()], "the nodes have room for 1 of the 2 pods of two (2048 MiB each), the emptiest node (a) is at") {
		t.Errorf("one node: %v %v", ids(p), p.messages)
	}
	busy := node{name: "a", memTotal: 8000, memUsed: 6000, cpuTotal: 8}
	if p := planWake([]kube.Workload{two}, []node{busy}, 4, start.Add(time.Minute)); !strings.HasPrefix(p.messages[two.ID()], "no node has room: two needs 2 pods of 2048 MiB, ") {
		t.Errorf("no place at all: %v", p.messages)
	}
	// A count that is absurd ends the search at the first pod without a place.
	many := 2000000000
	absurd := queued("env0", "absurd", 1, 1, start)
	absurd.Metadata.Annotations = map[string]string{kube.WakingKey: start.Format(time.RFC3339)}
	absurd.Spec.Replicas = &many
	if p := planWake([]kube.Workload{absurd, small}, []node{half("a")}, 4, start); len(p.release) != 0 {
		t.Errorf("what is starting fills the nodes: %v", ids(p))
	}
}

// Catches: a pod that is taken for smaller than Kubernetes counts it, so that it has no place where the plan saw one.
func TestPodMemory(t *testing.T) {
	const c, d = `{"name":"c","resources":{"requests":{"memory":"100Mi"}}}`, `{"name":"d","resources":{"requests":{"memory":"200Mi"}}}`
	const big, none = `{"name":"i","resources":{"requests":{"memory":"1000Mi"}}}`, `{"name":"n"}`
	const side = `{"name":"s","restartPolicy":"Always","resources":{"requests":{"memory":"50Mi"}}}`
	const silent = `{"name":"q","restartPolicy":"Always"}`
	for name, tc := range map[string]struct {
		init, containers string
		want             float64
	}{
		"containers":                      {"", c + "," + d, 300},
		"a larger init container":         {big, c, 1000},
		"a smaller one":                   {c, d, 200},
		"one without a request":           {none, c, 100},
		"a sidecar":                       {side, c, 150},
		"a sidecar that doesn't say":      {silent, c, 612},
		"a sidecar, then a large init":    {side + "," + big, c, 1050},
		"a large init, then a sidecar":    {big + "," + side, c, 1000},
		"an init container without any":   {none, "", 1},
		"nothing at all":                  {"", "", 1},
		"a sidecar and an init with none": {side + "," + none, c, 150},
	} {
		w := workloadOf(t, `{"spec":{"template":{"spec":{"initContainers":[`+tc.init+`],"containers":[`+tc.containers+`]}}}}`)
		if got := podMemory(w); got != tc.want {
			t.Errorf("%s: %v MiB, want %v", name, got, tc.want)
		}
	}
}

// Catches: what a sidecar was seen to use being forgotten, so that it counts as 512 MiB for ever.
func TestASidecarIsMeasured(t *testing.T) {
	w := workloadOf(t, `{"spec":{"template":{"spec":{"initContainers":[{"name":"s","restartPolicy":"Always"},{"name":"i"}],"containers":[{"name":"c"}]}}}}`)
	got, worth := raised(w, map[string]float64{"c": 10, "s": 20, "i": 30})
	if !worth || len(got) != 2 || got["c"] != 10 || got["s"] != 20 {
		t.Error(got, worth)
	}
}

// Catches: a line that stands still behind a workload for which room never comes, or one that others overtake for ever.
func TestTheFirstIsOvertakenInTurns(t *testing.T) {
	work := []kube.Workload{queued("env0", "big", 4000, 1, start), queued("env1", "small", 100, 1, start.Add(time.Second))}
	full := []node{{name: "a", memTotal: 10000, memUsed: 6000, cpuTotal: 8}}
	for waited, held := range map[time.Duration]bool{
		time.Second: false, openTurn - time.Second: false, openTurn: true, openTurn + keptTurn - time.Second: true,
		openTurn + keptTurn: false, 2*openTurn + keptTurn: true, 5 * time.Hour: false,
	} {
		p := planWake(work, full, 4, start.Add(waited))
		if held != (len(p.release) == 0) || held != (p.messages["env1/Deployment/small"] == "another environment has waited longer and goes first") {
			t.Errorf("after %s: %v %v", waited, ids(p), p.messages)
		}
	}
	// Within an environment the name of the first is no news.
	work[1].Metadata.Namespace = "env0"
	if p := planWake(work, full, 4, start.Add(openTurn)); p.messages["env0/Deployment/small"] != "big goes first" {
		t.Error(p.messages)
	}
}

// Catches: a time of asking that can't be read and changes the order of the line, or keeps a turn for ever.
func TestATimeOfAskingThatCantBeRead(t *testing.T) {
	full := []node{{name: "a", memTotal: 10000, memUsed: 6000, cpuTotal: 8}}
	for _, written := range []string{"nonsense", "0000", start.Add(time.Hour).Format(time.RFC3339)} {
		big := queued("env0", "big", 4000, 1, start)
		big.Metadata.Annotations[kube.QueuedKey] = written
		small := queued("env1", "small", 100, 1, start)
		p := planWake([]kube.Workload{big, small}, full, 4, start.Add(openTurn+time.Minute))
		if !slices.Equal(ids(p), []string{"env1/small"}) {
			t.Errorf("%q: %v", written, p.messages)
		}
		// One that asked a while ago is ahead of it, although an environment of an earlier name comes first in every other way.
		both := []node{{name: "a", memTotal: 100000, cpuTotal: 8}}
		if p := planWake([]kube.Workload{big, small}, both, 1, start.Add(time.Minute)); !slices.Equal(ids(p), []string{"env1/small"}) {
			t.Errorf("%q with one slot: %v", written, ids(p))
		}
	}
}

// Catches: the first in line that never starts because smaller ones keep coming and take what comes free.
func TestTheFirstStartsWhileSmallOnesKeepComing(t *testing.T) {
	const life = 3 * time.Minute
	nodes := []node{{name: "a", memTotal: 10000, cpuTotal: 8}}
	ends := map[string]time.Time{}
	var work []kube.Workload
	for i := range 7 { // what runs already, ending one by one
		ends[fmt.Sprint("old", i)] = start.Add(time.Duration(i+1) * 25 * time.Second)
		nodes[0].memUsed += 1000
	}
	work = append(work, queued("big", "big", 4000, 1, start))
	made, overtook := 0, 0
	woke := map[string]time.Time{}
	var bigAt time.Duration
	for at := time.Duration(0); at <= openTurn+keptTurn && bigAt == 0; at += 5 * time.Second {
		now := start.Add(at)
		for id, end := range ends {
			if !now.Before(end) {
				delete(ends, id)
				nodes[0].memUsed -= 1000
			}
		}
		for waiting := 0; waiting < 3; {
			waiting = 0
			for _, w := range work {
				if w.Metadata.Namespace != "big" && w.Queued() {
					waiting++
				}
			}
			if waiting < 3 {
				made++
				work = append(work, queued(fmt.Sprint("env", made), "small", 1000, 1, now))
			}
		}
		for i := range work {
			if from, ok := woke[work[i].ID()]; ok && now.Sub(from) >= 20*time.Second {
				one := 1
				work[i].Spec.Replicas, work[i].Status.ReadyReplicas = &one, 1
			}
		}
		p := planWake(work, nodes, 4, now)
		for _, s := range p.settled {
			work = slices.DeleteFunc(work, func(w kube.Workload) bool { return w.ID() == s.ID() })
		}
		for _, s := range p.release {
			if s.Metadata.Namespace == "big" {
				bigAt = at
				continue
			}
			overtook++
			for i := range work {
				if work[i].ID() == s.ID() {
					work[i].Metadata.Annotations = map[string]string{kube.WakingKey: now.Format(time.RFC3339), kube.ReplicasKey: "1"}
				}
			}
			woke[s.ID()], ends[s.ID()] = now, now.Add(life)
			nodes[0].memUsed += 1000
		}
	}
	if overtook == 0 || bigAt == 0 || bigAt > openTurn+keptTurn {
		t.Errorf("started after %s, overtaken %d times", bigAt, overtook)
	}
}

// Catches: starts in one round that each see the nodes as they were, so that together they fill one above the limit.
func TestStartsInOneRoundStayWithinTheLimit(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for round := range 500 {
		var nodes []node
		for range 1 + r.IntN(5) {
			total := float64(2000 + r.IntN(20000))
			nodes = append(nodes, node{name: "n", memTotal: total, memUsed: total * r.Float64() / 2, cpuTotal: 8})
		}
		var work []kube.Workload
		for i := range 30 {
			work = append(work, queued(fmt.Sprint("env", i), "app", 1+r.IntN(3000), 1+r.IntN(4), start))
		}
		p := planWake(work, nodes, 100, start.Add(time.Minute))
		// The scheduler puts each pod where the most is free.
		after := slices.Clone(nodes)
		for _, w := range p.release {
			for range pods(w) {
				n := roomiest(after)
				n.pending += podMemory(w)
				if n.memUsed+n.pending > math.Ceil(n.memTotal*memoryLimit) {
					t.Fatalf("round %d: %s fills a node to %.0f%%", round, w.ID(), 100*(n.memUsed+n.pending)/n.memTotal)
				}
			}
		}
	}
}

// Catches: a message that tells who else waits.
func TestNoMessageNamesAnotherEnvironment(t *testing.T) {
	full := []node{{name: "a", memTotal: 10000, memUsed: 6000, cpuTotal: 8}}
	work := []kube.Workload{queued("atlas", "ledger", 4000, 1, start), queued("borea", "mail", 5000, 1, start.Add(time.Second)),
		queued("cirrus", "web", 100, 1, start.Add(2*time.Second)), queued("delta", "cron", 90000, 1, start.Add(3*time.Second))}
	for _, at := range []time.Duration{time.Minute, openTurn + time.Minute} {
		p := planWake(work, full, 1, start.Add(at))
		for _, w := range work {
			for _, other := range work {
				if other.ID() != w.ID() && (strings.Contains(p.messages[w.ID()], other.Metadata.Namespace) || strings.Contains(p.messages[w.ID()], other.Metadata.Name)) {
					t.Errorf("after %s %s is told of %s: %q", at, w.ID(), other.ID(), p.messages[w.ID()])
				}
			}
		}
	}
}

// Catches: a round that takes too long for the waker to look every two seconds.
func TestARoundOverManyIsQuick(t *testing.T) {
	var nodes []node
	for range 50 {
		nodes = append(nodes, node{name: "n", memTotal: 16000, cpuTotal: 8})
	}
	var work []kube.Workload
	for i := range 200 {
		work = append(work, queued(fmt.Sprint("env", i%50), fmt.Sprint("app", i), 100+i*20, 1+i%5, start))
	}
	begun := time.Now()
	planWake(work, nodes, 200, start.Add(time.Minute))
	if took := time.Since(begun); took > time.Second {
		t.Error(took)
	}
}

// Catches: a workload that can't be started keeping its place at the front, a slot and memory, round after round.
func TestACountThatCantBeUsedStopsNobody(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 8000, cpuTotal: 8}}
	for _, count := range []string{"x", "-1", "3000000000"} {
		broken := queued("env0", "broken", 6000, 1, start)
		broken.Metadata.Annotations[kube.ReplicasKey] = count
		small := queued("env1", "small", 1000, 1, start.Add(time.Second))
		for name, measured := range map[string][]node{"measured": nodes, "not measured": nil} {
			p := planWake([]kube.Workload{broken, small}, measured, 1, start.Add(time.Minute))
			if !slices.Equal(ids(p), []string{"env1/small"}) || p.messages[broken.ID()] != "broken can't start: its annotation ploceus.dev/replicas is no number of pods" || p.need != 0 {
				t.Errorf("%q, %s: %v %v", count, name, ids(p), p.messages)
			}
		}
	}
}

// Catches: what is no part of the line putting the rest of its environment ahead of those who asked earlier.
func TestWhatIsOutOfTheLineGivesNoPlaceInIt(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 8000, cpuTotal: 8}}
	broken := queued("env0", "broken", 100, 1, start)
	broken.Metadata.Annotations[kube.ReplicasKey] = "x"
	for _, out := range []kube.Workload{broken, queued("env0", "huge", 9000, 1, start)} {
		work := []kube.Workload{out, queued("env1", "x", 100, 1, start.Add(10*time.Second)), queued("env0", "app", 100, 1, start.Add(20*time.Second))}
		if p := planWake(work, nodes, 1, start.Add(time.Minute)); !slices.Equal(ids(p), []string{"env1/x"}) {
			t.Errorf("%s: %v", out.ID(), ids(p))
		}
	}
}

// Catches: a start whose time lies ahead keeping its slot and memory until then, so that the queue stands still.
func TestAStartTimeThatLiesAheadStopsNobody(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 8000, cpuTotal: 8}, {name: "b", memTotal: 8000, cpuTotal: 8}}
	small := queued("env1", "small", 1000, 1, start)
	for ahead, holds := range map[time.Duration]bool{time.Minute: true, stuckAfter: false, 100 * 365 * 24 * time.Hour: false} {
		many := 1000
		w := queued("env0", "ahead", 6000, 1, start)
		w.Metadata.Annotations = map[string]string{kube.WakingKey: start.Add(ahead).Format(time.RFC3339)}
		w.Spec.Replicas = &many
		for name, c := range map[string]struct {
			nodes []node
			slots int
		}{"its memory": {nodes, 4}, "its slot": {[]node{{name: "a", memTotal: 1e9, cpuTotal: 8}}, 1}, "not measured": {nil, 4}} {
			if p := planWake([]kube.Workload{w, small}, c.nodes, c.slots, start); holds != (len(p.release) == 0) {
				t.Errorf("%s ahead, %s: %v %v", ahead, name, ids(p), p.messages)
			}
		}
	}
}

// waking is a workload that was released at since and isn't ready.
func waking(ns, name string, mib, replicas int, since time.Time) kube.Workload {
	w := queued(ns, name, mib, replicas, since)
	w.Spec.Replicas = &replicas
	w.Metadata.Annotations = map[string]string{kube.WakingKey: since.Format(time.RFC3339)}
	return w
}

// Catches: a cluster of which no node takes anything for a moment, and everybody told that no node can ever take them.
func TestWithoutANodeNobodyFitsNowhere(t *testing.T) {
	cordoned := []node{{name: noNode, memTotal: 1, memUsed: 1, cpuTotal: 1, cpuUsed: 1}}
	w := queued("env0", "app", 100, 1, start)
	p := planWake([]kube.Workload{w}, cordoned, 4, start)
	if len(p.nowhere) != 0 || !slices.Equal(p.waiting, []string{w.ID()}) || !strings.HasPrefix(p.messages[w.ID()], "no node has room") {
		t.Errorf("%+v %v", p.nowhere, p.messages)
	}
}

// Catches: pods of a start that have no place yet and hold no memory, so that another takes what they are about to use.
func TestPodsWithoutAPlaceAreReserved(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 8000, cpuTotal: 8}}
	work := []kube.Workload{waking("env0", "two", 4000, 2, start), queued("env1", "small", 1000, 1, start)}
	if p := planWake(work, nodes, 4, start); len(p.release) != 0 {
		t.Errorf("%v %v", ids(p), p.messages)
	}
}

// Catches: a workload that can't start counted as one that somebody stands in line behind.
func TestWhatFitsNowhereIsNobodyAhead(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 8000, cpuTotal: 8}}
	work := []kube.Workload{queued("env0", "huge", 9000, 1, start), queued("env1", "a", 100, 1, start.Add(time.Second)),
		queued("env2", "b", 100, 1, start.Add(2*time.Second))}
	p := planWake(work, nodes, 1, start.Add(time.Minute))
	if m := p.messages["env2/Deployment/b"]; m != "in line behind 1 other environments" {
		t.Error(m)
	}
}
