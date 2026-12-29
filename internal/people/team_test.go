package people

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// team is a stored one, with a role for each of these accounts of GitHub.
func team(roles map[string]string) stored {
	data := map[string]string{}
	for subject, role := range roles {
		data[Key(GitHub, subject)] = `{"role":"` + role + `"}`
	}
	return stored{kindTeam, 1, data}
}

// teams is standing with bob in that state, and team blue of these.
func teams(state string, blue map[string]string) cluster {
	c := standing(state)
	c.Objects["team-blue"] = team(blue)
	return c
}

// Catches: any text taken for a role, a role of who isn't approved, other entries taken for people, and one bad entry
// that closes the server or says nothing.
func TestARoleCounts(t *testing.T) {
	all := objects([2]string{"1", Approved}, [2]string{"2", Blocked}, [2]string{"3", Waiting}, [2]string{"4", Approved}, [2]string{"5", Approved}, [2]string{"6", Approved})
	blue := team(map[string]string{"1": Member, "2": TeamAdmin, "3": Member, "4": "Admin", "5": "", "7": TeamAdmin})
	blue.Data["limits"] = "no limit"
	blue.Data[Key(GitHub, "6")] = "admin"
	all["team-blue"] = blue
	all["team-all"] = team(nil) // no new one is made, one that is there is a team like any other
	all["colleagues"] = team(nil)
	k, _, _ := fake(t, cluster{Objects: all})
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Teams["blue"].Roles; len(got) != 1 || got[Key(GitHub, "1")] != Member {
		t.Error(got)
	}
	said := strings.Join(d.Problems, "\n")
	if len(d.Teams) != 2 || len(d.Problems) != 3 || !d.Teams["blue"].Limits.Unreadable || !strings.Contains(said, Key(GitHub, "6")) || !strings.Contains(said, "colleagues") {
		t.Error(d.TeamNames(), said)
	}
}

// Catches: a team without an admin, a typo that makes a team or an entry, a role for who isn't approved or has another
// name by now, a change by a member, and a write where nothing changes.
func TestPlanTeam(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	// bob's role in blue after it, "-" for none, or why not.
	for name, c := range map[string]struct {
		state, was, action, team, login, by string
		want                                string
		writes                              int
	}{
		"make":                 {Approved, "", Make, "green", "n2", alice, TeamAdmin, 1},
		"make one that exists": {Approved, "", Make, "blue", "n2", alice, "there is a team blue already", 0},
		"make all":             {Approved, "", Make, "all", "n2", alice, `no new team is called "all": in the catalog that means every team`, 0},
		"add a member":         {Approved, "", MakeMember, "blue", "n2", alice, Member, 1},
		"add an admin":         {Approved, "", MakeAdmin, "blue", "n2", alice, TeamAdmin, 1},
		"raise":                {Approved, Member, MakeAdmin, "blue", "n2", alice, TeamAdmin, 1},
		"a member already":     {Approved, Member, MakeMember, "blue", "n2", alice, Member, 0},
		"drop":                 {Approved, Member, Drop, "blue", "n2", alice, "-", 1},
		"drop who is blocked":  {Blocked, TeamAdmin, Drop, "blue", "n2", alice, "-", 1},
		"drop who isn't in it": {Approved, "", Drop, "blue", "n2", alice, "n2 isn't in team blue", 0},
		"no such team":         {Approved, "", MakeMember, "gren", "n2", alice, "there is no team gren", 0},
		"waiting":              {Waiting, "", MakeMember, "blue", "n2", alice, "n2 isn't approved, so can't have a role; approve them first", 0},
		"blocked":              {Blocked, "", Make, "green", "n2", alice, "n2 isn't approved, so can't have a role; approve them first", 0},
		"another name":         {Approved, "", MakeAdmin, "blue", "rob", alice, "the name of this account is n2 now, not rob; look at the list again", 0},
		"by a member":          {Approved, Member, MakeAdmin, "blue", "n2", bob, OnlyAdminsOrTeam, 0},
	} {
		in := teams(c.state, map[string]string{"1001": TeamAdmin})
		if c.was != "" {
			in.Objects["team-blue"] = team(map[string]string{"1001": TeamAdmin, "2": c.was})
		}
		k, state, _ := fake(t, in)
		err := ChangeTeam(t.Context(), k, TeamChange{Action: c.action, Team: c.team, Key: bob, Login: c.login, By: c.by, Issuer: GitHub}, now)
		var got string
		var denied Denial
		var barred NoRight
		switch {
		case errors.As(err, &denied), errors.As(err, &barred):
			got = err.Error()
		case err != nil:
			t.Fatal(name, err)
		default:
			entry := state().Objects["team-"+c.team].Data[bob]
			got = "-"
			for _, role := range []string{Member, TeamAdmin} {
				if strings.Contains(entry, `"role":"`+role+`"`) || entry == `{"role":"`+role+`"}` {
					got = role
				}
			}
		}
		if got != c.want || state().Writes != c.writes {
			t.Errorf("%s: %q, %d writes", name, got, state().Writes)
		}
	}
}

