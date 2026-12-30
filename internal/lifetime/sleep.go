package lifetime

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

// PutToSleep is "ploceus sleep".
func PutToSleep(out io.Writer, k kube.Cluster) error {
	n, err := Sleep(k, nil)
	fmt.Fprintf(out, "sleep %s: %d workloads\n", k.NS, n)
	sayRuns(out, k)
	return err
}

// Unfinished counts the Jobs with the label of a run that go on.
func Unfinished(k kube.Cluster) (int, error) {
	var jobs struct{ Items []runs.Job }
	if err := k.Get(&jobs, "jobs", "-l", kube.RunLabel); err != nil {
		return 0, err
	}
	return len(slices.DeleteFunc(jobs.Items, runs.Job.Over)), nil
}

// sayRuns says how many runs go on: sleeping leaves them be.
func sayRuns(out io.Writer, k kube.Cluster) {
	switch n, err := Unfinished(k); {
	case err != nil:
		fmt.Fprintf(out, "whether runs go on there is unknown: %v\n", err)
	case n == 0:
	case n == 1:
		fmt.Fprintln(out, "1 run goes on there")
	default:
		fmt.Fprintf(out, "%d runs go on there\n", n)
	}
}

// Sleep scales to zero and remembers the count in the same patch, so an interrupted run can be repeated. It also cancels
// a wake that is still queued. The guard runs before each change; the janitor uses it to notice new activity.
func Sleep(k kube.Cluster, guard func() bool) (int, error) {
	return kube.UntilSettled(func() (int, error) { return sleepOnce(k, guard) })
}

func sleepOnce(k kube.Cluster, guard func() bool) (int, error) {
	all, err := k.Workloads()
	if err != nil {
		return 0, err
	}
	changed := 0
	var failures []error
	for _, w := range all {
		cancel := map[string]any{kube.QueuedKey: nil, kube.MessageKey: nil, kube.NeedsKey: nil, kube.WakingKey: nil}
		var zero *int
		switch {
		case w.ReplacedBy() != "": // it sleeps already, but has to go on sleeping when the laptop lets go
			if w.Metadata.Annotations[kube.StayKey] != "" || w.Metadata.Labels[kube.AwakeLabel] == "true" {
				continue
			}
			cancel = map[string]any{kube.StayKey: "true"}
		case w.Queued():
		case w.Replicas() == 0 || w.Metadata.Labels[kube.AwakeLabel] == "true":
			continue
		default:
			zero, cancel[kube.ReplicasKey] = new(int), strconv.Itoa(w.Replicas())
		}
		if guard != nil && !guard() {
			break
		}
		if err := k.Annotate(w, cancel, zero); err != nil {
			failures = append(failures, err)
			continue
		}
		if w.ReplacedBy() == "" {
			changed++
		}
	}
	return changed, errors.Join(failures...)
}

func Restart(out io.Writer, name, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	return RestartIn(out, k, name)
}

// RestartIn restarts a workload with a cluster that the caller opened, and so with its time limit.
func RestartIn(out io.Writer, k kube.Cluster, name string) error {
	all, err := k.Workloads()
	if err != nil {
		return err
	}
	for _, w := range all {
		if w.Metadata.Name == name {
			used := k.Touch() // first: nothing starts in an environment that is being deleted
			var gone kube.Deleting
			if errors.As(used, &gone) {
				return used
			}
			text, err := k.Run(nil, "rollout", "restart", strings.ToLower(w.Kind)+"/"+name)
			fmt.Fprint(out, text)
			return errors.Join(err, used)
		}
	}
	var job struct {
		Metadata struct{ Labels map[string]string }
	}
	if k.Get(&job, "job", name) == nil {
		if _, run := job.Metadata.Labels[kube.RunLabel]; run {
			return errors.New("a run can't be restarted")
		}
	}
	return fmt.Errorf("no workload %q in %s", name, k.NS)
}

// Janitor runs in the cluster. Anything it cannot read or parse is left alone.
func Janitor(out io.Writer) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	k.Limit = kube.RunLimit
	return janitor(out, k)
}

func janitor(out io.Writer, k kube.Cluster) error {
	envs, err := k.Environments()
	if err != nil {
		return err
	}
	p, unread := ReadPolicy(k)
	var failures []error
	for _, n := range envs {
		if n.Metadata.DeletionTimestamp != nil {
			continue
		}
		var err error
		if unread == nil {
			err = tend(out, k.In(n.Metadata.Name), p, n)
		} else { // nothing is decided by it, and a claim is given back all the same
			_, err = reclaim(out, k.In(n.Metadata.Name), n)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", n.Metadata.Name, err))
		}
	}
	return errors.Join(append(failures, unread)...)
}
