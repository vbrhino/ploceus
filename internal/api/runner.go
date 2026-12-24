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
)

// Runner knows what became of the deploys and removals that were started, and can end them.
type Runner interface {
	Jobs(context.Context) ([]Job, error) // those that go on, and the last ones that ended
	JobLog(ctx context.Context, id string, from int) (JobLog, error)
	Cancel(ctx context.Context, ns, id string, by Person) error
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

func (r onLaptop) Cancel(_ context.Context, ns, id string, _ Person) error { return r.l.Cancel(ns, id) }

func (r onLaptop) DeployLog(_ context.Context, ns, repo string) (string, error) {
	return r.l.DeployLog(ns, repo), nil
}

// inJobs reads and ends the Jobs of the server. An id or a repository of a request never says which environment is
// meant: that is the one of the Job.
type inJobs struct{ s *Service }

// jobName is what a Job of the server is called; anything else would reach kubectl as it is.
var jobName = regexp.MustCompile(`^d[0-9a-f]{10}-[0-9]+$`)

func (r inJobs) Jobs(ctx context.Context) ([]Job, error) {
	list := []Job{}
	if !jobs.Configured() {
		return list, nil
	}
	states, err := shared(ctx, r.s, "jobs", func(ctx context.Context) ([]jobs.State, error) {
		k, err := r.s.admin(ctx)
		if err != nil {
			return nil, err
		}
		envs, err := k.Environments()
		if err != nil {
			return nil, err
		}
		return jobs.States(k, envs)
	})
	a, _ := ctx.Value(askedKey{}).(asked)
	for _, j := range states {
		if allowed(a.who, a.route, j.NS) != nil {
			continue
		}
		// The record of a deploy is stamped before its Job is made. The page would take it for that of an earlier deploy, and
		// show the Job beside it, so the start is told a little earlier, as on a laptop.
		started := j.Started
		if at, err := time.Parse(time.RFC3339, started); err == nil {
			started = at.Add(-5 * time.Second).Format(time.RFC3339)
		}
		list = append(list, Job{ID: j.ID, Repo: j.Repo, NS: j.NS, Kind: j.Kind, Running: j.Running, Failed: j.Failed, Started: started,
			Began: j.Kind == jobs.Deploy, By: j.By, Waiting: j.Waiting, Cancelled: j.Cancelled, CancelledBy: j.CancelledBy, Reason: j.Reason})
	}
	return list, err
}

func noJob(id string) error {
	return Problem{http.StatusNotFound, "there is no deploy or removal " + id + "; a Job is kept for a week at most"}
}

// find is the Job of an id and the environment it belongs to, for whoever may do this there. It asks the cluster now:
// what changes something decides on it.
func (r inJobs) find(ctx context.Context, k kube.Cluster, id string) (jobs.Job, string, error) {
	if !jobName.MatchString(id) {
		return jobs.Job{}, "", noJob("of that name")
	}
	j, err := job(k, id)
	if err != nil {
		return j, "", err
	}
	envs, err := k.Environments()
	if err != nil {
		return j, "", err
	}
	return mayHave(ctx, j, envs)
}

// look is find for reading: the Job and the environments are read once for everybody who asks at about the same time.
// Who may have it is decided for each.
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
	_, ns, err = mayHave(ctx, j, envs)
	return ns, err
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

func mayHave(ctx context.Context, j jobs.Job, envs []kube.Namespace) (jobs.Job, string, error) {
	n, there := jobs.EnvironmentOf(envs, j)
	if !there {
		return j, "", noJob(j.Metadata.Name)
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	return j, n.Metadata.Name, allowed(a.who, a.route, n.Metadata.Name)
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

func (r inJobs) Cancel(ctx context.Context, ns, id string, by Person) error {
	k, err := r.s.keeper() // a change that began goes on, also when the page is closed
	if err != nil {
		return err
	}
	j, of, err := r.find(ctx, k, id)
	if err != nil {
		return err
	}
	if of != ns {
		return noJob(id + " in " + ns)
	}
	err = jobs.Cancel(k, j, by.Login, by.Key != "")
	var refused jobs.Refused
	if errors.As(err, &refused) {
		return Problem{http.StatusConflict, err.Error()}
	}
	return err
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
