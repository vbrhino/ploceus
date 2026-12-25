package api

// What a block, a removal as global admin, a drop from a team or a loss of the role of its admin reaches: their own
// environments that they keep no place in are cleaned up by themselves, and those of others that they could change are
// named.

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Reach is what such a change closes, what it may leave behind and what it doesn't reach.
type Reach struct {
	Left       []string `json:"left,omitempty" doc:"what it doesn't reach"`
	Teams      []string `json:"teams,omitempty" doc:"which teams have no admin now"`
	Closed     []string `json:"closed,omitempty" doc:"their own environments, which are being cleaned up"`
	Could      []string `json:"could,omitempty" doc:"environments of others that they could change, where they may have left something that goes on"`
	MoreClosed int      `json:"moreClosed,omitempty" doc:"closed ones that aren't named"`
	MoreCould  int      `json:"moreCould,omitempty" doc:"others that aren't named"`
	// NotClosed are of who left and run on: something of the owner or the team is in doubt.
	NotClosed     []string `json:"notClosed,omitempty" doc:"their own environments, which run on as their owner or team can't be told for sure"`
	MoreNotClosed int      `json:"moreNotClosed,omitempty" doc:"such ones that aren't named"`
}

// What none of them can take back: nothing of it carries a person.
var unreached = []string{
	"Keys that an admin gave out as files keep working where nothing is cleaned up: ploceus server invite, ploceus env create",
	"What they started in environments of others goes on, and so do the keys of the pods there, which they may have copied: cleaning one up ends both",
}

// mostNamed is how many environments an answer names in one list.
const mostNamed = 50

// Closer is what cleans up the environments of who left, for the loop of the server too.
func (s *Service) Closer() *clean.Closer {
	s.closing.Do(func() {
		var log Log = noLog{}
		if s.Audit != nil {
			log = s.Audit
		}
		s.closer = &clean.Closer{People: s.People, Log: log, Issuer: func() (string, error) {
			settings, err := s.settings()
			return settings.Issuer, err
		}}
	})
	return s.closer
}

// lookedAt is who had what before a change: afterwards it can't be told any more.
type lookedAt struct {
	d    people.Directory
	envs []kube.Namespace
	err  error
}

func (s *Service) lookBefore() (was lookedAt) {
	k, err := s.keeper()
	if err == nil {
		was.d, err = s.directory()
	}
	if err == nil {
		was.envs, err = k.Environments()
	}
	was.err = err
	return was
}

// reach fills in what a change of the person with this key reached. The change is made, so nothing here fails it.
func (s *Service) reach(ctx context.Context, r *Reach, was lookedAt, key, action, team string) {
	if was.err != nil {
		fmt.Fprintln(os.Stderr, "what the change reaches can't be read:", was.err)
		r.Left = append(r.Left, "The environments couldn't be read: look over those that they could change"+ownClose(was.d, key, action, team))
		return
	}
	settings, err := s.settings()
	if err != nil {
		return
	}
	before := was.d.Actor(key, settings.Issuer)
	var closed, stayed, could []where
	later := false
	for _, n := range was.envs {
		at := whereIs(n)
		if n.Metadata.DeletionTimestamp != nil {
			continue
		}
		if at.Person == key && !at.closed && closesOwn(before, action, team, at.Team) {
			switch done, err := s.closeNow(ctx, at.ns); {
			case done:
				closed = append(closed, at)
			case err != nil:
				fmt.Fprintf(os.Stderr, "%s isn't cleaned up yet: %v\n", at.ns, err)
				later = true
			case action != people.Drop || !before.Admin: // a global admin who is taken out keeps theirs
				stayed = append(stayed, at)
			}
		}
		if !at.cleans && people.Loses(before, before.After(action, team), at.Spot, at.Spot) {
			could = append(could, at)
		}
	}
	if later {
		r.Left = append(r.Left, "Not all of their own environments could be cleaned up now: that goes on by itself")
	}
	r.Closed, r.MoreClosed = named(ctx, closed)
	r.NotClosed, r.MoreNotClosed = named(ctx, stayed)
	r.Could, r.MoreCould = named(ctx, could)
	s.recent.drop() // or a kept list shows them open
}

// closesOwn says whether the change can end their place in an environment of their own, of team of. Whether it did,
// people.Directory.Closes tells.
func closesOwn(before people.Actor, action, team, of string) bool {
	switch action {
	case people.Block:
		return true
	case people.Drop:
		return of == team
	case people.Dismiss: // their own lived on by the right alone, where they have no role
		return before.Roles[of] == ""
	}
	return false
}

// ownClose says that their own environments are cleaned up, only where that is so: a demotion closes none, and a global
// admin who is taken out of a team keeps theirs. Without any global admin in d, it isn't known who is one.
func ownClose(d people.Directory, key, action, team string) string {
	switch {
	case action == people.Block:
		return ". Their own are cleaned up by themselves"
	case action == people.Dismiss:
		return ". Their own in teams that they aren't in are cleaned up by themselves"
	case action == people.Drop && len(d.Admins) > 0 && !d.Admins[key]:
		return ". Their own in team " + team + " are cleaned up by themselves"
	}
	return ""
}

func (s *Service) closeNow(ctx context.Context, ns string) (bool, error) {
	k, err := s.keeper()
	if err != nil {
		return false, err
	}
	return s.Closer().Close(k, ns, after(ctx).First())
}

// named gives the names of those that who asks may see, at most mostNamed of them, and how many there are besides.
func named(ctx context.Context, all []where) (names []string, more int) {
	for _, at := range all {
		if can(ctx, people.RightSee, at) != nil {
			more++
			continue
		}
		names = append(names, at.ns)
	}
	slices.Sort(names)
	if over := len(names) - mostNamed; over > 0 {
		names, more = names[:mostNamed], more+over
	}
	return names, more
}
