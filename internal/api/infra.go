package api

// The shared infra of the installation, which only a global admin installs from the page: a Job with an account of its
// own. A cluster admin does the same with "ploceus shared install".

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/jobs"
)

// SharedInfra is what environments use together, as installed.
type SharedInfra struct {
	Version    string   `json:"version,omitempty" doc:"left out: nothing is installed"`
	Components []string `json:"components" doc:"what runs of it"`
}

type inSharedInstall struct {
	Version string `json:"version,omitempty" doc:"such as 1.4.0; left out: the newest"`
}

func (in inSharedInstall) check() error {
	if err := deploy.CheckVersion(in.Version); err != nil {
		return Problem{http.StatusBadRequest, err.Error()}
	}
	return nil
}

type inSharedCancel struct {
	Job string `json:"job" audit:"what"`
	UID string `json:"uid,omitempty"` // the UID of the Job that the caller was shown; empty when they don't know it
}

// sharedCancelled is an empty answer that tells the audit log which version was cancelled.
type sharedCancelled struct{ version string }

func (c sharedCancelled) inLog() string { return c.version }

func theVersion(version string) string { return cmp.Or(version, "newest") }

// sharedInTheLog writes down which version is installed, also when none is named.
func sharedInTheLog(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		var to inSharedInstall
		if err == nil && json.Unmarshal(body, &to) == nil {
			c.what = "shared infra " + theVersion(to.Version)
		}
		return c, err
	}
	return r
}

// inATurn lets a change that is of no environment wait for its turn, as those of one do, and reads after the wait who
// asks once more.
func (s *Service) inATurn(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		c.hold = func(ctx context.Context) (func(), error) { return s.turn(ctx, &s.recent) }
		c.fresh = func(context.Context) (where, error) { return where{}, nil }
		return c, nil
	}
	return r
}

func (s *Service) sharedInfra(ctx context.Context, _ None) (SharedInfra, error) {
	if s.Laptop != nil {
		return SharedInfra{}, onlyOnTheServer
	}
	return shared(ctx, s, "shared-infra", func(ctx context.Context) (SharedInfra, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return SharedInfra{}, err
		}
		version, components, err := deploy.SharedRecord(k)
		return SharedInfra{version, components}, err
	})
}

func (s *Service) installShared(ctx context.Context, in inSharedInstall) (Started, error) {
	if s.Laptop != nil {
		return Started{}, onlyOnTheServer
	}
	settings, err := jobs.FromEnv()
	if err != nil {
		return Started{}, Problem{http.StatusConflict, err.Error()}
	}
	k, err := s.keeper()
	if err != nil {
		return Started{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	name, err := jobs.StartShared(k, settings, a.who.Login, in.Version)
	return Started{name}, conflict(err)
}

func (s *Service) cancelShared(ctx context.Context, in inSharedCancel) (sharedCancelled, error) {
	var done sharedCancelled
	if s.Laptop != nil {
		return done, onlyOnTheServer
	}
	if !jobName.MatchString(in.Job) {
		return done, noJob("of that name")
	}
	k, err := s.keeper()
	if err != nil {
		return done, err
	}
	j, err := job(k, in.Job)
	if err != nil {
		return done, err
	}
	// The Jobs of environments are cancelled there.
	if !j.Shared() {
		return done, noJob(in.Job)
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	done.version = "shared infra " + theVersion(j.Version())
	return done, conflict(jobs.Cancel(k, j, a.who.Login, a.who.Key != "", in.UID))
}

// conflict says of why jobs refused that asking again won't help.
func conflict(err error) error {
	var refused jobs.Refused
	if errors.As(err, &refused) {
		return Problem{http.StatusConflict, err.Error()}
	}
	return err
}
