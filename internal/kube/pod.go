package kube

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const crashLimit = 5 // restarts after which waiting longer makes no sense

// Shortage is why a pod has no node when the nodes are full, and not merely unfit for it.
const Shortage = "Shortage"

// DiskWait is the reason of the warning that a volume can't be attached to the node of the pod.
const DiskWait = "FailedAttachVolume"

type Pod struct {
	Metadata struct {
		Name              string
		CreationTimestamp string
		DeletionTimestamp *string
		UID               string
		ResourceVersion   string
		Labels            map[string]string
		OwnerReferences   []struct{ Kind, Name, UID string }
	}
	Status struct {
		Phase      string
		Conditions []struct{ Type, Status, Reason, Message, LastTransitionTime string }
		// Init containers come first, as they run first.
		InitContainerStatuses, ContainerStatuses []ContainerStatus
	}
}

type ContainerStatus struct {
	Name         string
	Ready        bool
	RestartCount int
	State        struct {
		Waiting    *struct{ Reason, Message string }
		Running    *struct{ StartedAt string }
		Terminated *Ended
	}
	LastState struct{ Terminated *Ended }
}

// Ended is what a container that stopped left behind: why, when it ran, and with what code.
type Ended struct {
	Reason, StartedAt, FinishedAt string
	ExitCode                      int
	Message                       string // the termination message, which the container wrote itself
}

// Trouble says why something does not run. Without a state there is none, or it is simply still starting.
type Trouble struct {
	State    string `json:"state"`  // for a list: No node, Can't start, Crashing, Not ready
	Reason   string `json:"reason"` // one line
	Hopeless bool   `json:"-"`      // waiting longer makes no sense for a deploy
	// Where it is, for who looks further: the word of Kubernetes or Shortage, and the container whose log tells more.
	Why, Pod, Container string `json:"-"`
}

func (p Pod) Trouble() Trouble {
	if p.Metadata.DeletionTimestamp != nil || p.Status.Phase == "Succeeded" {
		return Trouble{}
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status == "False" {
			t := Trouble{State: "No node", Reason: fmt.Sprintf("%s has no node: %s", p.Metadata.Name, c.Message)}
			if strings.Contains(c.Message, "Insufficient ") || strings.Contains(c.Message, "Too many pods") || strings.Contains(c.Message, "exceed max volume count") {
				t.Why = Shortage
			}
			return t
		}
	}
	for _, c := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		if c.Ready {
			continue
		}
		if w := c.State.Waiting; w != nil && slices.Contains([]string{"ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError"}, w.Reason) {
			return Trouble{State: "Can't start", Reason: fmt.Sprintf("%s cannot start: %s %s", p.Metadata.Name, w.Reason, w.Message), Why: w.Reason}
		}
		last := c.LastState.Terminated
		if last == nil && c.State.Terminated != nil && c.State.Terminated.ExitCode != 0 {
			last = c.State.Terminated
		}
		if last != nil && last.ExitCode != 0 {
			return Trouble{State: "Crashing", Reason: fmt.Sprintf("%s crashed %d times: %s", p.Metadata.Name, max(c.RestartCount, 1), whyEnded(last.Reason, last.ExitCode)),
				Hopeless: c.RestartCount >= crashLimit, Pod: p.Metadata.Name, Container: c.Name}
		}
	}
	return Trouble{}
}

func whyEnded(reason string, exitCode int) string {
	if reason == "OOMKilled" {
		return "out of memory, raise its memory limit"
	}
	return fmt.Sprintf("exit code %d", exitCode)
}

// Restarts says of the newest pods that run now how often a container had to start again, of the one that did so last.
func (w Workload) Restarts(pods []Pod) (text string) {
	since := ""
	for _, c := range w.running(pods) {
		if last := c.LastState.Terminated; c.RestartCount > 0 && last != nil && c.State.Running.StartedAt > since {
			text, since = fmt.Sprintf("%d times, last after %s", c.RestartCount, whyEnded(last.Reason, last.ExitCode)), c.State.Running.StartedAt
		}
	}
	return text
}

// UnprovenSince is when a container that may be between two crashes last started: one that restarted before, or one
// without a readiness probe, which looks fine until it exits. Empty when there is none.
func (w Workload) UnprovenSince(pods []Pod) (since string) {
	unprobed := w.Unprobed()
	for _, c := range w.running(pods) {
		if c.RestartCount > 0 || slices.Contains(unprobed, c.Name) {
			since = max(since, c.State.Running.StartedAt)
		}
	}
	return since
}

// running lists the containers of the newest pods that are ready and run, sidecars too.
func (w Workload) running(pods []Pod) (all []ContainerStatus) {
	for _, p := range w.Newest(pods) {
		for _, c := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			if c.Ready && c.State.Running != nil {
				all = append(all, c)
			}
		}
	}
	return all
}

// Of tells whether a pod belongs to a workload. Its name can't: that of shop-api starts with shop- too.
func (p Pod) Of(w Workload) bool {
	return slices.ContainsFunc(p.Metadata.OwnerReferences, func(o struct{ Kind, Name, UID string }) bool {
		return o.UID == w.Metadata.UID || w.Kind == "Deployment" && o.Kind == "ReplicaSet" && o.Name == w.Metadata.Name+"-"+p.Metadata.Labels["pod-template-hash"]
	})
}

