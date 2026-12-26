package api

// Who is let in: up to global admins, and to the admins of a team about who asks for it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
)

// Applicant is somebody who asked to be let in, or was named.
type Applicant struct {
	Key     string `json:"key"`
	Name    string `json:"name" doc:"at the provider; it can be chosen to look like that of somebody else"`
	Number  string `json:"number" doc:"of the account at the provider; it never changes"`
	State   string `json:"state"`
	Since   string `json:"since" doc:"when they asked; of who doesn't wait, when it was decided"`
	Admin   bool   `json:"admin,omitempty" doc:"a global admin"`
	Profile string `json:"profile,omitempty" doc:"their page at GitHub"`
	Team    string `json:"team,omitempty" doc:"the team that they asked for; an approval is for this one"`
	You     bool   `json:"you,omitempty" doc:"who asks"`
}

type inPerson struct {
	Key   string `path:"key" json:"-" audit:"detail"`
	Login string `json:"login" doc:"the name that the list showed" audit:"what"`
}

type inApproval struct {
	inPerson
	Team string `json:"team,omitempty" doc:"the team that the list showed; left out: none" audit:"team"`
}

func (in inApproval) check() error {
	if in.Team != "" && !people.TeamName(in.Team) {
		return badTeam
	}
	return in.inPerson.check()
}

var badTeam = Problem{http.StatusBadRequest, "invalid team"}

// inConfirmed is a decision that asks for the name twice.
type inConfirmed struct {
	inPerson
	Confirm string `json:"confirm" doc:"the name once more"`
}

func (in inConfirmed) check() error {
	if in.Confirm != in.Login {
		return Problem{http.StatusBadRequest, "type the name of the person to confirm"}
	}
	return in.inPerson.check()
}

// check keeps anything else out of the arguments of kubectl.
func (in inPerson) check() error {
	if !people.IsKey(in.Key) {
		return Problem{http.StatusBadRequest, "invalid request"}
	}
	return nil
}

// ofAPerson tells whether somebody has the key in the path, before anything is written down about them. An approval names
// its team itself; a refusal and a block are of the team that was asked for.
func (s *Service) ofAPerson(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		key := req.PathValue("key")
		c.there = func(context.Context) (where, string, error) {
			at := where{person: true}
			d, err := s.directory()
			if err != nil {
				return at, "", err
			}
			p, known := d.People[key]
			if !known {
				return at, "", noSuchPerson
			}
			// Only who waits: the team that somebody refused asked for is no right of its admins.
			if p.State == people.Waiting {
				at.Team = d.Asked(p)
			}
			if r.Action == people.Approve {
				return at, "", nil
			}
			return at, d.Asked(p), nil
		}
		return c, nil
	}
	return r
}

var noSuchPerson = Problem{http.StatusNotFound, people.NoSuchPerson}

func (s *Service) waiting(ctx context.Context, _ None) ([]Applicant, error) {
	return s.applicants(ctx, people.Directory.Waiting)
}

func (s *Service) others(ctx context.Context, _ None) ([]Applicant, error) {
	return s.applicants(ctx, people.Directory.Others)
}

// theirs says whether who asks decides about this person: who waits, for a team of theirs; who doesn't, has a role in
// one. Global admins see everybody.
func theirs(ctx context.Context, d people.Directory, p people.Person) bool {
	if can(ctx, people.RightGlobal, where{}) == nil {
		return true
	}
	if p.State == people.Waiting {
		return can(ctx, people.RightPeople, where{Spot: people.Spot{Team: d.Asked(p)}}) == nil
	}
	// Never by the team that they asked for: that of who was refused is no right of its admins.
	for name, t := range d.Teams {
		if t.Roles[p.Key]+t.Blocked[p.Key] != "" && can(ctx, people.RightPeople, where{Spot: people.Spot{Team: name}}) == nil {
			return true
		}
	}
	return false
}

// applicants are those of the provider that signs in now.
func (s *Service) applicants(ctx context.Context, of func(people.Directory, string, time.Time) []people.Person) ([]Applicant, error) {
	if err := s.onlyHere(); err != nil {
		return nil, err
	}
	settings, err := s.settings()
	if err != nil {
		return nil, err
	}
	d, err := s.directory()
	if err != nil {
		return nil, err
	}
	asking, _ := ctx.Value(askedKey{}).(asked)
	list := []Applicant{}
	for _, p := range of(d, settings.Issuer, time.Now()) {
		if !theirs(ctx, d, p) {
			continue
		}
		a := Applicant{Key: p.Key, Name: p.Login, Number: p.Subject, State: p.State, Since: p.Asked, Admin: d.Admins[p.Key]}
		if p.State != people.Waiting {
			a.Since = p.Decided
		}
		a.Team, a.You = d.Asked(p), p.Key == asking.who.Key
		if p.Issuer == people.GitHub {
			a.Profile = people.GitHub + "/" + url.PathEscape(p.Login)
		}
		list = append(list, a)
	}
	return list, nil
}

func (s *Service) approve(ctx context.Context, in inApproval) (Empty, error) {
	_, err := s.decide(ctx, in.inPerson, people.Approve, in.Team, "approval")
	if err == nil {
		_, _ = s.bind(after(ctx), rights.Touched{Key: in.Key}) // nobody lost anything
	}
	return Empty{}, err
}

func (s *Service) refuse(ctx context.Context, in inPerson) (Empty, error) {
	_, err := s.decide(ctx, in, people.Refuse, "", "refusal")
	return Empty{}, err
}