// Catches: a team "all" that is there already and can no longer be changed or removed.
func TestATeamCalledAllThatIsThere(t *testing.T) {
	in := teams(Approved, nil)
	in.Objects["team-all"] = team(map[string]string{"1001": TeamAdmin})
	k, state, _ := fake(t, in)
	change := TeamChange{Action: MakeMember, Team: "all", Key: Key(GitHub, "2"), Login: "n2", By: Key(GitHub, "1001"), Issuer: GitHub}
	if err := ChangeTeam(t.Context(), k, change, now); err != nil || state().Objects["team-all"].Data[change.Key] == "" {
		t.Fatal(err, state().Objects["team-all"])
	}
	if err := ChangeTeam(t.Context(), k, TeamChange{Action: Remove, Team: "all", By: change.By, Issuer: GitHub}, now); err != nil {
		t.Fatal(err)
	}
	if _, there := state().Objects["team-all"]; there {
		t.Error("it stays")
	}
}

// Catches: a team without entries, as after a change with kubectl, taken for none and made again, or one that no admin can
// be given to.
func TestAnEmptyTeamIsATeam(t *testing.T) {
	bob := Key(GitHub, "2")
	change := func(action string) TeamChange {
		return TeamChange{Action: action, Team: "blue", Key: bob, Login: "n2", By: Key(GitHub, "1001"), Issuer: GitHub}
	}
	k, state, _ := fake(t, teams(Approved, nil))
	if err := ChangeTeam(t.Context(), k, change(Make), now); err == nil || err.Error() != "there is a team blue already" || state().Writes != 0 {
		t.Error(err, state().Writes)
	}
	if err := ChangeTeam(t.Context(), k, change(MakeAdmin), now); err != nil {
		t.Fatal(err)
	}
	if d, err := Read(k); err != nil || d.Teams["blue"].Roles[bob] != TeamAdmin {
		t.Error(err, d.Teams["blue"].Roles)
	}
}

// Catches: a team made with an entry for a key that nobody has.
func TestNobodyUnknownGetsARole(t *testing.T) {
	k, state, _ := fake(t, teams(Approved, nil))
	err := ChangeTeam(t.Context(), k, TeamChange{Action: Make, Team: "green", Key: Key(GitHub, "404"), By: Key(GitHub, "1001"), Issuer: GitHub}, now)
	if err == nil || err.Error() != "there is no such person" || state().Writes != 0 {
		t.Error(err, state().Writes)
	}
}

