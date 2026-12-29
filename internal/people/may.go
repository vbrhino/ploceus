package people

// The table of who may what.

import (
	"maps"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Right is what something asks of who does it.
type Right int

const (
	RightNone       Right = iota // nobody: whatever was given no right
	RightOpen                    // anybody
	RightEach                    // whoever is approved, about each thing that they may see
	RightCreate                  // make an environment in a team
	RightSee                     // see an environment
	RightChange                  // change what runs in it
	RightOwn                     // what is up to its owner, such as deleting it
	RightTimes                   // decide when it sleeps and is deleted, and whether it is kept
	RightPeople                  // decide about the people of a team
	RightPeopleList              // see who is let in
	RightCatalog                 // choose the repositories of a team
	RightGlobal                  // what is up to global admins
)

// Actor is who does something, with the roles that count. The zero value may nothing that isn't open.
type Actor struct {
	Key   string
	Admin bool              // a global admin
	Roles map[string]string // by team: Member or TeamAdmin
}

// Spot is the place of what is done: of an environment its person, its team and whom it is shared with.
type Spot struct {
	Person, Team string
	Shared       []string
}

// SpotOf reads the place from what a Namespace holds. A text that is no key is shared with nobody.
func SpotOf(person, team, shared string) Spot {
	keys := slices.DeleteFunc(strings.Split(shared, ","), func(key string) bool { return !IsKey(key) })
	return Spot{Person: person, Team: team, Shared: keys}
}

// May says whether an actor has a right at a place.
func May(a Actor, right Right, at Spot) bool {
	role := a.Roles[at.Team]
	switch {
	case right == RightNone:
		return false
	case right == RightOpen, a.Admin:
		return true
	case right == RightEach:
		return a.Key != ""
	case right == RightCreate:
		return role != ""
	case right == RightPeople, right == RightCatalog:
		return role == TeamAdmin
	case right == RightPeopleList:
		return slices.Contains(slices.Collect(maps.Values(a.Roles)), TeamAdmin)
	}
	return mayThere(a.Key, role, right, at)
}

// mayThere is May about an environment. Without its person or its team nobody has a right in it.
func mayThere(key, role string, right Right, at Spot) bool {
	if at.Person == "" || at.Team == "" || role == "" {
		return false
	}
	lead := role == TeamAdmin
	switch right {
	case RightSee:
		return true
	case RightChange:
		return lead || at.Person == key || slices.Contains(at.Shared, key)
	case RightOwn:
		return lead || at.Person == key
	case RightTimes:
		return lead
	}
	return false
}

// Actor is the person with this key as May takes them: empty for who isn't approved or is of another provider.
func (d Directory) Actor(key, issuer string) Actor {
	if p := d.People[key]; p.State != Approved || p.Issuer != issuer {
		return Actor{}
	}
	a := Actor{Key: key, Admin: d.Admins[key], Roles: map[string]string{}}
	for name, t := range d.Teams {
		if role := t.Roles[key]; role != "" {
			a.Roles[name] = role
		}
	}
	return a
}

// Changers gives for a place the keys of everybody who may change it, sorted: who is in the binding of an environment
// there. Who everybody is, is read once, however many places are asked about.
func (d Directory) Changers(issuer string) func(at Spot) []string {
	keys := slices.Sorted(maps.Keys(d.People))
	actors := make([]Actor, len(keys))
	for i, key := range keys {
		actors[i] = d.Actor(key, issuer)
	}
	return func(at Spot) []string {
		var may []string
		for i, a := range actors {
			if May(a, RightChange, at) {
				may = append(may, keys[i])
			}
		}
		return may
	}
}

// Standing is what is known of whether the owner of an environment is still theirs to be.
type Standing int

const (
	Stays   Standing = iota // they may still delete it
	Left                    // something says that they may not
	Unknown                 // nothing says either: what is kept of them or of the team can't be read
)

// Standing never takes somebody for gone only because nothing is found of them.
func (d Directory) Standing(key, issuer string, at Spot) Standing {
	p, known := d.People[key]
	team, there := d.Teams[at.Team]
	switch {
	case May(d.Actor(key, issuer), RightOwn, at):
		return Stays
	case !known:
		return Unknown
	case p.State == Blocked || p.Issuer != issuer:
		return Left
	case p.State == Approved && there && !team.Has(key) && d.admins:
		return Left
	}
	return Unknown
}

// Closes says why an environment is cleaned up by itself, as its owner left; empty when it isn't. It is stricter than
// Standing: whatever is in doubt closes nothing, as a mistake here ends what people run. Another provider is never a
// reason, as after a change of provider everybody would be one.
func (d Directory) Closes(issuer string, n kube.Namespace) string {
	if !n.Managed() || n.Closed() || n.Metadata.DeletionTimestamp != nil {
		return ""
	}
	key, name := n.Metadata.Labels[kube.PersonLabel], n.Metadata.Labels[kube.TeamLabel]
	p, known := d.People[key]
	team, there := d.Teams[name]
	switch {
	case !known || !there || !d.admins || d.unread[name] || issuer == "" || p.Issuer != issuer:
		return ""
	case p.State == Blocked:
		return "its owner is blocked"
	case p.State == Approved && !team.Has(key) && !d.Admins[key]:
		return "its owner is out of team " + name
	}
	return ""
}

// After is the actor once they are blocked, no global admin any more, dropped from a team or made a member of it.
func (a Actor) After(action, team string) Actor {
	if action == Block {
		return Actor{}
	}
	a.Roles = maps.Clone(a.Roles)
	switch {
	case action == Dismiss:
		a.Admin = false
	case action == Drop:
		delete(a.Roles, team)
	case action == MakeMember && a.Roles[team] != "":
		a.Roles[team] = Member
	}
	return a
}

// Loses says whether somebody could change an environment and no longer may, their own ones apart: those are closed.
func Loses(before, after Actor, was, is Spot) bool {
	return was.Person != before.Key && May(before, RightChange, was) && !May(after, RightChange, is)
}

// NotInTeam is what who has no role in a team is told about making an environment there.
func NotInTeam(team string) string {
	return "you aren't in team " + team + "; a global admin puts you in one"
}

// OnlyAdminsOrTeam is what who may not decide about people or a team is told.
const OnlyAdminsOrTeam = "only a global admin or an admin of the team may do that"

// NoSuchPerson is about a key that nobody has, and what an admin of a team hears about who doesn't wait for theirs.
const NoSuchPerson = "there is no such person"

// NotThere is about somebody who isn't in a team, known or not. A key can be computed, so the two must not differ.
func NotThere(team string) string {
	return "there is no such person in team " + team + "; a global admin adds people"
}

// NoPerson is why something isn't done about somebody who, to who asks, isn't there.
type NoPerson string

func (n NoPerson) Error() string { return string(n) }

// Changed is why something isn't written: what who asks saw holds no more.
type Changed string

func (c Changed) Error() string { return string(c) }

// NoRight is why something isn't done for want of a right.
type NoRight string

func (n NoRight) Error() string { return string(n) }
