package deploy

import (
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
	giveUpAfter  = 3               // of looks in a row that say the same: a workload can be made anew, and a pod can still start
)

var lookAgain = time.Second // how long a deploy waits between two looks at what it applied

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

// steady means every container of a pod is ready, never restarted and has been running longer than steadyFor. With
// false it says why, in the words that follow "pod <name>", and "" when the pod is steady.
func steady(p kube.Pod, now time.Time) string {
	if p.Metadata.DeletionTimestamp != nil {
		return "is stopping"
	}
	if len(p.Status.ContainerStatuses) == 0 {
		return "has no containers yet"
	}
	for _, c := range p.Status.InitContainerStatuses { // a sidecar keeps running, the others have finished
		if t := c.State.Terminated; t != nil && t.ExitCode == 0 {
			continue
		}
		if why := containerSteady(c, now); why != "" {
			return why
		}
	}
	for _, c := range p.Status.ContainerStatuses {
		if why := containerSteady(c, now); why != "" {
			return why
		}
	}
	return ""
}

// containerSteady gives why a container isn't steady, "" when it is. A start time that can't be read counts as
// not ready.
func containerSteady(c kube.ContainerStatus, now time.Time) string {
	if !c.Ready || c.State.Running == nil {
		return "isn't ready"
	}
	// One that restarted before may be crash looping, and only watching tells.
	if c.RestartCount > 0 {
		return "restarted before"
	}
	started, err := time.Parse(time.RFC3339, c.State.Running.StartedAt)
	if err != nil {
		return "isn't ready"
	}
	if now.Sub(started) <= steadyFor {
		return fmt.Sprintf("started less than %d s ago", int(steadyFor.Seconds()))
	}
	return ""
}

// untouched means every workload a deploy applied is there as it was: none changed, new, made again or gone.
func untouched(before, after []kube.Workload, resources []string) bool {
	for _, r := range resources {
		if waitsFor(r) == "" {
			continue
		}
		same := func(w kube.Workload) bool { return kube.ResourceName(w.Kind, w.Metadata.Name) == r }
		i, j := slices.IndexFunc(before, same), slices.IndexFunc(after, same)
		if i < 0 || j < 0 || after[j].Metadata.UID != before[i].Metadata.UID || after[j].Metadata.Generation != before[i].Metadata.Generation {
			return false
		}
	}
	return true
}

