package main

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type workload struct {
	Kind     string
	Metadata struct {
		Name, Namespace, UID, ResourceVersion string
		Generation                            int
		Labels                                map[string]string
		Annotations                           map[string]string
	}
	Spec struct {
		Replicas *int
		Template struct {
			Spec struct {
				Containers []container
			}
		}
	}
	Status struct {
		ObservedGeneration, Replicas, ReadyReplicas, UpdatedReplicas int
		CurrentRevision, UpdateRevision                              string
	}
}

func (w workload) replicas() int {
	if w.Spec.Replicas == nil {
		return 1
	}
	return *w.Spec.Replicas
}

func (k kube) workloads() ([]workload, error) {
	var l struct{ Items []workload }
	err := k.get(&l, "deployments,statefulsets")
	return l.Items, err
}

// sleep scales to zero and remembers the count in the same patch, so an interrupted run can be repeated. It also cancels
// a wake that is still queued. The guard runs before each change; the janitor uses it to notice new activity.
func sleep(k kube, guard func() bool) (int, error) {
	return untilSettled(func() (int, error) { return sleepOnce(k, guard) })
}

func sleepOnce(k kube, guard func() bool) (int, error) {
	all, err := k.workloads()
	if err != nil {
		return 0, err
	}
	changed := 0
	var failures []error
	for _, w := range all {
		cancel := map[string]any{queuedKey: nil, messageKey: nil, needsKey: nil, wakingKey: nil}
		var zero *int
		switch {
		case w.replacedBy() != "": // it sleeps already, but has to go on sleeping when the laptop lets go
			if w.Metadata.Annotations[stayKey] != "" || w.Metadata.Labels[awakeLabel] == "true" {
				continue
			}
			cancel = map[string]any{stayKey: "true"}
		case w.queued():
		case w.replicas() == 0 || w.Metadata.Labels[awakeLabel] == "true":
			continue
		default:
			zero, cancel[replicasKey] = new(int), strconv.Itoa(w.replicas())
		}
		if guard != nil && !guard() {
			break
		}
		if err := k.annotate(w, cancel, zero); err != nil {
			failures = append(failures, err)
			continue
		}
		if w.replacedBy() == "" {
			changed++
		}
	}
	return changed, errors.Join(failures...)
}

func sleepWake(out io.Writer, ns, verb, repo string, wait bool) error {
	k, err := developer(ns)
	if err != nil {
		return err
	}
	if verb == "sleep" {
		n, err := sleep(k, nil)
		fmt.Fprintf(out, "sleep %s: %d workloads\n", ns, n)
		return err
	}
	if err := k.touch(); err != nil {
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
	k, err := developer(ns)
	if err != nil {
		return err
	}
	if err := infraStatus(k, out); err != nil {
		return err
	}
	all, err := k.workloads()
	if err != nil {
		return err
	}
	for _, w := range all {
		if w.stands() != "" {
			continue
		}
		asleep := ""
		if by := w.replacedBy(); by != "" {
			asleep = " " + describeSession(by)
		} else if w.asleep() {
			asleep = " asleep"
			if w.queued() {
				asleep = " queued: " + w.Metadata.Annotations[messageKey]
			}
		}
		fmt.Fprintf(out, "%s/%s %d/%d%s\n", w.Kind, w.Metadata.Name, w.Status.ReadyReplicas, w.replicas(), asleep)
	}
	hosts, err := k.run(nil, "get", "ingress", "-o", `jsonpath={range .items[*].spec.rules[*]}http://{.host}`+httpPort+`{"\n"}{end}`)
	fmt.Fprint(out, hosts)
	return err
}

func logs(out io.Writer, ns, name string) error {
	k, err := developer(ns)
	if err != nil {
		return err
	}
	if !nsPattern.MatchString(name) {
		return errors.New("logs needs a workload name")
	}
	kind := "deployment"
	if all, err := k.workloads(); err == nil {
		for _, w := range all {
			if w.Metadata.Name == name {
				kind = strings.ToLower(w.Kind)
			}
		}
	}
	if _, err := k.run(nil, "get", "job", name); err == nil {
		kind = "job"
	}
	text, err := k.run(nil, "logs", kind+"/"+name, "--tail=500", "--all-containers", "--all-pods", "--prefix", "--timestamps")
	fmt.Fprint(out, text)
	return err
}

// janitor runs in the cluster. Anything it cannot read or parse is left alone.
func janitor(out io.Writer) error {
	k, err := admin()
	if err != nil {
		return err
	}
	envs, err := k.environments()
	if err != nil {
		return err
	}
	p, err := readPolicy(k)
	if err != nil {
		return err
	}
	var failures []error
	for _, n := range envs {
		if n.Metadata.DeletionTimestamp != nil || n.Metadata.Labels[keepLabel] == "true" {
			continue
		}
		if err := tend(out, k.in(n.Metadata.Name), p, n); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", n.Metadata.Name, err))
		}
	}
	return errors.Join(failures...)
}