// Catches: a team that nobody looks after: its last admin dropped or made a member, also when the other one is blocked
// or of another provider, or two drop each other at once; and a blocked admin who then can't be taken out.
func TestOneTeamAdminRemains(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	change := func(action, key, login string) TeamChange {
		return TeamChange{Action: action, Team: "blue", Key: key, Login: login, By: alice, Issuer: GitHub}
	}
	const only = "n1001 is the only admin of team blue; make somebody else its admin first"
	foreign := teams(Approved, map[string]string{"1001": TeamAdmin})
	name, o := person(other, "7", Approved)
	foreign.Objects[name] = o
	foreign.Objects["team-blue"].Data[Key(other, "7")] = `{"role":"admin"}`
	for what, c := range map[string]cluster{
		"the last one":            teams(Approved, map[string]string{"1001": TeamAdmin, "2": Member}),
		"another one is blocked":  teams(Blocked, map[string]string{"1001": TeamAdmin, "2": TeamAdmin}),
		"one of another provider": foreign,
	} {
		for _, action := range []string{Drop, MakeMember} {
			k, state, _ := fake(t, c)
			if err := ChangeTeam(t.Context(), k, change(action, alice, "n1001"), now); err == nil || err.Error() != only || state().Writes != 0 {
				t.Errorf("%s, %s: %v, %d writes", what, action, err, state().Writes)
			}
		}
	}

	// Catches: a blocked admin who can't be taken out, because their entry reads as that of the last one.
	blocked, _, _ := fake(t, teams(Blocked, map[string]string{"2": TeamAdmin}))
	if err := ChangeTeam(t.Context(), blocked, change(Drop, bob, "n2"), now); err != nil {
		t.Error(err)
	}

	k, state, _ := fake(t, teams(Approved, map[string]string{"1001": TeamAdmin, "2": TeamAdmin}))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []TeamChange{change(Drop, bob, "n2"), change(Drop, alice, "n1001")} {
		wg.Go(func() { errs[i] = ChangeTeam(t.Context(), k, c, now) })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || len(state().Objects["team-blue"].Data) != 1 {
		t.Error(errs, state().Objects["team-blue"].Data)
	}
}

// asked is teams where eve waits and asked for that team, alice being admin of blue.
func asked(name string) cluster {
	c := teams(Approved, map[string]string{"1001": TeamAdmin})
	c.Objects["team-green"] = team(map[string]string{"1001": TeamAdmin, "666": TeamAdmin})
	object, eve := person(GitHub, "666", Waiting)
	if name != "" {
		eve.Data["team"] = name
	}
	c.Objects[object] = eve
	return c
}

// Catches: somebody let into a team that no admin saw, a role that was left behind in another team counting again, and
// an approval that was stopped between the writes and leaves them approved without their team for good.
func TestAnApprovalIsForTheTeamShown(t *testing.T) {
	eve := Key(GitHub, "666")
	approve := func(shown string) Decision {
		c := byAlice(Approve, eve, "n666")
		c.Team = shown
		return c
	}
	for name, c := range map[string]struct{ asked, shown, want string }{
		"the team shown":    {"blue", "blue", ""},
		"none":              {"", "", ""},
		"one that is gone":  {"red", "", ""},
		"another meanwhile": {"blue", "green", "n666 asked for team blue meanwhile; look at the list again"},
		"one meanwhile":     {"blue", "", "n666 asked for team blue meanwhile; look at the list again"},
		"gone meanwhile":    {"red", "red", "there is no team red any more; look at the list again"},
		"none any more":     {"", "blue", "n666 asks for no team now; look at the list again"},
	} {
		k, state, _ := fake(t, asked(c.asked))
		err := Decide(t.Context(), k, approve(c.shown), now)
		if c.want != "" {
			if err == nil || err.Error() != c.want || state().Writes != 0 {
				t.Errorf("%s: %v, %d writes", name, err, state().Writes)
			}
			continue
		}
		d, readErr := Read(k)
		if err != nil || readErr != nil || d.People[eve].State != Approved {
			t.Fatal(name, err, readErr)
		}
		for _, in := range []string{"blue", "green"} {
			want := ""
			if in == c.shown {
				want = Member
			}
			if got := d.Teams[in].Roles[eve]; got != want {
				t.Errorf("%s: %q in %s", name, got, in)
			}
		}
	}

	stopped := asked("blue")
	stopped.Fail = map[int]string{2: "Error from server (InternalError): stop"}
	k, state, _ := fake(t, stopped)
	if err := Decide(t.Context(), k, approve("blue"), now); err == nil {
		t.Fatal("went on")
	}
	if got := state().Objects["person-"+eve].Data["state"]; got != Waiting || state().Objects["team-blue"].Data[eve] == "" {
		t.Error("the team first:", got, state().Objects["team-blue"].Data)
	}
	if err := Decide(t.Context(), k, approve("blue"), now); err != nil || state().Objects["person-"+eve].Data["state"] != Approved {
		t.Error(err)
	}
}

// Catches: a role that a stopped approval or a removed object left behind, which counts once "people add" lets them in.
func TestAddCountsNothingLeftBehind(t *testing.T) {
	for _, was := range []string{"", Waiting, Refused, Approved} { // "": the person was removed
		c := teams(Approved, map[string]string{"1001": TeamAdmin, "9": TeamAdmin})
		if was != "" {
			name, o := person(GitHub, "9", was)
			c.Objects[name] = o
		}
		k, state, _ := fake(t, c)
		if err := Add(new(strings.Builder), k, Account{Issuer: GitHub, Subject: "9", Login: "n9"}, false, true); err != nil {
			t.Fatal(was, err)
		}
		if _, left := state().Objects["team-blue"].Data[Key(GitHub, "9")]; left != (was == Approved) {
			t.Errorf("%q: left %v", was, left)
		}
	}
}

// Catches: a pick by who doesn't wait, of a team that isn't there, a write when nothing changes, and a pick that lasts
// into a new request.
func TestWhoWaitsPicksATeam(t *testing.T) {
	eve := Key(GitHub, "666")
	for name, c := range map[string]struct {
		in     cluster
		team   string
		want   string
		writes int
	}{
		"picks":        {asked(""), "blue", "", 1},
		"another":      {asked("blue"), "green", "", 1},
		"the same":     {asked("blue"), "blue", "", 0},
		"no such team": {asked(""), "red", "there is no team red; pick another one", 0},
		"not a name":   {asked(""), "../x", "there is no such team; pick another one", 0},
		"approved":     {teams(Approved, nil), "blue", "you don't wait for an approval; load the page again", 0},
		"refused":      {teams(Refused, nil), "blue", "you don't wait for an approval; load the page again", 0},
		"blocked":      {teams(Blocked, nil), "blue", "you don't wait for an approval; load the page again", 0},
		"expired":      {aged(Waiting, 15*24*time.Hour), "blue", "you don't wait for an approval; load the page again", 0},
	} {
		key := eve
		if _, is := c.in.Objects["person-"+eve]; !is {
			key = Key(GitHub, "2")
		}
		k, state, _ := fake(t, c.in)
		wrote, err := PickTeam(t.Context(), k, GitHub, key, c.team, now)
		if c.want == "" {
			if err != nil || wrote != (c.writes == 1) || state().Objects["person-"+key].Data["team"] != c.team {
				t.Errorf("%s: %v %v %v", name, err, wrote, state().Objects["person-"+key].Data)
			}
		} else if err == nil || err.Error() != c.want {
			t.Errorf("%s: %v", name, err)
		}
		if state().Writes != c.writes {
			t.Errorf("%s: %d writes", name, state().Writes)
		}
	}

	over := asked("blue")
	over.Objects["person-"+eve].Data["asked"] = now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	k, state, _ := fake(t, over)
	if _, err := NewSession(t.Context(), k, GitHub, "666", "eve", true, now); err != nil {
		t.Fatal(err)
	}
	if got, is := state().Objects["person-"+eve].Data["team"]; is {
		t.Error("the new request has a team:", got)
	}
}

// Catches: a pick that is kept from who reads after it, and one that changes nothing and throws away what was read.
func TestOnlyAPickThatWritesAsksAgain(t *testing.T) {
	eve := Key(GitHub, "666")
	k, _, _ := fake(t, asked("blue"))
	reads := 0
	c := &Cache{K: k, Load: func() (Directory, error) {
		reads++
		return Read(k)
	}}
	read := func() string {
		d, err := c.Read()
		if err != nil {
			t.Fatal(err)
		}
		return d.People[eve].Team
	}
	read()
	if err := c.PickTeam(t.Context(), GitHub, eve, "blue", now); err != nil {
		t.Fatal(err)
	}
	if err := c.PickTeam(t.Context(), GitHub, eve, "red", now); err == nil {
		t.Fatal("red")
	}
	if read(); reads != 1 {
		t.Error("read", reads, "times")
	}
	if err := c.PickTeam(t.Context(), GitHub, eve, "green", now); err != nil || read() != "green" || reads != 2 {
		t.Error(err, reads)
	}
}

// Catches: a block that leaves a team without an admin without a word, and one that names teams that have another one.
func TestOrphanedTeams(t *testing.T) {
	c := admins2(Blocked)
	c.Objects["team-blue"] = team(map[string]string{"2": TeamAdmin, "1001": Member})
	c.Objects["team-green"] = team(map[string]string{"2": TeamAdmin, "1001": TeamAdmin})
	c.Objects["team-red"] = team(map[string]string{"2": Member})
	k, _, _ := fake(t, c)
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Orphaned(Key(GitHub, "2"), GitHub); strings.Join(got, ",") != "blue" {
		t.Error(got)
	}
}

// Catches: a team gone that still has environments, one being deleted included; who is told to delete what is being
// deleted already; "removed" while it is there; and a team that changed since it was read taken away without a second
// look, at its environments too.
func TestATeamThatCantBeRemoved(t *testing.T) {
	alice := Key(GitHub, "1001")
	for name, c := range map[string]struct {
		change       func(*cluster)
		by, team     string
		want         string
		stays        bool
		denied       bool
		wantedWrites int
	}{
		"empty":              {nil, alice, "blue", "", false, false, 1},
		"environments":       {func(c *cluster) { c.Used = []string{"alpha", "beta"} }, alice, "blue", "team blue has environments, so it stays: alpha, beta; delete them first", true, true, 0},
		"some being deleted": {func(c *cluster) { c.Used, c.Going = []string{"alpha", "beta"}, []string{"beta"} }, alice, "blue", "alpha, beta; delete them first", true, true, 0},
		"all being deleted":  {func(c *cluster) { c.Used, c.Going = []string{"alpha"}, []string{"alpha"} }, alice, "blue", "so it stays: alpha; they are being deleted: wait and try again", true, true, 0},
		"made meanwhile": {func(c *cluster) {
			c.Meanwhile, c.Appear = map[int]map[string]stored{1: {"team-blue": {kindTeam, 2, nil}}}, []string{"gamma"}
		}, alice, "blue", "so it stays: gamma; delete them first", true, true, 1},
		"no list":           {func(c *cluster) { c.Broken = "namespaces" }, alice, "blue", "the environments of the team can't be listed", true, false, 0},
		"delete fails":      {func(c *cluster) { c.Fail = map[int]string{1: "Error from server (Forbidden): no"} }, alice, "blue", "(Forbidden)", true, false, 1},
		"changed meanwhile": {func(c *cluster) { c.Meanwhile = map[int]map[string]stored{1: {"team-blue": {kindTeam, 2, nil}}} }, alice, "blue", "", false, false, 2},
		"no such team":      {nil, alice, "gren", "there is no team gren", true, true, 0},
		"by no admin":       {nil, Key(GitHub, "2"), "blue", OnlyAdmins, true, true, 0},
	} {
		in := teams(Approved, map[string]string{"1001": TeamAdmin})
		if c.change != nil {
			c.change(&in)
		}
		k, state, _ := fake(t, in)
		err := ChangeTeam(t.Context(), k, TeamChange{Action: Remove, Team: c.team, By: c.by, Issuer: GitHub}, now)
		var denied Denial
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) || errors.As(err, &denied) != c.denied {
			t.Errorf("%s: %v", name, err)
		}
		if _, is := state().Objects["team-blue"]; is != c.stays || state().Writes != c.wantedWrites {
			t.Errorf("%s: there %v, %d writes", name, is, state().Writes)
		}
	}
}

