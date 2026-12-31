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

// places is how many pods of this size and with these volumes the node has a place for.
func (n node) places(size float64, disks volumes) float64 {
	found := math.Floor(max(n.free(), 0) / size)
	if !n.limited || !disks.any() {
		return found
	}
	left := n.disks - disks.shared
	switch {
	case left < 0:
		return 0
	case disks.own == 0:
		return found
	}
	return min(found, float64(left/disks.own))
}

// places is how many pods of this size these nodes have memory for, all at once.
func places(nodes []node, size float64) (found float64) {
	for _, n := range nodes {
		found += n.places(size, volumes{})
	}
	return found
}

// fits says whether count pods of this size, with these volumes, have a place on these nodes.
func fits(nodes []node, size float64, count int, disks volumes) bool {
	found := 0.0
	for _, n := range nodes {
		found += n.places(size, disks)
	}
	return found >= float64(count)
}

// reserve puts each pod on the node with the most room of those that have a place for it then, or else, as the disks of a
// start can be attached already, on the node with the most room. Those without memory count there all in one: a count from
// an annotation can be absurd. What the pods share is taken once on each node.
func reserve(nodes []node, size float64, count int, disks volumes) {
	if len(nodes) == 0 {
		return
	}
	there := make([]bool, len(nodes))
	for ; count > 0; count-- {
		best := -1
		for i := range nodes {
			need := disks
			if there[i] {
				need.shared = 0
			}
			if nodes[i].places(size, need) > 0 && (best < 0 || nodes[i].free() > nodes[best].free()) {
				best = i
			}
		}
		pods := 1
		if best < 0 {
			for i := range nodes {
				if best < 0 || nodes[i].free() > nodes[best].free() {
					best = i
				}
			}
			if nodes[best].free() < size {
				pods = count
			}
		}
		taken := disks.own * pods
		if !there[best] {
			taken, there[best] = taken+disks.shared, true
		}
		nodes[best].pending += size * float64(pods)
		nodes[best].take(taken)
		count -= pods - 1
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
