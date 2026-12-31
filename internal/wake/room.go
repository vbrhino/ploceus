package wake

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// The queue judges measured use, a node autoscaler only a pod that can't be scheduled. So a full cluster releases nothing
// that would make an autoscaler act. The waker therefore switches on a placeholder whose pod no node that exists may
// take: it holds no room of those nodes, also while something starts on them.
const (
	placeholderName = "node-request"
	placeholderIn   = "ploceus-system"
	idleRequest     = "1Mi" // the memory request that the chart ships
	hostLabel       = "kubernetes.io/hostname"

	roomWait    = time.Minute // CPU peaks are short, and starts in flight hold more memory than they keep
	nodeReserve = 1024        // MiB that a fresh node may already use
)

// NodeRequest is what the waker remembers between rounds. A restart forgets it: the minute of waiting starts again, a
// request that stands is taken for what its size says, and one more node may be asked for what fits nowhere.
type NodeRequest struct {
	Max    int       // nodes; 0 asks for none
	since  time.Time // of the first round in which whom waited
	whom   string    // the workload that the minute, or the request, is for
	served bool      // whom needs no minute: its request made way for theirs
	known  bool      // whether it is known what the standing request is for
	beyond bool      // it is for what fits nowhere
	asked  unplaced  // what fits nowhere and was asked for last; whom moves on while a request stands
	tried  request   // the request for asked, until every node that joined is measured

	// A node joined and what fits nowhere and was asked for has no place on it, or too few places can come for all its
	// pods. Neither that workload, as it was then, nor a pod as large when one such pod fits no node, is asked for again
	// until it changes, leaves the queue, or a node is larger than largest. Forgetting it with the node that joined would
	// ask for one without end, as an autoscaler removes an empty node.
	given   map[string]unplaced
	largest float64

	unreadDisks string // why the limits of disks weren't read, the last time
}

type request struct {
	up       bool
	mib      int
	excluded []string // the hosts that the pod may not go to
}

// joined says whether n is a node that the request made way for.
func (r request) joined(n node) bool { return n.host != "" && !slices.Contains(r.excluded, n.host) }

// maxNodes reads how far the cluster may grow; 0, the default, asks for no node.
func maxNodes() (int, error) {
	n, err := strconv.Atoi(config.Env("PLOCEUS_MAX_NODES", "0"))
	if err != nil || n < 0 {
		return 0, errors.New("PLOCEUS_MAX_NODES must be 0 or a positive number")
	}
	return n, nil
}

// planRoom gives the next state of the placeholder. waited is how long there has been no room.
func planRoom(now request, p wakePlan, waited time.Duration, hosts []string, measured []node, most int) request {
	switch {
	case p.blind: // a round that measured nothing knows no room: it asks for none and keeps what stands, unless the cluster is full
		if now.up && len(hosts) >= most {
			return request{}
		}
		return now
	case p.need == 0 && !(p.unread && now.up):
		return request{}
	case now.up && (slices.ContainsFunc(measured, now.joined) || len(hosts) >= most):
		return request{}
	case now.up:
		return now // another size or affinity makes another pod, and the autoscaler starts over
	case waited < roomWait || p.starting || len(hosts) == 0 || len(hosts) >= most:
		return request{}
	}
	return request{up: true, mib: int(math.Ceil((p.need + nodeReserve) / memoryLimit)), excluded: hosts}
}