// undisturbed means a deploy changed no workload it applied, and all of them already ran steadily. With false it gives
// why the deploy watches them a moment anyway: the reason of the first workload that isn't there yet, that a pod of it
// isn't steady, or that has fewer pods than replicas. Empty when a workload changed, is new, made again or gone, or
// none of a workload's pods runs.
func undisturbed(before, after []kube.Workload, pods []kube.Pod, resources []string, now time.Time) (bool, string) {
	if !untouched(before, after, resources) { // all of them first: a reason says that none changed
		return false, ""
	}
	found := false
	for _, r := range resources {
		if waitsFor(r) == "" {
			continue
		}
		same := func(w kube.Workload) bool { return kube.ResourceName(w.Kind, w.Metadata.Name) == r }
		was, w := before[slices.IndexFunc(before, same)], after[slices.IndexFunc(after, same)]
		if w.Replicas() == 0 {
			continue
		}
		if !Settled(was) || !Settled(w) {
			return false, w.Metadata.Name + " isn't ready yet"
		}
		running := 0
		for _, p := range pods {
			// The prefix can take a neighbour's pod along; it then has to be steady too. Settled counts our own.
			if !strings.HasPrefix(p.Metadata.Name, w.Metadata.Name+"-") || p.Status.Phase == "Succeeded" || p.Metadata.Labels[kube.RunLabel] != "" {
				continue
			}
			if why := steady(p, now); why != "" {
				return false, "pod " + p.Metadata.Name + " " + why
			}
			running++
		}
		if running < w.Replicas() {
			if running == 0 { // none of it runs
				return false, ""
			}
			return false, fmt.Sprintf("%s has %d of %d pods", w.Metadata.Name, running, w.Replicas())
		}
		found = true
	}
	return found, ""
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

// alreadyRuns reads the cluster for undisturbed, and returns the workloads it found and the line that says why the
// deploy watches them a moment; empty when there is nothing to say. What can't be read is not skipped: the deploy then
// waits, and says the reading failed, without a word about changes when the workloads are what can't be read.
func alreadyRuns(k kube.Cluster, before []kube.Workload, resources []string) (after []kube.Workload, same bool, note string) {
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
	const unchanged = "no deployment or statefulset changed; watching them a moment: "
	for _, err := range failed {
		if err == nil {
			continue
		}
		// awaitReady returns at once without a deployment or statefulset that runs something.
		watched := slices.ContainsFunc(resources, func(r string) bool { return waitsFor(r) != "" })
		if failed[0] == nil {
			watched = slices.ContainsFunc(after, func(w kube.Workload) bool {
				return w.Replicas() > 0 && slices.Contains(resources, kube.ResourceName(w.Kind, w.Metadata.Name))
			})
		}
		line, _, _ := strings.Cut(err.Error(), "\n")
		why := "couldn't read the cluster: " + line
		switch {
		case !watched:
		case failed[0] != nil: // nothing is known about a change
			return after, false, "watching the workloads a moment: " + why
		case untouched(before, after, resources):
			return after, false, unchanged + why
		}
		return after, false, ""
	}
	same, why := undisturbed(before, after, pods.Items, resources, now)
	if why != "" {
		note = unchanged + why
	}
	return after, same, note
}

// awaitReady waits until what a deploy applied really runs. It gives up early when a pod of it keeps crashing, and when
// one of them is no longer there at all.
func awaitReady(k kube.Cluster, out io.Writer, resources []string) error {
	said, lost, away, deadline := "", 0, 0, time.Now().Add(readyTimeout)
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
		here := make(map[string]bool, len(all))
		for _, w := range all {
			name := kube.ResourceName(w.Kind, w.Metadata.Name)
			here[name] = true
			if !slices.Contains(resources, name) || w.Replicas() == 0 {
				continue
			}
			mine = append(mine, w.Metadata.Name)
			if !Settled(w) {
				waiting, late = append(waiting, w.Metadata.Name), append(late, w)
			}
		}
		// Something can make a workload anew, so one that is gone is only missed once it stays away.
		gone := absent(resources, here)
		if len(gone) == 0 {
			away = 0
		} else {
			away++
		}
		if away > giveUpAfter {
			cause := "deployed, but not there: " + strings.Join(gone, ", ")
			// The line of kubectl names no namespace, and what was applied in another one looks the same from here.
			text := cause + ". Something removed it after it was applied, or a command applied it in another namespace than " +
				k.NS + ", and a deploy waits only for its own. ploceus status -n " + k.NS + " shows what is there. " +
				"What was removed comes back with another deploy. For another namespace, take it out of the command or " +
				"manifest. A command that applies nothing here can get >&2: a deploy doesn't read what goes there."
			return kube.Quoted{Summary: cause, Text: text}
		}
		if len(mine) == 0 && len(gone) == 0 {
			return nil
		}
		if len(waiting) == 0 {
			if len(gone) > 0 || time.Since(steady) < steadyFor {
				time.Sleep(lookAgain)
				continue
			}
			return nil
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
		if lost > giveUpAfter || time.Now().After(deadline) {
			cause := "deployed, but not running: " + strings.TrimPrefix(line, "waiting for ")
			return kube.Quoted{Summary: cause, Text: cause + "\nKubernetes keeps trying, so it may still start by itself; ploceus status -n " + k.NS + " tells. Deploy again only when you changed something."}
		}
		time.Sleep(lookAgain)
	}
}

// workloadKinds are the workloads a deploy waits for, as Kubernetes calls them.
var workloadKinds = map[string]string{"deployment.apps": "Deployment", "statefulset.apps": "StatefulSet"}

// waitsFor says what workload a name that the commands applied stands for, and "" for anything else.
func waitsFor(resource string) string {
	group, _, grouped := strings.Cut(resource, "/")
	if !grouped {
		return ""
	}
	return workloadKinds[group]
}

// absent names what a deploy applied that the environment doesn't have at all, such as "shop (Deployment)".
func absent(resources []string, here map[string]bool) []string {
	var gone []string
	for _, r := range resources {
		if kind := waitsFor(r); kind != "" && !here[r] {
			_, name, _ := strings.Cut(r, "/")
			gone = append(gone, name+" ("+kind+")")
		}
	}
	return gone
}
