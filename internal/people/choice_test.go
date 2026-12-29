package people

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Catches: a name that isn't one, the same one counted twice, a whole organisation beside one of its repositories, and
// more of either than a choice takes.
func TestWhatAChoiceIs(t *testing.T) {
	many := func(n int, format string) []string {
		var all []string
		for i := range n {
			all = append(all, fmt.Sprintf(format, i))
		}
		return all
	}
	for name, c := range map[string]struct {
		parts []string
		want  string // the choice, or how the refusal reads
	}{
		"one of each":            {[]string{" example ", "other/my.shop_1"}, "example,other/my.shop_1"},
		"twice, in any case":     {[]string{"Example", "example", "other/Shop", "Other/shop"}, "Example,other/Shop"},
		"nothing":                {nil, ""},
		"an empty part":          {[]string{""}, "no organisation"},
		"markup":                 {[]string{"<b>"}, "no organisation"},
		"a bad repository":       {[]string{"other/.x!"}, "no organisation"},
		"a dot":                  {[]string{"other/."}, "no organisation"},
		"a way up":               {[]string{"other/.."}, "no organisation"},
		"three parts":            {[]string{"a/b/c"}, "no organisation"},
		"whole and one":          {[]string{"example/shop", "Example"}, "as a whole"},
		"ten organisations":      {many(10, "o%d"), strings.Join(many(10, "o%d"), ",")},
		"eleven organisations":   {many(11, "o%d"), "from 10 organisations"},
		"two hundred of one":     {many(200, "o/r%d"), strings.Join(many(200, "o/r%d"), ",")},
		"one repository too far": {many(201, "o/r%d"), "200 repositories"},
	} {
		got, err := ParseChoice(c.parts)
		if err != nil && !strings.Contains(err.Error(), c.want) || err == nil && strings.Join(got, ",") != c.want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

// Catches: an entry that can't be read followed by the default, one that stops the clean-up or the roles of its team, and
// a choice that is lost beside limits that can't be read.
func TestAChoiceThatCantBeRead(t *testing.T) {
	for name, c := range map[string]struct {
		entry      string
		want       string
		unreadable bool
	}{
		"read":                  {"example, other/shop", "example,other/shop", false},
		"by hand, with a comma": {"example,", "example", false},
		"a bad name":            {"other/.x!", "", true},
		"a form of later":       {"example@v2", "", true},
		"empty":                 {"", "", true},
		"only commas":           {" , ", "", true},
	} {
		in := teams(Approved, map[string]string{"2": TeamAdmin})
		in.Objects["team-blue"].Data["catalog"] = c.entry
		in.Objects["team-blue"].Data["limits"] = "x"
		k, _, _ := fake(t, in)
		d, err := Read(k)
		if err != nil {
			t.Fatal(err)
		}
		got := d.Choices()["blue"]
		said := strings.Contains(strings.Join(d.Problems, "\n"), "its repositories can't be read")
		if strings.Join(got.Repositories, ",") != c.want || got.Unreadable != c.unreadable || said != c.unreadable {
			t.Errorf("%s: %+v, %q", name, got, d.Problems)
		}
		if d.unread["blue"] || d.Teams["blue"].Roles[Key(GitHub, "2")] != TeamAdmin {
			t.Errorf("%s: the team itself: %v %v", name, d.unread, d.Teams["blue"].Roles)
		}
	}
}

// Catches: a choice that drops limits, a role or an entry that no version knows, a member or another team's admin who
// writes it, a second admin who overwrites the first, and a broken one that can't be saved anew.
func TestChoosingForATeam(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	for name, c := range map[string]struct {
		was, by     string // the entry; empty: none
		role        string // of bob
		set, shown  []string
		want, entry string
		writes      int
	}{
		"by a team admin":   {"", bob, TeamAdmin, []string{"example", "other/shop"}, nil, "", "example, other/shop", 1},
		"by a global admin": {"", alice, Member, []string{"other"}, nil, "", "other", 1},
		"by a member":       {"", bob, Member, []string{"other"}, nil, OnlyAdminsOrTeam, "", 0},
		"changed meanwhile": {"third", bob, TeamAdmin, []string{"other"}, []string{"example"}, "changed meanwhile", "third", 0},
		"one set meanwhile": {"third", bob, TeamAdmin, []string{"other"}, nil, "changed meanwhile", "third", 0},
		"gone meanwhile":    {"", bob, TeamAdmin, []string{"other"}, []string{"example"}, "changed meanwhile", "", 0},
		"over a broken one": {"!", bob, TeamAdmin, []string{"other"}, nil, "", "other", 1},
		"take a broken one": {"!", bob, TeamAdmin, nil, nil, "", "", 1},
		"the default again": {"example", bob, TeamAdmin, []string{}, []string{"example"}, "", "", 1},
		"nothing to take":   {"", bob, TeamAdmin, nil, nil, "", "", 0},
		"the same":          {"example", bob, TeamAdmin, []string{"example"}, []string{"example"}, "", "example", 0},
		"wrong input":       {"", bob, TeamAdmin, []string{"<b>"}, nil, "no organisation", "", 0},
	} {
		in := teams(Approved, map[string]string{"2": c.role})
		data := in.Objects["team-blue"].Data
		data["limits"], data["later"] = `{"environments":3}`, "kept"
		if c.was != "" {
			data["catalog"] = c.was
		}
		before := len(data)
		k, state, calls := fake(t, in)
		err := ChangeTeam(t.Context(), k, TeamChange{Action: Catalog, Team: "blue", By: c.by, Issuer: GitHub, Repositories: c.set, ShownRepositories: c.shown}, now)
		got := state().Objects["team-blue"].Data
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) || got["catalog"] != c.entry || state().Writes != c.writes {
			t.Errorf("%s: %v, %q, %d writes, %s", name, err, got["catalog"], state().Writes, calls())
		}
		if got["limits"] != `{"environments":3}` || got["later"] != "kept" || got[bob] == "" || len(got) > before+1 {
			t.Errorf("%s: what else is there: %v", name, got)
		}
		var stale Changed
		if errors.As(err, &stale) != (c.want == "changed meanwhile") {
			t.Errorf("%s: %T", name, err)
		}
	}
}

// Catches: a team admin who chooses for another team, or a member who chooses at all.
func TestWhoChooses(t *testing.T) {
	blue := Spot{Team: "blue"}
	for name, c := range map[string]struct {
		actor Actor
		want  []bool // blue, green
	}{
		"a member":     {Actor{Key: "k", Roles: map[string]string{"blue": Member}}, []bool{false, false}},
		"a team admin": {Actor{Key: "k", Roles: map[string]string{"blue": TeamAdmin, "green": Member}}, []bool{true, false}},
		"in no team":   {Actor{Key: "k"}, []bool{false, false}},
		"global":       {Actor{Key: "k", Admin: true}, []bool{true, true}},
	} {
		if got := []bool{May(c.actor, RightCatalog, blue), May(c.actor, RightCatalog, Spot{Team: "green"})}; !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Catches: limits, a role or a member taken out that drops the choice of the team.
func TestWhatElseIsDoneWithATeamKeepsItsChoice(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	one := 1
	for name, c := range map[string]TeamChange{
		"limits": {Action: Limit, Limits: Limits{Environments: &one}},
		"a role": {Action: MakeAdmin, Key: bob, Login: "n2"},
		"a drop": {Action: Drop, Key: bob, Login: "n2"},
	} {
		in := teams(Approved, map[string]string{"2": Member})
		in.Objects["team-blue"].Data["catalog"] = "other/shop"
		k, state, calls := fake(t, in)
		c.Team, c.By, c.Issuer = "blue", alice, GitHub
		err := ChangeTeam(t.Context(), k, c, now)
		if got := state().Objects["team-blue"].Data["catalog"]; err != nil || got != "other/shop" || state().Writes != 1 {
			t.Errorf("%s: %v, %q, %d writes, %s", name, err, got, state().Writes, calls())
		}
	}
}
