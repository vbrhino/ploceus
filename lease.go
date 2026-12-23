package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A command on a laptop can take the place of a workload W. Two versions must never run at once, and W always comes back.
//
//	W      replicas 0, ploceus.dev/replicas remembers the count, ploceus.dev/replaced-by names the session
//	dev-W  gets W's traffic; ploceus.dev/session names the same session, ploceus.dev/heartbeat rises while the laptop lives
//
// Only one session can create dev-W, and only its owner may stop W. The laptop kills its command when it couldn't renew
// for killAfter. The waker takes dev-W away when the heartbeat stood still for the longer leaseTime, and only then W returns.
const (
	replacedKey  = "ploceus.dev/replaced-by"
	sessionKey   = "ploceus.dev/session"
	heartbeatKey = "ploceus.dev/heartbeat"
	releasedKey  = "ploceus.dev/released"    // on dev-W: the session that has ended, so its W may return
	stayKey      = "ploceus.dev/stay-asleep" // on W: the environment sleeps, so don't start W when it returns
	devLabel     = "ploceus.dev/dev"         // on dev-W and its pods: the name of W

	stopAfter = 45 * time.Second
	killAfter = 55 * time.Second
	stopGrace = 10 * time.Second
	leaseTime = 60 * time.Second
	beatEvery = 10 * time.Second
)

// overdue says what happens to the local command when the last successful renewal was sent this long ago.
func overdue(age time.Duration) (stop, kill bool) { return age >= stopAfter, age >= killAfter }

func devName(name string) string { return "dev-" + name }

func (w workload) replacedBy() string { return w.Metadata.Annotations[replacedKey] }
func (w workload) session() string    { return w.Metadata.Annotations[sessionKey] }
func (w workload) stands() string     { return w.Metadata.Labels[devLabel] } // the workload it stands in for

// standsForOne says whether the workload it stands in for is among these resources.
func (w workload) standsForOne(resources []string) bool {
	return w.stands() != "" && (slices.Contains(resources, resourceName("Deployment", w.stands())) || slices.Contains(resources, resourceName("StatefulSet", w.stands())))
}

// empty means scaled to zero, and the cluster has acted on it.
func (w workload) empty() bool {
	return w.replicas() == 0 && w.Status.Replicas == 0 && w.Status.ObservedGeneration >= w.Metadata.Generation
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
	workload
	annotations map[string]any
	replicas    *int
}

func (k kube) apply(c change) error { return k.annotate(c.workload, c.annotations, c.replicas) }

// takeOver stops W for a session.
func takeOver(w workload, session string) change {
	count, a := strconv.Itoa(w.replicas()), w.Metadata.Annotations
	var stay any
	if a[replicasKey] != "" { // asleep: zero is not the count to go back to
		count = a[replicasKey]
		if a[queuedKey] == "" {
			stay = "true"
		}
	}
	return change{w, map[string]any{replacedKey: session, replicasKey: count, stayKey: stay, queuedKey: nil, messageKey: nil, wakingKey: nil}, new(int)}
}

// letGo ends the session of a dev-W: nothing of it runs any more and it holds no place in the wake queue.
func letGo(d workload) change {
	a := map[string]any{sessionKey: nil, heartbeatKey: nil, replicasKey: nil, queuedKey: nil, messageKey: nil, wakingKey: nil}
	if d.session() != "" {
		a[releasedKey] = d.session()
	}
	return change{d, a, new(int)}
}