// Catches: a role that an approval stopped halfway left behind, which counts after a block and an unblock, also in the
// second team; the person written first, so that stopped there the role stays; the roles of who was approved lost by a
// block; and an approval that leaves the entry in one of two other teams.
func TestWhatABlockAndAnApprovalTakeAway(t *testing.T) {
	bob, alice := Key(GitHub, "2"), Key(GitHub, "1001")
	two := func(state string) cluster {
		c := teams(state, map[string]string{"1001": TeamAdmin, "2": TeamAdmin})
		c.Objects["team-green"] = team(map[string]string{"2": Member})
		return c
	}
	for state, kept := range map[string]bool{Waiting: false, Refused: false, Approved: true} {
		k, st, calls := fake(t, two(state))
		if err := Decide(t.Context(), k, Decision{Action: Block, Key: bob, Login: "n2", By: alice, Issuer: GitHub}, now); err != nil {
			t.Fatal(state, err)
		}
		for _, name := range []string{"team-blue", "team-green"} {
			if _, is := st().Objects[name].Data[bob]; is != kept {
				t.Errorf("%s: %s: %v", state, name, is)
			}
		}
		if made := calls(); !kept && strings.Index(made, "patch configmap person-"+bob) < strings.Index(made, "patch configmap team-green") {
			t.Errorf("%s: %s", state, made)
		}
		d, err := Read(k)
		if err != nil {
			t.Fatal(err)
		}
		if blue := d.Teams["blue"]; kept != (blue.Blocked[bob] == TeamAdmin) || blue.Roles[bob] != "" {
			t.Errorf("%s: %v %v", state, blue.Roles, blue.Blocked)
		}
	}
	k, st, _ := fake(t, two(Waiting))
	if err := Decide(t.Context(), k, Decision{Action: Approve, Key: bob, Login: "n2", By: alice, Issuer: GitHub}, now); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"team-blue", "team-green"} {
		if _, is := st().Objects[name].Data[bob]; is {
			t.Errorf("approved with an entry in %s", name)
		}
	}
}

