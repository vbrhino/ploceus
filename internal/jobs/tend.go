package jobs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	slots     = 4                // Jobs that go on at the same time in the cluster: the builder has one gigabyte
	kept      = 3                // ended Jobs of one repository in one environment
	staleFor  = 20 * time.Second // then the entry of a Job that no container renews is renewed
	tendEvery = 5 * time.Second
)

// Pod is a pod of a Job as far as we read it.
type Pod struct {
	Metadata struct {
		Name   string
		Labels map[string]string
	}
	Status struct {
		Reason, Message       string
		InitContainerStatuses []containerStatus
		ContainerStatuses     []containerStatus
	}
	trouble string // why it can't start
}

// podsOf reads pods of Jobs, and of each what keeps it from starting.
func podsOf(k kube.Cluster, selector string) ([]Pod, error) {
	var l struct{ Items []json.RawMessage }
	if err := k.In(Namespace).Get(&l, "pods", "-l", selector); err != nil {
		return nil, err
	}
	pods := make([]Pod, len(l.Items))
	for i, raw := range l.Items {
		var other kube.Pod
		if err := errors.Join(json.Unmarshal(raw, &pods[i]), json.Unmarshal(raw, &other)); err != nil {
			return nil, err
		}
		if t := other.Trouble(); t.State == "No node" || t.State == "Can't start" {
			pods[i].trouble = t.Reason
		}
	}
	return pods, nil
}

// state says whether a container has started, and whether it ended.
func (p Pod) state(container string) (started, over bool) {
	for _, c := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		if c.Name == container {
			return c.State.Running != nil || c.State.Terminated != nil, c.State.Terminated != nil
		}
	}
	return false, false
}

// running is the container that runs, empty between two of them.
func (p Pod) running() string {
	for _, c := range containers {
		if started, over := p.state(c); started && !over {
			return c
		}
	}
	return ""
}

type containerStatus struct {
	Name  string
	State struct {
		Waiting, Running *struct{}
		Terminated       *struct {
			Reason, Message string
			ExitCode        int
		}
	}
}

// account is a ServiceAccount of the Jobs of an environment.
type account struct {
	Metadata struct {
		Name   string
		Labels map[string]string
	}
}

// seen is what a round of tend read. An environment without entries is one whose record could not be read.
type seen struct {
	jobs     []Job
	accounts []account
	envs     []kube.Namespace
	pods     []Pod
	entries  map[string]map[string]kube.Attempt // environment -> repository
}

// claim is an entry to write for a Job; uid and entry tell the Job and its claim from later ones under the same name.
type claim struct{ ns, repo, job, reason, uid, entry string }

func (j Job) claim(reason string) claim {
	return claim{j.Metadata.Labels[envLabel], j.repo(), j.Metadata.Name, reason, j.Metadata.UID, j.Metadata.Annotations[entryNote]}
}

type todo struct {
	release, delete, closed, accounts []string
	renew, end                        []claim
	cancelled, dropped                []claim // ends that say who cancelled; a dropped Job is deleted after it
	signal                            []target
}

// wantsEntry says whether a Job has something to do with the entry of its repository: it waits or fetches, so that
// nobody else renews it, it was cancelled, or it ended and its end may be missing.
func wantsEntry(j Job, pods []Pod) bool {
	if j.kind() != Deploy {
		return false
	}
	if !j.goesOn() {
		return j.Metadata.Annotations[closedNote] == ""
	}
	return j.cancelledBy() != "" || !building(podOf(j, pods))
}

func podOf(j Job, pods []Pod) *Pod {
	i := slices.IndexFunc(pods, func(p Pod) bool {
		// The pod of a deleted Job of this name lives on for a while. Kubernetes labels each with the UID of its Job.
		uid := p.Metadata.Labels["batch.kubernetes.io/controller-uid"]
		return p.Metadata.Labels["job-name"] == j.Metadata.Name && (uid == "" || uid == j.Metadata.UID)
	})
	if i < 0 {
		return nil
	}
	return &pods[i]
}

// building says whether the container that takes up the entry has started.
func building(p *Pod) bool {
	return p != nil && slices.ContainsFunc(p.Status.InitContainerStatuses, func(c containerStatus) bool {
		return c.Name == "build" && c.State.Waiting == nil && (c.State.Running != nil || c.State.Terminated != nil)
	})
}

