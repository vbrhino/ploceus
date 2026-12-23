package lease

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

var start = time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

// world simulates a cluster, its waker and laptops, one second at a time. Every write goes through the same decisions and
// patches as the real thing. Reads are old by the time they are acted on, and answers get lost.
type world struct {
	*rand.Rand
	t          time.Time
	kind       string // of W
	objects    map[string]*kube.Workload
	version    int
	pods       map[string]int         // running, per workload
	ending     map[string][]time.Time // stopping, but still running until then
	seen       Sightings
	wakerDown  time.Time
	todo       []write // the waker's writes that are under way
	laptops    []*laptop
	asleep     bool // what the user last asked for
	trouble    bool // whether things go wrong at random
	violations []string
}

type write struct {
	at time.Time
	do func()
}

type laptop struct {
	*Holder
	name       string
	op         *operationInFlight
	writes     int
	crashAt    int // before or after this write; 0 is never
	crashAfter bool
	off        bool // the CLI is gone
	frozen     time.Time
	renewed    time.Time // when the last successful renewal was sent
	running    bool      // the local command
	stopping   time.Time // when it gets killed; zero while it may run
	stubborn   bool      // it ignores TERM
	holding    bool
	clean      bool // ended by itself
	failed     error
}

type operationInFlight struct {
	reaches, returns time.Time
	write            func() error
	then             func(error)
	err              error
}

func newWorld(seed uint64, kind string) *world {
	w := &world{Rand: rand.New(rand.NewPCG(seed, 7)), t: start, kind: kind, objects: map[string]*kube.Workload{}, pods: map[string]int{}, ending: map[string][]time.Time{}, seen: Sightings{}}
	two := 2
	o := &kube.Workload{Kind: kind}
	o.Metadata.Name, o.Metadata.Namespace, o.Metadata.Generation, o.Spec.Replicas = "shop", "alpha", 1, &two
	o.Metadata.Annotations = map[string]string{}
	w.put(o)
	w.controllers()
	return w
}

func (w *world) put(o *kube.Workload) {
	w.version++
	o.Metadata.ResourceVersion = strconv.Itoa(w.version)
	w.objects[o.Metadata.Name] = o
}

func (w *world) read(name string) *kube.Workload {
	o := w.objects[name]
	if o == nil {
		return nil
	}
	c := *o
	n := *o.Spec.Replicas
	c.Spec.Replicas, c.Metadata.Annotations = &n, maps.Clone(o.Metadata.Annotations)
	return &c
}

func (w *world) apply(c Change) error {
	o := w.read(c.Metadata.Name)
	if o == nil {
		return fmt.Errorf("NotFound")
	}
	if o.Metadata.ResourceVersion != c.Metadata.ResourceVersion {
		return kube.ErrChanged
	}
	for key, v := range c.annotations {
		if v == nil {
			delete(o.Metadata.Annotations, key)
		} else {
			o.Metadata.Annotations[key] = v.(string)
		}
	}
	if c.replicas != nil && *c.replicas != *o.Spec.Replicas {
		n := *c.replicas
		o.Spec.Replicas = &n
		o.Metadata.Generation++
	}
	w.put(o)
	return nil
}

func (w *world) controllers() {
	for _, name := range []string{"shop", "dev-shop"} {
		o, want := w.objects[name], 0
		if o != nil {
			want = o.Replicas()
		}
		for w.pods[name] > want {
			w.pods[name]--
			w.ending[name] = append(w.ending[name], w.t.Add(time.Duration(w.IntN(90))*time.Second))
		}
		w.pods[name] = max(w.pods[name], want)
		if o != nil && (o.Status.ObservedGeneration != o.Metadata.Generation || o.Status.Replicas != want) {
			c := w.read(name)
			c.Status.ObservedGeneration, c.Status.Replicas = c.Metadata.Generation, want
			w.put(c)
		}
	}
}

func (w *world) alive(name string) int {
	n := w.pods[name]
	for _, until := range w.ending[name] {
		if until.After(w.t) {
			n++
		}
	}
	return n
}