// next is planRoom with the time that has passed.
func (r *NodeRequest) next(now request, p wakePlan, at time.Time, hosts []string, measured []node) request {
	if p.blind { // a round without a measurement neither starts the minute of waiting nor forgets it
		return r.keep(now, p, at, hosts, measured)
	}
	beyond := len(p.waiting) == 0 && len(p.nowhere) > 0
	r.learn(now.up && r.beyond, p, hosts, measured)
	if beyond {
		p.need, p.first = r.worthAsking(p.nowhere, now.up, len(hosts), measured)
	}
	if p.need == 0 && p.unread {
		return r.keep(now, p, at, hosts, measured)
	}
	if p.need == 0 {
		r.since, r.whom, r.known, r.served = time.Time{}, "", false, false
		return planRoom(now, p, 0, hosts, measured, r.Max)
	}
	if r.since.IsZero() || r.whom != "" && r.whom != p.first {
		r.since, r.served = at, false
	}
	r.whom = p.first
	if now.up && !r.known {
		if largest := largestNode(measured); largest > 0 {
			r.known, r.beyond = true, float64(now.mib)*memoryLimit-nodeReserve > largest*memoryLimit+1
		}
	}
	// A request can't change its size without the autoscaler starting over, so one that stands for another kind is taken back.
	// With a node that joined it is taken back anyway, and the next one waits its minute.
	// While runs are unread, one that waits for room may be who it stands for.
	if now.up && r.known && r.beyond != beyond && !(p.unread && beyond) && !slices.ContainsFunc(measured, now.joined) {
		// Nobody may ever answer a request for what fits nowhere: who begins to wait then is asked for in the next round.
		r.known, r.served = false, r.beyond
		return request{}
	}
	waited := at.Sub(r.since)
	if r.served {
		waited = max(waited, roomWait)
	}
	// What started after the wait began only overtook, and overtakers never stop coming.
	p.starting = p.starting && !p.began.After(r.since)
	next := planRoom(now, p, waited, hosts, measured, r.Max)
	switch {
	case now.up && !next.up:
		r.since, r.known, r.served = time.Time{}, false, false
	case next.up && !now.up:
		r.known, r.beyond, r.served = true, beyond, false
		if beyond {
			r.asked, r.tried = p.queued[p.first], next
		}
	}
	return next
}

// keep is next for a round that can't tell who needs a node: it forgets nothing, unless the request is taken back.
func (r *NodeRequest) keep(now request, p wakePlan, at time.Time, hosts []string, measured []node) request {
	next := planRoom(now, p, at.Sub(r.since), hosts, measured, r.Max)
	if now.up && !next.up {
		r.since, r.known, r.served = time.Time{}, false, false
	}
	return next
}

// learn keeps a request for what fits nowhere from being repeated: a node joined, and it brought no place or not enough
// can follow. A node is listed before it is measured, and one that is the last of Max ends the request by then: so this goes
// by the request as it was made. standing says whether one for what fits nowhere still stands.
func (r *NodeRequest) learn(standing bool, p wakePlan, hosts []string, measured []node) {
	largest := largestNode(measured)
	if largest > r.largest {
		r.given = nil
	}
	maps.DeleteFunc(r.given, func(id string, was unplaced) bool { return p.queued[id] != was && !p.missed(id) })
	if !r.tried.up {
		return
	}
	joined := emptied(slices.DeleteFunc(slices.Clone(measured), func(n node) bool { return !r.tried.joined(n) }))
	unmeasured := 0
	for _, host := range hosts {
		if r.tried.joined(node{host: host}) && !slices.ContainsFunc(measured, func(n node) bool { return n.host == host }) {
			unmeasured++
		}
	}
	coming := r.Max - len(hosts) + unmeasured
	for _, u := range p.nowhere {
		if len(joined) > 0 && u == r.asked && (places(joined, u.pod) == 0 || !enough(u, coming, measured)) {
			if r.given == nil {
				r.given = map[string]unplaced{}
			}
			r.given[u.id], r.largest = u, max(r.largest, largest)
		}
	}
	// Without that request a node that joins later came for something else.
	if unmeasured == 0 && (len(joined) > 0 || !standing) && !p.missed(r.asked.id) {
		r.tried = request{}
	}
}

// worthAsking returns the first of these that another node may still help.
func (r *NodeRequest) worthAsking(nowhere []unplaced, standing bool, hosts int, measured []node) (pod float64, id string) {
	for _, u := range nowhere {
		if _, given := r.given[u.id]; given || r.tooLarge(u.pod) {
			continue
		}
		// Pods that a node can give need enough nodes; for a larger pod only a larger node helps, and whether there is one
		// the autoscaler knows. What a request stands for isn't judged again: a node that joined uses up one of Max before
		// its places are known, and the request would be taken back too early.
		if standing && u == r.asked || perNode(u.pod, measured) == 0 || enough(u, r.Max-hosts, measured) {
			return u.pod, u.id
		}
	}
	return 0, ""
}

