package deploy

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

const (
	readyTimeout = 10 * time.Minute
	steadyFor    = 5 * time.Second // without a probe a container counts as ready until the moment it crashes

)

// settled means the latest version of a workload runs completely and nothing of the previous one is left.
func settled(w kube.Workload) bool {
	s, wanted := w.Status, w.Replicas()
	if s.ObservedGeneration < w.Metadata.Generation || s.ReadyReplicas < wanted {
		return false
	}
	if w.Kind == "StatefulSet" {
		return s.CurrentRevision == s.UpdateRevision
	}
	return s.UpdatedReplicas >= wanted && s.Replicas <= wanted
}

// newest picks the latest pod of a workload: an older one that crashed says nothing about this deploy.
func newest(pods []kube.Pod, workload string) (found kube.Pod) {
	for _, p := range pods {
		if strings.HasPrefix(p.Metadata.Name, workload+"-") && p.Metadata.CreationTimestamp >= found.Metadata.CreationTimestamp {
			found = p
		}
	}
	return found
}

// steady means every container of a pod is ready, never restarted and has been running longer than steadyFor.
func steady(p kube.Pod, now time.Time) bool {
	if p.Metadata.DeletionTimestamp != nil || len(p.Status.ContainerStatuses) == 0 {
		return false
	}
	for _, c := range p.Status.InitContainerStatuses { // a sidecar keeps running, the others have finished
		if t := c.State.Terminated; t != nil && t.ExitCode == 0 {
			continue
		}
		if !containerSteady(c, now) {
			return false
		}
	}
	return !slices.ContainsFunc(p.Status.ContainerStatuses, func(c kube.ContainerStatus) bool { return !containerSteady(c, now) })
}

func containerSteady(c kube.ContainerStatus, now time.Time) bool {
	// One that restarted before may be crash looping, and only watching tells.
	if !c.Ready || c.RestartCount > 0 || c.State.Running == nil {
		return false
	}
	started, err := time.Parse(time.RFC3339, c.State.Running.StartedAt)
	return err == nil && now.Sub(started) > steadyFor
}

// undisturbed means a deploy changed no workload it applied, and all of them already ran steadily.
func undisturbed(before, after []kube.Workload, pods []kube.Pod, resources []string, now time.Time) bool {
	found := false
	for _, r := range resources {
		if !strings.HasPrefix(r, "deployment.apps/") && !strings.HasPrefix(r, "statefulset.apps/") {
			continue
		}
		same := func(w kube.Workload) bool { return kube.ResourceName(w.Kind, w.Metadata.Name) == r }
		i, j := slices.IndexFunc(before, same), slices.IndexFunc(after, same)
		if i < 0 || j < 0 {
			return false
		}
		was, w := before[i], after[j]
		if w.Metadata.UID != was.Metadata.UID || w.Metadata.Generation != was.Metadata.Generation {
			return false
		}
		if w.Replicas() == 0 {
			continue
		}
		if !settled(was) || !settled(w) {
			return false
		}
		running := 0
		for _, p := range pods {
			// The prefix can take a neighbour's pod along; it then has to be steady too. settled counts our own.
			if !strings.HasPrefix(p.Metadata.Name, w.Metadata.Name+"-") || p.Status.Phase == "Succeeded" {
				continue
			}
			if !steady(p, now) {
				return false
			}
			running++
		}
		if running < w.Replicas() {
			return false
		}
		found = true
	}
	return found
}

// alreadyRuns reads the cluster for undisturbed. What can't be read is not skipped: the deploy then waits.
func alreadyRuns(k kube.Cluster, before []kube.Workload, resources []string) bool {
	after, err := k.Workloads()
	if err != nil {
		return false
	}
	now, err := clusterTime(k)
	if err != nil {
		return false
	}
	var l struct{ Items []kube.Pod }
	return k.Get(&l, "pods") == nil && undisturbed(before, after, l.Items, resources, now)
}

// clusterTime is the time where startedAt comes from; the clock of a laptop can be far off.
func clusterTime(k kube.Cluster) (time.Time, error) {
	// The server stamps what it would create, and creates nothing.
	out, err := k.Run(nil, "create", "configmap", "ploceus-clock", "--dry-run=server", "-o", "jsonpath={.metadata.creationTimestamp}")
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, out)
}

// awaitReady waits until what a deploy applied really runs. It gives up early when a pod of it keeps crashing.
func awaitReady(k kube.Cluster, out io.Writer, resources []string) error {
	said, lost, deadline := "", 0, time.Now().Add(readyTimeout)
	steady := time.Now()
	for {
		if stop.Asked() {
			return stop.ErrStopped
		}
		all, err := k.Workloads()
		if err != nil {
			return err
		}
		var mine, waiting []string
		for _, w := range all {
			if !slices.Contains(resources, kube.ResourceName(w.Kind, w.Metadata.Name)) || w.Replicas() == 0 {
				continue
			}
			mine = append(mine, w.Metadata.Name)
			if !settled(w) {
				waiting = append(waiting, w.Metadata.Name)
			}
		}
		if len(mine) == 0 {
			return nil
		}
		if len(waiting) == 0 {
			if time.Since(steady) >= steadyFor {
				return nil
			}
			time.Sleep(time.Second)
			continue
		}
		steady = time.Now()
		var l struct{ Items []kube.Pod }
		if err := k.Get(&l, "pods"); err != nil {
			return err
		}
		line, hopeless := "waiting for "+strings.Join(waiting, ", "), false
		for _, name := range waiting {
			if reason, gone := newest(l.Items, name).Trouble(); reason != "" {
				line, hopeless = line+"; "+reason, hopeless || gone
			}
		}
		if hopeless { // the pods of this deploy may still have to appear, so don't judge at first sight
			lost++
		} else {
			lost = 0
		}
		if line != said {
			fmt.Fprintln(out, line)
			said = line
		}
		if lost > 3 || time.Now().After(deadline) {
			return fmt.Errorf("deployed, but not running: %s", strings.TrimPrefix(line, "waiting for "))
		}
		time.Sleep(time.Second)
	}
}
