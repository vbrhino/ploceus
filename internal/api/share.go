package api

// Whom an environment is shared with: who may delete it says so, about somebody of its team.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
)

type inShare struct {
	inEnvironment
	Person string `json:"person" doc:"the key of the person" audit:"detail"`
	Login  string `json:"login" doc:"the name that the list showed" audit:"what"`
}

func (in inShare) check() error { return inPerson{Key: in.Person}.check() }

// inUnshare needs no name: who is gone has none, and any key that the environment is shared with can be taken back.
type inUnshare struct {
	inEnvironment
	Person string `json:"person" doc:"the key of the person" audit:"detail"`
	Login  string `json:"login,omitempty" doc:"the name that the list showed" audit:"what"`
}

func (in inUnshare) check() error { return inPerson{Key: in.Person}.check() }

// Unshared is what taking a share back leaves as it is.
type Unshared struct {
	Left  []string `json:"left" doc:"what taking it back doesn't reach"`
	Could []string `json:"could,omitempty" doc:"the environment, when they could change it and no longer may"`
}

func (s *Service) share(ctx context.Context, in inShare) (Empty, error) {
	err := s.sharing(ctx, people.For, in.NS, func(d people.Directory, issuer string, at where) ([]string, error) {
		if at.Person == "" || at.Team == "" {
			return nil, Problem{http.StatusConflict, "environment " + in.NS + " belongs to nobody, so it can't be shared"}
		}
		// One answer for everybody who can't get it: an owner may not learn who is known, or blocked.
		if d.Actor(in.Person, issuer).Roles[at.Team] == "" {
			return nil, Problem{http.StatusNotFound, people.NotThere(at.Team)}
		}
		if in.Person == at.Person {
			return nil, Problem{http.StatusBadRequest, "environment " + in.NS + " is theirs already"}
		}
		if name := d.People[in.Person].Login; name != in.Login {
			return nil, Problem{http.StatusBadRequest, fmt.Sprintf("the name of this account is %s now, not %s; look at the list again", name, in.Login)}
		}
		if slices.Contains(at.Shared, in.Person) {
			return at.Shared, nil
		}
		return append(slices.Clone(at.Shared), in.Person), nil
	})
	if err == nil {
		_, _ = s.bind(after(ctx), rights.Touched{Namespaces: []string{in.NS}}) // nobody lost anything
	}
	return Empty{}, err
}

// namedAsKnown writes down what the people call who the request is about, not what was sent: nothing checks that.
func (s *Service) namedAsKnown(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err == nil && s.Laptop == nil {
			d, _ := s.directory() // unread, or gone: no name, and the key stands beside it
			c.what = d.People[c.detail].Login
		}
		return c, err
	}
	return r
}

func (s *Service) unshare(ctx context.Context, in inUnshare) (Unshared, error) {
	var could []string
	first := func(key string) people.Waiter { return people.For(key).First() }
	err := s.sharing(ctx, first, in.NS, func(d people.Directory, issuer string, at where) ([]string, error) {
		rest := at.Spot
		rest.Shared = slices.DeleteFunc(slices.Clone(at.Shared), func(key string) bool { return key == in.Person })
		could = nil
		if a := d.Actor(in.Person, issuer); !at.cleans && people.Loses(a, a, at.Spot, rest) {
			could = []string{in.NS}
		}
		return rest.Shared, nil
	})
	if err != nil {
		return Unshared{}, err
	}
	left := []string{"What they started in this environment goes on, and so do the keys of its pods, which they may have copied: cleaning it up ends both"}
	unbound, err := s.bind(after(ctx).First(), rights.Touched{Namespaces: []string{in.NS}})
	stale := slices.IndexFunc(unbound, func(l rights.Left) bool { return slices.Contains(l.Stale, in.Person) })
	switch {
	case stale >= 0 && unbound[stale].Finalizer != "":
		left = append(left, stillLets+in.NS+heldThere(unbound[stale].Finalizer))
	case stale >= 0 || err != nil && could != nil:
		left = append(left, stillLets+in.NS+keepsTrying)
	}
	return Unshared{left, could}, nil
}

// sharing changes whom an environment is shared with, under the lock of the people: who asks may still do so by what was
// just read, of them and of the environment.
func (s *Service) sharing(ctx context.Context, turn func(key string) people.Waiter, ns string, change func(d people.Directory, issuer string, at where) ([]string, error)) error {
	if err := s.onlyHere(); err != nil {
		return err
	}
	settings, err := s.settings()
	if err != nil {
		return err
	}
	k, err := s.keeper()
	if err != nil {
		return err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	err = s.held(ctx, turn(a.who.Key), func(d people.Directory) error {
		return lifetime.Share(k, ns, func(n kube.Namespace) ([]string, error) {
			at, err := environmentIn(n, ns)
			if err != nil {
				return nil, err
			}
			who := a.who
			who.Actor = d.Actor(who.Key, settings.Issuer)
			if err := allowed(who, a.route, at); err != nil {
				return nil, err
			}
			return change(d, settings.Issuer, at)
		})
	})
	if errors.Is(err, kube.ErrChanged) {
		return Problem{http.StatusConflict, "environment " + ns + " kept changing while it was shared; try again"}
	}
	return err
}