// giveBack returns W to the cluster. The waker starts it, unless the environment sleeps.
func giveBack(w workload, now time.Time) change {
	a := map[string]any{replacedKey: nil, stayKey: nil}
	switch {
	case w.replicas() != 0: // somebody scaled it up already
		a[replicasKey] = nil
	case w.Metadata.Annotations[stayKey] == "":
		a[queuedKey], a[messageKey] = now.UTC().Format(time.RFC3339), "waits for its turn"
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
func planLeases(all []workload, seen sightings, now time.Time) (changes []change) {
	before := map[string]time.Time{}
	for key, s := range seen {
		before[key+"\n"+s.state] = s.since
	}
	clear(seen)
	still := func(w workload, state string) bool { // unchanged for a whole lease
		since, known := before[w.id()+"\n"+state]
		if !known {
			since = now
		}
		s := seen[w.id()]
		s.state, s.since = state, since
		seen[w.id()] = s
		return now.Sub(since) >= leaseTime
	}
	stands := map[string]*workload{}
	for i, d := range all {
		if d.stands() == "" {
			continue
		}
		stands[d.Metadata.Namespace+"/"+d.stands()] = &all[i]
		if d.session() == "" && d.replicas() == 0 && d.Metadata.Annotations[replicasKey] == "" {
			continue
		}
		if still(d, "session "+d.session()+" "+d.Metadata.Annotations[heartbeatKey]) {
			changes = append(changes, letGo(d))
		}
	}
	for _, w := range all {
		if w.replacedBy() == "" {
			continue
		}
		d := stands[w.Metadata.Namespace+"/"+w.Metadata.Name]
		switch {
		case d != nil && d.session() == w.replacedBy():
		case d != nil && d.session() == "" && d.Metadata.Annotations[releasedKey] == w.replacedBy():
			if d.empty() {
				changes = append(changes, giveBack(w, now))
			}
		case still(w, "alone "+w.replacedBy()): // its laptop may still run, and the lists aren't read at one moment
			if d == nil || d.session() != "" || d.empty() {
				changes = append(changes, giveBack(w, now))
			}
		}
	}
	return changes
}

func (k kube) tendLeases(all []workload, seen sightings) error {
	var failures []error
	for _, c := range planLeases(all, seen, time.Now()) {
		if err := k.apply(c); !errors.Is(err, errChanged) { // changed: the next round decides again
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
func (h *holder) next(w, d *workload, podsW, podsD int) (move, error) {
	mine := d != nil && d.session() == h.session
	held := w != nil && w.replacedBy() == h.session
	h.made = h.made || mine
	if h.ending {
		switch {
		case mine:
			return clearDev, nil
		case d != nil && d.session() == "" && d.Metadata.Annotations[releasedKey] == h.session:
			if podsD > 0 || !d.empty() {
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
	case w.replacedBy() != "" && !held:
		return 0, replacedError(*w)
	case d != nil && d.stands() != h.name:
		return 0, fmt.Errorf("%s is the name of another workload", devName(h.name))
	case mine && held:
		if err := h.check(w, d, true); err != nil {
			return 0, err
		}
		if podsW > 0 || !w.empty() {
			return waitForPods, nil
		}
		return holds, nil
	case mine:
		return stopOriginal, nil
	case h.made || held:
		return 0, errLost
	case d == nil:
		return createDev, nil
	case d.session() != "":
		return 0, fmt.Errorf("%s is being replaced %s", h.name, describeSession(d.session()))
	}
	return claimDev, nil
}

// check says whether a session may be renewed.
func (h *holder) check(w, d *workload, taken bool) error {
	switch {
	case d == nil || d.session() != h.session:
		return errLost
	case taken && (w == nil || w.replacedBy() != h.session):
		return errLost
	case taken && w.replicas() != 0:
		return fmt.Errorf("%s was started in the cluster by somebody: %w", h.name, errLost)
	}
	return nil
}

func replacedError(w workload) error {
	return fmt.Errorf("%s runs %s; end that command (Ctrl-C) first. If that laptop is gone, %s returns by itself after about a minute",
		w.Metadata.Name, describeSession(w.replacedBy()), w.Metadata.Name)
}

// refuseReplaced protects a workload on a laptop from a deploy, which would start a second version.
func (k kube) refuseReplaced(repo string) error {
	repos, err := k.repos()
	if err != nil {
		return err
	}
	all, err := k.workloads()
	if err != nil {
		return err
	}
	for _, w := range all {
		if w.replacedBy() != "" && slices.Contains(repos[repo].Resources, resourceName(w.Kind, w.Metadata.Name)) {
			return replacedError(w)
		}
	}
	return nil
}