// plan decides what a round does.
func plan(s seen, now time.Time) (t todo) {
	var waiting []Job
	ended, going := map[string][]Job{}, 0
	for _, j := range s.jobs {
		// In a closed environment the server may write no entry, so its Jobs go as those of one that is gone.
		if n, there := EnvironmentOf(s.envs, j); !j.Shared() && (!there || n.Closed()) {
			t.delete = append(t.delete, j.Metadata.Name)
			continue
		}
		switch {
		case !j.goesOn():
			ended[j.Metadata.Labels[keyLabel]] = append(ended[j.Metadata.Labels[keyLabel]], j)
		case j.cancelledBy() != "":
			if !j.Spec.Suspend {
				going++
			}
			if t.stop(j, s, now) {
				continue
			}
		case j.Spec.Suspend:
			waiting = append(waiting, j)
		default:
			going++
		}
		t.settle(j, s, now)
	}
	// The oldest first.
	slices.SortFunc(waiting, func(a, b Job) int {
		return cmp.Or(strings.Compare(a.Metadata.CreationTimestamp, b.Metadata.CreationTimestamp), strings.Compare(a.Metadata.Name, b.Metadata.Name))
	})
	for _, j := range waiting[:min(len(waiting), max(0, slots-going))] {
		t.release = append(t.release, j.Metadata.Name)
	}
	for _, all := range ended {
		slices.SortFunc(all, func(a, b Job) int { return cmp.Compare(b.number(), a.number()) })
		for _, j := range all[min(len(all), kept):] {
			if !wantsEntry(j, s.pods) { // one whose end is still missing stays until it is written
				t.delete = append(t.delete, j.Metadata.Name)
			}
		}
	}
	for _, a := range s.accounts {
		uid := a.Metadata.Labels[uidLabel]
		if uid != "" && !slices.ContainsFunc(s.envs, func(n kube.Namespace) bool { return n.Metadata.UID == uid }) {
			t.accounts = append(t.accounts, a.Metadata.Name)
		}
	}
	slices.Sort(t.delete)
	return t
}

// stop goes on with a cancel: it asks again, as the next container doesn't know of it, and after too long it drops the
// Job, which also goes for one that never started.
func (t *todo) stop(j Job, s seen, now time.Time) (dropped bool) {
	c := j.claim(j.reason())
	if j.Spec.Suspend {
		t.dropped = append(t.dropped, c)
		return true
	}
	if overdue(j, s, now) {
		c.reason += "; its last step didn't end"
		t.dropped = append(t.dropped, c)
		return true
	}
	if p := podOf(j, s.pods); p != nil && p.running() != "" {
		t.signal = append(t.signal, target{p.Metadata.Name, p.running()})
	}
	return false
}

// overdue says whether a cancelled Job went on for too long. Its last step gets its time from the cancel, or from when
// Helm was done. The environment writes that itself, so it can't put the end off for ever.
func overdue(j Job, s seen, now time.Time) bool {
	cancelled, ok := since(j.Metadata.Annotations[cancelledAtNote], now)
	if !ok {
		return false
	}
	entries, read := s.entries[j.Metadata.Labels[envLabel]]
	entry := entries[j.repo()]
	switch {
	case !read || j.kind() != Deploy: // of these nobody knows whether Helm is at work
		return cancelled > patienceHelm
	case entry.Job != j.Metadata.Name:
		return cancelled > patience
	case entry.Step == kube.StepInfra:
		return cancelled > patienceHelm
	}
	quiet := cancelled
	if rolled, ok := since(entry.Rolled, now); ok {
		quiet = min(quiet, rolled)
	}
	return quiet > patience || cancelled > patienceHelm+patience
}

// settle looks after the entry of one Job.
func (t *todo) settle(j Job, s seen, now time.Time) {
	entries, read := s.entries[j.Metadata.Labels[envLabel]]
	if !read || !wantsEntry(j, s.pods) {
		return
	}
	entry := entries[j.repo()]
	open := entry.Job == j.Metadata.Name && entry.Ended == ""
	c := j.claim("")
	kind, _ := j.ended()
	switch {
	case j.cancelledBy() != "" && kind == "Failed" && entry.Job == j.Metadata.Name && (open || entry.Reason == deploy.StoppedEarly):
		c.reason = j.reason()
		t.cancelled = append(t.cancelled, c)
	case !j.goesOn() && open:
		c.reason = why(j, podOf(j, s.pods))
		t.end = append(t.end, c)
	case !j.goesOn():
		t.closed = append(t.closed, j.Metadata.Name)
	case open && !building(podOf(j, s.pods)):
		if age, ok := since(entry.Seen, now); !ok || age > staleFor {
			t.renew = append(t.renew, c)
		}
	}
}

