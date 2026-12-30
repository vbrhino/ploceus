package offload

// What a start waits for, and what ends the wait: everything that the status of the Job and of its pod can tell. No log
// is read here.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// whyLimit is the longest text of the cluster that is passed on, in bytes.
const whyLimit = 300

// unmadeLimit is how long a pod that a warning says can't start is waited for.
var unmadeLimit = 5 * time.Minute

type condition struct{ Type, Status, Reason, Message string }

type waitedJob struct {
	Metadata struct {
		UID         string
		Annotations map[string]string
	}
	Spec   struct{ Suspend *bool }
	Status struct {
		Active, Succeeded, Failed int
		Conditions                []condition
	}
}

type waitedContainer struct {
	Name  string
	State struct {
		Waiting *struct{ Reason, Message string }
		Running *struct{}
		// Ended holds no message, and that of a container that couldn't start is the only reason there is.
		Terminated *struct {
			Reason, Message string
			ExitCode        int
		}
	}
}

type waitedPod struct {
	Metadata struct {
		Name, CreationTimestamp, UID string
		DeletionTimestamp            *string
		OwnerReferences              []struct{ UID string }
	}
	Spec   struct{ NodeName string }
	Status struct {
		Phase, Reason, Message                   string
		Conditions                               []condition
		InitContainerStatuses, ContainerStatuses []waitedContainer
	}
}

// waiting is what a wait keeps from one look to the next.
type waiting struct {
	k          kube.Cluster
	run        Started
	short      string
	say        func(string)
	unplaced   time.Time // since when there is no pod, or none with a node
	pulling    time.Time // since when an image can't be pulled
	pull       string    // why not
	unmade     time.Time // since when a warning says its pod can't start
	unmadeWhy  string    // why that warning says
	unmadeTold string    // the warning last said
}

// gaveUp is why a run didn't start: more looks don't change it.
type gaveUp string

func (g gaveUp) Error() string { return string(g) }

