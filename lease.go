package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// A command on a laptop can take the place of a workload W. Two versions must never run at once, and W always comes back.
//
//	W      replicas 0, ploceus.dev/replicas remembers the count, ploceus.dev/replaced-by names the session
//	dev-W  gets W's traffic; ploceus.dev/session names the same session, ploceus.dev/heartbeat rises while the laptop lives
//
// Only one session can create dev-W, and only its owner may stop W. The laptop kills its command when it couldn't renew
// for killAfter. The waker takes dev-W away when the heartbeat stood still for the longer leaseTime, and only then W returns.
const (
	heartbeatKey = "ploceus.dev/heartbeat"
	releasedKey  = "ploceus.dev/released" // on dev-W: the session that has ended, so its W may return

	stopAfter = 45 * time.Second
	killAfter = 55 * time.Second
	stopGrace = 10 * time.Second
	leaseTime = 60 * time.Second
	beatEvery = 10 * time.Second
)

// overdue says what happens to the local command when the last successful renewal was sent this long ago.
func overdue(age time.Duration) (stop, kill bool) { return age >= stopAfter, age >= killAfter }

func devName(name string) string { return "dev-" + name }

// standsForOne says whether the workload it stands in for is among these resources.
func standsForOne(w kube.Workload, resources []string) bool {
	return w.Stands() != "" && (slices.Contains(resources, kube.ResourceName("Deployment", w.Stands())) || slices.Contains(resources, kube.ResourceName("StatefulSet", w.Stands())))
}

// empty means scaled to zero, and the cluster has acted on it.
func empty(w kube.Workload) bool {
	return w.Replicas() == 0 && w.Status.Replicas == 0 && w.Status.ObservedGeneration >= w.Metadata.Generation
}

// newSession says since when and where, so others can see who holds a workload; the last part makes it unique.
func newSession(at time.Time, host, unique string) string {
	return at.UTC().Format(time.RFC3339) + " " + strings.Join(strings.Fields(host), "-") + " " + unique
}

func describeSession(id string) string {
	if f := strings.Fields(id); len(f) == 3 {
		return fmt.Sprintf("on laptop %s since %s", f[1], f[0])
	}
	return "on a laptop"
}

// change is one patch; it only succeeds when the workload is still as it was read.
type change struct {
	kube.Workload
	annotations map[string]any
	replicas    *int
}

func apply(k kube.Cluster, c change) error { return k.Annotate(c.Workload, c.annotations, c.replicas) }

// takeOver stops W for a session.
func takeOver(w kube.Workload, session string) change {
	count, a := strconv.Itoa(w.Replicas()), w.Metadata.Annotations
	var stay any
	if a[kube.ReplicasKey] != "" { // asleep: zero is not the count to go back to
		count = a[kube.ReplicasKey]
		if a[kube.QueuedKey] == "" {
			stay = "true"
		}
	}
	return change{w, map[string]any{kube.ReplacedKey: session, kube.ReplicasKey: count, kube.StayKey: stay, kube.QueuedKey: nil, kube.MessageKey: nil, kube.WakingKey: nil}, new(int)}
}

// letGo ends the session of a dev-W: nothing of it runs any more and it holds no place in the wake queue.
func letGo(d kube.Workload) change {
	a := map[string]any{kube.SessionKey: nil, heartbeatKey: nil, kube.ReplicasKey: nil, kube.QueuedKey: nil, kube.MessageKey: nil, kube.WakingKey: nil}
	if d.Session() != "" {
		a[releasedKey] = d.Session()
	}
	return change{d, a, new(int)}
}

// giveBack returns W to the cluster. The waker starts it, unless the environment sleeps.
func giveBack(w kube.Workload, now time.Time) change {
	a := map[string]any{kube.ReplacedKey: nil, kube.StayKey: nil}
	switch {
	case w.Replicas() != 0: // somebody scaled it up already
		a[kube.ReplicasKey] = nil
	case w.Metadata.Annotations[kube.StayKey] == "":
		a[kube.QueuedKey], a[kube.MessageKey] = now.UTC().Format(time.RFC3339), "waits for its turn"
	}
	return change{w, a, nil}
}

// sightings remembers since when something looks the way it does, on the waker's own clock.
type sightings map[string]struct {
	state string
	since time.Time
}

