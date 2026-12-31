package wake

import (
	"fmt"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// A node carries no more volumes of a driver than the driver names, and a pod whose volume finds no place waits for ever.
// So room now is memory and disks. What fits no node, and the request for another one, go by memory. The limit of an empty
// node only tells whose disks can never be carried (everCarried): the queue then goes by memory for that workload too.
//
// The count is rough on the safe side. A disk stays attached for up to a minute after its workload fell asleep, and one of
// a start can count twice, attached and reserved, until the start ends or no longer holds a slot. Both only make others
// wait a little, while to tell them apart the waker would have to follow every volume to its pod.

// volumes is what the pods of a workload bring to their nodes: own of each pod by itself, shared once to each node, as
// the replicas use the same claim.
type volumes struct{ own, shared int }

func (v volumes) any() bool { return v.own+v.shared > 0 }

func disksOf(w kube.Workload) volumes {
	found := volumes{own: len(w.Spec.VolumeClaimTemplates)}
	for _, v := range w.Spec.Template.Spec.Volumes {
		switch {
		case v.PersistentVolumeClaim != nil:
			found.shared++
		case v.Ephemeral != nil:
			found.own++
		}
	}
	return found
}

// bringsDisks says whether the disks of this queued or starting workload matter.
func bringsDisks(w kube.Workload) bool { return disksOf(w).any() && !(w.Waking() && isReady(w)) }

// take is disks that are spoken for.
func (n *node) take(disks int) { n.disks = max(n.disks-disks, 0) }

// everCarried says whether the pods have a place once nothing runs and every disk is free.
func everCarried(nodes []node, size float64, count int, disks volumes) bool {
	bare := emptied(nodes)
	for i, n := range nodes {
		bare[i].limited, bare[i].disks = n.limited, n.limit
	}
	return fits(bare, size, count, disks)
}

// noDisks is the message of a workload that only its disks keep waiting.
func noDisks(w kube.Workload, nodes []node, size float64, count int, disks volumes) string {
	found, most := 0.0, 0
	for _, n := range nodes {
		found += n.places(size, disks)
		if n.limited && n.places(size, volumes{}) > 0 {
			most = max(most, n.disks)
		}
	}
	if found > 0 {
		return fmt.Sprintf("the nodes have room for the disks of %.0f of the %d pods of %s", found, count, w.Metadata.Name)
	}
	return fmt.Sprintf("no node has room for its disks: %s needs %d, the nodes carry %d more", w.Metadata.Name, disks.own+disks.shared, most)
}

// readDisks notes on the nodes how many disks each still carries, of the driver of the storage class of the environments.
// On an error no node has a limit.
func readDisks(k kube.Cluster, nodes []node) error {
	classes, err := listed[struct {
		Metadata    struct{ Name string }
		Provisioner string
	}](k, "storageclasses")
	if err != nil {
		return err
	}
	class, driver := config.Env("PLOCEUS_STORAGE_CLASS", "ploceus"), ""
	for _, c := range classes {
		if c.Metadata.Name == class {
			driver = c.Provisioner
		}
	}
	carriers, err := listed[struct {
		Metadata struct{ Name string }
		Spec     struct {
			Drivers []struct {
				Name        string
				Allocatable struct{ Count *int }
			}
		}
	}](k, "csinodes")
	if err != nil {
		return err
	}
	limits := map[string]int{}
	for _, c := range carriers {
		for _, d := range c.Spec.Drivers {
			if d.Name == driver && d.Allocatable.Count != nil {
				limits[c.Metadata.Name] = *d.Allocatable.Count
			}
		}
	}
	if len(limits) == 0 {
		return nil
	}
	attachments, err := listed[struct {
		Spec struct{ Attacher, NodeName string }
	}](k, "volumeattachments")
	if err != nil {
		return err
	}
	attached := map[string]int{}
	for _, a := range attachments {
		if a.Spec.Attacher == driver {
			attached[a.Spec.NodeName]++
		}
	}
	for i, n := range nodes {
		if limit, ok := limits[n.name]; ok {
			nodes[i].limited, nodes[i].limit, nodes[i].disks = true, limit, max(limit-attached[n.name], 0)
		}
	}
	return nil
}

// listed reads all of a resource of the cluster; an answer without a list is an error.
func listed[T any](k kube.Cluster, resource string) ([]T, error) {
	var l struct{ Items []T }
	err := k.Get(&l, resource)
	if err == nil && l.Items == nil {
		err = fmt.Errorf("no list of %s", resource)
	}
	if err != nil {
		return nil, fmt.Errorf("limits of disks unknown: %w", err)
	}
	return l.Items, nil
}

// unsaid is err when it isn't what the round before said: a cluster that refuses would be logged every round.
func (r *NodeRequest) unsaid(err error) error {
	if r == nil {
		return err
	}
	said := r.unreadDisks
	r.unreadDisks = ""
	if err != nil {
		r.unreadDisks = err.Error()
	}
	if r.unreadDisks == said {
		return nil
	}
	return err
}
