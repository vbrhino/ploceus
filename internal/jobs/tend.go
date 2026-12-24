package jobs

import (
	"cmp"
	"context"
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
	Metadata struct{ Labels map[string]string }
	Status   struct {
		Reason, Message       string
		InitContainerStatuses []containerStatus
		ContainerStatuses     []containerStatus
	}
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

type claim struct{ ns, repo, job, reason string }

type todo struct {
	release, delete, closed, accounts []string
	renew, end                        []claim
}

// wantsEntry says whether a Job has something to do with the entry of its repository: it waits or fetches, so that
// nobody else renews it, or it ended and its end may be missing.
func wantsEntry(j Job, pods []Pod) bool {
	if j.kind() != Deploy {
		return false
	}
	if !j.goesOn() {
		return j.Metadata.Annotations[closedNote] == ""
	}
	return !building(podOf(j, pods))
}

func podOf(j Job, pods []Pod) *Pod {
	i := slices.IndexFunc(pods, func(p Pod) bool { return p.Metadata.Labels["job-name"] == j.Metadata.Name })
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
		if _, there := EnvironmentOf(s.envs, j); !there {
			t.delete = append(t.delete, j.Metadata.Name)
			continue
		}
		switch {
		case !j.goesOn():
			ended[j.Metadata.Labels[keyLabel]] = append(ended[j.Metadata.Labels[keyLabel]], j)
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

// settle looks after the entry of one Job.
func (t *todo) settle(j Job, s seen, now time.Time) {
	entries, read := s.entries[j.Metadata.Labels[envLabel]]
	if !read || !wantsEntry(j, s.pods) {
		return
	}
	entry := entries[j.repo()]
	open := entry.Job == j.Metadata.Name && entry.Ended == ""
	c := claim{ns: j.Metadata.Labels[envLabel], repo: j.repo(), job: j.Metadata.Name}
	switch {
	case !j.goesOn() && open:
		c.reason = why(j, podOf(j, s.pods))
		t.end = append(t.end, c)
	case !j.goesOn():
		t.closed = append(t.closed, j.Metadata.Name)
	case open:
		if age, ok := since(entry.Seen, now); !ok || age > staleFor {
			t.renew = append(t.renew, c)
		}
	}
}

// why says why a Job ended without writing that itself; empty when it succeeded. Of the containers only the message of
// fetch counts: the others run with files of the repository, or its commands.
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
		case c.Name == "fetch" && end.Message != "":
			return end.Message
		}
	}
	return "its job failed; the log of job " + j.Metadata.Name + " says why"
}

// Tend looks after the Jobs until ctx ends. What goes wrong is said once, and tried again the next round.
func Tend(ctx context.Context, log io.Writer) {
	said := ""
	for {
		k, err := kube.Admin()
		if err == nil {
			k.Steady, k.OwnClock = true, true
			err = round(k)
		}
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
	var pods struct{ Items []Pod }
	if err := builds.Get(&pods, "pods", "-l", keyLabel); err != nil {
		return s, err
	}
	s.pods, s.entries = pods.Items, map[string]map[string]kube.Attempt{}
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
	for _, name := range t.closed {
		run("patch", "job", name, "--type=merge", "-p", `{"metadata":{"annotations":{"`+closedNote+`":"true"}}}`)
	}
	return first
}
