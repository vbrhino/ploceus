package api

// When an environment of the server sleeps and is deleted, and whether it is kept: decided under the lock of the people,
// within what the limits of its team allow. The limits are asked here only, never by the janitor: a lower one stops and
// deletes nothing.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
)

type inTimes struct {
	inEnvironment
	SleepAfter  string `json:"sleepAfter,omitempty" doc:"without use, such as 8h or never; left out: as the policy says"`
	DeleteAfter string `json:"deleteAfter,omitempty" doc:"asleep, such as 14d or never; left out: as the policy says"`
	// Without it nothing is compared: a script that knows what it wants says only that.
	Shown *OwnTimes `json:"shown,omitempty" doc:"the own times that the list showed; 409 when they are others now; left out: not compared"`
}

func (in inTimes) check() error {
	if _, err := lifetime.DefaultPolicy.Given(in.SleepAfter, in.DeleteAfter); err != nil {
		return Problem{http.StatusBadRequest, err.Error()}
	}
	return nil
}

func timesInTheLog(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		var to inTimes
		if err == nil && json.Unmarshal(body, &to) == nil {
			var set []string
			if to.SleepAfter != "" {
				set = append(set, "sleep after: "+to.SleepAfter)
			}
			if to.DeleteAfter != "" {
				set = append(set, "delete after: "+to.DeleteAfter)
			}
			c.what = cmp.Or(strings.Join(set, ", "), "as the policy says")
		}
		return c, err
	}
	return r
}

func (s *Service) times(ctx context.Context, in inTimes) (Output, error) {
	if s.Laptop != nil {
		return Output{}, onlyOnTheServer
	}
	settings, err := s.settings()
	if err != nil {
		return Output{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	var said Output
	err = s.onEnvironment(ctx, asks(ctx), in.NS, func(k kube.Cluster, n kube.Namespace, d people.Directory) error {
		if sleep, asleep := lifetime.OwnTimes(n); in.Shown != nil && *in.Shown != (OwnTimes{sleep, asleep}) {
			return Problem{http.StatusConflict, "the times of " + in.NS + " changed meanwhile; look at them again"}
		}
		policy, err := lifetime.ReadPolicy(k)
		if err != nil {
			return err
		}
		// On the policy, not on the times that it has: those can be unreadable, and this puts them right.
		to, err := policy.Given(in.SleepAfter, in.DeleteAfter)
		if err != nil {
			return err
		}
		if err := mayTime(d, a.who.Key, settings.Issuer, n.Metadata.Labels[kube.TeamLabel], to, in.SleepAfter == "", in.DeleteAfter == ""); err != nil {
			return err
		}
		said = Output{fmt.Sprintf("%s: %s\n", in.NS, to)}
		return lifetime.SetTimes(k, n, lifetime.Own(in.SleepAfter, in.DeleteAfter))
	})
	if err != nil {
		return Output{}, err
	}
	return said, nil
}

// keep is persist and unpersist on the server.
func (s *Service) keep(ctx context.Context, ns string, on bool) (Output, error) {
	settings, err := s.settings()
	if err != nil {
		return Output{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	err = s.onEnvironment(ctx, asks(ctx), ns, func(k kube.Cluster, n kube.Namespace, d people.Directory) error {
		if on {
			if err := mayKeep(d, a.who.Key, settings.Issuer, n.Metadata.Labels[kube.TeamLabel]); err != nil {
				return err
			}
		}
		return lifetime.Keep(k, n, on)
	})
	if err != nil {
		return Output{}, err
	}
	return Output{fmt.Sprintf("%s persistent: %t\n", ns, on)}, nil
}

// limitsFor are the limits of a team that hold for who has this key: none hold for a global admin.
func limitsFor(d people.Directory, key, issuer, team string) people.Limits {
	if people.May(d.Actor(key, issuer), people.RightGlobal, people.Spot{}) {
		return people.Limits{}
	}
	return d.Teams[team].Limits
}

// mayKeep says why who has this key keeps nothing for ever in team.
func mayKeep(d people.Directory, key, issuer, team string) error {
	switch limits := limitsFor(d, key, issuer, team); {
	case limits.Unreadable:
		return Problem{http.StatusConflict, "the limits of team " + team + " can't be read, so nothing new is kept in it; a global admin sets them anew"}
	case limits.SleepAfter != "":
		return Problem{http.StatusConflict, "team " + team + " allows " + limits.Most() + " at most, so nothing in it is kept for ever; a global admin can keep it, or raises the limit"}
	}
	return nil
}

// mayTime says why who has this key gives no environment of team these times. A time that was left out is the one of the
// policy, and the refusal says so: who reads it didn't type it.
func mayTime(d people.Directory, key, issuer, team string, to lifetime.Policy, leftSleep, leftDelete bool) error {
	limits := limitsFor(d, key, issuer, team)
	switch {
	case limits.Unreadable:
		return Problem{http.StatusConflict, "the limits of team " + team + " can't be read, so no times are set in it; a global admin sets them anew"}
	case limits.Above(to.SleepAfter, to.DeleteAfter, false) != "":
		var follows []string
		maxSleep, maxAsleep := limits.Times()
		if leftSleep && maxSleep > 0 && to.SleepAfter > maxSleep {
			follows = append(follows, "sleep after was left out, so it follows the policy, whose "+lifetime.Period(to.SleepAfter)+" is above the limit")
		}
		if leftDelete && maxAsleep > 0 && to.DeleteAfter > maxAsleep {
			follows = append(follows, "delete after was left out, so it follows the policy, whose "+lifetime.Period(to.DeleteAfter)+" is above the limit")
		}
		why := "team " + team + " allows " + limits.Most() + " at most; "
		if len(follows) > 0 {
			why += strings.Join(follows, ", and ") + ": give it here; "
		}
		return Problem{http.StatusConflict, why + "a global admin can set longer times, or raises the limit"}
	}
	return nil
}

// held is what a list of environments is compared with, read once for all of them.
type held struct {
	issuer string
	d      people.Directory
	// used is empty while no team has a limit on memory, and when it can't be listed.
	used map[string]float64
}

// heldTo reads what listed environments are compared with.
func (s *Service) heldTo(ctx context.Context) (held, error) {
	var h held
	settings, err := s.settings()
	if err != nil {
		return h, err
	}
	h.issuer = settings.Issuer
	if h.d, err = s.directory(); err != nil {
		return h, err
	}
	for _, team := range h.d.Teams {
		if team.Limits.MemoryGi != nil {
			h.used = s.memoryUsed(ctx)
			break
		}
	}
	return h, nil
}

// limitedBy says of a listed environment how it stands to the limits of its team.
func (h held) limitedBy(ctx context.Context, e *Listed, at where) {
	// Empty when its own times can't be read: the list says that it can't expire.
	sleep, _ := lifetime.ParsePeriod(e.SleepAfter)
	asleep, _ := lifetime.ParsePeriod(e.DeleteAfter)
	limits := h.d.Teams[at.Team].Limits
	if used, known := h.used[e.Name]; known && limits.MemoryGi != nil {
		gi := people.Gi(used)
		e.MemoryGi = &gi
	}
	why := []string{limits.Above(sleep, asleep, e.Persistent), limits.AboveMemory(h.used[e.Name])}
	e.AboveLimit = strings.Join(slices.DeleteFunc(why, func(text string) bool { return text == "" }), "; ")
	a, _ := ctx.Value(askedKey{}).(asked)
	e.NoKeep = slices.Contains(e.May, "times") && mayKeep(h.d, a.who.Key, h.issuer, at.Team) != nil
}
