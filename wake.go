package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Waking is a request, not an action. The CLI marks sleeping workloads as queued; one controller in the cluster releases
// them a few at a time, infra first, and only while a node really has room. All state is on the workloads themselves:
//
//	asleep    replicas 0, ploceus.dev/replicas remembers the count
//	queued    asleep + ploceus.dev/wake-requested, with the reason for waiting in ploceus.dev/wake-message
//	starting  released + ploceus.dev/waking, until every replica is ready
const (
	queuedKey  = "ploceus.dev/wake-requested"
	wakingKey  = "ploceus.dev/waking"
	messageKey = "ploceus.dev/wake-message"
	needsKey   = "ploceus.dev/wake-needs" // the value of wake-requested it belongs to, then the infra to wait for

	infraOnly = "*infra" // not a valid repo name

	wakeTick     = 2 * time.Second
	stuckAfter   = 10 * time.Minute // a start that takes longer no longer holds a slot
	wakeTimeout  = 15 * time.Minute
	memoryLimit  = 0.85 // of what a node can allocate, measured use plus starts in flight
	cpuLimit     = 0.80
	unknownStart = 512 // MiB, for workloads that don't say what they need
)

type node struct {
	name                       string
	memUsed, memTotal          float64 // MiB
	cpuUsed, cpuTotal, pending float64 // cores; MiB promised to starts in flight
}

func (n node) free() float64 {
	if n.cpuTotal > 0 && n.cpuUsed/n.cpuTotal > cpuLimit {
		return 0
	}
	return n.memTotal*memoryLimit - n.memUsed - n.pending
}

func (w workload) id() string { return w.Metadata.Namespace + "/" + w.Kind + "/" + w.Metadata.Name }
func (w workload) infra() bool {
	return w.Metadata.Annotations["meta.helm.sh/release-name"] == infraRelease
}
func (w workload) queued() bool { return w.Metadata.Annotations[queuedKey] != "" && w.asleep() }
func (w workload) waking() bool { return w.Metadata.Annotations[wakingKey] != "" }
func (w workload) asleep() bool {
	return w.Metadata.Annotations[replicasKey] != "" && w.replacedBy() == ""
}
func isReady(w workload) bool { return w.replicas() == 0 || w.Status.ReadyReplicas >= w.replicas() }

// needsOf returns the infra this workload waits for; nil is all of it. A list from another request doesn't count: an older
// waker leaves it behind, and an older command line or giveBack queues without one.
func needsOf(w workload) []string {
	f := strings.Fields(w.Metadata.Annotations[needsKey])
	if len(f) == 0 || f[0] != w.Metadata.Annotations[queuedKey] {
		return nil
	}
	return f[1:]
}

// missing names what a queued service still waits for; infra waits for nothing.
func missing(w workload, blockers []workload) (names []string) {
	needed := needsOf(w)
	for _, b := range blockers {
		if !w.infra() && among(b, needed) {
			names = append(names, b.Metadata.Name)
		}
	}
	return names
}

// memory is what a start of all replicas is expected to take, in MiB.
func memory(w workload) float64 {
	total := 0.0
	for _, c := range w.Spec.Template.Spec.Containers {
		total += expected(w, c)
	}
	count := w.replicas()
	if n, err := strconv.Atoi(w.Metadata.Annotations[replicasKey]); err == nil {
		count = n
	}
	return total * float64(count)
}

// quantity reads a Kubernetes quantity such as 512Mi, 2Gi, 250m or 1500000n.
func quantity(s string) float64 {
	units := []struct {
		suffix string
		factor float64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}}
	for _, u := range units {
		if v, ok := strings.CutSuffix(s, u.suffix); ok {
			n, _ := strconv.ParseFloat(v, 64)
			return n * u.factor
		}
	}
	n, _ := strconv.ParseFloat(s, 64)
	return n
}

type wakePlan struct {
	release  []workload
	settled  []workload        // ready, so no longer "starting"
	messages map[string]string // why a queued workload still waits
}

