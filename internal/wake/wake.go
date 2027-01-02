package wake

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/stop"
)

// Waking is a request, not an action. The CLI marks sleeping workloads as queued; one controller in the cluster releases
// them a few at a time, infra first, and only while a node really has room. All state is on the workloads themselves:
//
//	asleep    replicas 0, ploceus.dev/replicas remembers the count
//	queued    asleep + ploceus.dev/wake-requested, with the reason for waiting in ploceus.dev/wake-message
//	starting  released + ploceus.dev/waking, until every replica is ready
//
// A run is a Job that is made suspended and waits in the same line (runs.go): queued while it is suspended, starting
// until its pod is ready, which takes ploceus.dev/waking off.
const (
	InfraOnly = "*infra" // not a valid repo name

	wakeTick     = 2 * time.Second
	stuckAfter   = 10 * time.Minute // a start that takes longer no longer holds a slot
	Timeout      = 15 * time.Minute
	memoryLimit  = 0.85 // of what a node can allocate, measured use plus starts in flight
	cpuLimit     = 0.80
	unknownStart = 512 // MiB, for workloads that don't say what they need
)

type node struct {
	name, host                 string  // host is the value of the hostname label
	memUsed, memTotal          float64 // MiB
	cpuUsed, cpuTotal, pending float64 // cores; MiB promised to starts in flight
	disks, limit               int     // how many more volumes it carries, and at most, when limited
	limited                    bool
}

func (n node) free() float64 {
	if n.cpuTotal > 0 && n.cpuUsed/n.cpuTotal > cpuLimit {
		return 0
	}
	return n.memTotal*memoryLimit - n.memUsed - n.pending
}

// standsForOne says whether the workload it stands in for is among these resources.
func standsForOne(w kube.Workload, resources []string) bool {
	return w.Stands() != "" && (slices.Contains(resources, kube.ResourceName("Deployment", w.Stands())) || slices.Contains(resources, kube.ResourceName("StatefulSet", w.Stands())))
}

// IsReady is isReady for who looks at a host from outside this package.
func IsReady(w kube.Workload) bool { return isReady(w) }

// StuckAfter is how long a start may take before it no longer holds a slot.
const StuckAfter = stuckAfter

// isReady wants a status of the latest change: right after a sleep and a wake it still counts the pods of before.
func isReady(w kube.Workload) bool {
	return w.Replicas() == 0 || w.Status.ObservedGeneration >= w.Metadata.Generation && w.Status.ReadyReplicas >= w.Replicas()
}

// overQuota says whether the quota of its environment refuses its pods and none of those that were made is still
// starting, by a status of the latest change. A StatefulSet says that only in events, which the waker can't read.
func overQuota(w kube.Workload) bool {
	if w.Status.ObservedGeneration < w.Metadata.Generation || w.Status.Replicas > w.Status.ReadyReplicas {
		return false
	}
	for _, c := range w.Status.Conditions {
		if c.Type == "ReplicaFailure" && c.Status == "True" && strings.Contains(c.Message, "exceeded quota") {
			return true
		}
	}
	return false
}

// needsOf returns the infra this workload waits for; nil is all of it. A list from another request doesn't count: an older
// waker leaves it behind, and an older command line or lease.GiveBack queues without one.
func needsOf(w kube.Workload) []string {
	f := strings.Fields(w.Metadata.Annotations[kube.NeedsKey])
	if len(f) == 0 || f[0] != w.Metadata.Annotations[kube.QueuedKey] {
		return nil
	}
	return f[1:]
}

// missing names what a queued service still waits for; infra waits for nothing.
func missing(w kube.Workload, blockers []kube.Workload) (names []string) {
	needed := needsOf(w)
	for _, b := range blockers {
		if !w.Infra() && among(b, needed) {
			names = append(names, b.Metadata.Name)
		}
	}
	return names
}

var quantity = kube.Quantity

