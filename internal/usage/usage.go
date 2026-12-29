// Package usage says what uses the cluster: its nodes, and who of the environments, the builds and the rest uses CPU,
// memory and volumes. It only reads.
package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
)

// ClusterUse is the whole answer. CPU is in thousandths of a core, memory in bytes. What isn't known is left out.
type ClusterUse struct {
	At        string         `json:"at" doc:"when it was read"`
	Metrics   string         `json:"metrics" enum:"ok,absent,failed" doc:"absent: the cluster has none; failed: a question about them got no answer or was refused"`
	Problems  []string       `json:"problems" doc:"what is missing"`
	Total     *ClusterTotal  `json:"total,omitempty" doc:"left out when the nodes can't be read"`
	Nodes     []ClusterNode  `json:"nodes,omitzero" doc:"left out when the nodes can't be read"`
	Groups    []ClusterGroup `json:"groups" doc:"environments, builds, the named groups of the values of the chart, other"`
	Dashboard string         `json:"dashboard,omitempty" doc:"the link of the values of the chart"`
}

// ClusterAmount is an amount of CPU and memory.
type ClusterAmount struct {
	CPUMilli    int64 `json:"cpuMilli"`
	MemoryBytes int64 `json:"memoryBytes"`
}

func (a *ClusterAmount) add(b ClusterAmount) {
	a.CPUMilli += b.CPUMilli
	a.MemoryBytes += b.MemoryBytes
}

// ClusterTotal is that of all nodes.
type ClusterTotal struct {
	Capacity   ClusterAmount  `json:"capacity" doc:"what pods can get of all nodes"`
	Used       *ClusterAmount `json:"used,omitempty" doc:"the use of the measured nodes"`
	UsedOf     *ClusterAmount `json:"usedOf,omitempty" doc:"what pods can get of the measured nodes"`
	Unmeasured int            `json:"unmeasured" doc:"how many nodes have no measurement"`
}

// ClusterNode is one node; its amount is what pods can get of it.
type ClusterNode struct {
	Name     string   `json:"name"`
	Ready    bool     `json:"ready"`
	Cordoned bool     `json:"cordoned"`
	Pressure []string `json:"pressure" doc:"of disk, memory and pid, those it is short of"`
	ClusterAmount
	Used *ClusterAmount `json:"used,omitempty" doc:"left out when not measured"`
}

// ClusterGroup is who uses a part of the cluster.
type ClusterGroup struct {
	Kind    string         `json:"kind" doc:"environments, builds, group or other; later ones may be added"`
	Name    string         `json:"name,omitempty" doc:"of a group"`
	Pods    *int           `json:"pods,omitempty" doc:"left out when the use of pods isn't known"`
	Used    *ClusterAmount `json:"used,omitempty" doc:"left out when the use of pods isn't known"`
	Items   []ClusterItem  `json:"items,omitzero" doc:"of environments and builds"`
	Builder *ClusterAmount `json:"builder,omitempty" doc:"of builds: the builder; left out when not measured"`
}

// ClusterItem is an environment, or a build that runs.
type ClusterItem struct {
	Environment string         `json:"environment,omitempty"`
	Owner       string         `json:"owner,omitempty" doc:"of an environment"`
	Team        string         `json:"team,omitempty" doc:"of an environment"`
	VolumeBytes *int64         `json:"volumeBytes,omitempty" doc:"of an environment: the size its volumes ask for; left out when unread"`
	Job         string         `json:"job,omitempty" doc:"of a build"`
	What        string         `json:"what,omitempty" doc:"of a build: deploy, destroy or shared"`
	Repo        string         `json:"repo,omitempty" doc:"of a build"`
	By          string         `json:"by,omitempty" doc:"of a build: who asked for it"`
	Pods        *int           `json:"pods,omitempty" doc:"left out when unknown"`
	Used        *ClusterAmount `json:"used,omitempty" doc:"left out when unknown"`
}

// Volumes gives the size that the volumes of an environment ask for. It ends with ctx.
type Volumes func(ctx context.Context, env kube.Namespace) (int64, error)

const volumesWithin = 8 * time.Second

// VolumesOf reads the volumes of one namespace.
func VolumesOf(k kube.Cluster, ns string) (bytes int64, err error) {
	var l struct {
		Items []struct {
			Spec struct {
				Resources struct{ Requests map[string]string }
			}
		}
	}
	if err := k.In(ns).Get(&l, "persistentvolumeclaims"); err != nil {
		return 0, err
	}
	for _, claim := range l.Items {
		bytes += int64(math.Round(kube.Quantity(claim.Spec.Resources.Requests["storage"])))
	}
	return bytes, nil
}

// Read asks the cluster, for as long as the context of k allows; ctx is that context. It fails only without the
// environments: everything would be filed wrong. What else misses is told in the answer.
func Read(ctx context.Context, k kube.Cluster, volumes Volumes) (ClusterUse, error) {
	envs, err := k.Environments()
	if err != nil {
		return ClusterUse{}, err
	}
	s := seen{envs: envs, volumes: map[string]int64{}}
	var wg sync.WaitGroup
	wg.Go(func() { s.nodes, s.nodesErr = readNodes(k) })
	wg.Go(func() { s.nodeUse, s.nodeUseErr = readMetrics(k, "nodes") })
	wg.Go(func() { s.podUse, s.podUseErr = readMetrics(k, "pods") })
	wg.Go(func() { s.values, s.valuesErr = lifetime.Defaults(k) })
	wg.Go(func() { s.jobs, s.jobsErr = jobs.States(k, envs) })
	var mu sync.Mutex
	var volumesErr error
	within, done := context.WithTimeout(ctx, volumesWithin)
	defer done()
	for _, n := range envs {
		wg.Go(func() {
			size, err := volumes(within, n)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				volumesErr = fmt.Errorf("the volumes of %s: %w", n.Metadata.Name, err)
				return
			}
			s.volumes[n.Metadata.Name] = size
		})
	}
	wg.Wait()
	for _, err := range []error{s.nodesErr, s.nodeUseErr, s.podUseErr, s.valuesErr, s.jobsErr, volumesErr} {
		if err != nil {
			fmt.Fprintln(os.Stderr, "the use of the cluster:", err)
		}
	}
	return divide(s, time.Now()), nil
}

func readNodes(k kube.Cluster) ([]node, error) {
	var l struct{ Items []node }
	err := k.Get(&l, "nodes")
	return l.Items, err
}

// readMetrics asks for the raw path: its error says whether the cluster has metrics.
func readMetrics(k kube.Cluster, of string) ([]metric, error) {
	raw, err := k.Run(nil, "get", "--raw", "/apis/metrics.k8s.io/v1beta1/"+of)
	if err != nil {
		return nil, err
	}
	var l struct{ Items []metric }
	err = json.Unmarshal([]byte(raw), &l)
	return l.Items, err
}
