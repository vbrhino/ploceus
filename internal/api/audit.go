package api

// The audit log on the page: all of it for global admins, and what is of their teams for the admins of a team.

import (
	"context"
	"net/http"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
)

// auditShown is how many entries an answer holds at most.
const auditShown = 500

type inAudit struct {
	Environment string `query:"environment" json:"-"`
	Person      string `query:"person" json:"-"`
	Since       string `query:"since" json:"-"`
}

func (in inAudit) check() error {
	switch {
	case in.Environment != "" && !kube.EnvironmentName(in.Environment):
		return Problem{http.StatusBadRequest, "environment is the name of one: lowercase letters, digits and hyphens"}
	case kube.OneLine(in.Person, 100) != in.Person:
		return Problem{http.StatusBadRequest, "person is a name as the log shows it: one line of at most 100 bytes"}
	case in.Since == "":
		return nil
	}
	// "never" and what isn't above zero are periods too, of no use here.
	if d, err := lifetime.ParsePeriod(in.Since); err != nil || d <= 0 || in.Since == "never" {
		return Problem{http.StatusBadRequest, "since is a period such as 8h or 7d"}
	}
	return nil
}

// AuditLog is what who asks may read of the log.
type AuditLog struct {
	Entries    []AuditEntry `json:"entries" doc:"newest first, at most 500"`
	More       bool         `json:"more,omitempty" doc:"there are others that fit; a shorter period or a person narrows them"`
	Unreadable int          `json:"unreadable,omitempty" doc:"for global admins: how many entries of the log can't be read"`
}

// AuditEntry is one change that somebody asked for.
type AuditEntry struct {
	At      string `json:"at"`
	Who     string `json:"who"`
	Checked bool   `json:"checked" doc:"false: nobody checked the name"`
	Action  string `json:"action"`
	Env     string `json:"env,omitempty"`
	Team    string `json:"team,omitempty"`
	What    string `json:"what,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Outcome string `json:"outcome" doc:"asked, done, refused or failed"`
}

// ring is the log as it was read, the same for everybody: nothing changes it.
type ring struct {
	entries    []audit.Entry
	unreadable int
}

func (s *Service) auditLog(ctx context.Context, in inAudit) (AuditLog, error) {
	answer := AuditLog{Entries: []AuditEntry{}}
	if s.Laptop != nil {
		return answer, onlyOnTheServer
	}
	filter := audit.Filter{Env: in.Environment, Person: in.Person}
	if in.Since != "" {
		d, _ := lifetime.ParsePeriod(in.Since) // the check of the input read it
		filter.From = time.Now().Add(-d)
	}
	log, err := shared(ctx, s, "audit", func(ctx context.Context) (ring, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return ring{}, err
		}
		entries, unreadable, err := audit.Read(k)
		return ring{entries, unreadable}, err
	})
	if err != nil {
		return answer, err
	}
	global := can(ctx, people.RightGlobal, where{}) == nil
	for _, e := range log.entries {
		// Without a team it is of global admins only, also when a team would have an empty name.
		theirs := global || e.Team != "" && can(ctx, people.RightPeople, where{Spot: people.Spot{Team: e.Team}}) == nil
		if !theirs || !filter.Keeps(e) {
			continue
		}
		if len(answer.Entries) == auditShown {
			answer.More = true
			break
		}
		e = e.Shown()
		answer.Entries = append(answer.Entries, AuditEntry{e.At, e.Who, e.Checked, e.Action, e.Env, e.Team, e.What, e.Detail, e.Outcome})
	}
	if global {
		answer.Unreadable = log.unreadable
	}
	return answer, nil
}