func (w *world) waker() {
	for i := 0; i < len(w.todo); i++ {
		if !w.todo[i].at.After(w.t) {
			w.todo[i].do()
			w.todo = append(w.todo[:i], w.todo[i+1:]...)
			i--
		}
	}
	if w.wakerDown.After(w.t) || len(w.todo) > 0 {
		return
	}
	if w.trouble && w.IntN(200) == 0 {
		w.seen, w.wakerDown = Sightings{}, w.t.Add(time.Duration(w.IntN(100))*time.Second)
		return
	}
	later := func(do func()) {
		delay := 0
		if w.trouble {
			delay = w.IntN(8)
		}
		w.todo = append(w.todo, write{w.t.Add(time.Duration(delay) * time.Second), do})
	}
	first := w.read("dev-shop") // deployments are listed before statefulsets
	finish := func() {
		var all []kube.Workload
		if w.kind == "Deployment" {
			first = w.read("dev-shop")
		}
		for _, o := range []*kube.Workload{first, w.read("shop")} {
			if o != nil {
				all = append(all, *o)
			}
		}
		for _, c := range planLeases(all, w.seen, w.t) {
			later(func() { _ = w.apply(c) })
		}
		for _, o := range all {
			if o.Queued() {
				count, _ := strconv.Atoi(o.Metadata.Annotations[kube.ReplicasKey])
				later(func() {
					_ = w.apply(Change{o, map[string]any{kube.ReplicasKey: nil, kube.QueuedKey: nil, kube.MessageKey: nil}, &count})
				})
			}
		}
	}
	w.todo = append(w.todo, write{w.t.Add(time.Duration(1+w.IntN(3)) * time.Second), finish})
}

func (w *world) join(l *laptop) *laptop {
	l.Holder = &Holder{Name: "shop", Session: NewSession(w.t, l.name, strconv.Itoa(len(w.laptops)))}
	w.laptops = append(w.laptops, l)
	return l
}

// send does one write that reaches the cluster a while after it was decided, and may fail on the way there or back.
func (w *world) send(l *laptop, do func() error, then func(error)) {
	l.writes++
	number := l.writes
	op := &operationInFlight{reaches: w.t, returns: w.t, then: then}
	lost, silent := false, false
	if w.trouble {
		op.reaches = w.t.Add(time.Duration(w.IntN(5)) * time.Second)
		op.returns = op.reaches.Add(time.Duration(w.IntN(4)) * time.Second)
		lost, silent = w.IntN(12) == 0, w.IntN(12) == 0
	}
	op.write = func() error {
		crash := number == l.crashAt
		if crash && !l.crashAfter {
			l.off = true
			return nil
		}
		var err error
		if lost {
			err = fmt.Errorf("timeout")
		} else if err = do(); silent && err == nil {
			err = fmt.Errorf("timeout")
		}
		l.off = l.off || crash
		return err
	}
	l.op = op
}

func (w *world) beat(l *laptop) {
	sent, o, d := w.t, w.read("shop"), w.read("dev-shop")
	if err := l.Check(o, d, l.holding); err != nil {
		l.failed = err
		return
	}
	n, _ := strconv.Atoi(d.Metadata.Annotations[HeartbeatKey])
	w.send(l, func() error {
		return w.apply(Change{*d, map[string]any{HeartbeatKey: strconv.Itoa(n + 1)}, nil})
	}, func(err error) {
		if err == nil {
			l.renewed = sent
			l.running = l.running || l.holding && !l.Ending && l.stopping.IsZero() && w.t.Sub(sent) < StopAfter
		}
	})
}

func (w *world) stop(l *laptop) {
	if l.running && l.stopping.IsZero() {
		l.stopping = w.t.Add(StopGrace)
	}
}

func (w *world) laptop(l *laptop) {
	if l.frozen.After(w.t) {
		return
	}
	// The guard, which also outlives the CLI.
	if stop, kill := Overdue(w.t.Sub(l.renewed)); l.running {
		if stop || l.off || l.failed != nil || l.Ending {
			w.stop(l)
		}
		if !l.stopping.IsZero() && (kill || !w.t.Before(l.stopping) || !l.stubborn && w.IntN(4) == 0) {
			l.running, l.Ending = false, true
		}
	}
	if op := l.op; op != nil { // also when the CLI is gone by now
		if op.write != nil && !op.reaches.After(w.t) {
			op.err, op.write = op.write(), nil
		}
		if op.write != nil || op.returns.After(w.t) {
			return
		}
		l.op = nil
		if !l.off {
			op.then(op.err)
		}
	}
	if l.off || l.clean || l.op != nil {
		return
	}
	if l.failed != nil {
		l.Ending = true
	}
	if l.Made && !(l.Ending && !l.running) && w.t.Sub(l.renewed) >= BeatEvery && l.failed == nil {
		w.beat(l)
		return
	}
	if l.running || l.holding && !l.Ending {
		if !l.running && l.failed == nil {
			w.beat(l)
		}
		return
	}
	o, d := w.read("shop"), w.read("dev-shop")
	m, err := l.Next(o, d, w.alive("shop"), w.alive("dev-shop"))
	if err != nil {
		l.failed, l.Ending = err, true
		return
	}
	ignore := func(error) {}
	create := func() error {
		if now := w.objects["dev-shop"]; now != nil && (d == nil || now.Metadata.ResourceVersion != d.Metadata.ResourceVersion) {
			return kube.ErrChanged
		} else if now == nil && d != nil {
			return fmt.Errorf("NotFound")
		}
		one, n := 1, &kube.Workload{Kind: "Deployment"}
		n.Metadata.Name, n.Metadata.Namespace, n.Metadata.Generation, n.Spec.Replicas = "dev-shop", "alpha", 1, &one
		if d != nil {
			n.Metadata.Generation = d.Metadata.Generation + 1
		}
		n.Metadata.Labels = map[string]string{kube.DevLabel: "shop"}
		n.Metadata.Annotations = map[string]string{kube.SessionKey: l.Session, HeartbeatKey: "1"}
		w.put(n)
		return nil
	}
	switch m {
	case CreateDev, ClaimDev:
		w.send(l, create, ignore)
	case StopOriginal:
		w.send(l, func() error { return w.apply(TakeOver(*o, l.Session)) }, ignore)
	case Holds:
		l.holding = true
	case ClearDev:
		w.send(l, func() error { return w.apply(LetGo(*d)) }, ignore)
	case DeleteDev:
		w.send(l, func() error { delete(w.objects, "dev-shop"); return nil }, ignore)
	case RestoreOriginal:
		w.send(l, func() error { return w.apply(GiveBack(*o, w.t)) }, ignore)
	case Finished:
		l.clean = true
	}
}

