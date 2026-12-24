package api

// Who is let in, for the global admins of the server.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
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
}

type inPerson struct {
	Key   string `path:"key" json:"-" audit:"detail"`
	Login string `json:"login" doc:"the name that the list showed" audit:"what"`
}

var personKey = regexp.MustCompile(`^[0-9a-f]{20}$`)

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
	Left []string `json:"left" doc:"what the block doesn't reach"`
}

// What a block can't take back: nothing of it carries a person.
var unreached = []string{
	"Keys that an admin gave out as files keep working: ploceus server invite, ploceus env create",
	"What they started in environments goes on",
}

// check keeps anything else out of the arguments of kubectl.
func (in inPerson) check() error {
	if !personKey.MatchString(in.Key) {
		return Problem{http.StatusBadRequest, "invalid request"}
	}
	return nil
}

// ofAPerson tells whether somebody has the key in the path, before anything is written down about them.
func (s *Service) ofAPerson(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		key := req.PathValue("key")
		c.there = func(context.Context) error {
			d, err := s.directory()
			if err != nil {
				return err
			}
			if _, known := d.People[key]; !known {
				return Problem{http.StatusNotFound, "there is no such person"}
			}
			return nil
		}
		return c, nil
	}
	return r
}

func (s *Service) waiting(context.Context, None) ([]Applicant, error) {
	return s.applicants(people.Directory.Waiting)
}

func (s *Service) others(context.Context, None) ([]Applicant, error) {
	return s.applicants(people.Directory.Others)
}

// applicants are those of the provider that signs in now.
func (s *Service) applicants(of func(people.Directory, string, time.Time) []people.Person) ([]Applicant, error) {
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
	list := []Applicant{}
	for _, p := range of(d, settings.Issuer, time.Now()) {
		a := Applicant{Key: p.Key, Name: p.Login, Number: p.Subject, State: p.State, Since: p.Asked, Admin: d.Admins[p.Key]}
		if p.State != people.Waiting {
			a.Since = p.Decided
		}
		if p.Issuer == people.GitHub {
			a.Profile = people.GitHub + "/" + url.PathEscape(p.Login)
		}
		list = append(list, a)
	}
	return list, nil
}

func (s *Service) approve(ctx context.Context, in inPerson) (Empty, error) {
	return Empty{}, s.decide(ctx, in, people.Approve, "approval")
}

func (s *Service) refuse(ctx context.Context, in inPerson) (Empty, error) {
	return Empty{}, s.decide(ctx, in, people.Refuse, "refusal")
}

func (s *Service) block(ctx context.Context, in inBlock) (Reach, error) {
	if err := s.decide(ctx, in.inPerson, people.Block, "block"); err != nil {
		return Reach{}, err
	}
	return Reach{unreached}, nil
}

func (s *Service) unblock(ctx context.Context, in inPerson) (Empty, error) {
	return Empty{}, s.decide(ctx, in, people.Unblock, "unblock")
}

// decide makes a decision of who asks; noun is what it is called when it can't be written.
func (s *Service) decide(ctx context.Context, in inPerson, action, noun string) error {
	if err := s.onlyHere(); err != nil {
		return err
	}
	settings, err := s.settings()
	if err != nil {
		return err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	err = s.People.Decide(people.Decision{Action: action, Key: in.Key, Login: in.Login, By: a.who.Key, Issuer: settings.Issuer}, time.Now())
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
