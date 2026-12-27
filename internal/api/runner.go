package api

// The deploys and removals that were started: processes on a laptop, Jobs on the server. The page asks both the same.

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Runner knows what became of the deploys and removals that were started, and can end them.
type Runner interface {
	Jobs(context.Context) ([]Job, error) // those that go on, and the last ones that ended
	JobLog(ctx context.Context, id string, from int) (JobLog, error)
	// Cancel ends one that goes on. uid is that of the Job the page has for id, empty when it doesn't know.
	Cancel(ctx context.Context, ns, id, uid string, by Person) error
	DeployLog(ctx context.Context, ns, repo string) (string, error) // of the last deploy; empty when there is none
}

func (s *Service) runner() Runner {
	if s.Laptop != nil {
		return onLaptop{s.Laptop}
	}
	return inJobs{s}
}

type onLaptop struct{ l Laptop }

func (r onLaptop) Jobs(context.Context) ([]Job, error) { return r.l.Jobs(), nil }

func (r onLaptop) JobLog(_ context.Context, id string, from int) (JobLog, error) {
	return r.l.JobLog(id, from)
}

func (r onLaptop) Cancel(_ context.Context, ns, id, _ string, _ Person) error {
	return r.l.Cancel(ns, id)
}

func (r onLaptop) DeployLog(_ context.Context, ns, repo string) (string, error) {
	return r.l.DeployLog(ns, repo), nil
}

// inJobs reads and ends the Jobs of the server. An id or a repository of a request never says which environment is
// meant: that is the one of the Job.
type inJobs struct{ s *Service }

// jobsNow is what is kept for the list: the Jobs, and the environments of that moment to say who may see them.
type jobsNow struct {
	states []jobs.State
	envs   []kube.Namespace
}

// jobName is what a Job of the server is called; anything else would reach kubectl as it is.
var jobName = regexp.MustCompile(`^d[0-9a-f]{10}-[0-9]+$`)

func (r inJobs) Jobs(ctx context.Context) ([]Job, error) {
	list := []Job{}
	if !jobs.Configured() {
		return list, nil
	}
	now, err := shared(ctx, r.s, "jobs", func(ctx context.Context) (jobsNow, error) {
		k, err := r.s.admin(ctx)
		if err != nil {
			return jobsNow{}, err
		}
		envs, err := k.Environments()
		if err != nil {
			return jobsNow{}, err
		}
		states, err := jobs.States(k, envs)
		return jobsNow{states, envs}, err
	})
	seen := map[string]bool{} // the names of the environments that who asks may see
	for _, n := range now.envs {
		seen[n.Metadata.Name] = can(ctx, people.RightSee, whereIs(n)) == nil
	}
	global := can(ctx, people.RightGlobal, where{}) == nil
	for _, j := range now.states {
		// The shared infra is of no environment: only a global admin hears of its installs.
		if infra := j.Kind == jobs.Shared; infra && !global || !infra && !seen[j.NS] {
			continue
		}
		// The record of a deploy is stamped before its Job is made. The page would take it for that of an earlier deploy, and
		// show the Job beside it, so the start is told a little earlier, as on a laptop.
		started := j.Started
		if at, err := time.Parse(time.RFC3339, started); err == nil {
			started = at.Add(-5 * time.Second).Format(time.RFC3339)
		}
		list = append(list, Job{ID: j.ID, UID: j.UID, Repo: j.Repo, NS: j.NS, Kind: j.Kind, Running: j.Running, Failed: j.Failed, Started: started,
			Began: j.Kind == jobs.Deploy, By: j.By, Waiting: j.Waiting, Cancelled: j.Cancelled, CancelledBy: j.CancelledBy, Reason: j.Reason})
	}
	return list, err
}

func noJob(id string) error {
	return Problem{http.StatusNotFound, "there is no deploy or removal " + id + "; a Job is kept for a week at most"}
}

// look is the environment of a Job, empty for that of the shared infra, for whoever may read it: the Job and the environments are read once for everybody who
// asks at about the same time. Who may have it is decided for each.
func (r inJobs) look(ctx context.Context, id string) (ns string, err error) {
	if !jobName.MatchString(id) {
		return "", noJob("of that name")
	}
	j, err := shared(ctx, r.s, "job/"+id, func(ctx context.Context) (jobs.Job, error) {
		k, err := r.s.admin(ctx)
		if err != nil {
			return jobs.Job{}, err
		}
		return job(k, id)
	})
	if err != nil {
		return "", err
	}
	if j.Shared() {
		if can(ctx, people.RightGlobal, where{}) != nil {
			return "", noJob(id)
		}
		return "", nil
	}
	// One after the other, never inside each other: each takes one of the places of the cluster.
	envs, err := shared(ctx, r.s, "job-environments", func(ctx context.Context) ([]kube.Namespace, error) {
		k, err := r.s.admin(ctx)
		if err != nil {
			return nil, err
		}
		return k.Environments()
	})
	if err != nil {
		return "", err
	}
	n, there := jobs.EnvironmentOf(envs, j)
	if !there {
		return "", noJob(id)
	}
	return n.Metadata.Name, mayHave(ctx, n, id)
}

