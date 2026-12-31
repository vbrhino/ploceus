package api

// Signing in on a command line, and its keys for Kubernetes. No code, secret, session or key goes into a log or an error.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/people"
)

var challengePattern = regexp.MustCompile(`^[A-Z2-7]{52}$`)

type inTerminal struct {
	Challenge string `json:"challenge" doc:"the hash of the secret of the command that asks"`
}

func (in inTerminal) check() error {
	if !challengePattern.MatchString(in.Challenge) {
		return Problem{http.StatusBadRequest, "invalid request"}
	}
	return nil
}

// Code is what the page takes to the command that asked.
type Code struct {
	Code string `json:"code"`
}

type inRedeem struct {
	Code   string `json:"code" doc:"from the page"`
	Secret string `json:"secret" doc:"of the command that asked"`
}

// Terminal is the session of a command line, and the cluster where its keys count.
type Terminal struct {
	Session   string `json:"session"`
	Login     string `json:"login"`
	Seconds   int    `json:"seconds" doc:"how long the session lasts"`
	Cluster   string `json:"cluster" doc:"the address of the API server, as a laptop reaches it"`
	Authority string `json:"authority" doc:"the certificate of the authority of the API server, PEM"`
	Scheme    string `json:"scheme,omitempty" doc:"http or https, what the server puts before the hosts of the addresses that it shows; absent from a server of before"`
	Port      string `json:"port,omitempty" doc:"what the server puts after those hosts, such as :8443; absent when it shows no port"`
}

// Untold is why a command line can't be told the cluster: a sentence for who asks, and what is for the output.
type Untold struct {
	Said string
	Why  error
}

func (u Untold) Error() string { return u.Said }

func (u Untold) Unwrap() error { return u.Why }

// Key is for Kubernetes.
type Key struct {
	Key     string `json:"key"`
	Seconds int    `json:"seconds" doc:"how long it lasts"`
}

func (s *Service) grant(ctx context.Context, in inTerminal) (Code, error) {
	if err := s.onlyHere(); err != nil {
		return Code{}, err
	}
	settings, err := s.settings()
	if err != nil {
		return Code{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	code, err := s.People.Grant(ctx, settings.Issuer, a.token, in.Challenge, time.Now())
	if err != nil {
		return Code{}, terminalProblem(settings.Issuer, "the code can't be written down", err)
	}
	return Code{code}, nil
}

func (s *Service) redeem(ctx context.Context, in inRedeem) (Terminal, error) {
	if err := s.onlyHere(); err != nil {
		return Terminal{}, err
	}
	settings, err := s.settings()
	if err != nil {
		return Terminal{}, err
	}
	// Anybody can send this, so people that can't be read are told the output as every made-up token is.
	if _, err := s.directory(); err != nil {
		return Terminal{}, err
	}
	// Before the code is used: without them the session is of no use, and the code stays good.
	cluster, authority, scheme, shownPort, err := s.Cluster()
	if err != nil {
		if why := errors.Unwrap(err); why != nil {
			s.repeating("a command line can't be told the cluster", why) // anybody can cause it
		}
		// Not 503: waiting doesn't help, and the command line ends at this status.
		return Terminal{}, Problem{http.StatusNotImplemented, err.Error()}
	}
	token, login, seconds, err := s.People.Redeem(ctx, settings.Issuer, in.Code, in.Secret, time.Now())
	if err != nil {
		return Terminal{}, terminalProblem(settings.Issuer, "the sign-in can't be written down", err)
	}
	key, _, _ := strings.Cut(token, ".")
	s.note("terminal", "done", login, key)
	return Terminal{token, login, seconds, cluster, authority, scheme, shownPort}, nil
}

// issueKey writes no line per key: kubectl asks for one every hour.
func (s *Service) issueKey(ctx context.Context, _ None) (Key, error) {
	if err := s.onlyHere(); err != nil {
		return Key{}, err
	}
	settings, err := s.settings()
	if err != nil {
		return Key{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	key, seconds, err := s.People.IssueKey(ctx, settings.Issuer, a.token, time.Now())
	if err != nil {
		return Key{}, terminalProblem(settings.Issuer, "the key can't be made", err)
	}
	return Key{key, seconds}, nil
}

// terminalProblem is what a command line is told. What the cluster said is for who reads the output of the server.
func terminalProblem(issuer, failed string, err error) error {
	switch {
	case errors.Is(err, people.ErrBusy):
		return tooMany
	case errors.Is(err, people.ErrBadCode), errors.Is(err, people.ErrNotPage), errors.Is(err, people.ErrNotTerminal):
		return Problem{http.StatusForbidden, err.Error()}
	case errors.Is(err, people.ErrSessionOver):
		return Problem{http.StatusUnauthorized, err.Error()}
	case errors.Is(err, people.ErrNotApproved):
		return Problem{http.StatusForbidden, notApproved}
	case errors.Is(err, people.ErrNoAdmin):
		return noAdmin(issuer)
	case !inTime(err):
		return notAnswered(err)
	}
	fmt.Fprintf(os.Stderr, "%s: %v\n", failed, err)
	return Problem{http.StatusServiceUnavailable, failed + "; try again"}
}
