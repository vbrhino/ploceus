package people

import (
	"slices"
	"strconv"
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
	all := []Right{RightNone, RightOpen, RightEach, RightCreate, RightSee, RightChange, RightOwn, RightTimes, RightPeople, RightPeopleList, RightCatalog, RightGlobal}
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

// Catches: an owner taken for gone for want of anything that says so, or one kept who was blocked or taken out.
func TestStandingNeedsEvidence(t *testing.T) {
	const owner, issuer = "0123456789abcdef0123", "https://provider"
	person := func(state string) map[string]Person { return map[string]Person{owner: {Issuer: issuer, State: state}} }
	blue := map[string]Team{"blue": {}}
	for name, c := range map[string]struct {
		d    Directory
		want Standing
	}{
		"a member":  {Directory{People: person(Approved), Teams: map[string]Team{"blue": {Roles: map[string]string{owner: Member}}}}, Stays},
		"taken out": {Directory{People: person(Approved), Teams: blue, admins: true}, Left},
		"blocked":   {Directory{People: person(Blocked), Teams: blue}, Left},
		"of another provider": {Directory{People: map[string]Person{owner: {Issuer: "https://other", State: Approved}},
			Teams: map[string]Team{"blue": {Roles: map[string]string{owner: Member}}}}, Left},
		"an entry that gives no role": {Directory{People: person(Approved), Teams: map[string]Team{"blue": {entries: map[string]string{owner: "{"}}}}, Unknown},
		"not found":                   {Directory{Teams: blue}, Unknown},
		"an unknown state":            {Directory{People: person("aproved"), Teams: blue}, Unknown},
		"no such team":                {Directory{People: person(Approved)}, Unknown},
		// Catches: everybody who is no member taken for gone when the object of the global admins is passed over or missing.
		"no admins were read": {Directory{People: person(Approved), Teams: blue}, Unknown},
	} {
		if got := c.d.Standing(owner, issuer, Spot{Person: owner, Team: "blue"}); got != c.want {
			t.Errorf("%s: %d", name, got)
		}
	}
}

// Catches: a second table that drifts: a role, team, state or share with which the binding and May disagree.
func TestChangersAreThoseThatMayChange(t *testing.T) {
	const issuer = "http://login.test"
	d := Directory{People: map[string]Person{}, Admins: map[string]bool{}, Teams: map[string]Team{
		"blue": {Roles: map[string]string{}}, "green": {Roles: map[string]string{}},
	}}
	var keys []string
	add := func(state, from, role, team string, global bool) {
		key := Key(issuer, strconv.Itoa(len(keys)))
		keys = append(keys, key)
		d.People[key] = Person{Key: key, Issuer: from, State: state}
		if role != "" {
			d.Teams[team].Roles[key] = role
		}
		if global {
			d.Admins[key] = true
		}
	}
	for _, state := range []string{Approved, Waiting, Refused, Blocked, ""} {
		for _, from := range []string{issuer, "http://other.test"} {
			for _, global := range []bool{false, true} {
				add(state, from, "", "", global)
				for _, team := range []string{"blue", "green"} {
					add(state, from, Member, team, global)
					add(state, from, TeamAdmin, team, global)
				}
			}
		}
	}
	changers := d.Changers(issuer)
	some := 0
	for _, person := range append([]string{""}, keys...) {
		for _, team := range []string{"", "blue", "green", "red"} {
			for _, shared := range [][]string{nil, {keys[1]}, {keys[2], keys[3]}} {
				at := Spot{Person: person, Team: team, Shared: shared}
				var want []string
				for _, key := range keys {
					if May(d.Actor(key, issuer), RightChange, at) {
						want = append(want, key)
					}
				}
				slices.Sort(want)
				some += len(want)
				if got := changers(at); !slices.Equal(got, want) {
					t.Fatalf("%+v: %v, want %v", at, got, want)
				}
			}
		}
	}
	if some == 0 {
		t.Fatal("nobody may change anything")
	}
}
