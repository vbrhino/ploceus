package api

// Cleaning up an environment that somebody else could change, and opening it again.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
)

// cleanUp writes the label that closes the environment and says how far it is; the loop of the server does the rest.
func (s *Service) cleanUp(ctx context.Context, in inDelete) (Output, error) {
	if s.Laptop != nil {
		return Output{}, onlyOnTheServer
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	said := in.NS + " is being cleaned up: everything in it stops\n"
	err := s.onEnvironment(ctx, asks(ctx), in.NS, func(k kube.Cluster, n kube.Namespace, _ people.Directory) error {
		if !clean.Started(n) {
			return clean.Start(k, n, a.who.Login)
		}
		switch n.Metadata.Labels[kube.ClosedLabel] {
		case kube.Settling:
			said = in.NS + " is cleaned up all but: it can be opened in a moment\n"
		case kube.Clean:
			said = in.NS + " is clean already: open it\n"
		}
		return nil
	})
	if err != nil {
		return Output{}, err
	}
	return Output{said + s.lingering(ctx, in.NS)}, nil
}

// lingering takes the binding of a closed environment away at once, as it has admin and the clean-up takes a while to get
// to it, and says when Kubernetes still lets people change it.
func (s *Service) lingering(ctx context.Context, ns string) string {
	left, err := s.bind(after(ctx).First(), rights.Touched{Namespaces: []string{ns}})
	stale := slices.IndexFunc(left, func(l rights.Left) bool { return len(l.Stale) > 0 })
	switch {
	case stale >= 0 && left[stale].Finalizer != "":
		return "Kubernetes still lets people change it" + heldThere(left[stale].Finalizer) + "\n"
	case stale >= 0 || err != nil:
		return "Kubernetes still lets people change it" + keepsTrying + "\n"
	}
	return ""
}

var onlyOnTheServer = Problem{http.StatusConflict, "this works on the page of the server"}

// open makes a clean environment whole again and takes the label off last. It is closed until then, so asking again
// finishes what stopped halfway.
func (s *Service) open(ctx context.Context, in inEnvironment) (Output, error) {
	if s.Laptop != nil {
		return Output{}, onlyOnTheServer
	}
	var n kube.Namespace
	var k kube.Cluster
	err := s.onEnvironment(ctx, asks(ctx), in.NS, func(cluster kube.Cluster, read kube.Namespace, d people.Directory) error {
		k, n = cluster, read
		if !n.Closed() {
			return nil
		}
		_, err := s.takesOver(ctx, d, whereIs(n))
		return err
	})
	if err != nil || !n.Closed() {
		return Output{in.NS + " is open\n"}, err
	}
	if err := openable(k, n); err != nil {
		return Output{}, err
	}
	policy, err := lifetime.ReadPolicy(k)
	if err != nil {
		return Output{}, err
	}
	var made Output
	// Outside the lock of the people: it can wait minutes for variables. Nothing is written on the Namespace until it did.
	if made, err = output(func(out io.Writer) error { return lifetime.CreateIn(out, k, n, policy) }); err != nil {
		return Output{}, err
	}
	// Before the label goes: nothing is made in it until then.
	s.capMemory(k, n)
	// The environment is made by now, so this finishes.
	err = s.onEnvironment(ctx, after(ctx), in.NS, func(k kube.Cluster, n kube.Namespace, d people.Directory) error {
		if !n.Closed() {
			return nil
		}
		if n.Metadata.Labels[kube.ClosedLabel] != kube.Clean {
			return notClean(in.NS, "it is being cleaned up")
		}
		takes, err := s.takesOver(ctx, d, whereIs(n))
		if err != nil {
			return err
		}
		return clean.Open(k, n, takes)
	})
	if err == nil {
		_, _ = s.bind(after(ctx), rights.Touched{Namespaces: []string{in.NS}}) // nobody lost anything
	}
	return made, err
}

// openable says why an environment can't be opened now. One that isn't clean after all goes back into the loop.
func openable(k kube.Cluster, n kube.Namespace) error {
	ns := n.Metadata.Name
	if !clean.Started(n) {
		return Problem{http.StatusConflict, "environment " + ns + " was closed by a cluster admin; clean it up first, or ask a cluster admin to open it"}
	}
	left, err := clean.Unfinished(k, n)
	switch {
	case err != nil:
		return mayNotLook(ns, err)
	case n.Metadata.Labels[kube.ClosedLabel] == kube.Clean && left == "":
		return nil
	case n.Metadata.Labels[kube.ClosedLabel] == kube.Clean:
		if err := clean.Again(k, n); err != nil && !errors.Is(err, kube.ErrChanged) {
			return err
		}
	}
	if left == "" {
		left = "it is being cleaned up"
	}
	return notClean(ns, left)
}

func notClean(ns, why string) error {
	return Problem{http.StatusConflict, fmt.Sprintf("environment %s isn't clean yet: %s; try again in a moment", ns, why)}
}

// takesOver says who owns the environment once it is open: nil when its owner stays, as who may still delete it. Of one
// whose owner left, that is who asks, and only an admin of the team.
func (s *Service) takesOver(ctx context.Context, d people.Directory, at where) (*clean.Holder, error) {
	settings, err := s.settings()
	if err != nil {
		return nil, err
	}
	if at.Person == "" || at.Team == "" {
		return nil, nil
	}
	switch d.Standing(at.Person, settings.Issuer, at.Spot) {
	case people.Stays:
		return nil, nil
	case people.Unknown:
		return nil, Problem{http.StatusConflict, "it can't be told whether environment " + at.ns + " still has its owner, as what is kept of them or of team " +
			at.Team + " can't be read; a global admin looks into it"}
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	if d.Actor(a.who.Key, settings.Issuer).Roles[at.Team] != people.TeamAdmin {
		return nil, Problem{http.StatusConflict, "the owner of environment " + at.ns + " is out of team " + at.Team + "; an admin of team " + at.Team + " opens it"}
	}
	return &clean.Holder{Person: a.who.Key, Owner: ownerName(d.People[a.who.Key].Login, a.who.Key)}, nil
}

// asks is who asks, before anything is written for them.
func asks(ctx context.Context) people.Waiter {
	a, _ := ctx.Value(askedKey{}).(asked)
	return people.For(a.who.Key)
}

// onEnvironment runs do under the lock of the people, on the Namespace as just read and when who asks may still do what
// they ask by what was just read, of them and of the environment. kube.ErrChanged makes it read and decide again.
func (s *Service) onEnvironment(ctx context.Context, by people.Waiter, ns string, do func(k kube.Cluster, n kube.Namespace, d people.Directory) error) error {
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
	err = s.held(ctx, by, func(d people.Directory) error {
		_, err := kube.UntilSettled(func() (int, error) {
			// Not with the context of the request: a change that began goes on, also when the page is closed.
			var n kube.Namespace
			if err := k.Get(&n, "namespace", ns); err != nil && !strings.Contains(err.Error(), "NotFound") {
				return 0, err
			}
			at, err := environmentIn(n, ns)
			if err != nil {
				return 0, err
			}
			who := a.who
			who.Actor = d.Actor(who.Key, settings.Issuer)
			if err := allowed(who, a.route, at); err != nil {
				return 0, err
			}
			if n.Metadata.DeletionTimestamp != nil {
				return 0, Problem{http.StatusConflict, "environment " + ns + " is being deleted"}
			}
			return 0, do(k, n, d)
		})
		return err
	})
	if errors.Is(err, kube.ErrChanged) {
		return Problem{http.StatusConflict, "environment " + ns + " kept changing while it was written; try again"}
	}
	return err
}
