package main

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// sleep scales to zero and remembers the count in the same patch, so an interrupted run can be repeated. It also cancels
// a wake that is still queued. The guard runs before each change; the janitor uses it to notice new activity.
func sleep(k kube.Cluster, guard func() bool) (int, error) {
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

func sleepWake(out io.Writer, ns, verb, repo string, wait bool) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if verb == "sleep" {
		n, err := sleep(k, nil)
		fmt.Fprintf(out, "sleep %s: %d workloads\n", ns, n)
		return err
	}
	if err := k.Touch(); err != nil {
		return err
	}
	n, err := requestWake(k, repo)
	fmt.Fprintf(out, "wake %s: %d workloads queued\n", ns, n)
	if err != nil || !wait {
		return err
	}
	if repo == "" {
		return awaitWake(k, out, everything)
	}
	use, err := readInfraUse(k)
	if err != nil {
		return err
	}
	return awaitWake(k, out, use.ofWake(repo))
}

func status(out io.Writer, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if err := infraStatus(k, out); err != nil {
		return err
	}
	all, err := k.Workloads()
	if err != nil {
		return err
	}
	for _, w := range all {
		if w.Stands() != "" {
			continue
		}
		asleep := ""
		if by := w.ReplacedBy(); by != "" {
			asleep = " " + describeSession(by)
		} else if w.Asleep() {
			asleep = " asleep"
			if w.Queued() {
				asleep = " queued: " + w.Metadata.Annotations[kube.MessageKey]
			}
		}
		fmt.Fprintf(out, "%s/%s %d/%d%s\n", w.Kind, w.Metadata.Name, w.Status.ReadyReplicas, w.Replicas(), asleep)
	}
	hosts, err := k.Run(nil, "get", "ingress", "-o", `jsonpath={range .items[*].spec.rules[*]}http://{.host}`+config.HTTPPort+`{"\n"}{end}`)
	fmt.Fprint(out, hosts)
	return err
}

func logs(out io.Writer, ns, name string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if !kube.NamePattern.MatchString(name) {
		return errors.New("logs needs a workload name")
	}
	kind := "deployment"
	if all, err := k.Workloads(); err == nil {
		for _, w := range all {
			if w.Metadata.Name == name {
				kind = strings.ToLower(w.Kind)
			}
		}
	}
	if _, err := k.Run(nil, "get", "job", name); err == nil {
		kind = "job"
	}
	text, err := k.Run(nil, "logs", kind+"/"+name, "--tail=500", "--all-containers", "--all-pods", "--prefix", "--timestamps")
	fmt.Fprint(out, text)
	return err
}

// janitor runs in the cluster. Anything it cannot read or parse is left alone.
func janitor(out io.Writer) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	envs, err := k.Environments()
	if err != nil {
		return err
	}
	p, err := readPolicy(k)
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
