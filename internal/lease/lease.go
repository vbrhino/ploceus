package lease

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
	HeartbeatKey = "ploceus.dev/heartbeat"
	releasedKey  = "ploceus.dev/released" // on dev-W: the session that has ended, so its W may return

	StopAfter = 45 * time.Second
	killAfter = 55 * time.Second
	StopGrace = 10 * time.Second
	Duration  = 60 * time.Second
	BeatEvery = 10 * time.Second
)

// Overdue says what happens to the local command when the last successful renewal was sent this long ago.
func Overdue(age time.Duration) (stop, kill bool) { return age >= StopAfter, age >= killAfter }

func DevName(name string) string { return "dev-" + name }

// empty means scaled to zero, and the cluster has acted on it.
func empty(w kube.Workload) bool {
	return w.Replicas() == 0 && w.Status.Replicas == 0 && w.Status.ObservedGeneration >= w.Metadata.Generation
}

// NewSession says since when and where, so others can see who holds a workload; the last part makes it unique.
func NewSession(at time.Time, host, unique string) string {
	return at.UTC().Format(time.RFC3339) + " " + strings.Join(strings.Fields(host), "-") + " " + unique
}

func DescribeSession(id string) string {
	if f := strings.Fields(id); len(f) == 3 {
		return fmt.Sprintf("on laptop %s since %s", f[1], f[0])
	}
	return "on a laptop"
}

// Change is one patch; it only succeeds when the workload is still as it was read.
type Change struct {
	kube.Workload
	annotations map[string]any
	replicas    *int
}

func Apply(k kube.Cluster, c Change) error { return k.Annotate(c.Workload, c.annotations, c.replicas) }

// TakeOver stops W for a session.
func TakeOver(w kube.Workload, session string) Change {
	count, a := strconv.Itoa(w.Replicas()), w.Metadata.Annotations
	var stay any
	if a[kube.ReplicasKey] != "" { // asleep: zero is not the count to go back to
		count = a[kube.ReplicasKey]
		if a[kube.QueuedKey] == "" {
			stay = "true"
		}
	}
	return Change{w, map[string]any{kube.ReplacedKey: session, kube.ReplicasKey: count, kube.StayKey: stay, kube.QueuedKey: nil, kube.MessageKey: nil, kube.WakingKey: nil}, new(int)}
}

// LetGo ends the session of a dev-W: nothing of it runs any more and it holds no place in the wake queue.
func LetGo(d kube.Workload) Change {
	a := map[string]any{kube.SessionKey: nil, HeartbeatKey: nil, kube.ReplicasKey: nil, kube.QueuedKey: nil, kube.MessageKey: nil, kube.WakingKey: nil}
	if d.Session() != "" {
		a[releasedKey] = d.Session()
	}
	return Change{d, a, new(int)}
}

// GiveBack returns W to the cluster. The waker starts it, unless the environment sleeps.
func GiveBack(w kube.Workload, now time.Time) Change {
	a := map[string]any{kube.ReplacedKey: nil, kube.StayKey: nil}
	switch {
	case w.Replicas() != 0: // somebody scaled it up already
		a[kube.ReplicasKey] = nil
	case w.Metadata.Annotations[kube.StayKey] == "":
		a[kube.QueuedKey], a[kube.MessageKey] = now.UTC().Format(time.RFC3339), "waits for its turn"
	}
	return Change{w, a, nil}
}

// Sightings remembers since when something looks the way it does, on the waker's own clock.
type Sightings map[string]struct {
	state string
	Since time.Time
}