type wakePlan struct {
	release  []kube.Workload
	settled  []kube.Workload     // ready, so no longer "starting"
	messages map[string]string   // why a queued workload still waits
	need     float64             // MiB of one pod of the first that waits for room; 0 when nobody does
	first    string              // the workload that need stands for
	waiting  []string            // those that wait for room
	nowhere  []unplaced          // those whose pods have no place even on empty nodes, in the order of the line
	queued   map[string]unplaced // every queued workload that can be started, as it is now
	starting bool                // a start still goes on, and may free memory when it ends
	began    time.Time           // of the oldest of those starts
	blind    bool                // nothing was measured, so nothing new is known of the need for a node
	unread   bool                // runs may wait that aren't in this plan: that nobody needs a node is no certainty
}

// unplaced is what a queued workload asks the nodes for.
type unplaced struct {
	id, uid string
	pod     float64 // MiB of one pod
	count   int
}

// missed says whether this may be a run that waits and wasn't read.
func (p *wakePlan) missed(id string) bool {
	_, read := p.queued[id]
	return p.unread && !read && strings.Contains(id, "/Job/")
}

// starts notes a start that goes on.
func (p *wakePlan) starts(at time.Time) {
	if !p.starting || at.Before(p.began) {
		p.began = at
	}
	p.starting = true
}

// line is what the workloads say about who waits, in what order, and for what.
type line struct {
	queue    map[string][]kube.Workload // namespace -> queued workloads
	order    []string                   // the namespaces, the one that asked first at the front
	blockers map[string][]kube.Workload // infra that is not ready yet
	starting []kube.Workload            // starts that take a slot and memory
}

// place is when the earliest workload of an environment asked, as time and as written. One that is out of the line only
// counts for an environment that has no other.
type place struct {
	out     bool
	at      time.Time
	written string
}

func (a place) compare(b place) int {
	return cmp.Or(a.at.Compare(b.at), strings.Compare(a.written, b.written))
}

// readLine sorts the workloads into the line, and notes in p what is ready and what still starts. inLine says whether a
// queued workload has a place in it.
func readLine(all []kube.Workload, p *wakePlan, now time.Time, inLine func(kube.Workload) bool) line {
	l := line{queue: map[string][]kube.Workload{}, blockers: map[string][]kube.Workload{}}
	first := map[string]place{}
	for _, w := range all {
		ns := w.Metadata.Namespace
		switch {
		case w.Waking() && isReady(w):
			p.settled = append(p.settled, w)
		case w.Waking():
			started, _ := time.Parse(time.RFC3339, w.Metadata.Annotations[kube.WakingKey])
			// What only waits for the quota starts nothing, and would keep a slot from every other environment.
			// A time far ahead would keep one until then; a little ahead is a difference between clocks.
			if now.Sub(started).Abs() < stuckAfter && !overQuota(w) {
				p.starts(started)
				l.starting = append(l.starting, w)
			}
			if w.Infra() {
				l.blockers[ns] = append(l.blockers[ns], w)
			}
		case w.Queued():
			l.queue[ns] = append(l.queue[ns], w)
			mine := place{!inLine(w), asked(w, now), w.Metadata.Annotations[kube.QueuedKey]}
			if old, known := first[ns]; !known || old.out && !mine.out || old.out == mine.out && mine.compare(old) < 0 {
				first[ns] = mine
			}
			if w.Infra() {
				l.blockers[ns] = append(l.blockers[ns], w)
			}
		}
	}
	l.order = slices.Sorted(maps.Keys(l.queue))
	slices.SortStableFunc(l.order, func(a, b string) int { return first[a].compare(first[b]) })
	return l
}

