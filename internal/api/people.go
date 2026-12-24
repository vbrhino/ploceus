package api

// Who waits to be let in, for the global admins of the server.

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

// Applicant is somebody who waits.
type Applicant struct {
	Key     string `json:"key"`
	Name    string `json:"name" doc:"at the provider; it can be chosen to look like that of somebody else"`
	Number  string `json:"number" doc:"of the account at the provider; it never changes"`
	State   string `json:"state"`
	Since   string `json:"since"`
	Profile string `json:"profile,omitempty" doc:"their page at GitHub"`
}

type inPerson struct {
	Key   string `path:"key" json:"-" audit:"detail"`
	Login string `json:"login" doc:"the name that the list showed" audit:"what"`
}

var personKey = regexp.MustCompile(`^[0-9a-f]{20}$`)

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
	for _, p := range d.Waiting(settings.Issuer) {
		a := Applicant{Key: p.Key, Name: p.Login, Number: p.Subject, State: p.State, Since: p.Asked}
		if p.Issuer == people.GitHub {
			a.Profile = people.GitHub + "/" + url.PathEscape(p.Login)
		}
		list = append(list, a)
	}
	return list, nil
}

func (s *Service) approve(ctx context.Context, in inPerson) (Empty, error) {
	if err := s.onlyHere(); err != nil {
		return Empty{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	err := s.People.Approve(in.Key, in.Login, a.who.Key, time.Now())
	var denied people.Denial
	switch {
	case errors.As(err, &denied):
		return Empty{}, Problem{http.StatusBadRequest, err.Error()}
	case err != nil:
		fmt.Fprintln(os.Stderr, "an approval can't be written:", err)
		return Empty{}, Problem{http.StatusServiceUnavailable, "the approval can't be written down; try again"}
	}
	return Empty{}, nil
}
