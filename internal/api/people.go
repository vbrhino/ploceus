package api

// Who is let in, and the teams, for the global admins of the server.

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

	"github.com/vbrhino/ploceus/internal/people"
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

type inBlock struct {
	inPerson
	Confirm string `json:"confirm" doc:"the name once more"`
}

func (in inBlock) check() error {
	if in.Confirm != in.Login {
		return Problem{http.StatusBadRequest, "type the name of the person to confirm"}
	}
	return in.inPerson.check()
}

// Reach is what a block leaves as it is.
type Reach struct {
	Left  []string `json:"left" doc:"what the block doesn't reach"`
	Teams []string `json:"teams,omitempty" doc:"which teams have no admin now"`
}

// What a block can't take back: nothing of it carries a person.
var unreached = []string{
	"Keys that an admin gave out as files keep working: ploceus server invite, ploceus env create",
	"What they started in environments goes on",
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
			var at where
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

var noSuchPerson = Problem{http.StatusNotFound, "there is no such person"}

func (s *Service) waiting(ctx context.Context, _ None) ([]Applicant, error) {
	return s.applicants(ctx, people.Directory.Waiting)
}

func (s *Service) others(ctx context.Context, _ None) ([]Applicant, error) {
	return s.applicants(ctx, people.Directory.Others)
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
	return Empty{}, err
}

func (s *Service) refuse(ctx context.Context, in inPerson) (Empty, error) {
	_, err := s.decide(ctx, in, people.Refuse, "", "refusal")
	return Empty{}, err
}

func (s *Service) block(ctx context.Context, in inBlock) (Reach, error) {
	left, err := s.decide(ctx, in.inPerson, people.Block, "", "block")
	if err != nil {
		return Reach{}, err
	}
	return Reach{append(slices.Clone(unreached), left...), s.withoutAdmin(in.Key)}, nil
}

func (s *Service) unblock(ctx context.Context, in inPerson) (Empty, error) {
	_, err := s.decide(ctx, in, people.Unblock, "", "unblock")
	return Empty{}, err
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
	err = s.global(ctx, noun, func(by, issuer string) error {
		err := s.People.Decide(people.Decision{Action: action, Key: in.Key, Login: in.Login, Team: team, By: by, Issuer: issuer}, time.Now())
		left, err = keyStays("Their key for Kubernetes works for an hour at most", err)
		return err
	})
	return left, err
}

// keyStays takes an account that couldn't be removed out of an error: all else is done, so it is said and no failure.
func keyStays(say string, err error) ([]string, error) {
	var stays people.KeyStays
	if !errors.As(err, &stays) {
		return nil, err
	}
	fmt.Fprintln(os.Stderr, stays)
	return []string{say + ": kubectl -n " + people.Namespace + " delete serviceaccount " + stays.Account}, nil
}

// global makes what a global admin asks for, with their key and the provider that signs in now.
func (s *Service) global(ctx context.Context, noun string, make func(by, issuer string) error) error {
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
	switch {
	case errors.As(err, &denied):
		return Problem{http.StatusBadRequest, err.Error()}
	case err != nil:
		fmt.Fprintf(os.Stderr, "the %s can't be written: %v\n", noun, err)
		return Problem{http.StatusServiceUnavailable, "the " + noun + " can't be written down; try again"}
	}
	return nil
}
