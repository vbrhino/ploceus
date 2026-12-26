package lifetime

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
)

// PutToSleep is "ploceus sleep".
func PutToSleep(out io.Writer, k kube.Cluster) error {
	n, err := Sleep(k, nil)
	fmt.Fprintf(out, "sleep %s: %d workloads\n", k.NS, n)
	return err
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
			text, err := k.Run(nil, "rollout", "restart", strings.ToLower(w.Kind)+"/"+name)
			fmt.Fprint(out, text)
			return errors.Join(err, k.Touch())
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
	p, err := ReadPolicy(k)
	if err != nil {
		return err
	}
	var failures []error
	for _, n := range envs {
		if n.Metadata.DeletionTimestamp != nil || n.Metadata.Labels[kube.KeepLabel] == "true" {
			continue
		}
		if err := tend(out, k.In(n.Metadata.Name), p, n); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", n.Metadata.Name, err))
		}
	}
	return errors.Join(failures...)
}