// planLeases decides what the waker does about sessions. now is a moment after all was read: a heartbeat may have come in
// just before. seen carries over to the next round; a restarted waker starts counting again.
func planLeases(all []kube.Workload, seen sightings, now time.Time) (changes []change) {
	before := map[string]time.Time{}
	for key, s := range seen {
		before[key+"\n"+s.state] = s.since
	}
	clear(seen)
	still := func(w kube.Workload, state string) bool { // unchanged for a whole lease
		since, known := before[w.ID()+"\n"+state]
		if !known {
			since = now
		}
		s := seen[w.ID()]
		s.state, s.since = state, since
		seen[w.ID()] = s
		return now.Sub(since) >= leaseTime
	}
	stands := map[string]*kube.Workload{}
	for i, d := range all {
		if d.Stands() == "" {
			continue
		}
		stands[d.Metadata.Namespace+"/"+d.Stands()] = &all[i]
		if d.Session() == "" && d.Replicas() == 0 && d.Metadata.Annotations[kube.ReplicasKey] == "" {
			continue
		}
		if still(d, "session "+d.Session()+" "+d.Metadata.Annotations[heartbeatKey]) {
			changes = append(changes, letGo(d))
		}
	}
	for _, w := range all {
		if w.ReplacedBy() == "" {
			continue
		}
		d := stands[w.Metadata.Namespace+"/"+w.Metadata.Name]
		switch {
		case d != nil && d.Session() == w.ReplacedBy():
		case d != nil && d.Session() == "" && d.Metadata.Annotations[releasedKey] == w.ReplacedBy():
			if empty(*d) {
				changes = append(changes, giveBack(w, now))
			}
		case still(w, "alone "+w.ReplacedBy()): // its laptop may still run, and the lists aren't read at one moment
			if d == nil || d.Session() != "" || empty(*d) {
				changes = append(changes, giveBack(w, now))
			}
		}
	}
	return changes
}

func tendLeases(k kube.Cluster, all []kube.Workload, seen sightings) error {
	var failures []error
	for _, c := range planLeases(all, seen, time.Now()) {
		if err := apply(k, c); !errors.Is(err, kube.ErrChanged) { // changed: the next round decides again
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

type move int

const (
	createDev move = iota
	claimDev       // an ended session left dev-W behind
	stopOriginal
	waitForPods
	holds // nothing of W runs any more
	clearDev
	deleteDev
	restoreOriginal
	finished
)

var errLost = errors.New("no longer in the hands of this command")

// holder is the laptop's side of one session.
type holder struct {
	name, session string
	made          bool // dev-W has been ours
	ending        bool
}

// next says what the laptop does now, from what it just read: W, dev-W and how many pods of each are left. Repeating it
// is safe after any failure, also when a write arrived but its answer didn't.
func (h *holder) next(w, d *kube.Workload, podsW, podsD int) (move, error) {
	mine := d != nil && d.Session() == h.session
	held := w != nil && w.ReplacedBy() == h.session
	h.made = h.made || mine
	if h.ending {
		switch {
		case mine:
			return clearDev, nil
		case d != nil && d.Session() == "" && d.Metadata.Annotations[releasedKey] == h.session:
			if podsD > 0 || !empty(*d) {
				return waitForPods, nil
			}
			return deleteDev, nil
		case !held || d != nil:
			return finished, nil // not ours any more
		case podsD > 0:
			return waitForPods, nil
		}
		return restoreOriginal, nil
	}
	switch {
	case w == nil:
		return 0, fmt.Errorf("%s is gone: %w", h.name, errLost)
	case w.ReplacedBy() != "" && !held:
		return 0, replacedError(*w)
	case d != nil && d.Stands() != h.name:
		return 0, fmt.Errorf("%s is the name of another workload", devName(h.name))
	case mine && held:
		if err := h.check(w, d, true); err != nil {
			return 0, err
		}
		if podsW > 0 || !empty(*w) {
			return waitForPods, nil
		}
		return holds, nil
	case mine:
		return stopOriginal, nil
	case h.made || held:
		return 0, errLost
	case d == nil:
		return createDev, nil
	case d.Session() != "":
		return 0, fmt.Errorf("%s is being replaced %s", h.name, describeSession(d.Session()))
	}
	return claimDev, nil
}

// check says whether a session may be renewed.
func (h *holder) check(w, d *kube.Workload, taken bool) error {
	switch {
	case d == nil || d.Session() != h.session:
		return errLost
	case taken && (w == nil || w.ReplacedBy() != h.session):
		return errLost
	case taken && w.Replicas() != 0:
		return fmt.Errorf("%s was started in the cluster by somebody: %w", h.name, errLost)
	}
	return nil
}

func replacedError(w kube.Workload) error {
	return fmt.Errorf("%s runs %s; end that command (Ctrl-C) first. If that laptop is gone, %s returns by itself after about a minute",
		w.Metadata.Name, describeSession(w.ReplacedBy()), w.Metadata.Name)
}

// refuseReplaced protects a workload on a laptop from a deploy, which would start a second version.
func refuseReplaced(k kube.Cluster, repo string) error {
	repos, err := k.Repos()
	if err != nil {
		return err
	}
	all, err := k.Workloads()
	if err != nil {
		return err
	}
	for _, w := range all {
		if w.ReplacedBy() != "" && slices.Contains(repos[repo].Resources, kube.ResourceName(w.Kind, w.Metadata.Name)) {
			return replacedError(w)
		}
	}
	return nil
}