func (w *world) user(sleep bool) {
	w.asleep = sleep
	for _, name := range []string{"shop", "dev-shop"} {
		o := w.read(name)
		switch {
		case o == nil:
		case sleep && o.ReplacedBy() != "":
			_ = w.apply(Change{*o, map[string]any{kube.StayKey: "true"}, nil})
		case sleep && o.Queued():
			_ = w.apply(Change{*o, map[string]any{kube.QueuedKey: nil}, nil})
		case sleep && o.Replicas() > 0:
			_ = w.apply(Change{*o, map[string]any{kube.ReplicasKey: strconv.Itoa(o.Replicas())}, new(int)})
		case !sleep && o.Metadata.Annotations[kube.StayKey] != "":
			_ = w.apply(Change{*o, map[string]any{kube.StayKey: nil}, nil})
		case !sleep && o.Asleep() && !o.Queued():
			_ = w.apply(Change{*o, map[string]any{kube.QueuedKey: w.t.Format(time.RFC3339)}, nil})
		}
	}
}

// second plays one second and checks that never two versions run.
func (w *world) second() {
	w.t = w.t.Add(time.Second)
	if !w.trouble || w.IntN(3) > 0 {
		w.controllers()
	}
	w.waker()
	versions := 0
	for _, l := range w.laptops {
		w.laptop(l)
		if l.running && !l.frozen.After(w.t) {
			versions++
		}
	}
	if w.alive("shop") > 0 {
		versions++
	}
	if versions > 1 {
		w.violations = append(w.violations, fmt.Sprintf("%s: %d versions", w.t.Sub(start), versions))
	}
}

// settle lets everything come to rest without further trouble and says what is wrong with the end.
func (w *world) settle() string {
	w.trouble = false
	for range 400 {
		w.second()
	}
	o := w.objects["shop"]
	want := 2
	if w.asleep {
		want = 0
	}
	if o.ReplacedBy() != "" || o.Replicas() != want || w.asleep && (o.Metadata.Annotations[kube.ReplicasKey] != "2" || o.Queued()) || !w.asleep && o.Asleep() {
		return fmt.Sprintf("W did not come back: replicas %d (want %d), %v", o.Replicas(), want, o.Metadata.Annotations)
	}
	if d := w.objects["dev-shop"]; d != nil && (d.Replicas() != 0 || d.Session() != "") {
		return fmt.Sprintf("dev-W is still there: %d, %v", d.Replicas(), d.Metadata.Annotations)
	}
	return ""
}

func TestACrashAtAnyMomentGivesTheOriginalBack(t *testing.T) {
	for _, kind := range []string{"Deployment", "StatefulSet"} {
		clean := newWorld(1, kind)
		l := clean.join(&laptop{name: "a"})
		ran := false
		for i := range 300 {
			clean.second()
			ran = ran || l.running
			l.Ending = l.Ending || i == 200
		}
		if !ran || !l.clean || l.failed != nil || clean.objects["dev-shop"] != nil {
			t.Fatalf("%s: a normal run: ran %t, clean %t, %v", kind, ran, l.clean, l.failed)
		}
		if bad := clean.settle(); bad != "" || len(clean.violations) > 0 {
			t.Fatal(bad, clean.violations)
		}
		for crash := 1; crash <= l.writes; crash++ {
			for _, after := range []bool{false, true} {
				w := newWorld(uint64(crash), kind)
				l := w.join(&laptop{name: "a", crashAt: crash, crashAfter: after, stubborn: true})
				for i := range 300 {
					w.second()
					l.Ending = l.Ending || i == 200
				}
				if bad := w.settle(); bad != "" || len(w.violations) > 0 || !l.off {
					t.Errorf("%s, crash at write %d (after: %t, crashed %t): %s %v", kind, crash, after, l.off, bad, w.violations)
				}
			}
		}
	}
}