// planWake decides what may start now. Environments are served in the order they asked; without measurements only one
// workload starts at a time. The first in line that waits for room is overtaken in turns.
func planWake(all []kube.Workload, nodes []node, slots int, now time.Time) wakePlan {
	p := wakePlan{messages: map[string]string{}, queued: map[string]unplaced{}}
	if len(nodes) == 0 {
		slots = 1
	}
	nodes = slices.Clone(nodes)
	// Without a node that takes anything, everybody waits for room: what fits nowhere can't be told.
	var empty []node
	if len(nodes) > 0 && nodes[0].name != noNode {
		empty = emptied(nodes)
	}
	l := readLine(all, &p, now, func(w kube.Workload) bool {
		return countable(w) && (empty == nil || fits(empty, podMemory(w), pods(w), volumes{}))
	})
	for _, w := range l.starting {
		slots--
		reserve(nodes, podMemory(w), pods(w), disksOf(w))
	}
	// With nothing queued there is no reason to ask for a node at all, measured or not.
	p.blind = len(nodes) == 0 && len(l.order) > 0
	kept := false // it is the turn of the first that waits for room, so nobody overtakes it
	var first kube.Workload
	ahead := 0 // environments before this one that are in the line
	for _, ns := range l.order {
		waiting := l.queue[ns]
		slices.SortStableFunc(waiting, startOrder)
		inLine := false
		for _, w := range waiting {
			// It would be released in vain every round, and keep its place, a slot and memory from the others.
			if !countable(w) {
				p.messages[w.ID()] = w.Metadata.Name + " can't start: its annotation " + kube.ReplicasKey + " is no number of pods"
				continue
			}
			size, count, disks := podMemory(w), pods(w), disksOf(w)
			// What never gets its disks goes by memory: Kubernetes says why only of a pod that was made.
			counted := disks
			if len(nodes) > 0 && !everCarried(nodes, size, count, disks) {
				counted = volumes{}
			}
			asks := unplaced{w.ID(), w.Metadata.UID, size, count}
			p.queued[asks.id] = asks
			if missing := missing(w, l.blockers[ns]); len(missing) > 0 {
				p.messages[w.ID()], inLine = "waits for "+strings.Join(missing, ", "), true
				continue
			}
			if stopping(w, now) {
				p.messages[w.ID()], inLine = "waits until its old pods have stopped", true
				continue
			}
			if empty != nil && !fits(empty, size, count, volumes{}) {
				p.messages[w.ID()] = fitsNowhere(w, empty, size, count)
				p.nowhere = append(p.nowhere, asks)
				continue
			}
			inLine = true
			switch {
			case len(nodes) > 0 && !fits(nodes, size, count, counted):
				p.messages[w.ID()] = noRoom(w, nodes, size, count, counted)
				if len(p.waiting) == 0 {
					p.need, p.first, first = size, w.ID(), w
					kept = now.Sub(asked(w, now))%(openTurn+keptTurn) >= openTurn
				}
				p.waiting = append(p.waiting, w.ID())
			case kept && first.Metadata.Namespace == ns:
				p.messages[w.ID()] = first.Metadata.Name + " goes first"
			case kept:
				p.messages[w.ID()] = "another environment has waited longer and goes first"
			case slots <= 0 && ahead > 0:
				p.messages[w.ID()] = fmt.Sprintf("in line behind %d other environments", ahead)
			case slots <= 0:
				p.messages[w.ID()] = "waits until other workloads have started"
			default:
				slots--
				reserve(nodes, size, count, disks)
				p.release = append(p.release, w)
				p.starts(now)
			}
		}
		if inLine {
			ahead++
		}
	}
	return p
}

