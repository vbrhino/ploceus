package wake

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const queueStep, startStep = "In the queue", "Starting"

func since(at string, now time.Time) int64 {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return 0
	}
	return max(now.Truncate(time.Second).Sub(t), 0).Milliseconds() // a laptop's clock stamps a request of an older command line, or one that couldn't ask the cluster
}

// released is what to remember of a workload that leaves the queue. The start is still open.
func released(w kube.Workload, now time.Time) string {
	before := w.Wakes()
	if len(before) > 0 && len(before[0].Steps) == 1 { // that start was cut off
		before = before[1:]
	}
	return encode(kube.Remember(before, kube.Took{At: now.UTC().Format(time.RFC3339),
		Steps: []kube.Step{{Name: queueStep, MS: since(w.Metadata.Annotations[kube.QueuedKey], now)}}}))
}

// started closes what released opened. An older waker opened nothing; then all stays as it is.
func started(w kube.Workload, now time.Time) string {
	all := w.Wakes()
	if len(all) > 0 && len(all[0].Steps) == 1 && all[0].At == w.Metadata.Annotations[kube.WakingKey] {
		all[0].Steps = append(all[0].Steps, kube.Step{Name: startStep, MS: since(all[0].At, now)})
	}
	return encode(all)
}

func encode(all []kube.Took) string {
	raw, err := json.Marshal(all)
	if err != nil || len(all) == 0 {
		return "[]"
	}
	return string(raw)
}

// spell is how long one workload waited and started, as Await saw it on the clock of this machine.
type spell struct {
	name          string
	queued, start time.Duration
	ready         bool
}

type spells []*spell

func (s *spells) see(picked []kube.Workload, after time.Duration) {
	after = after.Round(time.Second)
	for _, w := range picked {
		var mine *spell
		for _, known := range *s {
			if known.name == w.Metadata.Name {
				mine = known
			}
		}
		waits := w.Queued() || w.Waking() && !isReady(w)
		if mine == nil && waits {
			mine = &spell{name: w.Metadata.Name}
			*s = append(*s, mine)
		}
		switch {
		case mine == nil || !waits && (mine.ready || w.Replicas() == 0): // without replicas it stopped waiting and never ran
		case w.Queued():
			mine.queued, mine.ready = after, false
		default:
			mine.start, mine.ready = after-mine.queued, !waits
		}
	}
}

func (s spells) print(out io.Writer, after time.Duration) {
	if len(s) == 0 {
		return
	}
	fmt.Fprintf(out, "waited %.0f s\n", after.Seconds())
	for _, w := range s {
		line := fmt.Sprintf("  %-20s queued %.0f s", w.name, w.queued.Seconds())
		if w.ready {
			line += fmt.Sprintf(", started in %.0f s", w.start.Seconds())
		}
		fmt.Fprintln(out, line)
	}
}