// planWake decides what may start now. Environments are served in the order they asked; without measurements only one
// workload starts at a time.
func planWake(all []workload, nodes []node, slots int, now time.Time) wakePlan {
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
	reserve := func(w workload) {
		if n := roomiest(); n != nil {
			n.pending += memory(w)
		}
	}
	queue := map[string][]workload{} // namespace -> queued workloads
	since := map[string]string{}
	blockers := map[string][]workload{} // infra that is not ready yet
	for _, w := range all {
		ns := w.Metadata.Namespace
		switch {
		case w.waking() && isReady(w):
			p.settled = append(p.settled, w)
		case w.waking():
			started, _ := time.Parse(time.RFC3339, w.Metadata.Annotations[wakingKey])
			if now.Sub(started) < stuckAfter {
				slots--
				reserve(w)
			}
			if w.infra() {
				blockers[ns] = append(blockers[ns], w)
			}
		case w.queued():
			queue[ns] = append(queue[ns], w)
			if at := w.Metadata.Annotations[queuedKey]; since[ns] == "" || at < since[ns] {
				since[ns] = at
			}
			if w.infra() {
				blockers[ns] = append(blockers[ns], w)
			}
		}
	}
	order := slices.Sorted(maps.Keys(queue))
	slices.SortStableFunc(order, func(a, b string) int { return strings.Compare(since[a], since[b]) })
	full := "" // once the first in line has to wait for room, nobody overtakes
	for position, ns := range order {
		waiting := queue[ns]
		slices.SortStableFunc(waiting, func(a, b workload) int {
			if a.infra() != b.infra() {
				if a.infra() {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Metadata.Name, b.Metadata.Name)
		})
		for _, w := range waiting {
			if missing := missing(w, blockers[ns]); len(missing) > 0 {
				p.messages[w.id()] = "waits for " + strings.Join(missing, ", ")
				continue
			}
			if n := roomiest(); full == "" && n != nil && n.free() < max(memory(w), 1) {
				full = fmt.Sprintf("no node has room: %s needs %.0f MiB, the emptiest node (%s) is at %.0f%% memory and %.0f%% CPU",
					w.Metadata.Name, memory(w), n.name, 100*(n.memUsed+n.pending)/n.memTotal, 100*n.cpuUsed/n.cpuTotal)
			}
			switch {
			case full != "":
				p.messages[w.id()] = full
			case slots <= 0 && position > 0:
				p.messages[w.id()] = fmt.Sprintf("in line behind %d other environments", position)
			case slots <= 0:
				p.messages[w.id()] = "waits until other workloads have started"
			default:
				slots--
				reserve(w)
				p.release = append(p.release, w)
			}
		}
	}
	return p
}

// errChanged means somebody else changed the workload since it was read: read again and decide again.
var errChanged = errors.New("changed in the meantime")

// untilSettled repeats an idempotent pass over the workloads as long as some of them changed under its hands.
func untilSettled(pass func() (int, error)) (int, error) {
	total := 0
	for attempt := 1; ; attempt++ {
		n, err := pass()
		total += n
		if !errors.Is(err, errChanged) || attempt == 10 {
			return total, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (k kube) annotate(w workload, annotations map[string]any, replicas *int) error {
	change := map[string]any{"metadata": map[string]any{"annotations": annotations, "resourceVersion": w.Metadata.ResourceVersion}}
	if replicas != nil {
		change["spec"] = map[string]any{"replicas": *replicas}
	}
	return k.patch(w, "merge", change)
}

func (k kube) patch(w workload, how string, change map[string]any) error {
	raw, err := json.Marshal(change)
	if err != nil {
		return err
	}
	_, err = k.in(w.Metadata.Namespace).run(nil, "patch", w.Kind, w.Metadata.Name, "--type="+how, "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "Conflict") {
		return errChanged
	}
	return err
}

// readNodes returns measured use per schedulable node, or nothing when the cluster has no metrics.
func readNodes(k kube) ([]node, error) {
	var l struct {
		Items []struct {
			Metadata struct{ Name string }
			Spec     struct{ Unschedulable bool }
			Status   struct {
				Allocatable map[string]string
				Conditions  []struct{ Type, Status string }
			}
		}
	}
	if err := k.get(&l, "nodes"); err != nil {
		return nil, err
	}
	raw, err := k.run(nil, "get", "--raw", "/apis/metrics.k8s.io/v1beta1/nodes")
	if err != nil {
		return nil, nil //nolint:nilerr // a cluster without metrics is fine: then one workload starts at a time
	}
	var m struct {
		Items []struct {
			Metadata struct{ Name string }
			Usage    map[string]string
		}
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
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
			found = append(found, node{name: i.Metadata.Name, memUsed: quantity(u["memory"]) / (1 << 20), memTotal: quantity(i.Status.Allocatable["memory"]) / (1 << 20),
				cpuUsed: quantity(u["cpu"]), cpuTotal: quantity(i.Status.Allocatable["cpu"])})
		}
	}
	if len(found) == 0 && len(m.Items) > 0 { // measured, but every node is cordoned or under pressure
		return []node{{name: "none available", memTotal: 1, memUsed: 1, cpuTotal: 1, cpuUsed: 1}}, nil
	}
	return found, nil
}

func wakeRound(k kube, slots int, now time.Time, seen sightings) error {
	envs, err := k.environments()
	if err != nil {
		return err
	}
	managed := map[string]bool{}
	for _, n := range envs {
		managed[n.Metadata.Name] = n.Metadata.DeletionTimestamp == nil
	}
	var l struct{ Items []workload }
	if err := k.get(&l, "deployments,statefulsets", "-A"); err != nil {
		return err
	}
	all := slices.DeleteFunc(l.Items, func(w workload) bool { return !managed[w.Metadata.Namespace] })
	leases := tendLeases(k, all, seen)
	all = slices.DeleteFunc(all, func(w workload) bool { return !w.queued() && !w.waking() })
	if len(all) == 0 {
		return leases
	}
	nodes, err := readNodes(k)
	if err != nil {
		return errors.Join(leases, err)
	}
	p := planWake(all, nodes, slots, now)
	failures := []error{leases}
	for _, w := range p.settled {
		failures = append(failures, k.annotate(w, map[string]any{wakingKey: nil}, nil))
	}
	for _, w := range p.release {
		count, err := strconv.Atoi(w.Metadata.Annotations[replicasKey])
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", w.id(), err))
			continue
		}
		fmt.Printf("%s start %s\n", now.UTC().Format(time.RFC3339), w.id())
		failures = append(failures, startWorkload(k, w, map[string]any{replicasKey: nil, queuedKey: nil, messageKey: nil, needsKey: nil, wakingKey: now.UTC().Format(time.RFC3339)}, count))
	}
	for _, w := range all {
		if m := p.messages[w.id()]; m != "" && m != w.Metadata.Annotations[messageKey] {
			failures = append(failures, k.annotate(w, map[string]any{messageKey: m}, nil))
		}
	}
	failures = slices.DeleteFunc(failures, func(err error) bool { return errors.Is(err, errChanged) }) // the next round is soon
	return errors.Join(failures...)
}

func waker() error {
	k, err := admin()
	if err != nil {
		return err
	}
	slots, err := strconv.Atoi(env("PLOCEUS_WAKE_SLOTS", "4"))
	if err != nil || slots < 1 {
		return errors.New("PLOCEUS_WAKE_SLOTS must be a positive number")
	}
	go keepMeasuring(k)
	seen := sightings{}
	for {
		if err := wakeRound(k, slots, time.Now(), seen); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		time.Sleep(wakeTick)
	}
}

// requestWake queues the sleeping workloads of one repo and the infra it needs, or of the whole environment.
func requestWake(k kube, repo string) (int, error) {
	use, err := readInfraUse(k) // when that fails, the whole environment can still wake: every service then waits for all infra
	if repo != "" && repo != infraOnly {
		if err != nil {
			return 0, err
		}
		if _, ok := use.repos[repo]; !ok {
			return 0, fmt.Errorf("%q is not deployed in %s", repo, k.ns)
		}
	}
	at := time.Now().UTC().Format(time.RFC3339)
	return untilSettled(func() (int, error) { return queue(k, repo, use, at) })
}

func queue(k kube, repo string, use infraUse, at string) (int, error) {
	all, err := k.workloads()
	if err != nil {
		return 0, err
	}
	// Infra first, and no service when that fails: the waker may look halfway, and must not see a service without its infra.
	slices.SortStableFunc(all, func(a, b workload) int {
		switch {
		case a.infra() == b.infra():
			return 0
		case a.infra():
			return -1
		}
		return 1
	})
	live := infraNames(all)
	count, infraFailed := 0, false
	var failures []error
	for _, w := range all {
		if infraFailed && !w.infra() {
			break
		}
		if repo != "" && !w.infra() && !partOf(w, use.repos[repo].Resources) {
			continue
		}
		if w.Metadata.Annotations[stayKey] != "" {
			if err := k.annotate(w, map[string]any{stayKey: nil}, nil); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if !w.asleep() || w.queued() {
			continue
		}
		request := map[string]any{queuedKey: at, messageKey: "waits for its turn", needsKey: nil}
		if needed := use.ofService(w, live); needed != nil && !w.infra() {
			request[needsKey] = strings.Join(append([]string{at}, needed...), " ")
		}
		if err := k.annotate(w, request, nil); err != nil {
			failures = append(failures, err)
			infraFailed = infraFailed || w.infra()
			continue
		}
		count++
	}
	return count, errors.Join(failures...)
}

// awaitWake reports progress until nothing is queued or starting among the workloads that pick returns.
func awaitWake(k kube, out io.Writer, pick func([]workload) []workload) error {
	said, deadline := "", time.Now().Add(wakeTimeout)
	for {
		if stopping.Load() {
			return errStopped
		}
		all, err := k.workloads()
		if err != nil {
			return err
		}
		var starting, reasons []string
		queued := map[string][]string{} // reason -> who waits for it
		for _, w := range pick(all) {
			switch {
			case w.queued():
				reason := w.Metadata.Annotations[messageKey]
				if queued[reason] == nil {
					reasons = append(reasons, reason)
				}
				queued[reason] = append(queued[reason], w.Metadata.Name)
			case w.waking() && !isReady(w):
				starting = append(starting, w.Metadata.Name)
			}
		}
		if len(starting)+len(reasons) == 0 {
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
		if time.Now().After(deadline) {
			return fmt.Errorf("not awake after %s: %s", wakeTimeout, strings.TrimSpace(line))
		}
		time.Sleep(time.Second)
	}
}