// Catches: a role or a pick for a person of a provider that doesn't sign in any more, their entry then stuck for good,
// and an entry that doesn't say who made it.
func TestAPersonOfAnotherProvider(t *testing.T) {
	const other = "http://other.test"
	alice, dan := Key(GitHub, "1001"), Key(other, "7")
	for state, action := range map[string]string{Approved: MakeMember, Waiting: "pick"} {
		c := teams(Approved, map[string]string{"1001": TeamAdmin})
		name, o := person(other, "7", state)
		c.Objects[name] = o
		c.Objects["team-green"] = stored{kindTeam, 1, map[string]string{dan: `{"role":"member"}`}}
		k, st, _ := fake(t, c)
		login := o.Data["login"]
		if action == "pick" {
			if _, err := PickTeam(t.Context(), k, GitHub, dan, "blue", now); err == nil || st().Writes != 0 {
				t.Error("pick:", err, st().Writes)
			}
			continue
		}
		change := TeamChange{Action: action, Team: "blue", Key: dan, Login: login, By: alice, Issuer: GitHub}
		if err := ChangeTeam(t.Context(), k, change, now); err == nil || !strings.Contains(err.Error(), "can't have a role") || st().Writes != 0 {
			t.Error("role:", err, st().Writes)
		}
		change.Action, change.Team = Drop, "green"
		if err := ChangeTeam(t.Context(), k, change, now); err != nil {
			t.Error("drop:", err)
		}
		if _, is := st().Objects["team-green"].Data[dan]; is {
			t.Error("still in it")
		}
	}
	in := teams(Approved, nil)
	name, o := person(other, "7", Approved)
	in.Objects[name] = o
	in.Objects["team-blue"] = stored{kindTeam, 1, map[string]string{dan: `{"role":"member"}`}}
	mixed, _, _ := fake(t, in)
	if d, err := Read(mixed); err != nil || !errors.Is(d.MayMake(dan, "blue", GitHub), ErrNotApproved) {
		t.Error("an environment for who can't sign in:", err)
	}
	k, st, _ := fake(t, teams(Approved, nil))
	if err := ChangeTeam(t.Context(), k, TeamChange{Action: Make, Team: "green", Key: Key(GitHub, "2"), Login: "n2", By: alice, Issuer: GitHub}, now); err != nil {
		t.Fatal(err)
	}
	if entry := st().Objects["team-green"].Data[Key(GitHub, "2")]; !strings.Contains(entry, `"by":"`+alice+`"`) {
		t.Error(entry)
	}
}