func (s *Service) block(ctx context.Context, in inConfirmed) (Reach, error) {
	was := s.lookBefore()
	left, err := s.decide(ctx, in.inPerson, people.Block, "", "block")
	// With lines in left the block is written, and what follows it goes on also when the account got no answer.
	if err != nil && len(left) == 0 {
		return Reach{}, err
	}
	r := Reach{Left: append(slices.Clone(unreached), left...), Teams: s.withoutAdmin(in.Key)}
	s.reach(ctx, &r, was, in.Key, people.Block, "")
	// After what closes their own, so that those lose their binding in the same answer.
	still := stillNamed // the account is gone, and with it every key
	if len(left) > 0 {
		still = stillLets
	}
	r.Left = append(r.Left, s.taken(ctx, in.Key, still, s.lostBy(was, in.Key, people.Block, ""))...)
	if err != nil {
		return Reach{}, err
	}
	return r, nil
}

func (s *Service) unblock(ctx context.Context, in inPerson) (Empty, error) {
	_, err := s.decide(ctx, in, people.Unblock, "", "unblock")
	if err == nil {
		_, _ = s.bind(after(ctx), rights.Touched{Key: in.Key}) // nobody lost anything
	}
	return Empty{}, err
}

func (s *Service) appoint(ctx context.Context, in inConfirmed) (Empty, error) {
	_, err := s.decide(ctx, in.inPerson, people.Appoint, "", "appointment")
	if err == nil {
		_, _ = s.bind(after(ctx), rights.Touched{Key: in.Key}) // nobody lost anything
	}
	return Empty{}, err
}

func (s *Service) dismiss(ctx context.Context, in inConfirmed) (Reach, error) {
	was := s.lookBefore()
	if _, err := s.decide(ctx, in.inPerson, people.Dismiss, "", "removal"); err != nil {
		return Reach{}, err
	}
	r := Reach{Left: slices.Clone(unreached)}
	s.reach(ctx, &r, was, in.Key, people.Dismiss, "")
	// After what closes their own, so that those lose their binding in the same answer.
	r.Left = append(r.Left, s.taken(ctx, in.Key, stillLets, s.lostBy(was, in.Key, people.Dismiss, ""))...)
	return r, nil
}

// withoutAdmin names the teams that a block left without one. The block stands also when they can't be read.
func (s *Service) withoutAdmin(key string) []string {
	settings, err := s.settings()
	if err == nil {
		var d people.Directory
		if d, err = s.directory(); err == nil {
			var lines []string
			for _, team := range d.Orphaned(key, settings.Issuer) {
				lines = append(lines, "Team "+team+` has no admin now: name one under "Teams"`)
			}
			return lines
		}
	}
	return []string{`The teams couldn't be read: look under "Teams" for one without an admin`}
}

// decide makes a decision of who asks; noun is what it is called when it can't be written. It gives what the decision
// didn't reach.
func (s *Service) decide(ctx context.Context, in inPerson, action, team, noun string) (left []string, err error) {
	err = s.asAdmin(ctx, noun, func(by, issuer string) error {
		err := s.People.Decide(ctx, people.Decision{Action: action, Key: in.Key, Login: in.Login, Team: team, By: by, Issuer: issuer}, time.Now())
		left, err = keyStays("Their key for Kubernetes works for an hour at most", err)
		return err
	})
	return left, err
}

// keyStays takes an account that couldn't be removed out of an error: all else is done, so it is said and no failure.
// Unless the removal got no answer: then the keys may still be good, and it isn't said that it worked.
func keyStays(say string, err error) ([]string, error) {
	var stays people.KeyStays
	if !errors.As(err, &stays) {
		return nil, err
	}
	fmt.Fprintln(os.Stderr, stays)
	left := []string{say + ": kubectl -n " + people.Namespace + " delete serviceaccount " + stays.Account}
	if kube.TimedOut(stays.Why) {
		// Asked again, a logout doesn't get to the account: what removes it is said here.
		return left, Problem{unanswered.Status, unanswered.Text + "\n" + left[0]}
	}
	return left, nil
}

// asAdmin makes what an admin asks for, with their key and the provider that signs in now.
func (s *Service) asAdmin(ctx context.Context, noun string, make func(by, issuer string) error) error {
	if err := s.onlyHere(); err != nil {
		return err
	}
	settings, err := s.settings()
	if err != nil {
		return err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	return written(noun, make(a.who.Key, settings.Issuer))
}

// written answers for a change of the people: why it isn't made, or only that it can't be written.
func written(noun string, err error) error {
	var denied people.Denial
	var barred people.NoRight
	var absent people.NoPerson
	var stale people.Changed
	switch {
	case errors.Is(err, people.ErrBusy):
		return tooMany
	case errors.As(err, &barred): // who asks lost the right while the request came in
		return Problem{http.StatusForbidden, err.Error()}
	case errors.As(err, &absent):
		return Problem{http.StatusNotFound, err.Error()}
	case errors.As(err, &denied):
		return Problem{http.StatusBadRequest, err.Error()}
	case errors.As(err, &stale):
		return Problem{http.StatusConflict, err.Error()}
	case isUnanswered(err):
		return err
	case !inTime(err):
		return notAnswered(err)
	case err != nil:
		fmt.Fprintf(os.Stderr, "the %s can't be written: %v\n", noun, err)
		return Problem{http.StatusServiceUnavailable, "the " + noun + " can't be written down; try again"}
	}
	return nil
}
