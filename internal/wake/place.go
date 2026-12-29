package wake

import (
	"math"
	"strconv"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// The first in line that waits for room is overtaken for openTurn, then by nobody for keptTurn, so that what comes free is
// for it, and so on. Both ends matter: memory can stay taken for hours, or a node holds more than the plan knows.
const (
	openTurn = 10 * time.Minute
	keptTurn = 10 * time.Minute
)

const noNode = "none available" // the name of the node that stands for a cluster of which no node takes anything

// podMemory is what one pod is expected to take, in MiB, counted as Kubernetes does: the containers and sidecars
// together, or an init container with the sidecars before it, whichever is larger. Never 0, so that a node without room
// takes nothing.
func podMemory(w kube.Workload) float64 {
	sidecars, largest := 0.0, 0.0
	for _, c := range w.Spec.Template.Spec.InitContainers {
		if c.RestartPolicy == "Always" {
			sidecars += expected(w, c)
		} else {
			largest = max(largest, sidecars+quantity(c.Resources.Requests["memory"])/(1<<20))
		}
	}
	together := sidecars
	for _, c := range w.Spec.Template.Spec.Containers {
		together += expected(w, c)
	}
	return max(together, largest, 1)
}

// pods is how many a start makes, at least one.
func pods(w kube.Workload) int {
	count := w.Replicas()
	if n, err := strconv.Atoi(w.Metadata.Annotations[kube.ReplicasKey]); err == nil {
		count = n
	}
	return max(count, 1)
}

// countable says whether release can make the pods that the annotation asks for: a number that replicas can be.
func countable(w kube.Workload) bool {
	n, err := strconv.ParseInt(w.Metadata.Annotations[kube.ReplicasKey], 10, 32)
	return err == nil && n >= 0
}

func roomiest(nodes []node) *node {
	var best *node
	for i := range nodes {
		if best == nil || nodes[i].free() > best.free() {
			best = &nodes[i]
		}
	}
	return best
}

// places is how many pods of this size these nodes have a place for, all at once.
func places(nodes []node, size float64) (found float64) {
	for _, n := range nodes {
		found += math.Floor(max(n.free(), 0) / size)
	}
	return found
}

// fits says whether count pods of this size have a place on these nodes.
func fits(nodes []node, size float64, count int) bool { return places(nodes, size) >= float64(count) }

// reserve puts each pod on the node with the most room then. Those without a place count on the roomiest node, all in one:
// a count from an annotation can be absurd.
func reserve(nodes []node, size float64, count int) {
	if len(nodes) == 0 {
		return
	}
	for ; count > 0; count-- {
		n := roomiest(nodes)
		if n.free() < size {
			n.pending += size * float64(count)
			return
		}
		n.pending += size
	}
}

// emptied returns the nodes as if nothing ran on them.
func emptied(nodes []node) []node {
	empty := make([]node, len(nodes))
	for i, n := range nodes {
		empty[i] = node{name: n.name, memTotal: n.memTotal}
	}
	return empty
}

// largestNode is the memory of the largest node, in MiB; 0 when none is measured.
func largestNode(nodes []node) (largest float64) {
	for _, n := range nodes {
		if n.name != noNode {
			largest = max(largest, n.memTotal)
		}
	}
	return largest
}

// asked is since when a workload waits. A time that can't be read, or lies ahead, counts as now.
func asked(w kube.Workload, now time.Time) time.Time {
	t, err := time.Parse(time.RFC3339, w.Metadata.Annotations[kube.QueuedKey])
	if err != nil || t.After(now) {
		return now
	}
	return t
}