// led is a cluster where bob is admin of blue and carl a member of it, alice the global admin and admin of green, and eve
// waits and asked for that team.
func led(asked, bob string) cluster {
	c := teams(Approved, map[string]string{"2": bob, "3": Member})
	c.Objects["team-green"] = team(map[string]string{"1001": TeamAdmin})
	name, carl := person(GitHub, "3", Approved)
	c.Objects[name] = carl
	name, eve := person(GitHub, "666", Waiting)
	eve.Data["team"] = asked
	c.Objects[name] = eve
	return c
}

// Catches: an admin of a team who decides about who asked for another one, meanwhile too, about who was refused, or
// blocks; one who lost that role before the lock; and a refusal that tells whether somebody is known.
func TestAnAdminOfATeamDecides(t *testing.T) {
	alice, bob, eve := Key(GitHub, "1001"), Key(GitHub, "2"), Key(GitHub, "666")
	for name, c := range map[string]struct {
		asked, role, action, key, login, shown string
		refused                                bool
		want                                   error
	}{
		"approves":                 {"blue", TeamAdmin, Approve, eve, "n666", "blue", false, nil},
		"refuses":                  {"blue", TeamAdmin, Refuse, eve, "n666", "", false, nil},
		"for another team":         {"green", TeamAdmin, Approve, eve, "rob", "green", false, NoPerson(NoSuchPerson)},
		"asks for another one now": {"green", TeamAdmin, Approve, eve, "n666", "blue", false, NoPerson(NoSuchPerson)},
		"who was refused":          {"blue", TeamAdmin, Approve, eve, "n666", "blue", true, NoPerson(NoSuchPerson)},
		"nobody":                   {"blue", TeamAdmin, Refuse, Key(GitHub, "404"), "n404", "", false, NoPerson(NoSuchPerson)},
		"a member by now":          {"blue", Member, Approve, eve, "n666", "blue", false, NoRight(OnlyAdminsOrTeam)},
		"a block":                  {"blue", TeamAdmin, Block, Key(GitHub, "3"), "n3", "", false, Denial(OnlyAdmins)},
		"an unblock":               {"blue", TeamAdmin, Unblock, Key(GitHub, "3"), "n3", "", false, Denial(OnlyAdmins)},
	} {
		in := led(c.asked, c.role)
		if c.refused {
			object := in.Objects["person-"+eve]
			object.Data["state"], object.Data["decided"], object.Data["by"] = Refused, now.Format(time.RFC3339), alice
		}
		k, state, _ := fake(t, in)
		err := Decide(t.Context(), k, Decision{Action: c.action, Key: c.key, Login: c.login, Team: c.shown, By: bob, Issuer: GitHub}, now)
		if !errors.Is(err, c.want) || (c.want == nil) != (state().Writes > 0) {
			t.Errorf("%s: %v, %d writes", name, err, state().Writes)
		}
	}
}

