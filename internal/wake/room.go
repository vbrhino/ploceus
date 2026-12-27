package wake

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// The queue judges measured use, a node autoscaler only a pod that can't be scheduled. So a full cluster releases nothing
// that would make an autoscaler act. The waker therefore switches on a placeholder whose pod no node that exists may
// take, and switches it off again before it starts anything else.
const (
	placeholderName = "node-request"
	placeholderIn   = "ploceus-system"
	idleRequest     = "1Mi" // the memory request that the chart ships
	hostLabel       = "kubernetes.io/hostname"

	roomWait    = time.Minute // CPU peaks are short, and starts in flight hold more memory than they keep
	nodeReserve = 1024        // MiB that a fresh node may already use
)

// NodeRequest is what the waker remembers between rounds.
type NodeRequest struct {
	Max   int       // nodes; 0 asks for none
	since time.Time // of the first round in which a workload waited for room
}

type request struct {
	up       bool
	mib      int
	excluded []string // the hosts that the pod may not go to
}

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
	joined := func(n node) bool { return n.host != "" && !slices.Contains(now.excluded, n.host) }
	switch {
	case p.blind: // a round that measured nothing knows no room: it asks for none and keeps what stands, unless the cluster is full
		if now.up && len(hosts) >= most {
			return request{}
		}
		return now
	case p.need == 0:
		return request{}
	case now.up && (slices.ContainsFunc(measured, joined) || len(hosts) >= most):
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
	switch {
	case p.blind: // a round without a measurement neither starts the minute of waiting nor forgets it
	case p.need == 0:
		r.since = time.Time{}
		return planRoom(now, p, 0, hosts, measured, r.Max)
	case r.since.IsZero():
		r.since = at
	}
	next := planRoom(now, p, at.Sub(r.since), hosts, measured, r.Max)
	if now.up && !next.up {
		r.since = time.Time{}
	}
	return next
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

// tend switches the placeholder on or off as the plan asks, and adds to the messages of those that wait for room what
// became of that.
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
		if p.full != "" && message == p.full {
			p.messages[id] = message + suffix
		}
	}
	return failed
}
