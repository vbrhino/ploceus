// Package runs says which Jobs of an environment are runs: those with the label kube.RunLabel, and how each of them
// stands, and stops one. Whoever shows runs hands it what it read; only Stop asks the cluster.
package runs

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// keptEnds is how many runs that are over are still shown, the newest first.
const keptEnds = 5

// whyLimit is the longest reason for waiting that is shown, in bytes.
const whyLimit = 300

// goneAfter is how long past the end of its grace a pod is believed when it says that its command runs: one on a
// machine that is gone says so for ever.
const goneAfter = 5 * time.Minute

// The states of a run.
const (
	Queued      = "queued"
	Starting    = "starting"
	Running     = "running"
	Ended       = "ended"
	OutOfMemory = "out of memory"
	Lost        = "lost"
)

// Job is what a run needs of the Job it runs in.
type Job struct {
	Metadata struct {
		Name, UID, ResourceVersion, CreationTimestamp string
		Annotations                                   map[string]string
	}
	Spec   struct{ Suspend *bool }
	Status kube.JobStatus
}

// Run is one command somebody ran in an environment.
type Run struct {
	ID      string `json:"id" doc:"the first 8 characters of the UID of its Job"`
	Job     string `json:"job" doc:"the Job it runs in"`
	Repo    string `json:"repo" doc:"the repository it belongs to; empty when its Job doesn't say"`
	Command string `json:"command" doc:"what it runs; empty when its Job doesn't say"`
	By      string `json:"by" doc:"who started it; empty when its Job doesn't say"`
	Agent   bool   `json:"agent,omitempty" doc:"started through a coding agent, not checked"`
	State   string `json:"state" enum:"queued,starting,running,ended,out of memory,lost"`
	Exit    *int   `json:"exit,omitempty" doc:"the exit code of the command; left out as long as it has none"`
	Started string `json:"started" doc:"when the command began; empty when that isn't known"`
	Ended   string `json:"ended" doc:"when the command ended; empty while it goes on, or when that isn't known"`
	Why     string `json:"why" doc:"why it waits; empty when it doesn't"`
	Tests   *Tests `json:"tests,omitempty" doc:"what the reports of the run say of its tests; left out while it goes on, and when no test was read"`
}

// From says what these Jobs are and how each of them stands: newest first, everything that hasn't ended and at most
// keptEnds of what has. pods holds the pods of the environment, those of runs among them.
func From(jobs []Job, pods []kube.Pod, now time.Time) []Run {
	jobs = slices.Clone(jobs)
	slices.SortFunc(jobs, func(a, b Job) int { // newest first, and of the same moment in name order
		if by := strings.Compare(b.Metadata.CreationTimestamp, a.Metadata.CreationTimestamp); by != 0 {
			return by
		}
		return strings.Compare(a.Metadata.Name, b.Metadata.Name)
	})
	list, ends := []Run{}, 0
	for _, j := range jobs {
		r := Run{ID: id(j), Job: j.Metadata.Name,
			Repo: j.Metadata.Annotations[kube.RunRepoKey], Command: j.Metadata.Annotations[kube.RunCommandKey], By: j.Metadata.Annotations[kube.RunByKey], Agent: agent(j)}
		r.State, r.Exit, r.Started, r.Ended = stand(j, newest(j.Metadata.UID, pods), now)
		if r.Exit != nil { // its command ended, so the pod has the container that says so
			r.Tests = testsOf(command(newest(j.Metadata.UID, pods)).State.Terminated.Message)
		}
		if r.State == Queued {
			r.Why = kube.OneLine(j.Metadata.Annotations[kube.MessageKey], whyLimit)
		}
		if over(r.State) {
			if ends == keptEnds {
				continue
			}
			ends++
		}
		list = append(list, r)
	}
	return list
}

// Open are the runs that go on, and those held: their command ended while the pod holds its log and the Job isn't
// over. A run whose Job is over goes on for as long as its command still runs.
func Open(jobs []Job, pods []kube.Pod, now time.Time) (unfinished, held []Run) {
	for _, j := range jobs {
		state, _, _, _ := stand(j, newest(j.Metadata.UID, pods), now)
		if j.Over() && state != Running {
			continue
		}
		r := Run{ID: id(j), Job: j.Metadata.Name, Repo: j.Metadata.Annotations[kube.RunRepoKey], By: j.Metadata.Annotations[kube.RunByKey], Agent: agent(j)}
		if r.State = state; over(state) {
			held = append(held, r)
		} else {
			unfinished = append(unfinished, r)
		}
	}
	return unfinished, held
}