// planLeases decides what the waker does about sessions. now is a moment after all was read: a heartbeat may have come in
// just before. seen carries over to the next round; a restarted waker starts counting again.
func planLeases(all []kube.Workload, seen Sightings, now time.Time) (changes []Change) {
	before := map[string]time.Time{}
	for key, s := range seen {
		before[key+"\n"+s.state] = s.Since
	}
	clear(seen)
	still := func(w kube.Workload, state string) bool { // unchanged for a whole lease
		since, known := before[w.ID()+"\n"+state]
		if !known {
			since = now
		}
		s := seen[w.ID()]
		s.state, s.Since = state, since
		seen[w.ID()] = s
		return now.Sub(since) >= Duration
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
		if still(d, "session "+d.Session()+" "+d.Metadata.Annotations[HeartbeatKey]) {
			changes = append(changes, LetGo(d))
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
				changes = append(changes, GiveBack(w, now))
			}
		case still(w, "alone "+w.ReplacedBy()): // its laptop may still run, and the lists aren't read at one moment
			if d == nil || d.Session() != "" || empty(*d) {
				changes = append(changes, GiveBack(w, now))
			}
		}
	}
	return changes
}

func Tend(k kube.Cluster, all []kube.Workload, seen Sightings) error {
	var failures []error
	for _, c := range planLeases(all, seen, time.Now()) {
		if err := Apply(k, c); !errors.Is(err, kube.ErrChanged) { // changed: the next round decides again
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

type Move int

const (
	CreateDev Move = iota
	ClaimDev       // an ended session left dev-W behind
	StopOriginal
	WaitForPods
	Holds // nothing of W runs any more
	ClearDev
	DeleteDev
	RestoreOriginal
	Finished
)

var ErrLost = errors.New("no longer in the hands of this command")

// Holder is the laptop's side of one session.
type Holder struct {
	Name, Session string
	Made          bool // dev-W has been ours
	Ending        bool
}

// Next says what the laptop does now, from what it just read: W, dev-W and how many pods of each are left. Repeating it
// is safe after any failure, also when a write arrived but its answer didn't.
func (h *Holder) Next(w, d *kube.Workload, podsW, podsD int) (Move, error) {
	mine := d != nil && d.Session() == h.Session
	held := w != nil && w.ReplacedBy() == h.Session
	h.Made = h.Made || mine
	if h.Ending {
		switch {
		case mine:
			return ClearDev, nil
		case d != nil && d.Session() == "" && d.Metadata.Annotations[releasedKey] == h.Session:
			if podsD > 0 || !empty(*d) {
				return WaitForPods, nil
			}
			return DeleteDev, nil
		case !held || d != nil:
			return Finished, nil // not ours any more
		case podsD > 0:
			return WaitForPods, nil
		}
		return RestoreOriginal, nil
	}
	switch {
	case w == nil:
		return 0, fmt.Errorf("%s is gone: %w", h.Name, ErrLost)
	case w.ReplacedBy() != "" && !held:
		return 0, ReplacedError(*w)
	case d != nil && d.Stands() != h.Name:
		return 0, fmt.Errorf("%s is the name of another workload", DevName(h.Name))
	case mine && held:
		if err := h.Check(w, d, true); err != nil {
			return 0, err
		}
		if podsW > 0 || !empty(*w) {
			return WaitForPods, nil
		}
		return Holds, nil
	case mine:
		return StopOriginal, nil
	case h.Made || held:
		return 0, ErrLost
	case d == nil:
		return CreateDev, nil
	case d.Session() != "":
		return 0, fmt.Errorf("%s is being replaced %s", h.Name, DescribeSession(d.Session()))
	}
	return ClaimDev, nil
}

// Check says whether a session may be renewed.
func (h *Holder) Check(w, d *kube.Workload, taken bool) error {
	switch {
	case d == nil || d.Session() != h.Session:
		return ErrLost
	case taken && (w == nil || w.ReplacedBy() != h.Session):
		return ErrLost
	case taken && w.Replicas() != 0:
		return fmt.Errorf("%s was started in the cluster by somebody: %w", h.Name, ErrLost)
	}
	return nil
}

func ReplacedError(w kube.Workload) error {
	return fmt.Errorf("%s runs %s; end that command (Ctrl-C) first. If that laptop is gone, %s returns by itself after about a minute",
		w.Metadata.Name, DescribeSession(w.ReplacedBy()), w.Metadata.Name)
}

// RefuseReplaced protects a workload on a laptop from a deploy, which would start a second version.
func RefuseReplaced(k kube.Cluster, repo string) error {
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
			return ReplacedError(w)
		}
	}
	return nil
}
