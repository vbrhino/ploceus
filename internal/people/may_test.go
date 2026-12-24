package people

import (
	"slices"
	"testing"
)

// Catches: a team admin who decides about another team, who sees nobody, or a member who does either.
func TestWhoDecidesAboutPeople(t *testing.T) {
	blue, green := Spot{Team: "blue"}, Spot{Team: "green"}
	for name, c := range map[string]struct {
		actor                  Actor
		inBlue, inGreen, lists bool
	}{
		"a member":     {Actor{Key: "k", Roles: map[string]string{"blue": Member}}, false, false, false},
		"a team admin": {Actor{Key: "k", Roles: map[string]string{"blue": TeamAdmin, "green": Member}}, true, false, true},
		"in no team":   {Actor{Key: "k"}, false, false, false},
		"global":       {Actor{Key: "k", Admin: true}, true, true, true},
	} {
		if May(c.actor, RightPeople, blue) != c.inBlue || May(c.actor, RightPeople, green) != c.inGreen || May(c.actor, RightPeopleList, Spot{}) != c.lists {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

// Catches: roles that count for who is not let in, and an empty actor that may more than what is open, or a laptop that
// gets through what has no right.
func TestWhoIsNotLetInMayNothing(t *testing.T) {
	d := Directory{People: map[string]Person{}, Admins: map[string]bool{}, Teams: map[string]Team{"blue": {Roles: map[string]string{}}}}
	for key, p := range map[string]Person{"waits": {State: Waiting, Issuer: "i"}, "refused": {State: Refused, Issuer: "i"},
		"blocked": {State: Blocked, Issuer: "i"}, "elsewhere": {State: Approved, Issuer: "other"}} {
		d.People[key], d.Admins[key], d.Teams["blue"].Roles[key] = p, true, TeamAdmin
	}
	all := []Right{RightNone, RightOpen, RightEach, RightCreate, RightSee, RightChange, RightOwn, RightTimes, RightPeople, RightPeopleList, RightGlobal}
	at := Spot{Person: "waits", Team: "blue", Shared: []string{"waits"}}
	for _, key := range []string{"waits", "refused", "blocked", "elsewhere", "nobody"} {
		for _, right := range all {
			if May(d.Actor(key, "i"), right, at) != (right == RightOpen) {
				t.Errorf("%s: right %d", key, right)
			}
		}
	}
	for _, right := range all {
		if May(Actor{Admin: true}, right, Spot{}) != (right != RightNone) {
			t.Errorf("a laptop: right %d", right)
		}
	}
}

// Catches: a text of the annotation that isn't a key, counted as one.
func TestOnlyKeysAreSharedWith(t *testing.T) {
	key := Key("i", "1")
	if at := SpotOf("p", "t", "x, "+key+"x,,"+key+",ALL"); !slices.Equal(at.Shared, []string{key}) || at.Person != "p" || at.Team != "t" {
		t.Errorf("%+v", at)
	}
}