// noRoom is the message of a workload whose pods have no place on these nodes now.
func noRoom(w kube.Workload, nodes []node, size float64, count int, disks volumes) string {
	if disks.any() && fits(nodes, size, count, volumes{}) {
		return noDisks(w, nodes, size, count, disks)
	}
	n := roomiest(nodes)
	emptiest := fmt.Sprintf("the emptiest node (%s) is at %.0f%% memory and %.0f%% CPU", n.name, 100*(n.memUsed+n.pending)/n.memTotal, 100*n.cpuUsed/n.cpuTotal)
	needs := fmt.Sprintf("%.0f MiB", size)
	if count > 1 {
		if some := places(nodes, size); some > 0 {
			return fmt.Sprintf("the nodes have room for %.0f of the %d pods of %s (%s each), %s", some, count, w.Metadata.Name, needs, emptiest)
		}
		needs = fmt.Sprintf("%d pods of %s", count, needs)
	}
	return fmt.Sprintf("no node has room: %s needs %s, %s", w.Metadata.Name, needs, emptiest)
}

// fitsNowhere is the message of a workload whose pods have no place on these empty nodes.
func fitsNowhere(w kube.Workload, empty []node, size float64, count int) string {
	if most := roomiest(empty).free(); size > most {
		return fmt.Sprintf("%s needs %.0f MiB in one pod, more than any node can give (%.0f MiB); use less memory or a larger node", w.Metadata.Name, size, most)
	}
	return fmt.Sprintf("%s needs %d pods of %.0f MiB; the nodes have place for %.0f, even when empty; use less memory, fewer replicas or a larger node",
		w.Metadata.Name, count, size, places(empty, size))
}

// startOrder is the order in which what is queued in one environment starts: infra, workloads, then runs by the time they
// asked.
func startOrder(a, b kube.Workload) int {
	rank := func(w kube.Workload) int {
		switch {
		case w.Infra():
			return 0
		case w.Kind == "Job":
			return 2
		}
		return 1
	}
	by := cmp.Compare(rank(a), rank(b))
	if by == 0 && a.Kind == "Job" {
		by = strings.Compare(a.Metadata.Annotations[kube.QueuedKey], b.Metadata.Annotations[kube.QueuedKey])
	}
	return cmp.Or(by, strings.Compare(a.Metadata.Name, b.Metadata.Name))
}

// stopping says whether pods of before the sleep are still there. A StatefulSet counts those as ready, so after a start
// its infra would seem to run. One that doesn't stop, on a node that is gone, holds nothing back for long.
func stopping(w kube.Workload, now time.Time) bool {
	queued, _ := time.Parse(time.RFC3339, w.Metadata.Annotations[kube.QueuedKey])
	return w.Replicas() == 0 && !lease.Empty(w) && now.Sub(queued).Abs() < stuckAfter
}

// readNodes returns measured use per schedulable node, or nothing when the cluster has no metrics or answers something
// else, and the hostname of every node, whatever its state.
func readNodes(k kube.Cluster) ([]node, []string, error) {
	var l struct {
		Items []struct {
			Metadata struct {
				Name   string
				Labels map[string]string
			}
			Spec   struct{ Unschedulable bool }
			Status struct {
				Allocatable map[string]string
				Conditions  []struct{ Type, Status string }
			}
		}
	}
	if err := k.Get(&l, "nodes"); err != nil {
		return nil, nil, err
	}
	hosts, host := []string{}, map[string]string{}
	for _, i := range l.Items {
		host[i.Metadata.Name] = cmp.Or(i.Metadata.Labels[hostLabel], i.Metadata.Name)
		hosts = append(hosts, host[i.Metadata.Name])
	}
	slices.Sort(hosts)
	raw, err := k.Run(nil, "get", "--raw", "/apis/metrics.k8s.io/v1beta1/nodes")
	if err != nil {
		return nil, hosts, nil //nolint:nilerr // a cluster without metrics is fine: then one workload starts at a time
	}
	var m struct {
		Items []struct {
			Metadata struct{ Name string }
			Usage    map[string]string
		}
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, hosts, nil //nolint:nilerr // metrics that answer something unreadable are no metrics: then one workload starts at a time
	}
	usage := map[string]map[string]string{}
	for _, i := range m.Items {
		usage[i.Metadata.Name] = i.Usage
	}
	var found []node
	for _, i := range l.Items {
		u, measured := usage[i.Metadata.Name]
		healthy := measured && !i.Spec.Unschedulable
		for _, c := range i.Status.Conditions {
			healthy = healthy && (c.Type == "Ready") == (c.Status == "True")
		}
		if healthy {
			found = append(found, node{name: i.Metadata.Name, host: host[i.Metadata.Name], memUsed: quantity(u["memory"]) / (1 << 20), memTotal: quantity(i.Status.Allocatable["memory"]) / (1 << 20),
				cpuUsed: quantity(u["cpu"]), cpuTotal: quantity(i.Status.Allocatable["cpu"])})
		}
	}
	if len(found) == 0 && len(m.Items) > 0 { // measured, but every node is cordoned or under pressure
		return []node{{name: noNode, memTotal: 1, memUsed: 1, cpuTotal: 1, cpuUsed: 1}}, hosts, nil
	}
	return found, hosts, nil
}