// Catches: an admin of a team who changes another team, pulls somebody in, or learns their name or whether they are
// known; one who lost that role before the lock; and one who makes or removes a team.
func TestAnAdminOfATeamChangesWhoIsInIt(t *testing.T) {
	bob, carl := Key(GitHub, "2"), Key(GitHub, "3")
	notThere := error(NoPerson(NotThere("blue")))
	for name, c := range map[string]struct {
		role, action, team, key, login string
		want                           error
	}{
		"raises":          {TeamAdmin, MakeAdmin, "blue", carl, "n3", nil},
		"takes out":       {TeamAdmin, Drop, "blue", carl, "n3", nil},
		"another team":    {TeamAdmin, MakeMember, "green", carl, "n3", NoRight(OnlyAdminsOrTeam)},
		"no such team":    {TeamAdmin, MakeMember, "gren", carl, "n3", NoRight(OnlyAdminsOrTeam)},
		"somebody else":   {TeamAdmin, MakeMember, "blue", Key(GitHub, "666"), "rob", notThere},
		"nobody":          {TeamAdmin, Drop, "blue", Key(GitHub, "404"), "n404", notThere},
		"a member by now": {Member, Drop, "blue", carl, "n3", NoRight(OnlyAdminsOrTeam)},
		"makes one":       {TeamAdmin, Make, "red", carl, "n3", Denial(OnlyAdmins)},
		"removes it":      {TeamAdmin, Remove, "blue", "", "", Denial(OnlyAdmins)},
	} {
		k, state, _ := fake(t, led("blue", c.role))
		err := ChangeTeam(t.Context(), k, TeamChange{Action: c.action, Team: c.team, Key: c.key, Login: c.login, By: bob, Issuer: GitHub}, now)
		if !errors.Is(err, c.want) || (c.want == nil) != (state().Writes > 0) {
			t.Errorf("%s: %v, %d writes", name, err, state().Writes)
		}
	}
}