// await comes back with the name of the pod once "io" and the command run in it.
func await(ctx context.Context, k kube.Cluster, run Started, short string, say func(string)) (string, error) {
	w := waiting{k: k, run: run, short: short, say: say}
	var unread time.Time
	tick := time.NewTicker(startLook)
	defer tick.Stop()
	for {
		pod, err := w.look()
		var over gaveUp
		switch {
		case ctx.Err() != nil:
			return "", fmt.Errorf("run %s didn't start: %w", run.ID, ctx.Err())
		case errors.As(err, &over):
			return "", fmt.Errorf("run %s didn't start: %w", run.ID, over)
		case err == nil:
			unread = time.Time{}
		case unread.IsZero():
			unread = time.Now()
		case time.Since(unread) >= unreadLimit:
			return "", fmt.Errorf("run %s can't be followed: %w", run.ID, clean{err})
		}
		if pod != "" {
			return pod, nil
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

// look gives the pod when it is ready, "" to look again, and a gaveUp when it never will be.
func (w *waiting) look() (string, error) {
	var job waitedJob
	switch err := w.k.Get(&job, "job", w.run.Job); {
	case err != nil && strings.Contains(err.Error(), "(NotFound)"):
		return "", gaveUp("its Job is gone: somebody stopped or removed it")
	case err != nil:
		return "", err
	case job.Metadata.UID != w.run.UID:
		return "", gaveUp("its Job is gone: another one has its name now")
	}
	var pods struct{ Items []waitedPod }
	if err := w.k.Get(&pods, "pods", "-l", kube.RunLabel+"="+w.short); err != nil {
		return "", err
	}
	var pod *waitedPod
	for i, p := range pods.Items {
		owned := slices.ContainsFunc(p.Metadata.OwnerReferences, func(o struct{ UID string }) bool { return o.UID == w.run.UID })
		if owned && (pod == nil || p.Metadata.CreationTimestamp > pod.Metadata.CreationTimestamp) {
			pod = &pods.Items[i]
		}
	}
	status, err := jobStatus(job)
	if err != nil {
		return "", err
	}
	if pod != nil {
		return w.pod(*pod, job, status.Over())
	}
	w.clearUnmade()
	switch {
	case status.Over():
		return "", gaveUp(cmp.Or(because(job.Status.Conditions, "Failed"), "its Job ended without a pod"))
	case job.Spec.Suspend != nil && *job.Spec.Suspend:
		w.unplaced, w.pulling = time.Time{}, time.Time{}
		if why := job.Metadata.Annotations[kube.MessageKey]; why != "" {
			w.say("waits its turn: " + kube.OneLine(why, whyLimit))
		}
		return "", nil
	}
	why, warned := "it has no pod yet", false
	if events, err := w.k.Events(); err == nil { // without them there is just less to tell
		for _, e := range events {
			if e.InvolvedObject.UID == w.run.UID && e.Type == "Warning" {
				why, warned = "it has no pod: "+kube.OneLine(e.Reason+": "+e.Message, whyLimit), true
				break
			}
		}
	}
	// A pod takes a moment to come: without a warning there is nothing to tell yet.
	return "", w.placing(why, warned)
}

// placing says why there is no node for the run, and gives up after unplacedLimit.
func (w *waiting) placing(why string, tell bool) error {
	if w.unplaced.IsZero() {
		w.unplaced = time.Now()
	}
	if tell {
		w.say(why)
	}
	if time.Since(w.unplaced) >= unplacedLimit {
		return gaveUp(fmt.Sprintf("after %s %s", unplacedLimit, why))
	}
	return nil
}

func (w *waiting) pod(p waitedPod, job waitedJob, over bool) (string, error) {
	// First: the containers of a pod that somebody stops end one by one, and that says nothing.
	if err := takenAway(p); err != nil {
		return "", err
	}
	all := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
	// A reason of its own, such as Evicted, says more than a container that stopped before that.
	reasoned := p.Status.Reason != ""
	if reasoned {
		if err := podOver(p, job, over); err != nil {
			return "", err
		}
	}
	if err := endedEarly(all); err != nil {
		return "", err
	}
	if !reasoned {
		if err := podOver(p, job, over); err != nil {
			return "", err
		}
	}
	if runningBoth(p) {
		return p.Metadata.Name, nil
	}
	if msg, no := noNode(p); no {
		w.pulling = time.Time{}
		w.clearUnmade()
		return "", w.placing("no node takes its pod: "+kube.OneLine(msg, whyLimit), true)
	}
	w.unplaced = time.Time{}
	pulling, unmadeWait, err := w.containerWaits(all)
	if err != nil {
		return "", err
	}
	return "", w.imageOrUnmade(p, pulling, unmadeWait)
}

func takenAway(p waitedPod) error {
	if p.Metadata.DeletionTimestamp == nil {
		return nil
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "DisruptionTarget" && c.Status == "True" {
			return gaveUp("the cluster took its pod away: " + because(p.Status.Conditions, "DisruptionTarget"))
		}
	}
	return gaveUp("its pod is being taken away: somebody stopped it")
}

func endedEarly(all []waitedContainer) error {
	for _, c := range all {
		t := c.State.Terminated
		if t == nil || (c.Name == "prepare" && t.ExitCode == 0) {
			continue
		}
		// "io" leaves without a source, and none is sent while the command can't be made: that is the reason then.
		if why := notMade(all); c.Name == "io" && t.ExitCode == 0 && why != "" {
			return gaveUp("the command couldn't start: " + why)
		}
		return gaveUp(ended(c.Name, t.ExitCode, t.Reason, t.Message))
	}
	return nil
}

func podOver(p waitedPod, job waitedJob, over bool) error {
	if !over && p.Status.Phase != "Failed" && p.Status.Phase != "Succeeded" {
		return nil
	}
	why := because(job.Status.Conditions, "Failed")
	if p.Status.Reason != "" {
		why = kube.OneLine(p.Status.Reason+": "+p.Status.Message, whyLimit)
	}
	return gaveUp(cmp.Or(why, "its pod ended before it was ready"))
}

func runningBoth(p waitedPod) bool {
	running := map[string]bool{}
	for _, c := range p.Status.ContainerStatuses {
		running[c.Name] = c.State.Running != nil
	}
	return running["io"] && running[kube.RunContainer]
}

func noNode(p waitedPod) (string, bool) {
	for _, c := range p.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status == "False" {
			return c.Message, true
		}
	}
	return "", false
}

func (w *waiting) containerWaits(all []waitedContainer) (pulling, unmade bool, err error) {
	for _, c := range all {
		waits := c.State.Waiting
		if waits == nil {
			continue
		}
		why := kube.OneLine(waits.Reason+": "+waits.Message, whyLimit)
		switch waits.Reason {
		case "InvalidImageName":
			return false, false, gaveUp("the image can't be pulled: " + why)
		case "ErrImagePull", "ImagePullBackOff":
			pulling = true
			// The reason of the failed pull says more than that of the pause after it.
			if waits.Reason == "ErrImagePull" || w.pull == "" {
				w.pull = why
			}
		default:
			if slices.Contains(notMadeReasons, waits.Reason) {
				w.say("its pod can't start yet: " + why)
			}
			if waits.Reason == "ContainerCreating" || waits.Reason == "PodInitializing" {
				unmade = true
			}
		}
	}
	return pulling, unmade, nil
}

func (w *waiting) imageOrUnmade(p waitedPod, pulling, unmadeWait bool) error {
	if !unmadeWait || pulling || !p.hasNode() {
		w.clearUnmade()
	}
	if unmadeWait && !pulling && p.hasNode() {
		w.warnUnmade(p)
	}
	if !pulling {
		w.pulling, w.pull = time.Time{}, ""
		if !w.unmade.IsZero() && time.Since(w.unmade) >= unmadeLimit {
			return gaveUp(fmt.Sprintf("after %s its pod can't start: %s", unmadeLimit, w.unmadeWhy))
		}
		return nil
	}
	if w.pulling.IsZero() {
		w.pulling = time.Now()
	}
	w.say("the image can't be pulled yet: " + w.pull)
	if time.Since(w.pulling) >= pullLimit {
		return gaveUp("the image can't be pulled: " + w.pull)
	}
	return nil
}

func (w *waiting) clearUnmade() {
	w.unmade = time.Time{}
	w.unmadeWhy, w.unmadeTold = "", ""
}

// warnUnmade follows the newest event of the pod: a warning keeps it from starting, and an event of progress ends that.
func (w *waiting) warnUnmade(p waitedPod) {
	events, err := w.k.Events()
	if err != nil {
		return
	}
	for _, e := range events {
		if e.InvolvedObject.UID != p.Metadata.UID {
			continue
		}
		switch e.Type {
		case "Normal":
			switch e.Reason {
			case "Pulling", "Pulled", "Created", "Started":
				w.clearUnmade()
				return
			}
		case "Warning":
			why := kube.OneLine(e.Reason+": "+e.Message, whyLimit)
			if w.unmade.IsZero() {
				w.unmade = time.Now()
			}
			w.unmadeWhy = why
			if why != w.unmadeTold {
				w.unmadeTold = why
				w.say("its pod can't start yet: " + why)
			}
			return
		}
	}
}

func (p waitedPod) hasNode() bool {
	if p.Spec.NodeName != "" {
		return true
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status == "True" {
			return true
		}
	}
	return false
}

// notMadeReasons are those of a container that the node can't make or start.
var notMadeReasons = []string{"CreateContainerConfigError", "CreateContainerError", "RunContainerError"}

// notMade says why the container of the command can't be made, empty when nothing says that.
func notMade(all []waitedContainer) string {
	for _, c := range all {
		if waits := c.State.Waiting; c.Name == kube.RunContainer && waits != nil && slices.Contains(notMadeReasons, waits.Reason) {
			return kube.OneLine(waits.Reason+": "+waits.Message, whyLimit)
		}
	}
	return ""
}

// ended says why a container that ended before the pod was ready did so.
func ended(container string, exit int, reason, message string) string {
	what := map[string]string{"prepare": "the program of Ploceus couldn't be put into the pod", "io": "the part that takes the source ended",
		kube.RunContainer: "the command couldn't start"}[container]
	why := fmt.Sprintf("exit code %d", exit)
	switch {
	case reason == "OOMKilled":
		why = "out of memory"
	case container == kube.RunContainer && (exit == 126 || exit == 127):
		why = "the image has no program that could start there, " + why
	case container == "io" && exit == 0:
		why = "no source came in time"
	}
	if message != "" {
		why += ": " + kube.OneLine(message, whyLimit)
	}
	return what + ": " + why
}

// because is why the condition of this type holds, empty when it doesn't.
func because(all []condition, kind string) string {
	for _, c := range all {
		if c.Type == kind && c.Status == "True" {
			return kube.OneLine(strings.Trim(c.Reason+": "+c.Message, ": "), whyLimit)
		}
	}
	return ""
}

// jobStatus is the status of the Job as kube knows it, which says whether it is over.
func jobStatus(j waitedJob) (status kube.JobStatus, err error) {
	raw, err := json.Marshal(j.Status)
	if err != nil {
		return status, err
	}
	return status, json.Unmarshal(raw, &status)
}
