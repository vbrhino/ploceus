package limits

// The loop: it brings a limit to the environments that exist, and puts right what was changed by hand.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

const (
	every  = 15 * time.Second
	atOnce = 10 // writes in one round
)

// Writer is the loop of the server over the quotas.
type Writer struct {
	// People is what is kept of them: a value of a moment ago is put right in the next round.
	People interface {
		Read() (people.Directory, error)
	}

	failed map[string]failure // by namespace
	count  int
}

// failure is the last one of an environment: when, counted in failures, and what it said.
type failure struct {
	at   int
	said string
}

// Tend writes until ctx ends. What it wrote and what goes wrong is said once, not every round.
func Tend(ctx context.Context, log io.Writer, w *Writer) {
	said := map[string]bool{}
	for w != nil {
		k, err := kube.Admin()
		k.Steady, k.OwnClock = true, true
		k.Limit = kube.RunLimit
		var lines []string
		if err == nil {
			lines = w.round(k)
		} else {
			lines = []string{err.Error()}
		}
		said = say(log, said, lines)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// say writes the lines that the round before didn't have, and gives those of this one.
func say(log io.Writer, before map[string]bool, lines []string) map[string]bool {
	now := map[string]bool{}
	for _, line := range lines {
		if !before[line] && !now[line] {
			fmt.Fprintln(log, "memory:", line)
		}
		now[line] = true
	}
	return now
}

// round writes what differs, without the lock of the people. It gives what to say.
func (w *Writer) round(k kube.Cluster) []string {
	d, err := w.People.Read()
	if err != nil {
		return []string{err.Error()}
	}
	envs, err := k.Environments()
	if err != nil {
		return []string{err.Error()}
	}
	all, err := quotas(k)
	if err != nil {
		return []string{err.Error()}
	}
	return w.writeAll(k, plan(envs, all, d))
}

// plan is what the environments need, without those that are right. One without a quota has nothing to write to.
func plan(envs []kube.Namespace, all map[string]quota, d people.Directory) []change {
	var changes []change
	for _, n := range envs {
		q, has := all[n.Metadata.Name]
		if !has {
			continue
		}
		if c, needed := decide(n, q, d); needed {
			changes = append(changes, c)
		}
	}
	return changes
}

// writeAll makes at most atOnce of these changes. One that fails doesn't stop the others, and ranks after those that
// didn't, so that they never keep the others from their turn.
func (w *Writer) writeAll(k kube.Cluster, changes []change) (lines []string) {
	if w.failed == nil {
		w.failed = map[string]failure{}
	}
	maps.DeleteFunc(w.failed, func(ns string, _ failure) bool {
		return !slices.ContainsFunc(changes, func(c change) bool { return c.ns == ns })
	})
	slices.SortStableFunc(changes, func(a, b change) int { return cmp.Compare(w.failed[a.ns].at, w.failed[b.ns].at) })
	for i, c := range changes {
		if i >= atOnce {
			// Not tried this round, and still wrong: said as before, so that it isn't said again when its turn comes.
			if last, is := w.failed[c.ns]; is {
				lines = append(lines, last.said)
			}
			continue
		}
		switch err := write(k, c); {
		case errors.Is(err, kube.ErrChanged): // the next round reads it again
		case err != nil:
			w.count++
			w.failed[c.ns] = failure{w.count, c.ns + ": " + err.Error()}
			lines = append(lines, w.failed[c.ns].said)
		default:
			delete(w.failed, c.ns)
			lines = append(lines, "resourcequota "+quotaName+" of "+c.ns+": "+resource+" "+cmp.Or(c.value, "taken off"))
		}
	}
	return lines
}