// Round releases what may start now. With room it also tends the request for another node; nil asks for none. A latest,
// when one is given, gets what the two reads found before the round changes either list; a failed read hands over nothing.
func Round(k kube.Cluster, slots int, now time.Time, seen lease.Sightings, room *NodeRequest, latest ...*Latest) error {
	envs, err := k.Environments()
	if err != nil {
		return err
	}
	managed := map[string]bool{}
	for _, n := range envs {
		managed[n.Metadata.Name] = n.Metadata.DeletionTimestamp == nil
	}
	var l struct{ Items []kube.Workload }
	if err := k.Get(&l, "deployments,statefulsets", "-A"); err != nil {
		return err
	}
	if len(latest) > 0 && latest[0] != nil {
		names := make(map[string]bool, len(envs))
		for _, n := range envs {
			names[n.Metadata.Name] = true
		}
		works := make([]kube.Workload, 0, len(l.Items))
		for _, w := range l.Items {
			if names[w.Metadata.Namespace] {
				works = append(works, w)
			}
		}
		latest[0].Put(Snapshot{At: now, Environments: slices.Clone(envs), Workloads: works})
	}
	placeholder := findPlaceholder(l.Items) // now: the next line drops it from the list
	all := slices.DeleteFunc(l.Items, func(w kube.Workload) bool { return !managed[w.Metadata.Namespace] })
	leases := lease.Tend(k, all, seen)
	all = slices.DeleteFunc(all, func(w kube.Workload) bool { return !w.Queued() && !w.Waking() })
	runs, unread := readRuns(k, managed, now) // without them the workloads still wake
	all = append(all, runs...)
	failed := errors.Join(leases, unread)
	if len(all) == 0 && unread == nil {
		return errors.Join(failed, dropChanged(room.tend(k, placeholder, wakePlan{}, now, nil, nil)))
	}
	nodes, hosts, err := readNodes(k)
	if err != nil {
		return errors.Join(failed, err)
	}
	var unlimited error
	if len(nodes) > 0 && slices.ContainsFunc(all, bringsDisks) {
		unlimited = readDisks(k, nodes) // without them the queue goes by memory alone
	}
	p := planWake(all, nodes, slots, now)
	p.unread = unread != nil
	// Before the starts: the pod of the request can have landed on a node that joined, where it has to make way for them.
	asked := room.tend(k, placeholder, p, now, hosts, nodes)
	if errors.Is(asked, kube.ErrChanged) {
		p.release = nil // decide again before anything starts
	}
	failures := []error{leases, unread, asked, room.unsaid(unlimited)}
	for _, w := range p.settled {
		done := map[string]any{kube.WakingKey: nil}
		if w.Kind != "Job" { // no times are kept of a run
			done[kube.WakesKey] = started(w, now)
		}
		failures = append(failures, k.Annotate(w, done, nil))
	}
	for _, w := range p.release {
		failures = append(failures, release(k, os.Stdout, w, now))
	}
	for _, w := range all {
		if m := p.messages[w.ID()]; m != "" && m != w.Metadata.Annotations[kube.MessageKey] {
			failures = append(failures, k.Annotate(w, map[string]any{kube.MessageKey: m}, nil))
		}
	}
	return dropChanged(failures...)
}