// agent says whether a coding agent started the run of this Job.
func agent(j Job) bool { return j.Metadata.Annotations[kube.RunAgentKey] == "true" }

// Starter is who started a run, in words: the name, cut to limit bytes, and that it was through an agent. Empty for a
// run of a person that names nobody.
func Starter(r Run, limit int) string {
	by := kube.OneLine(r.By, limit)
	switch {
	case !r.Agent:
		return by
	case by == "":
		return "an agent"
	}
	return by + ", through an agent"
}

// lingers says whether a pod of a Job that is over can still run the command it says it runs. Kubernetes calls a Job
// failed as soon as its pod is being deleted or its deadline passes, while the command has its grace to end. A time that
// can't be read counts as not past.
func lingers(pod *kube.Pod, now time.Time) bool {
	if pod.Metadata.DeletionTimestamp == nil {
		return true
	}
	end, err := time.Parse(time.RFC3339, *pod.Metadata.DeletionTimestamp)
	return err != nil || now.Sub(end) <= goneAfter
}

// Find is the Job of the run with this id.
func Find(jobs []Job, run string) (Job, error) {
	switch found := withID(jobs, run); len(found) {
	case 0:
		return Job{}, ErrNone
	case 1:
		return found[0], nil
	default:
		return Job{}, fmt.Errorf("%d runs have the id %s", len(found), run)
	}
}

func withID(jobs []Job, run string) []Job {
	var found []Job
	for _, j := range jobs {
		if id(j) == run {
			found = append(found, j)
		}
	}
	return found
}

// Pod is the pod of the Job with this UID, nil without one.
func Pod(uid string, pods []kube.Pod) *kube.Pod { return newest(uid, pods) }

// ID is what a run with this UID of a Job is called.
func ID(uid string) string { return uid[:min(kube.RunIDLength, len(uid))] }

// id is what a run is called.
func id(j Job) string { return ID(j.Metadata.UID) }

// over says whether a run is done with, whatever it did.
func over(state string) bool {
	return state == Ended || state == OutOfMemory || state == Lost
}

// Over says whether Kubernetes has the Job down as over. Its command can still go on, see Open.
func (j Job) Over() bool { return j.Status.Over() }

// newest is the pod of the Job, of several the last one made. A pod's owner names the Job by UID, its name doesn't:
// that of a pod of another Job can be the same.
func newest(uid string, pods []kube.Pod) *kube.Pod {
	var found *kube.Pod
	for i, p := range pods {
		if !slices.ContainsFunc(p.Metadata.OwnerReferences, func(o struct{ Kind, Name, UID string }) bool { return o.UID == uid }) {
			continue
		}
		if found == nil || p.Metadata.CreationTimestamp > found.Metadata.CreationTimestamp {
			found = &pods[i]
		}
	}
	return found
}

// stand is how a run stands, from its container and not from its Job: another container of the pod goes on after the
// command, so the Job can still run while the command ended long ago. A pod that is being deleted still runs what it
// runs, but not for ever: long past its grace it says nothing any more. Without a container that ran, the Job says how
// far it is.
func stand(j Job, pod *kube.Pod, now time.Time) (state string, exit *int, started, ended string) {
	if c := command(pod); c != nil {
		if t := c.State.Terminated; t != nil {
			if t.Reason == "OOMKilled" {
				return OutOfMemory, &t.ExitCode, t.StartedAt, t.FinishedAt
			}
			return Ended, &t.ExitCode, t.StartedAt, t.FinishedAt
		}
		if c.State.Running != nil && (!j.Over() || lingers(pod, now)) {
			return Running, nil, c.State.Running.StartedAt, ""
		}
	}
	switch {
	case j.Over():
		return Lost, nil, "", ""
	case j.Spec.Suspend != nil && *j.Spec.Suspend:
		return Queued, nil, "", ""
	}
	return Starting, nil, "", ""
}

// command is the container that runs the command of a run, nil when the pod has none.
func command(pod *kube.Pod) *kube.ContainerStatus {
	if pod == nil {
		return nil
	}
	for i, c := range pod.Status.ContainerStatuses {
		if c.Name == kube.RunContainer {
			return &pod.Status.ContainerStatuses[i]
		}
	}
	return nil
}
