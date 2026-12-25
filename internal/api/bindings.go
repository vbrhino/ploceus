package api

// What a change of rights writes into Kubernetes right away. The change itself is made by then, so nothing here fails
// it: what isn't written the loop of the server writes, and a right that was taken away and still holds there is named.

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
)

const (
	keepsTrying = ": the server keeps trying to take that away"
	unwritten   = "The rights in Kubernetes couldn't be written: the server keeps trying to"
)

// What is said of a right that still holds: by a key that still works, or only by a name in a binding.
const (
	stillLets  = "Kubernetes still lets them change "
	stillNamed = "They are still named in the binding of "
)

// heldThere says why a binding stays that the server can't remove.
func heldThere(finalizer string) string {
	return ": rolebinding " + rights.Binding + " there " + kube.Held(finalizer)
}

// Rights is the one writer of the bindings that say who may change an environment, for the loop of the server too.
func (s *Service) Rights() *rights.Writer {
	s.writing.Do(func() {
		s.writer = &rights.Writer{People: s.People, Issuer: func() (string, error) {
			settings, err := s.settings()
			return settings.Issuer, err
		}}
	})
	return s.writer
}

// bind writes what a change touched. Never under the lock of the people: it takes it. What goes wrong is said in the
// output of the server.
func (s *Service) bind(by people.Waiter, t rights.Touched) (left []rights.Left, err error) {
	k, err := s.keeper()
	if err == nil {
		left, err = s.Rights().Write(k, by, t)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "the rights in Kubernetes aren't written:", err)
	}
	for _, l := range left {
		fmt.Fprintln(os.Stderr, "the rights in Kubernetes aren't written:", l.Err)
	}
	return left, err
}

// taken writes a change that takes rights from the person with this key, and gives the lines for what a change didn't
// reach, which begin with still: none when Kubernetes says so too. lost are the environments that they could change and
// no longer may, and false when that isn't known; it is asked only when the bindings couldn't be looked at.
func (s *Service) taken(ctx context.Context, key, still string, lost func() ([]where, bool)) []string {
	left, err := s.bind(after(ctx).First(), rights.Touched{Key: key})
	var stays []where
	if err != nil {
		all, known := lost()
		if !known {
			return []string{unwritten}
		}
		stays = all
	}
	var lines []string
	for _, l := range left {
		at := whereIs(l.Namespace)
		switch {
		case !slices.Contains(l.Stale, key):
		case l.Finalizer != "" && can(ctx, people.RightSee, at) == nil:
			lines = append(lines, still+at.ns+heldThere(l.Finalizer))
		default:
			stays = append(stays, at)
		}
	}
	names, more := named(ctx, stays)
	switch {
	case len(names) == 0 && more == 0:
		return lines
	case len(names) == 0 && more == 1:
		names = []string{"1 environment"}
	case len(names) == 0:
		names = []string{fmt.Sprintf("%d environments", more)}
	case more > 0:
		names = append(names, fmt.Sprintf("%d more", more))
	}
	return append(lines, still+strings.Join(names, ", ")+keepsTrying)
}

// lostBy says what somebody could change before a change of theirs and not after it, by what was read before.
func (s *Service) lostBy(was lookedAt, key, action, team string) func() ([]where, bool) {
	return func() ([]where, bool) {
		settings, err := s.settings()
		if was.err != nil || err != nil {
			return nil, false
		}
		before := was.d.Actor(key, settings.Issuer)
		after := before.After(action, team)
		var lost []where
		for _, n := range was.envs {
			if at := whereIs(n); people.May(before, people.RightChange, at.Spot) && !people.May(after, people.RightChange, at.Spot) {
				lost = append(lost, at)
			}
		}
		return lost, true
	}
}
