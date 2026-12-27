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

// memory is what a start of all replicas is expected to take, in MiB.
func memory(w kube.Workload) float64 {
	total := 0.0
	for _, c := range w.Spec.Template.Spec.Containers {
		total += expected(w, c)
	}
	count := w.Replicas()
	if n, err := strconv.Atoi(w.Metadata.Annotations[kube.ReplicasKey]); err == nil {
		count = n
	}
	return total * float64(count)
}

var quantity = kube.Quantity

type wakePlan struct {
	release  []kube.Workload
	settled  []kube.Workload   // ready, so no longer "starting"
	messages map[string]string // why a queued workload still waits
	full     string            // the message of those that wait for room
	need     float64           // MiB that the first of them needs; 0 when nobody waits for room
	starting bool              // a start still goes on, and may free memory when it ends
	blind    bool              // nothing was measured, so nobody knows whether a node has room
}

// planWake decides what may start now. Environments are served in the order they asked; without measurements only one
// workload starts at a time.
func planWake(all []kube.Workload, nodes []node, slots int, now time.Time) wakePlan {
	p := wakePlan{messages: map[string]string{}}
	if len(nodes) == 0 {
		slots = 1
	}
	nodes = slices.Clone(nodes)
	roomiest := func() *node {
		var best *node
		for i := range nodes {
			if best == nil || nodes[i].free() > best.free() {
				best = &nodes[i]
			}
		}
		return best
	}
	reserve := func(w kube.Workload) {
		if n := roomiest(); n != nil {
			n.pending += memory(w)
		}
	}
	queue := map[string][]kube.Workload{} // namespace -> queued workloads
	since := map[string]string{}
	blockers := map[string][]kube.Workload{} // infra that is not ready yet
	for _, w := range all {
		ns := w.Metadata.Namespace
		switch {
		case w.Waking() && isReady(w):
			p.settled = append(p.settled, w)
		case w.Waking():
			started, _ := time.Parse(time.RFC3339, w.Metadata.Annotations[kube.WakingKey])
			// What only waits for the quota starts nothing, and would keep a slot from every other environment.
			if now.Sub(started) < stuckAfter && !overQuota(w) {
				p.starting = true
				slots--
				reserve(w)
			}
			if w.Infra() {
				blockers[ns] = append(blockers[ns], w)
			}
		case w.Queued():
			queue[ns] = append(queue[ns], w)
			if at := w.Metadata.Annotations[kube.QueuedKey]; since[ns] == "" || at < since[ns] {
				since[ns] = at
			}
			if w.Infra() {
				blockers[ns] = append(blockers[ns], w)
			}
		}
	}
	// With nothing queued there is no reason to ask for a node at all, measured or not.
	p.blind = len(nodes) == 0 && len(queue) > 0
	order := slices.Sorted(maps.Keys(queue))
	slices.SortStableFunc(order, func(a, b string) int { return strings.Compare(since[a], since[b]) })
	// Once the first in line has to wait for room (p.full), nobody overtakes.
	for position, ns := range order {
		waiting := queue[ns]
		slices.SortStableFunc(waiting, infraFirst)
		for _, w := range waiting {
			if missing := missing(w, blockers[ns]); len(missing) > 0 {
				p.messages[w.ID()] = "waits for " + strings.Join(missing, ", ")
				continue
			}
			if stopping(w, now) {
				p.messages[w.ID()] = "waits until its old pods have stopped"
				continue
			}
			if n := roomiest(); p.full == "" && n != nil && n.free() < max(memory(w), 1) {
				p.need = max(memory(w), 1)
				p.full = fmt.Sprintf("no node has room: %s needs %.0f MiB, the emptiest node (%s) is at %.0f%% memory and %.0f%% CPU",
					w.Metadata.Name, memory(w), n.name, 100*(n.memUsed+n.pending)/n.memTotal, 100*n.cpuUsed/n.cpuTotal)
			}
			switch {
			case p.full != "":
				p.messages[w.ID()] = p.full
			case slots <= 0 && position > 0:
				p.messages[w.ID()] = fmt.Sprintf("in line behind %d other environments", position)
			case slots <= 0:
				p.messages[w.ID()] = "waits until other workloads have started"
			default:
				slots--
				reserve(w)
				p.release = append(p.release, w)
				p.starting = true
			}
		}
	}
	return p
}

// infraFirst is the order in which the queued workloads of one environment start.
func infraFirst(a, b kube.Workload) int {
	if a.Infra() != b.Infra() {
		if a.Infra() {
			return -1
		}
		return 1
	}
	return strings.Compare(a.Metadata.Name, b.Metadata.Name)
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
		return []node{{name: "none available", memTotal: 1, memUsed: 1, cpuTotal: 1, cpuUsed: 1}}, hosts, nil
	}
	return found, hosts, nil
}

// Round releases what may start now. With room it also tends the request for another node; nil asks for none.
func Round(k kube.Cluster, slots int, now time.Time, seen lease.Sightings, room *NodeRequest) error {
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
	placeholder := findPlaceholder(l.Items) // now: the next line drops it from the list
	all := slices.DeleteFunc(l.Items, func(w kube.Workload) bool { return !managed[w.Metadata.Namespace] })
	leases := lease.Tend(k, all, seen)
	all = slices.DeleteFunc(all, func(w kube.Workload) bool { return !w.Queued() && !w.Waking() })
	if len(all) == 0 {
		return errors.Join(leases, dropChanged(room.tend(k, placeholder, wakePlan{}, now, nil, nil)))
	}
	nodes, hosts, err := readNodes(k)
	if err != nil {
		return errors.Join(leases, err)
	}
	p := planWake(all, nodes, slots, now)
	// Before the starts: a request that stands holds the room they need.
	asked := room.tend(k, placeholder, p, now, hosts, nodes)
	if errors.Is(asked, kube.ErrChanged) {
		p.release = nil // decide again before anything starts
	}
	failures := []error{leases, asked}
	for _, w := range p.settled {
		failures = append(failures, k.Annotate(w, map[string]any{kube.WakingKey: nil, kube.WakesKey: started(w, now)}, nil))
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
	err = startWorkload(k, w, map[string]any{kube.ReplicasKey: nil, kube.QueuedKey: nil, kube.MessageKey: nil, kube.NeedsKey: nil, kube.WakingKey: at, kube.WakesKey: released(w, now)}, count)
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

func Run() error {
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
		if err := Round(k, slots, time.Now(), seen, room); err != nil {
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