// Newest picks the pods of the latest version of a workload: an older one that crashed says nothing about it. One that
// failed for good, such as an evicted one, stays behind while another takes its place; of a job only the last pod counts.
func (w Workload) Newest(pods []Pod) []Pod {
	var mine []Pod
	for _, p := range pods {
		if p.Of(w) && (w.Kind == "Job" || p.Status.Phase != "Failed") {
			mine = append(mine, p)
		}
	}
	slices.SortStableFunc(mine, func(a, b Pod) int { return strings.Compare(b.Metadata.CreationTimestamp, a.Metadata.CreationTimestamp) })
	if len(mine) == 0 {
		return nil
	}
	if w.Kind == "Job" {
		return mine[:1]
	}
	latest := mine[0].version()
	// An old pod that was made again is the latest one. When all of the latest run and the rollout still isn't over,
	// the version that hangs is another.
	stuck := w.Status.Replicas > w.Status.UpdatedReplicas && !slices.ContainsFunc(mine, func(p Pod) bool {
		_, ready := p.Runs()
		return p.version() == latest && !ready
	})
	return slices.DeleteFunc(mine, func(p Pod) bool {
		_, ready := p.Runs()
		return p.version() != latest && (!stuck || ready)
	})
}

// version is the label that differs per version of a Deployment or StatefulSet.
func (p Pod) version() string {
	return p.Metadata.Labels["pod-template-hash"] + p.Metadata.Labels["controller-revision-hash"]
}

// Trouble is that of its newest pods. When their status says nothing, the last warning about one that isn't ready does.
func (w Workload) Trouble(pods []Pod, events []Event) Trouble {
	newest := w.Newest(pods)
	for _, p := range newest {
		if t := p.Trouble(); t.State != "" {
			t.Hopeless = t.Hopeless && p.version() == newest[0].version() // which of the two is new isn't certain
			return t
		}
	}
	for _, c := range w.Status.Conditions { // a quota or a security rule refuses the pod
		if c.Type == "ReplicaFailure" && c.Status == "True" {
			return Trouble{State: "Can't start", Reason: c.Message}
		}
	}
	about := map[string]string{} // what isn't ready -> since when a warning still counts
	for _, p := range newest {
		if since, ready := p.Runs(); !ready {
			about[p.Metadata.UID] = since
		}
	}
	if len(newest) < w.Replicas() {
		// A StatefulSet tells about a refused pod in an event only. One from before its last pod was made is over.
		since := ""
		if len(newest) > 0 {
			since = newest[0].Metadata.CreationTimestamp
		}
		about[w.Metadata.UID] = since
	}
	var last Event
	own := map[string]Event{} // pod -> its last warning that isn't the timeout of a mount
	for _, e := range events {
		// One from before, such as a node or a volume that came late, is over.
		if since, ok := about[e.InvolvedObject.UID]; ok && e.At() >= since {
			if e.At() >= last.At() {
				last = e
			}
			if !e.mountTimeout() && e.At() >= own[e.InvolvedObject.UID].At() {
				own[e.InvolvedObject.UID] = e
			}
		}
	}
	// The timeout of a mount follows from what failed before it. A disk that isn't attached says more than the timeout.
	if before := own[last.InvolvedObject.UID]; last.mountTimeout() && before.Reason == DiskWait {
		last = before
	}
	if last.Message == "" {
		return Trouble{}
	}
	t := Trouble{State: "Not ready", Reason: last.Reason + ": " + last.Message}
	if last.Reason == DiskWait {
		t.Why = DiskWait // a disk can still come, so this stays as Hopeless as every "Not ready"
	}
	return t
}

func (e Event) mountTimeout() bool {
	return e.Reason == "FailedMount" && strings.HasPrefix(e.Message, "Unable to attach or mount volumes")
}

// Runs tells whether a pod needs no explanation, and else when it last got further: a node, or a container that started.
func (p Pod) Runs() (since string, ready bool) {
	ready = len(p.Status.ContainerStatuses) > 0
	for _, c := range p.Status.ContainerStatuses {
		ready = ready && c.Ready
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status == "True" {
			since = c.LastTransitionTime
		}
	}
	for _, c := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		if c.State.Running != nil {
			since = max(since, c.State.Running.StartedAt)
		}
		if c.State.Terminated != nil {
			since = max(since, c.State.Terminated.StartedAt)
		}
	}
	return since, ready || p.Metadata.DeletionTimestamp != nil || p.Status.Phase == "Succeeded"
}

// Troubles lists what keeps the pods of this environment from running. Those of a run say nothing about an
// application: a command that ends with an error is nobody's failed deploy.
func (k Cluster) Troubles() (all []string, err error) {
	var l struct{ Items []Pod }
	if err := k.Get(&l, "pods"); err != nil {
		return nil, err
	}
	for _, p := range l.Items {
		if p.Metadata.Labels[RunLabel] != "" {
			continue
		}
		if t := p.Trouble(); t.State != "" {
			all = append(all, t.Reason)
		}
	}
	return all, nil
}

// Narrate prints new troubles while something else waits; call the result to stop.
func (k Cluster) Narrate(out io.Writer) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		said := map[string]bool{}
		for {
			select {
			case <-stop:
				return
			case <-time.After(3 * time.Second):
			}
			all, _ := k.Troubles()
			for _, t := range all {
				if !said[t] {
					fmt.Fprintln(out, "  "+t)
					said[t] = true
				}
			}
		}
	}()
	return func() { close(stop); <-done }
}

// OneLine makes text from the cluster fit to show or keep: one line of at most size bytes once encoded.
func OneLine(s string, size int) string {
	s = strings.Map(func(r rune) rune { // a terminal would obey control characters
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	used, cut := 0, 0
	for i, r := range s {
		used += utf8.RuneLen(r)
		if r == '"' || r == '\\' {
			used++
		}
		if used <= size-len("…") {
			cut = i + utf8.RuneLen(r)
		}
	}
	if used > size {
		return s[:cut] + "…"
	}
	return s
}
