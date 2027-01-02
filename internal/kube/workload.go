package kube

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ReplicasKey = "ploceus.dev/replicas"
	AwakeLabel  = "ploceus.dev/keep-awake"
)

const InfraRelease = "infra"

const (
	ReplacedKey = "ploceus.dev/replaced-by"
	SessionKey  = "ploceus.dev/session"
	StayKey     = "ploceus.dev/stay-asleep" // on W: the environment sleeps, so don't start W when it returns
	DevLabel    = "ploceus.dev/dev"         // on dev-W and its pods: the name of W

	// RunLabel is on the Job of a run and on its pod; its value is a short form of the name of the repository, which
	// nothing here needs.
	RunLabel      = "ploceus.dev/run"
	RunCommandKey = "ploceus.dev/run-command" // on the Job: what it runs
	RunByKey      = "ploceus.dev/run-by"      // on the Job: who started it
	RunAgentKey   = "ploceus.dev/run-agent"   // on the Job: "true" when a coding agent started it; left out for a person
	RunRepoKey    = "ploceus.dev/run-repo"    // on the Job: which repository it belongs to
	RunStartKey   = "ploceus.dev/run-start"   // on the Job and a fresh claim: tells the call that made it from another of the same name
	// RunContainer is the container of a run's pod that runs the command. Another one goes on after it, so the pod
	// outlives the command.
	RunContainer = "run"

	RunIDLength = 8
)

func (w Workload) ReplacedBy() string { return w.Metadata.Annotations[ReplacedKey] }

func (w Workload) Session() string { return w.Metadata.Annotations[SessionKey] }

func (w Workload) Stands() string { return w.Metadata.Labels[DevLabel] } // the workload it stands in for

type Container struct {
	Name           string
	Resources      struct{ Requests, Limits map[string]string }
	ReadinessProbe *struct{}
	RestartPolicy  string // "Always" on an init container: a sidecar
}

// Affinity is what the waker reads back of the node affinity it writes itself.
type Affinity struct {
	NodeAffinity struct {
		RequiredDuringSchedulingIgnoredDuringExecution struct {
			NodeSelectorTerms []struct{ MatchExpressions []struct{ Values []string } }
		}
	}
}

type Workload struct {
	Kind     string
	Metadata struct {
		Name, Namespace, UID, ResourceVersion string
		Generation                            int
		Labels                                map[string]string
		Annotations                           map[string]string
	}
	Spec struct {
		Replicas             *int
		VolumeClaimTemplates []struct{} // of a StatefulSet: one claim for each, per pod
		Template             struct {
			Metadata struct{ Labels map[string]string }
			Spec     struct {
				Affinity       *Affinity
				Containers     []Container
				InitContainers []Container
				Volumes        []struct{ PersistentVolumeClaim, Ephemeral *struct{} }
			}
		}
	}
	Status struct {
		ObservedGeneration, Replicas, ReadyReplicas, UpdatedReplicas int
		CurrentRevision, UpdateRevision                              string
		Conditions                                                   []struct{ Type, Status, Message string }
	}
}

func (w Workload) Replicas() int {
	if w.Spec.Replicas == nil {
		return 1
	}
	return *w.Spec.Replicas
}

// Ready is how many pods serve now. A wake has a status of before it: the old pods are gone and the new one doesn't exist
// yet, while the status still counts the old ones. Only a waking workload is read that way: a write of the waker raises
// the generation of a Deployment too, and a service that runs would drop to 0 for a moment each time it writes one.
func (w Workload) Ready() int {
	if w.Waking() && w.Status.ObservedGeneration < w.Metadata.Generation {
		return 0
	}
	return w.Status.ReadyReplicas
}

// Unprobed names the containers without a readiness probe. Kubernetes calls those ready as soon as they start. A sidecar
// among the init containers doesn't count: the app it serves says when it can work. A job is never ready, it ends.
func (w Workload) Unprobed() (names []string) {
	if w.Kind == "Job" {
		return nil
	}
	for _, c := range w.Spec.Template.Spec.Containers {
		if c.ReadinessProbe == nil {
			names = append(names, c.Name)
		}
	}
	return names
}

func (k Cluster) Workloads() ([]Workload, error) {
	var l struct{ Items []Workload }
	err := k.Get(&l, "deployments,statefulsets")
	return l.Items, err
}

func ResourceName(kind, name string) string {
	switch kind {
	case "Job":
		return "job.batch/" + name
	case "PersistentVolumeClaim":
		return "persistentvolumeclaim/" + name
	}
	return strings.ToLower(kind) + ".apps/" + name
}