// perNode is how many of these pods an empty node of the largest size has a place for.
func perNode(pod float64, measured []node) float64 {
	return math.Floor(largestNode(measured) * memoryLimit / pod)
}

// enough says whether all pods have a place once that many more nodes of the largest size are there.
func enough(u unplaced, coming int, measured []node) bool {
	return places(emptied(measured), u.pod)+float64(max(coming, 0))*perNode(u.pod, measured) >= float64(u.count)
}

// tooLarge says whether a pod is as large as one that fits no node and that no new node could take.
func (r *NodeRequest) tooLarge(pod float64) bool {
	for _, was := range r.given {
		if was.pod > r.largest*memoryLimit && pod >= was.pod {
			return true
		}
	}
	return false
}

func findPlaceholder(all []kube.Workload) *kube.Workload {
	for _, w := range all {
		if w.Kind == "Deployment" && w.Metadata.Namespace == placeholderIn && w.Metadata.Name == placeholderName {
			return &w
		}
	}
	return nil
}

// standing reads the request from the placeholder, and whether that is still as the chart ships it.
func standing(w kube.Workload) (now request, shipped bool) {
	spec := w.Spec.Template.Spec
	now.up = w.Replicas() > 0
	if spec.Affinity != nil {
		for _, term := range spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
			for _, e := range term.MatchExpressions {
				now.excluded = append(now.excluded, e.Values...)
			}
		}
	}
	small := len(spec.Containers) == 1 && spec.Containers[0].Resources.Requests["memory"] == idleRequest
	if now.up && len(spec.Containers) == 1 {
		now.mib = int(quantity(spec.Containers[0].Resources.Requests["memory"]) / (1 << 20))
	}
	return now, !now.up && spec.Affinity == nil && small
}

// switchTo is the patch of the placeholder. Taking back restores exactly what the chart ships, so that installing again
// changes nothing.
func switchTo(w kube.Workload, next request) map[string]any {
	replicas, memory, affinity := 0, idleRequest, any(nil)
	if next.up {
		replicas, memory = 1, fmt.Sprintf("%dMi", next.mib)
		unused := map[string]any{"key": hostLabel, "operator": "NotIn", "values": next.excluded}
		required := map[string]any{"nodeSelectorTerms": []any{map[string]any{"matchExpressions": []any{unused}}}}
		affinity = map[string]any{"nodeAffinity": map[string]any{"requiredDuringSchedulingIgnoredDuringExecution": required}}
	}
	return map[string]any{
		"metadata": map[string]any{"resourceVersion": w.Metadata.ResourceVersion},
		"spec": map[string]any{"replicas": replicas, "template": map[string]any{"spec": map[string]any{
			"affinity":   affinity,
			"containers": []any{map[string]any{"name": "pause", "resources": map[string]any{"requests": map[string]string{"memory": memory}}}},
		}}},
	}
}

// tend switches the placeholder on or off as the plan asks, and adds to the messages of who the request is for and of
// those that wait for room what became of that.
func (r *NodeRequest) tend(k kube.Cluster, w *kube.Workload, p wakePlan, at time.Time, hosts []string, measured []node) error {
	if r == nil {
		return nil
	}
	if w == nil {
		if r.Max == 0 {
			return nil
		}
		return fmt.Errorf("no deployment %s in %s, so no node can be asked for: upgrade the chart", placeholderName, placeholderIn)
	}
	now, shipped := standing(*w)
	next := r.next(now, p, at, hosts, measured)
	var failed error
	if (!next.up || !now.up) && (next.up || !shipped) {
		if err := k.Patch(*w, "strategic", switchTo(*w, next)); err != nil {
			failed = fmt.Errorf("%s: %w", w.ID(), err)
		}
	}
	suffix := ""
	switch {
	case r.Max == 0:
	case next.up && failed == nil:
		suffix = "; asked for another node"
	case len(hosts) >= r.Max:
		suffix = fmt.Sprintf("; the queue asks for no more than %d nodes", r.Max)
	}
	for id, message := range p.messages {
		if !p.blind && (id == r.whom || slices.Contains(p.waiting, id)) {
			p.messages[id] = message + suffix
		}
	}
	return failed
}