func TestNeverTwoVersionsWhateverHappens(t *testing.T) {
	seeds, ran, ended, refused := 1000, 0, 0, 0
	if testing.Short() {
		seeds = 200
	}
	failures := 0
	for seed := range seeds {
		w := newWorld(uint64(seed), []string{"Deployment", "StatefulSet"}[seed%2])
		w.trouble = true
		counted := map[*laptop]bool{}
		for i := range 900 {
			if i%150 == 0 || w.IntN(120) == 0 {
				w.join(&laptop{name: "laptop", stubborn: w.IntN(2) == 0, crashAt: w.IntN(20), crashAfter: w.IntN(2) == 0})
			}
			for _, l := range w.laptops {
				if w.IntN(150) == 0 { // the lid closes
					l.frozen = w.t.Add(time.Duration(w.IntN(200)) * time.Second)
				}
				l.Ending = l.Ending || w.IntN(200) == 0
				if l.running && !counted[l] {
					counted[l] = true
					ran++
				}
			}
			switch w.IntN(300) {
			case 0:
				w.user(true)
			case 1, 2:
				w.user(false)
			case 3:
				delete(w.objects, "dev-shop") // by hand
			}
			w.second()
		}
		for _, l := range w.laptops {
			if l.clean {
				ended++
			}
			if l.failed != nil && !l.Made {
				refused++
			}
			l.Ending = l.Ending || w.IntN(2) == 0
			l.off = l.off || !l.Ending
		}
		if bad := w.settle(); bad != "" || len(w.violations) > 0 {
			if failures++; failures <= 5 {
				t.Errorf("seed %d: %s %.3v", seed, bad, w.violations[:min(3, len(w.violations))])
			}
		}
	}
	if failures > 0 {
		t.Errorf("%d of %d went wrong", failures, seeds)
	}
	if ran < seeds/2 || ended == 0 || refused == 0 {
		t.Errorf("the simulation proves little: %d ran, %d ended by themselves, %d refused", ran, ended, refused)
	}
	t.Logf("%d commands ran, %d ended by themselves, %d were refused", ran, ended, refused)
}

func TestTheWakerCountsOnItsOwnClock(t *testing.T) {
	if killAfter >= Duration || StopAfter >= killAfter {
		t.Fatal("the command has to be dead before the lease ends")
	}
	w := newWorld(1, "StatefulSet")
	original, none := *w.read("shop"), 0
	original.Spec.Replicas = &none
	original.Metadata.Annotations = map[string]string{kube.ReplacedKey: "new", kube.ReplicasKey: "2"}
	dev := func(session, beat, released string) kube.Workload {
		d := kube.Workload{Kind: "Deployment"}
		one := 1
		d.Metadata.Name, d.Metadata.Namespace, d.Spec.Replicas = "dev-shop", "alpha", &one
		if session == "" {
			d.Spec.Replicas = &none
		}
		d.Metadata.Labels = map[string]string{kube.DevLabel: "shop"}
		d.Metadata.Annotations = map[string]string{kube.SessionKey: session, HeartbeatKey: beat, releasedKey: released}
		return d
	}
	seen := Sightings{}
	plan := func(second int, all ...kube.Workload) []Change {
		return planLeases(all, seen, start.Add(time.Duration(second)*time.Second))
	}
	for _, c := range []struct {
		name    string
		second  int
		all     []kube.Workload
		changes int
	}{
		{"first sight", 0, []kube.Workload{original, dev("new", "1", "")}, 0},
		{"another heartbeat, whatever its value", 59, []kube.Workload{original, dev("new", "0", "")}, 0},
		{"not yet a whole lease", 118, []kube.Workload{original, dev("new", "0", "")}, 0},
		{"a whole lease", 119, []kube.Workload{original, dev("new", "0", "")}, 1},
		{"the session on dev-W has ended", 120, []kube.Workload{original, dev("", "", "new")}, 1},
		{"dev-W was read before the new session began", 121, []kube.Workload{original, dev("", "", "old")}, 0},
		{"dev-W gone, but its laptop may still be there", 200, []kube.Workload{original}, 1},
		{"seen in between", 201, []kube.Workload{original, dev("new", "5", "")}, 0},
		{"so counting starts again", 262, []kube.Workload{original}, 0},
	} {
		if got := plan(c.second, c.all...); len(got) != c.changes {
			t.Errorf("%s: %d changes, want %d", c.name, len(got), c.changes)
		}
	}
	clear(seen) // a restarted waker
	if got := plan(1000, original, dev("new", "5", "")); len(got) != 0 {
		t.Errorf("a restarted waker counts from the start: %d changes", len(got))
	}
}