func job(k kube.Cluster, id string) (jobs.Job, error) {
	j, err := jobs.Get(k, id)
	return j, gone(err, id)
}

// gone says of a Job that isn't there that there is none.
func gone(err error, id string) error {
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return noJob(id)
	}
	return err
}

// mayHave says whether who asks may have the Job of this environment. One that they can't see is as one that isn't there.
func mayHave(ctx context.Context, n kube.Namespace, id string) error {
	at := whereIs(n)
	if can(ctx, people.RightSee, at) != nil {
		return noJob(id)
	}
	asking, _ := ctx.Value(askedKey{}).(asked)
	return allowed(asking.who, asking.route, at)
}

// output is what a Job printed so far, read once for everybody who looks at the same time.
func (r inJobs) output(ctx context.Context, id string) (JobLog, error) {
	return shared(ctx, r.s, "joblog/"+id, func(ctx context.Context) (JobLog, error) {
		k, err := r.s.admin(ctx)
		if err != nil {
			return JobLog{}, err
		}
		text, running, failed, err := r.s.kept.Read(k, id)
		return JobLog{Running: running, Failed: failed, Text: text}, gone(err, id) // it can have been deleted since it was looked up
	})
}

func (r inJobs) JobLog(ctx context.Context, id string, from int) (JobLog, error) {
	if _, err := r.look(ctx, id); err != nil {
		return JobLog{}, err
	}
	log, err := r.output(ctx, id)
	if err != nil {
		return JobLog{}, err
	}
	text := log.Text
	if log.Running { // a character that is only partly there comes with the next answer
		for i := len(text) - 1; i >= max(0, len(text)-utf8.UTFMax); i-- {
			if utf8.RuneStart(text[i]) {
				if !utf8.FullRuneInString(text[i:]) {
					text = text[:i]
				}
				break
			}
		}
	}
	from = min(max(from, 0), len(text))
	for from > 0 && from < len(text) && !utf8.RuneStart(text[from]) {
		from--
	}
	log.Next, log.Text = len(text), text[from:]
	return log, nil
}

func (r inJobs) Cancel(ctx context.Context, ns, id, uid string, by Person) error {
	if !jobName.MatchString(id) {
		return noJob("of that name")
	}
	k, err := r.s.keeper() // a change that began goes on, also when the page is closed
	if err != nil {
		return err
	}
	// Asked now, never kept: what changes something decides on it.
	j, err := job(k, id)
	if err != nil {
		return err
	}
	envs, err := k.Environments()
	if err != nil {
		return err
	}
	// Before anything else: what is said about the right names the environment of the path.
	n, there := jobs.EnvironmentOf(envs, j)
	if !there || n.Metadata.Name != ns {
		return noJob(id)
	}
	if err := mayHave(ctx, n, id); err != nil {
		return err
	}
	return conflict(jobs.Cancel(k, j, by.Login, by.Key != "", uid))
}

func (r inJobs) DeployLog(ctx context.Context, ns, repo string) (string, error) {
	if !jobs.Configured() {
		return "", nil
	}
	// The Job of the deploy on record, and no other: a later one from a laptop has its log there.
	id, err := shared(ctx, r.s, "entry-job/"+ns+"/"+repo, func(ctx context.Context) (string, error) {
		k, err := r.s.admin(ctx)
		if err != nil {
			return "", err
		}
		entry, err := k.In(ns).AttemptEntry(repo)
		return kube.ParseAttempt(entry).Job, err
	})
	if err != nil || id == "" {
		return "", err
	}
	// Who writes in the environment writes the entry too: the Job says itself whose it is.
	of, err := r.look(ctx, id)
	if err == nil && of == ns {
		var log JobLog
		if log, err = r.output(ctx, id); err == nil {
			return log.Text, nil
		}
	}
	var p Problem
	if errors.As(err, &p) && p.Status == http.StatusNotFound {
		err = nil
	}
	return "", err
}