// Catches: a team that was lost made anew with one admin, which cleans up what everybody else of it runs; or a refusal
// although nothing would be cleaned up.
func TestATeamIsNotMadeOverOpenEnvironments(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	for name, c := range map[string]struct {
		change func(*cluster)
		made   bool
	}{
		"of another":        {func(*cluster) {}, false},
		"of a global admin": {func(c *cluster) { c.Persons["alpha"] = alice }, true},
		"of its admin":      {func(c *cluster) { c.Persons["alpha"] = bob }, true},
		"of nobody":         {func(c *cluster) { delete(c.Persons, "alpha") }, true},
		"closed":            {func(c *cluster) { c.Shut = []string{"alpha"} }, true},
		"being deleted":     {func(c *cluster) { c.Going = []string{"alpha"} }, true},
		"no list":           {func(c *cluster) { c.Broken = "namespaces" }, false},
	} {
		in := teams(Approved, nil)
		delete(in.Objects, "team-blue")
		third, o := person(GitHub, "3", Approved)
		in.Objects[third] = o
		in.Used, in.Persons = []string{"alpha"}, map[string]string{"alpha": Key(GitHub, "3")}
		c.change(&in)
		k, state, _ := fake(t, in)
		err := ChangeTeam(t.Context(), k, TeamChange{Action: Make, Team: "blue", Key: bob, Login: "n2", By: alice, Issuer: GitHub}, now)
		if (err == nil) != c.made || (state().Writes == 1) != c.made {
			t.Error(name, err, state().Writes)
		}
		if name == "of another" && (!strings.Contains(err.Error(), "open environments still belong to it: alpha; making it anew would clean them up") || !strings.Contains(err.Error(), "put it back with: ploceus restore")) {
			t.Error(err)
		}
	}
}