const (
	QueuedKey  = "ploceus.dev/wake-requested"
	WakingKey  = "ploceus.dev/waking"
	MessageKey = "ploceus.dev/wake-message"
	NeedsKey   = "ploceus.dev/wake-needs" // the value of wake-requested it belongs to, then the infra to wait for
)

func (w Workload) ID() string { return w.Metadata.Namespace + "/" + w.Kind + "/" + w.Metadata.Name }

func (w Workload) Infra() bool {
	return w.Metadata.Annotations["meta.helm.sh/release-name"] == InfraRelease
}

func (w Workload) Queued() bool { return w.Metadata.Annotations[QueuedKey] != "" && w.Asleep() }

func (w Workload) Waking() bool { return w.Metadata.Annotations[WakingKey] != "" }

func (w Workload) Asleep() bool {
	return w.Metadata.Annotations[ReplicasKey] != "" && w.ReplacedBy() == ""
}

// ErrChanged means somebody else changed the workload since it was read: read again and decide again.
var ErrChanged = errors.New("changed in the meantime")

// UntilSettled repeats an idempotent pass over the workloads as long as some of them changed under its hands.
func UntilSettled(pass func() (int, error)) (int, error) {
	total := 0
	for attempt := 1; ; attempt++ {
		n, err := pass()
		total += n
		if !errors.Is(err, ErrChanged) || attempt == 10 {
			return total, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (k Cluster) Annotate(w Workload, annotations map[string]any, replicas *int) error {
	change := map[string]any{"metadata": map[string]any{"annotations": annotations, "resourceVersion": w.Metadata.ResourceVersion}}
	if replicas != nil {
		change["spec"] = map[string]any{"replicas": *replicas}
	}
	return k.Patch(w, "merge", change)
}

func (k Cluster) Patch(w Workload, how string, change map[string]any) error {
	raw, err := json.Marshal(change)
	if err != nil {
		return err
	}
	object, stdin := []string{w.Kind, w.Metadata.Name}, []byte(nil)
	// By name kubectl reads the object first, and the waker may list and patch Jobs, not get one. Given a manifest it
	// patches at once.
	if w.Kind == "Job" {
		object = []string{"-f", "-"}
		if stdin, err = json.Marshal(map[string]any{"apiVersion": "batch/v1", "kind": w.Kind, "metadata": map[string]string{"name": w.Metadata.Name, "namespace": w.Metadata.Namespace}}); err != nil {
			return err
		}
	}
	args := append(append([]string{"patch"}, object...), "--type="+how, "-p", string(raw))
	_, err = k.In(w.Metadata.Namespace).Run(stdin, args...)
	if err != nil && strings.Contains(err.Error(), "Conflict") {
		return ErrChanged
	}
	return err
}

// JobStatus is how far a Job is.
type JobStatus struct {
	Active, Ready, Succeeded, Failed int
	Conditions                       []struct{ Type, Status string }
}

// Over says whether the Job is over; the command of a pod that is being deleted can still go on then. A Job that never
// got a pod, as a quota refused it, counts none that failed: only its condition tells. One with a pod still active goes
// on, whatever the pods before it did.
func (s JobStatus) Over() bool {
	return s.Active == 0 && s.Succeeded+s.Failed > 0 || slices.ContainsFunc(s.Conditions, func(c struct{ Type, Status string }) bool {
		return (c.Type == "Failed" || c.Type == "Complete") && c.Status == "True"
	})
}

// Logs gives the last lines of every pod of a deployment, statefulset or job; of a run, by the name of its Job or its
// id, those of its command alone.
func (k Cluster) Logs(name string, lines int) (string, error) {
	if !NamePattern.MatchString(name) {
		return "", errors.New("logs needs a workload name")
	}
	kind := "deployment"
	var found *Workload // nil: it couldn't be read, so a refusal of its logs stays one
	if all, err := k.Workloads(); err == nil {
		for _, w := range all {
			if w.Metadata.Name == name {
				kind, found = strings.ToLower(w.Kind), &w
			}
		}
	}
	type jobInfo struct {
		Metadata struct {
			Name, UID string
			Labels    map[string]string
		}
		Spec   struct{ Suspend bool }
		Status JobStatus
	}
	var job jobInfo
	run := false
	if text, err := k.Run(nil, "get", "job", name, "-o", "json"); err == nil {
		kind, found = "job", &Workload{Kind: "Job"}
		if json.Unmarshal([]byte(text), &job) == nil {
			_, run = job.Metadata.Labels[RunLabel]
		}
	} else if found == nil && isRunID(name) {
		var jobs struct{ Items []jobInfo }
		if err := k.Get(&jobs, "jobs", "-l", RunLabel); err != nil {
			return "", err
		}
		var names []string
		for _, j := range jobs.Items {
			if strings.HasPrefix(j.Metadata.UID, name) {
				job, names = j, append(names, j.Metadata.Name)
			}
		}
		if len(names) > 1 {
			return "", NoPod{Why: fmt.Sprintf("more than one run has the id %s: give logs the name of one of these Jobs: %s", name, strings.Join(names, ", "))}
		}
		if len(names) == 1 {
			kind, found, run, name = "job", &Workload{Kind: "Job"}, true, names[0]
		}
	}
	containers := []string{"--all-containers", "--all-pods", "--prefix"}
	if run {
		containers = []string{"-c", RunContainer}
	}
	// Without a pod kubectl waits for one by watching. There is nothing to wait for here, and the server may not watch.
	args := append([]string{"logs", kind + "/" + name, "--tail=" + strconv.Itoa(lines)}, containers...)
	out, err := k.Run(nil, append(args, "--timestamps", "--pod-running-timeout=1ms")...)
	if found != nil && err != nil && (Forbidden(err) || strings.Contains(err.Error(), "timed out waiting for the condition")) {
		switch {
		case run && job.Status.Over():
			return "", NoPod{Why: "the pod of this run is gone, and its log with it"}
		case run && job.Spec.Suspend:
			return "", NoPod{Why: "this run waits, so there is no log yet"}
		case run:
			return "", NoPod{Why: "this run has no pod yet, so there is no log yet"}
		}
		return "", k.noPod(name, *found)
	}
	return out, err
}

func isRunID(name string) bool {
	if len(name) != RunIDLength {
		return false
	}
	for _, c := range name {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// NoPod says in our own words why there is no pod to read logs of. Where a command of Ploceus helps, Tool names it: a
// person types it, an agent has a tool of that name.
type NoPod struct{ Why, Tool, NS, Then string }

func (e NoPod) Error() string {
	if e.Tool == "" {
		return e.Why
	}
	return fmt.Sprintf("%s; \"ploceus %s -n %s\" %s", e.Why, e.Tool, e.NS, e.Then)
}

// ForAgent is Error for who has tools and no shell.
func (e NoPod) ForAgent() string {
	if e.Tool == "" {
		return e.Why
	}
	return e.Why + "; " + e.Tool + " " + e.Then
}

func (k Cluster) noPod(name string, w Workload) NoPod {
	switch {
	case w.Kind == "Job": // status lists no job but a run, an ended one can have lost its pod, and a deploy leaves an unchanged one
		return NoPod{Why: name + " is a job without a pod: none has started yet, or it was removed; to run it anew, delete the job with kubectl and deploy its repository again"}
	case w.ReplacedBy() != "":
		return NoPod{Why: name + " runs on a laptop, so it has no pod here; its output is in the terminal of the command that replaced it"}
	case w.Asleep() && !w.Queued():
		return NoPod{name + " sleeps", "wake", k.NS, "starts it"}
	case w.Replicas() == 0 && !w.Asleep():
		return NoPod{Why: name + " is scaled to 0, so it has no pod; set its replicas and deploy its repository again"}
	}
	return NoPod{name + " has no pod yet", "status", k.NS, "shows how far it is"}
}

// PrintLogs writes what "ploceus logs" shows of a workload.
func (k Cluster) PrintLogs(out io.Writer, name string) error {
	text, err := k.Logs(name, 500)
	fmt.Fprint(out, text)
	return err
}

// CrashLog gives what a container wrote before it ended the last time, or writes now when there is nothing from before.
func (k Cluster) CrashLog(pod, container string) string {
	args := []string{"logs", pod, "-c", container, "--tail=500"}
	for _, which := range [][]string{{"--previous"}, nil} {
		text, err := k.Run(nil, append(args, which...)...)
		// An ended container that hasn't started again has none before it: it is removed, and kubectl says so with exit code 0.
		// While it starts again, the run before can come out empty, also with exit code 0.
		if err == nil && strings.TrimSpace(text) != "" && !strings.HasPrefix(text, "unable to retrieve container logs") {
			return text
		}
	}
	return "" // without it there is just less to tell
}
