package api

// Letting in by name who never signed in: a global admin sees which account it is, and then lets it in.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
)

type inAccount struct {
	Name string `query:"name" json:"-"`
}

// Account is one of the provider, before it is let in.
type Account struct {
	Key     string `json:"key"`
	Name    string `json:"name" doc:"at the provider; it can be chosen to look like that of somebody else"`
	Number  string `json:"number" doc:"of the account at the provider; it never changes"`
	Made    string `json:"made,omitempty" doc:"when the account was made"`
	Profile string `json:"profile,omitempty" doc:"their page at GitHub"`
	State   string `json:"state,omitempty" doc:"of who is on the list already"`
}

type inAdd struct {
	Number string `json:"number" doc:"of the account: the number at GitHub, the sub at an OpenID provider"`
	Login  string `json:"login" doc:"the name of the account, as it was shown; one line of at most 60 bytes" audit:"what"`
	Team   string `json:"team,omitempty" doc:"a team to make them a member of; left out: none" audit:"team"`
}

func (in inAdd) check() error {
	switch {
	case kube.OneLine(in.Login, 60) != in.Login:
		return Problem{http.StatusBadRequest, "give the name of the account: one line of at most 60 bytes"}
	case in.Team != "" && !people.TeamName(in.Team):
		return badTeam
	}
	return nil
}

// Added is what is true after letting somebody in.
type Added struct {
	Result string `json:"result" doc:"let in, in already, or renamed: in already, and only the name changed"`
	Role   string `json:"role,omitempty" doc:"theirs in the team that was named"`
}

func (s *Service) account(ctx context.Context, in inAccount) (Account, error) {
	if err := s.onlyHere(); err != nil {
		return Account{}, err
	}
	settings, err := s.settings()
	if err != nil {
		return Account{}, err
	}
	if settings.API == "" {
		return Account{}, Problem{http.StatusBadRequest, "this provider can't be asked for an account: give its sub yourself; nothing is looked up then"}
	}
	a, err := people.LookUp(ctx, settings.API, settings.Issuer, in.Name)
	if err != nil {
		return Account{}, notFound(settings.API, err)
	}
	d, err := s.directory()
	if err != nil {
		return Account{}, err
	}
	found := Account{Key: people.Key(a.Issuer, a.Subject), Name: a.Login, Number: a.Subject}
	if !a.Made.IsZero() {
		found.Made = a.Made.UTC().Format(time.RFC3339)
	}
	if a.Issuer == people.GitHub {
		found.Profile = people.GitHub + "/" + url.PathEscape(a.Login)
	}
	if p, known := d.People[found.Key]; known && !p.Gone(time.Now()) {
		found.State = p.State
	}
	return found, nil
}

// notFound says why there is no account, and never with the status of the provider: the page reads 401 and 403 as its own.
func notFound(api string, err error) error {
	var no people.Denial
	var not people.NotLooked
	switch {
	case errors.As(err, &no):
		return Problem{http.StatusBadRequest, err.Error()}
	case !errors.As(err, &not):
		return err
	}
	fmt.Fprintln(os.Stderr, err)
	why := "GitHub can't be asked about " + not.Name + " now"
	if not.Status == http.StatusForbidden || not.Status == http.StatusTooManyRequests {
		why = "GitHub was asked too often without a key"
	}
	return Problem{http.StatusBadGateway, why + ": give the number instead, which is the \"id\" at " + api + "/users/" + not.Name}
}

// subjectIn is the number that was sent, as the sign-in of this provider keeps it.
func (s *Service) subjectIn(number string) (issuer, subject string, err error) {
	settings, err := s.settings()
	if err != nil {
		return "", "", err
	}
	subject, ok := people.Subject(settings.OpenID == "", number)
	switch {
	case ok:
		return settings.Issuer, subject, nil
	case settings.OpenID == "":
		return "", "", Problem{http.StatusBadRequest, "the number of an account is a number above 0"}
	}
	return "", "", Problem{http.StatusBadRequest, "a sub is " + people.SubRule}
}

func (s *Service) letIn(ctx context.Context, in inAdd) (Added, error) {
	if err := s.onlyHere(); err != nil {
		return Added{}, err
	}
	issuer, subject, err := s.subjectIn(in.Number)
	if err != nil {
		return Added{}, err
	}
	var got people.Admitted
	err = s.asAdmin(ctx, "approval", func(by, _ string) error {
		got, err = s.People.LetIn(ctx, people.Account{Issuer: issuer, Subject: subject, Login: in.Login}, in.Team, by, time.Now())
		return err
	})
	if err != nil {
		return Added{}, err
	}
	_, _ = s.bind(after(ctx), rights.Touched{Key: people.Key(issuer, subject)}) // nobody lost anything
	return Added(got), nil
}

// keyInTheLog writes down whom it is about, also for who is refused: the request has a number, not a key.
func (s *Service) keyInTheLog(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		var in inAdd
		if err == nil && json.Unmarshal(body, &in) == nil {
			if issuer, subject, wrong := s.subjectIn(in.Number); wrong == nil {
				c.detail = people.Key(issuer, subject)
			}
		}
		return c, err
	}
	return r
}
