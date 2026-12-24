package deploy

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

const (
	readyTimeout = 10 * time.Minute
	steadyFor    = 5 * time.Second // without a probe a container counts as ready until the moment it crashes

)

// Settled means the latest version of a workload runs completely and nothing of the previous one is left.
func Settled(w kube.Workload) bool {
	s, wanted := w.Status, w.Replicas()
	if s.ObservedGeneration < w.Metadata.Generation || s.ReadyReplicas < wanted {
		return false
	}
	if w.Kind == "StatefulSet" {
		return s.CurrentRevision == s.UpdateRevision
	}
	return s.UpdatedReplicas >= wanted && s.Replicas <= wanted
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
		if !Settled(was) || !Settled(w) {
			return false
		}
		running := 0
		for _, p := range pods {
			// The prefix can take a neighbour's pod along; it then has to be steady too. Settled counts our own.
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

// warnUnprobed names the containers in this deploy that have no readiness probe.
func warnUnprobed(out io.Writer, all []kube.Workload, resources []string) {
	for _, w := range all {
		names := w.Unprobed()
		if len(names) == 0 || w.Infra() || w.Replicas() == 0 || !slices.Contains(resources, kube.ResourceName(w.Kind, w.Metadata.Name)) {
			continue
		}
		fmt.Fprintf(out, "note: %s: no readiness probe on container %s; a container without one counts as ready as soon as it starts, so add a readinessProbe\n",
			w.Metadata.Name, strings.Join(names, ", "))
	}
}

// alreadyRuns reads the cluster for undisturbed, and returns the workloads it found. What can't be read is not skipped:
// the deploy then waits.
func alreadyRuns(k kube.Cluster, before []kube.Workload, resources []string) (after []kube.Workload, same bool) {
	var pods struct{ Items []kube.Pod }
	var now time.Time
	var failed [3]error
	var reads sync.WaitGroup // one after the other they take longer than all the rest of this step
	reads.Go(func() { after, failed[0] = k.Workloads() })
	reads.Go(func() {
		// Not side by side: a pod read before a slow clock answers looks older than it is.
		if now, failed[1] = k.Time(); failed[1] == nil {
			failed[2] = k.Get(&pods, "pods")
		}
	})
	reads.Wait()
	return after, errors.Join(failed[:]...) == nil && undisturbed(before, after, pods.Items, resources, now)
}

// awaitReady waits until what a deploy applied really runs. It gives up early when a pod of it keeps crashing.
func awaitReady(k kube.Cluster, out io.Writer, resources []string) error {
	said, lost, deadline := "", 0, time.Now().Add(readyTimeout)
	steady := time.Now()
	for {
		if stopAsked() {
			return stop.ErrStopped
		}
		all, err := k.Workloads()
		if err != nil {
			return err
		}
		var mine, waiting []string
		var late []kube.Workload
		for _, w := range all {
			if !slices.Contains(resources, kube.ResourceName(w.Kind, w.Metadata.Name)) || w.Replicas() == 0 {
				continue
			}
			mine = append(mine, w.Metadata.Name)
			if !Settled(w) {
				waiting, late = append(waiting, w.Metadata.Name), append(late, w)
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
		for _, w := range late {
			if t := w.Trouble(l.Items, nil); t.State != "" {
				line, hopeless = line+"; "+t.Reason, hopeless || t.Hopeless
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
			cause := "deployed, but not running: " + strings.TrimPrefix(line, "waiting for ")
			return kube.Quoted{Summary: cause, Text: cause + "\nKubernetes keeps trying, so it may still start by itself; ploceus status -n " + k.NS + " tells. Deploy again only when you changed something."}
		}
		time.Sleep(time.Second)
	}
}
