package api

// Giving an environment to a person and a team of theirs: a clean-up, and then other labels on its Namespace.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

type inGive struct {
	inEnvironment
	Confirm string `json:"confirm"`
	Person  string `json:"person" doc:"the key of who gets it" audit:"detail"`
	Login   string `json:"login" doc:"the name that the list showed" audit:"what"`
	// No audit:"team": the entry is of the team that had it.
	Team string `json:"team" doc:"the team of theirs that it goes to"`
}

func (in inGive) check() error {
	if err := (inDelete{in.inEnvironment, in.Confirm}).check(); err != nil {
		return err
	}
	if err := (inTeamName{in.Team}).check(); err != nil {
		return err
	}
	return inPerson{Key: in.Person}.check()
}

// toTeam writes down the team that it goes to beside the key of the person.
func toTeam(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		var to struct{ Team string }
		if err == nil && json.Unmarshal(body, &to) == nil {
			c.detail += " to team " + to.Team
		}
		return c, err
	}
	return r
}

// receives says why this person can't have an environment in this team.
func receives(d people.Directory, issuer string, in inGive) error {
	if _, exists := d.Teams[in.Team]; !exists {
		return Problem{http.StatusBadRequest, "there is no team " + in.Team + "; pick another one"}
	}
	// Not MayMake: that lets a global admin through without a role, and opening would then be in doubt about them.
	if d.Actor(in.Person, issuer).Roles[in.Team] == "" {
		return Problem{http.StatusBadRequest, "only somebody who is approved and in team " + in.Team + " can get it"}
	}
	if name := d.People[in.Person].Login; name != in.Login {
		return Problem{http.StatusBadRequest, fmt.Sprintf("the name of this account is %s now, not %s; look at the list again", name, in.Login)}
	}
	return nil
}

// callOff turns an announced deletion off: it can be of long after the clean-up began, and the environment is given for
// what is on its volumes. Without a record there is none; the loop takes it away for a moment to make it anew.
func callOff(k kube.Cluster) error {
	if err := k.Touch(); err != nil && !strings.Contains(err.Error(), "NotFound") {
		return err
	}
	return nil
}

// give closes the environment for a clean-up and then writes whose it is from here, in this order: the API server lets
// the server change the person of a closed one only, and it is never open and of the new person with what was left in it.
// Stopped in between, it is closed and of who had it, and giving it again finishes that.
func (s *Service) give(ctx context.Context, in inGive) (Output, error) {
	if s.Laptop != nil {
		return Output{}, onlyOnTheServer
	}
	settings, err := s.settings()
	if err != nil {
		return Output{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	closed, value := false, ""
	err = s.onEnvironment(ctx, asks(ctx), in.NS, func(k kube.Cluster, n kube.Namespace, d people.Directory) error {
		if n.Closed() && !clean.Started(n) {
			return Problem{http.StatusConflict, "environment " + in.NS + " was closed by a cluster admin; ask a cluster admin to open it first"}
		}
		if n.Metadata.Labels[kube.PersonLabel] == in.Person && n.Metadata.Labels[kube.TeamLabel] == in.Team {
			return Problem{http.StatusConflict, "environment " + in.NS + " is theirs in team " + in.Team + " already; to stop what runs there, clean it up"}
		}
		if err := receives(d, settings.Issuer, in); err != nil {
			return err
		}
		// Within a team the number stays as it is.
		if n.Metadata.Labels[kube.TeamLabel] != in.Team {
			if err := room(k, d, in.Team); err != nil {
				return err
			}
		}
		switch there, err := clean.Reachable(k, in.NS); {
		case err != nil:
			return err
		case !there:
			return Problem{http.StatusConflict, "the server can't clean environment " + in.NS + " up; " + kube.Rebind(in.NS)}
		}
		// A use, before it is closed for a clean-up. Any other fault of it shows again where the deletion is called off.
		var claimed kube.Deleting
		if err := callOff(k.In(in.NS)); errors.As(err, &claimed) {
			return err
		}
		begun := clean.Started(n)
		if !begun {
			if err := clean.Start(k, n, a.who.Login, nil); err != nil {
				return err
			}
			closed = true
			// The second write is on what the first one gave.
			n = kube.Namespace{}
			if err := k.Get(&n, "namespace", in.NS); err != nil {
				return err
			}
			if !clean.Started(n) || n.Metadata.DeletionTimestamp != nil {
				return kube.ErrChanged
			}
		}
		closed, value = true, n.Metadata.Labels[kube.ClosedLabel]
		if begun {
			if err := callOff(k.In(in.NS)); err != nil {
				return err
			}
		}
		return clean.Give(k, n, clean.Holder{Person: in.Person, Owner: ownerName(in.Login, in.Person)}, in.Team)
	})
	if !closed {
		return Output{}, err
	}
	// Also when the second write failed: it is closed.
	lingers := s.lingering(ctx, in.NS)
	if !inTime(err) {
		return Output{}, notAnswered(err)
	}
	if err != nil {
		why := "it couldn't be written"
		var p Problem
		var gone kube.Deleting
		switch {
		case errors.As(err, &gone):
			return Output{}, gone
		case errors.As(err, &p):
			why = p.Text
		}
		// Not in the answer: it can name what only an admin of the cluster may see.
		fmt.Fprintln(os.Stderr, "giving "+in.NS+":", err)
		return Output{}, Problem{http.StatusConflict, "environment " + in.NS + " is closed, and still of who had it: " + why +
			"; give it again to finish" + strings.TrimSuffix("\n"+lingers, "\n")}
	}
	said := in.NS + " is of " + in.Login + " in team " + in.Team + " now: everything in it stops; open it once it is clean\n"
	if value == kube.Clean {
		said = in.NS + " is of " + in.Login + " in team " + in.Team + " now: open it\n"
	}
	return Output{said + lingers}, nil
}