// dropChanged joins what went wrong. A change in the meantime is nothing to report: the next round is soon.
func dropChanged(failures ...error) error {
	return errors.Join(slices.DeleteFunc(failures, func(err error) bool { return errors.Is(err, kube.ErrChanged) })...)
}

// release starts a queued workload and logs what became of it.
func release(k kube.Cluster, log io.Writer, w kube.Workload, now time.Time) error {
	count, err := strconv.Atoi(w.Metadata.Annotations[kube.ReplicasKey])
	if err != nil {
		return fmt.Errorf("%s: %w", w.ID(), err)
	}
	at := now.UTC().Format(time.RFC3339)
	if w.Kind == "Job" { // only let go: what a run asks for is what its Job says
		err = k.Patch(w, "merge", map[string]any{
			"metadata": map[string]any{"annotations": map[string]any{kube.WakingKey: at, kube.MessageKey: nil}, "resourceVersion": w.Metadata.ResourceVersion},
			"spec":     map[string]any{"suspend": false},
		})
	} else {
		err = startWorkload(k, w, map[string]any{kube.ReplicasKey: nil, kube.QueuedKey: nil, kube.MessageKey: nil, kube.NeedsKey: nil, kube.WakingKey: at, kube.WakesKey: released(w, now)}, count)
	}
	switch {
	case errors.Is(err, kube.ErrChanged):
		fmt.Fprintf(log, "%s %s not started: it changed in the meantime, the waker decides again\n", at, w.ID())
	case err != nil:
		return fmt.Errorf("%s: %w", w.ID(), err)
	default:
		fmt.Fprintf(log, "%s start %s\n", at, w.ID())
	}
	return err
}

func Run(latest *Latest) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	k.Limit = kube.RunLimit
	slots, err := strconv.Atoi(config.Env("PLOCEUS_WAKE_SLOTS", "4"))
	if err != nil || slots < 1 {
		return errors.New("PLOCEUS_WAKE_SLOTS must be a positive number")
	}
	most, err := maxNodes()
	if err != nil {
		return err
	}
	room := &NodeRequest{Max: most} // with 0 it only takes back what an earlier setting left
	go keepMeasuring(k)
	seen := lease.Sightings{}
	for {
		if err := Round(k, slots, time.Now(), seen, room, latest); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		time.Sleep(wakeTick)
	}
}

// Unsettled says whether Request or Await has anything to do for this workload.
func Unsettled(w kube.Workload) bool {
	return w.Asleep() || w.Waking() || w.Metadata.Annotations[kube.StayKey] != ""
}

// Request queues the sleeping workloads of one repo and the infra it needs, or of the whole environment.
func Request(k kube.Cluster, repo string) (int, error) {
	use, err := ReadInfraUse(k) // when that fails, the whole environment can still wake: every service then waits for all infra
	if repo != "" && repo != InfraOnly {
		if err != nil {
			return 0, err
		}
		if _, ok := use.repos[repo]; !ok {
			return 0, fmt.Errorf("%q is not deployed in %s", repo, k.NS)
		}
	}
	at := sync.OnceValue(func() string { // asked only when something sleeps
		return k.TimeOrLocal().UTC().Format(time.RFC3339) // the waker counts from here, and it runs in the cluster
	})
	return kube.UntilSettled(func() (int, error) { return queue(k, repo, use, at) })
}

