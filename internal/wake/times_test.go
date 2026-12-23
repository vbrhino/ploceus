package wake

import (
	"bytes"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: a cut-off start that is closed later, a negative time, no limit, and damaged text that breaks the waker.
func TestAWakeKeepsTheQueueApartFromTheStart(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	after := func(s int) time.Time { return at.Add(time.Duration(s) * time.Second) }
	stamp := func(s int) string { return after(s).Format(time.RFC3339) }
	var w kube.Workload
	set := func(key, value string) {
		if w.Metadata.Annotations == nil {
			w.Metadata.Annotations = map[string]string{}
		}
		w.Metadata.Annotations[key] = value
	}
	round := func(queued, start, ready int) {
		set(kube.QueuedKey, stamp(queued))
		set(kube.WakesKey, released(w, after(start)))
		set(kube.WakingKey, stamp(start))
		if ready > 0 {
			set(kube.WakesKey, started(w, after(ready)))
		}
	}
	round(0, 12, 20)
	round(100, 101, 0)   // put to sleep again halfway
	round(200, 199, 203) // queued by a laptop whose clock is ahead
	got, want := w.Metadata.Annotations[kube.WakesKey],
		`[{"at":"`+stamp(199)+`","steps":[{"name":"In the queue","ms":0},{"name":"Starting","ms":4000}]},{"at":"`+stamp(12)+`","steps":[{"name":"In the queue","ms":12000},{"name":"Starting","ms":8000}]}]`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for _, damaged := range []string{"x", `[{"at":"x"}]`} {
		set(kube.WakesKey, damaged)
		round(0, 1, 2)
		if n := len(w.Wakes()); n != 1 {
			t.Errorf("%s: %d wakes", damaged, n)
		}
	}
	for range 50 {
		round(0, 1, 2)
	}
	if n := len(w.Metadata.Annotations[kube.WakesKey]); n > 1000 {
		t.Error("no limit:", n)
	}
}

// Catches: queue and start mixed up, workloads named that were awake already, and a start for one that was put to sleep.
func TestAwaitTellsWhoWaitedAndWhoStarted(t *testing.T) {
	w := func(name, key string, ready int) (w kube.Workload) {
		one, zero := 1, 0
		w.Metadata.Name, w.Spec.Replicas, w.Status.ReadyReplicas = name, &one, ready
		w.Metadata.Annotations = map[string]string{key: "x"}
		if key == kube.QueuedKey || key == kube.ReplicasKey {
			w.Metadata.Annotations[kube.ReplicasKey], w.Spec.Replicas = "1", &zero
		}
		return w
	}
	var s spells
	for i, all := range [][]kube.Workload{
		{w("db", kube.QueuedKey, 0), w("app", kube.QueuedKey, 0), w("idle", "", 1), w("cut", kube.QueuedKey, 0)},
		{w("db", kube.WakingKey, 0), w("app", kube.QueuedKey, 0), w("idle", "", 1), w("cut", kube.ReplicasKey, 0)},
		{w("db", kube.WakingKey, 1), w("app", kube.WakingKey, 0), w("idle", "", 1)},
		{w("db", "", 1), w("app", kube.WakingKey, 1), w("idle", "", 1)},
	} {
		s.see(all, time.Duration(i)*4*time.Second)
	}
	var out bytes.Buffer
	s.print(&out, 12*time.Second)
	if got, want := out.String(), "waited 12 s\n  db                   queued 0 s, started in 8 s\n  app                  queued 4 s, started in 8 s\n  cut                  queued 0 s\n"; got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
}