// why says why a Job ended without writing that itself; empty when it succeeded. Of the containers only the message of
// fetch, that of a removal and that of the shared infra count: the others run with files of the repository, or its commands.
func why(j Job, p *Pod) string {
	kind, reason := j.ended()
	switch {
	case kind == "Complete":
		return ""
	case reason == "DeadlineExceeded":
		return "it took longer than an hour"
	case p == nil:
		return "the pod disappeared"
	case p.Status.Reason != "":
		return "the pod was stopped by its node: " + p.Status.Reason + " " + p.Status.Message
	}
	for _, c := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		end := c.State.Terminated
		switch {
		case end == nil || end.ExitCode == 0:
		case end.Reason == "OOMKilled":
			return "out of memory"
		case (c.Name == "fetch" || j.kind() == Destroy || j.Shared()) && end.Message != "":
			return end.Message
		}
	}
	return "its job failed; the log of job " + j.Metadata.Name + " says why"
}

// Tend looks after the Jobs until ctx ends. What goes wrong is said once, and tried again the next round.
func Tend(ctx context.Context, log io.Writer) {
	said := ""
	for {
		err := tendOnce(kube.RunLimit)
		now := ""
		if err != nil {
			now = err.Error()
		}
		if now != said && now != "" {
			fmt.Fprintln(log, "jobs:", now)
		}
		said = now
		select {
		case <-ctx.Done():
			return
		case <-time.After(tendEvery):
		}
	}
}

// tendOnce is a round as the server, each call of which ends after limit.
func tendOnce(limit time.Duration) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	k.Steady, k.OwnClock, k.Limit = true, true, limit
	return round(k)
}

// round reads, decides and acts. What can't be read leads to nothing.
func round(k kube.Cluster) error {
	s, err := look(k)
	if err != nil {
		return err
	}
	t := plan(s, time.Now().UTC())
	return act(k, t)
}

func look(k kube.Cluster) (s seen, err error) {
	builds := k.In(Namespace)
	// The Jobs and accounts first: each was made after its environment, so the list of environments that follows has it.
	if s.jobs, err = list(k, keyLabel); err != nil {
		return s, err
	}
	var accounts struct{ Items []account }
	if err := builds.Get(&accounts, "serviceaccounts", "-l", uidLabel); err != nil {
		return s, err
	}
	s.accounts = accounts.Items
	if len(s.jobs) == 0 && len(s.accounts) == 0 {
		return s, nil
	}
	if s.envs, err = k.Environments(); err != nil {
		return s, err
	}
	if len(s.jobs) == 0 {
		return s, nil
	}
	if s.pods, err = podsOf(k, keyLabel); err != nil {
		return s, err
	}
	s.entries = map[string]map[string]kube.Attempt{}
	for _, j := range s.jobs {
		ns := j.Metadata.Labels[envLabel]
		if _, read := s.entries[ns]; read || !wantsEntry(j, s.pods) {
			continue
		}
		if _, there := EnvironmentOf(s.envs, j); !there {
			continue
		}
		if all, err := k.In(ns).Attempts(); err == nil {
			s.entries[ns] = all
		}
	}
	return s, nil
}

// act does what was decided. One that fails doesn't stop the others.
func act(k kube.Cluster, t todo) (first error) {
	builds := k.In(Namespace)
	did := func(err error) { first = cmp.Or(first, err) }
	run := func(args ...string) {
		_, err := builds.Run(nil, args...)
		did(err)
	}
	for _, name := range t.delete {
		run("delete", "job", name, "--ignore-not-found", "--wait=false")
	}
	for _, name := range t.accounts {
		run("delete", "serviceaccount", name, "--ignore-not-found", "--wait=false")
	}
	for _, name := range t.release {
		run("patch", "job", name, "--type=merge", "-p", `{"spec":{"suspend":false}}`)
	}
	for _, c := range t.renew {
		did(deploy.Renew(k.In(c.ns), c.repo, c.job))
	}
	for _, c := range t.end {
		did(deploy.Close(k.In(c.ns), c.repo, c.job, c.reason))
	}
	for _, c := range t.cancelled {
		did(deploy.Cancelled(k.In(c.ns), c.repo, c.job, c.entry, c.reason))
	}
	for _, c := range t.dropped {
		did(drop(k, c))
	}
	for _, c := range t.signal {
		did(signal(k, c))
	}
	for _, name := range t.closed {
		run("patch", "job", name, "--type=merge", "-p", `{"metadata":{"annotations":{"`+closedNote+`":"true"}}}`)
	}
	return first
}