func queue(k kube.Cluster, repo string, use InfraUse, at func() string) (int, error) {
	all, err := k.Workloads()
	if err != nil {
		return 0, err
	}
	// Infra first, and no service when that fails: the waker may look halfway, and must not see a service without its infra.
	slices.SortStableFunc(all, func(a, b kube.Workload) int {
		switch {
		case a.Infra() == b.Infra():
			return 0
		case a.Infra():
			return -1
		}
		return 1
	})
	live := infraNames(all)
	count, infraFailed := 0, false
	var failures []error
	for _, w := range all {
		if infraFailed && !w.Infra() {
			break
		}
		if repo != "" && !w.Infra() && !partOf(w, use.repos[repo].Resources) {
			continue
		}
		if w.Metadata.Annotations[kube.StayKey] != "" {
			if err := k.Annotate(w, map[string]any{kube.StayKey: nil}, nil); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if !w.Asleep() || w.Queued() {
			continue
		}
		request := map[string]any{kube.QueuedKey: at(), kube.MessageKey: "waits for its turn", kube.NeedsKey: nil}
		if needed := use.ofService(w, live); needed != nil && !w.Infra() {
			request[kube.NeedsKey] = strings.Join(append([]string{at()}, needed...), " ")
		}
		if err := k.Annotate(w, request, nil); err != nil {
			failures = append(failures, err)
			infraFailed = infraFailed || w.Infra()
			continue
		}
		count++
	}
	return count, errors.Join(failures...)
}

// Queue is "ploceus wake" without the wait: somebody is here, so idle time starts again, then what sleeps is queued.
func Queue(out io.Writer, k kube.Cluster, repo string) error {
	if err := k.Touch(); err != nil {
		return err
	}
	n, err := Request(k, repo)
	fmt.Fprintf(out, "wake %s: %d workloads queued\n", k.NS, n)
	return err
}

// Use records that somebody is here. A closed environment takes no record of that, and can still be reached.
func Use(k kube.Cluster) error {
	if err := k.Touch(); !kube.RefusedAsClosed(err) {
		return err
	}
	return nil
}

// All wakes everything that sleeps in the environment and waits for it.
func All(k kube.Cluster, out io.Writer) error {
	if err := Use(k); err != nil { // before anything is started there
		return err
	}
	n, err := Request(k, "")
	if err != nil || n == 0 {
		return err
	}
	fmt.Fprintf(out, "waking %s first\n", k.NS)
	return Await(k, out, Everything)
}

// Await reports progress until nothing is queued or starting among the workloads that pick returns.
func Await(k kube.Cluster, out io.Writer, pick func([]kube.Workload) []kube.Workload) error {
	said, begun := "", time.Now()
	var seen spells
	for {
		if stop.Asked() {
			return stop.ErrStopped
		}
		all, err := k.Workloads()
		if err != nil {
			return err
		}
		var starting, reasons []string
		queued := map[string][]string{} // reason -> who waits for it
		picked := pick(all)
		seen.see(picked, time.Since(begun))
		for _, w := range picked {
			switch {
			case w.Queued():
				reason := w.Metadata.Annotations[kube.MessageKey]
				if queued[reason] == nil {
					reasons = append(reasons, reason)
				}
				queued[reason] = append(queued[reason], w.Metadata.Name)
			case w.Waking() && !isReady(w):
				starting = append(starting, w.Metadata.Name)
			}
		}
		if len(starting)+len(reasons) == 0 {
			seen.print(out, time.Since(begun))
			return nil
		}
		line := ""
		if len(starting) > 0 {
			line = "starting " + strings.Join(starting, ", ") + "  "
		}
		if len(reasons) > 0 {
			groups := make([]string, len(reasons))
			for i, reason := range reasons {
				groups[i] = fmt.Sprintf("%s (%s)", strings.Join(queued[reason], ", "), reason)
			}
			line += "queued " + strings.Join(groups, ", ")
		}
		if line != said {
			fmt.Fprintln(out, strings.TrimSpace(line))
			said = line
		}
		if time.Since(begun) > Timeout {
			return fmt.Errorf("not awake after %s: %s", Timeout, strings.TrimSpace(line))
		}
		time.Sleep(time.Second)
	}
}
