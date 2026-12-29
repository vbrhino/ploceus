package people

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

var restoreTime = time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

func account(number string) string { return Key(GitHub, number) }

// filed is one of a file; teams are pairs of a team and a role.
func filed(number, state string, admin bool, teams ...string) Putting {
	p := Putting{KeptPerson: KeptPerson{Name: "p" + number, Number: number, Provider: GitHub, State: state, Admin: admin, Teams: map[string]string{}}}
	for i := 0; i < len(teams); i += 2 {
		p.Teams[teams[i]] = teams[i+1]
	}
	return p
}

func onList(same bool, teams []string, persons ...Putting) Restoring {
	r := Restoring{Same: same, People: persons, Teams: map[string]PuttingTeam{}}
	for _, name := range teams {
		r.Teams[name] = PuttingTeam{}
	}
	return r
}

func giving(r Restoring, give ...string) Restoring {
	r.Give = give
	return r
}

// holds builds what a cluster holds.
type holds map[string]stored

func (o holds) person(number, state, by string) holds {
	o["person-"+account(number)] = stored{kindPerson, 1, map[string]string{"issuer": GitHub, "subject": number, "login": "p" + number,
		"state": state, "asked": restoreTime.Format(time.RFC3339), "decided": restoreTime.Format(time.RFC3339), "by": by, "sessions": "[]"}}
	return o
}

func entryBy(role, by string) string {
	return `{"role":"` + role + `","by":"` + by + `","at":"2026-01-01T00:00:00Z"}`
}

// team makes one; roles are pairs of a number and a role.
func (o holds) team(name string, roles ...string) holds {
	data := map[string]string{}
	for i := 0; i < len(roles); i += 2 {
		data[account(roles[i])] = entryBy(roles[i+1], "x")
	}
	o[teamPrefix+name] = stored{kindTeam, 1, data}
	return o
}

func (o holds) admins(numbers ...string) holds {
	data := map[string]string{}
	for _, n := range numbers {
		data[account(n)] = `{"by":"x","at":"2026-01-01T00:00:00Z"}`
	}
	o[kindAdmins] = stored{kindAdmins, 1, data}
	return o
}

// short is a write in few words: the object, what it sets and what it takes away.
func short(writes []Write, numbers ...string) string {
	named := func(text string) string {
		for _, n := range numbers {
			text = strings.ReplaceAll(text, account(n), n)
		}
		return text
	}
	var all []string
	for _, w := range writes {
		if w.account {
			all = append(all, "account "+named(w.Name))
			continue
		}
		var parts []string
		for _, name := range slices.Sorted(maps.Keys(w.Fields)) {
			value := w.Fields[name]
			switch {
			case name == "decided":
				continue
			case IsKey(name):
				var e struct{ Role, By string }
				_ = json.Unmarshal([]byte(value), &e)
				if e.By != "restore" {
					e.Role = "NOT BY RESTORE"
				}
				parts = append(parts, strings.TrimSuffix(named(name)+"="+e.Role, "="))
			default:
				parts = append(parts, name+"="+named(value))
			}
		}
		slices.Sort(parts)
		for _, name := range slices.Sorted(slices.Values(w.Null)) {
			parts = append(parts, "-"+named(name))
		}
		all = append(all, named(w.Name)+"{"+strings.Join(parts, " ")+"}")
	}
	return strings.Join(all, " ")
}

func planned(t *testing.T, c cluster, r Restoring) Plan {
	t.Helper()
	k, _, _ := fake(t, c)
	p, err := Look(k, r, restoreTime)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func newAccount(number string) string {
	return "person-" + number + "{by=restore issuer=" + GitHub + " login=p" + number + " state=%s subject=" + number + "}"
}

// Catches: a cell of the table of who comes back that is the other way round.
func TestWhoComesBack(t *testing.T) {
	const n = "1"
	full := "admins{1} team-blue{1=member} "
	fresh := strings.Replace(newAccount(n), "%s", "approved", 1)
	old := func(state string, sessions bool) string {
		text := "person-1{by=restore state=" + state
		if sessions {
			text += " -sessions"
		}
		return text + "}"
	}
	blockedNew := strings.Replace(newAccount(n), "%s", "blocked", 1)
	const gives, refused = "only with --give", "refused"
	for _, row := range []struct {
		here, file   string
		same, give   bool
		writes, note string
	}{
		{"", Approved, false, false, full + fresh, ""},
		{"", Approved, false, true, full + fresh, ""},
		{"", Approved, true, false, "", gives},
		{"", Approved, true, true, full + fresh, ""},
		{Waiting, Approved, false, false, full + old("approved", false), ""},
		{Waiting, Approved, true, false, "", gives},
		{Waiting, Approved, true, true, full + old("approved", false), ""},
		{Refused, Approved, false, false, "", gives},
		{Refused, Approved, false, true, full + old("approved", true), ""},
		{Refused, Approved, true, false, "", gives},
		{Refused, Approved, true, true, full + old("approved", true), ""},
		{Approved, Approved, false, false, "", gives},
		{Approved, Approved, false, true, "admins{1} team-blue{1=member}", ""},
		{Approved, Approved, true, false, "", gives},
		{Approved, Approved, true, true, "admins{1} team-blue{1=member}", ""},
		{Blocked, Approved, false, false, "", "stays"},
		{Blocked, Approved, true, true, "", refused},
		{"bloked", Approved, false, false, "", refused},
		{"bloked", Blocked, false, false, "", refused},
		{"", Blocked, true, false, "account person-1 " + blockedNew, ""},
		{"", Blocked, false, false, "team-blue{1=member} account person-1 " + blockedNew, ""},
		{Waiting, Blocked, true, false, "account person-1 " + old("blocked", true), ""},
		{Waiting, Blocked, false, false, "team-blue{1=member} account person-1 " + old("blocked", true), ""},
		{Refused, Blocked, true, false, "account person-1 " + old("blocked", true), ""},
		{Approved, Blocked, false, false, "", "stays"},
		{Approved, Blocked, true, false, "", "stays"},
		{Blocked, Blocked, false, false, "", ""},
		{"", Blocked, false, true, "", refused},
	} {
		t.Run(fmt.Sprintf("here %q, file %s, same %t, give %t", row.here, row.file, row.same, row.give), func(t *testing.T) {
			o := holds{}.team("blue").admins()
			if row.here != "" {
				o.person(n, row.here, "somebody")
			}
			r := onList(row.same, []string{"blue"}, filed(n, row.file, row.file == Approved, "blue", Member))
			if row.give {
				r.Give = []string{"p1"}
			}
			p := planned(t, cluster{Objects: o}, r)
			if row.note == refused {
				if len(p.Refusals) != 1 {
					t.Error(p.Refusals)
				}
				return
			}
			if len(p.Refusals) != 0 {
				t.Error(p.Refusals)
			}
			if got := short(p.writes, n); got != row.writes {
				t.Error(got)
			}
			f := p.Fates[0]
			if (len(f.Withheld) > 0) != (row.note == gives) || (f.Stays != "") != (row.note == "stays") {
				t.Errorf("%+v", f)
			}
		})
	}
}

// Catches: a request that is over counts as one that waits, or keeps its sessions.
func TestAnExpiredRequestIsNotHere(t *testing.T) {
	for _, state := range []string{Waiting, Refused} {
		o := holds{}.person("1", state, "x")
		data := o["person-"+account("1")].Data
		data["asked"], data["decided"] = "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"
		p := planned(t, cluster{Objects: o}, onList(false, nil, filed("1", Approved, false)))
		if got := short(p.writes, "1"); got != "person-1{by=restore login=p1 state=approved -sessions}" {
			t.Error(state, got)
		}
	}
}

// Catches: the first admin of a new cluster keeps everybody else out, misses the role in a team that comes back, or
// gets back what was taken on the new cluster.
func TestTheFirstAdminOfANewList(t *testing.T) {
	o := holds{}.person("1", Approved, "installation").admins("1").team("blue")
	r := onList(false, []string{"blue", "lost"}, filed("1", Approved, true, "blue", TeamAdmin, "lost", TeamAdmin), filed("2", Approved, false, "lost", Member))
	p := planned(t, cluster{Objects: o}, r)
	want := "team-lost{1=admin 2=member} " + strings.Replace(newAccount("2"), "%s", "approved", 1)
	if got := short(p.writes, "1", "2"); got != want || len(p.Refusals) != 0 {
		t.Error(got, p.Refusals)
	}
	if !slices.Equal(p.Made, []string{"lost"}) || !slices.Equal(p.Fates[0].Withheld, []string{"admin of blue"}) {
		t.Error(p.Made, p.Fates[0].Withheld)
	}
	// Anybody else who is approved needs --give for the role in a team that comes back.
	o.person("3", Approved, "restore")
	r.People = append(r.People, filed("3", Approved, false, "lost", Member))
	p = planned(t, cluster{Objects: o}, r)
	if got := short(p.writes, "1", "2", "3"); got != want || !slices.Equal(p.Fates[2].Withheld, []string{"member of lost"}) {
		t.Error(got, p.Fates[2].Withheld)
	}
	// On the same list it needs --give as anybody.
	r.Same = true
	if got := short(planned(t, cluster{Objects: o}, r).writes, "1", "2"); got != "" {
		t.Error(got)
	}
}

// Catches: what was taken after a restore on a new list comes back with another one.
func TestASecondRestoreGivesNothingBack(t *testing.T) {
	r := onList(false, []string{"blue", "red"}, filed("1", Approved, true, "blue", Member), filed("2", Approved, false, "red", TeamAdmin))
	k, state, _ := fake(t, cluster{})
	put(t, k, r)
	c := state()
	delete(c.Objects["team-blue"].Data, account("1"))
	delete(c.Objects[kindAdmins].Data, account("1"))
	p := planned(t, cluster{Objects: c.Objects}, r)
	if got := short(p.writes, "1", "2"); got != "" {
		t.Error(got)
	}
	if !slices.Equal(p.Fates[0].Withheld, []string{"member of blue", "global admin"}) {
		t.Errorf("%+v", p.Fates[0])
	}
	// A team that was removed is made anew, with nobody in it.
	delete(c.Objects, "team-red")
	p = planned(t, cluster{Objects: c.Objects}, r)
	if got := short(p.writes, "1", "2"); got != "team-red{}" {
		t.Error(got)
	}
}

func put(t *testing.T, k kube.Cluster, r Restoring) {
	t.Helper()
	p, err := Look(k, r, restoreTime)
	if err == nil && len(p.Refusals) == 0 {
		_, err = PutBack(context.Background(), k, r, p, restoreTime)
	}
	if err != nil || len(p.Refusals) != 0 {
		t.Fatal(err, p.Refusals)
	}
}

// Catches: two writes of one object, of which the second conflicts for ever.
func TestOneWriteForEachObject(t *testing.T) {
	o := holds{}.team("blue").admins()
	var persons []Putting
	var give []string
	for i := range 12 {
		n := fmt.Sprint(i + 1)
		o.person(n, Approved, "x")
		persons, give = append(persons, filed(n, Approved, true, "blue", Member)), append(give, n)
	}
	k, state, _ := fake(t, cluster{Objects: o})
	put(t, k, giving(onList(true, []string{"blue"}, persons...), give...))
	if c := state(); c.Writes != 2 || len(c.Objects[kindAdmins].Data) != 12 || len(c.Objects["team-blue"].Data) != 12 {
		t.Error(c.Writes)
	}
}

// Catches: the object of the admins switches on the clean-up of an environment that wasn't looked at.
func TestMakingAdminsClosesNothingUnasked(t *testing.T) {
	o := holds{}.person("1", Approved, "x").team("blue")
	c := cluster{Objects: o, Environments: map[string][2]string{"mine": {account("1"), "blue"}}}
	p := planned(t, c, onList(false, []string{"blue"}, filed("2", Approved, true)))
	if len(p.Refusals) != 1 || !strings.Contains(p.Refusals[0], "mine of p1") || !strings.Contains(p.Refusals[0], "out of team blue") {
		t.Error(p.Refusals)
	}
}

// Catches: a member who was made no admin, on this list, and is one again unasked.
func TestAdminOfATeamNeedsGive(t *testing.T) {
	o := holds{}.person("1", Approved, "x").team("blue", "1", Member)
	p := planned(t, cluster{Objects: o}, onList(true, []string{"blue"}, filed("1", Approved, false, "blue", TeamAdmin)))
	if p.Writes() || !slices.Equal(p.Fates[0].Withheld, []string{"admin of blue"}) {
		t.Error(short(p.writes, "1"), p.Fates[0].Withheld)
	}
}

// Catches: a second try that blocks who the first look didn't, or cleans up what it didn't show.
func TestASecondTryTakesNoMore(t *testing.T) {
	o := holds{}.person("1", Blocked, "x").person("2", Waiting, "x").team("blue").admins()
	r := onList(true, []string{"blue"}, filed("1", Blocked, false), filed("2", Blocked, false))
	k, state, _ := fake(t, cluster{Objects: o})
	first, err := Look(k, r, restoreTime)
	if err != nil {
		t.Fatal(err)
	}
	c := state()
	c.Environments = map[string][2]string{"mine": {account("2"), "blue"}}
	save(os.Getenv("FAKE_CLUSTER"), c)
	if _, err := PutBack(context.Background(), k, r, first, restoreTime); err == nil || !strings.Contains(err.Error(), "wasn't shown") || state().Writes != 0 {
		t.Error(err)
	}
	c.Environments = nil
	// Unblocked, and removed again: not blocked anew.
	c.Objects["person-"+account("1")].Data["state"] = Waiting
	save(os.Getenv("FAKE_CLUSTER"), c)
	if _, err := PutBack(context.Background(), k, r, first, restoreTime); err != nil {
		t.Fatal(err)
	}
	if got := state().Objects["person-"+account("1")].Data["state"]; got != Waiting {
		t.Error("blocked again:", got)
	}
}

// Catches: an environment that is closed only between two writes, where the server can look.
func TestHalfwayClosesNothing(t *testing.T) {
	o := holds{}.person("1", Approved, "x").team("blue")
	c := cluster{Objects: o, Environments: map[string][2]string{"mine": {account("1"), "blue"}}}
	p := planned(t, c, giving(onList(true, []string{"blue"}, filed("1", Approved, false, "blue", Member), filed("2", Approved, true)), "p1", "p2"))
	if len(p.Refusals) != 1 || !strings.Contains(p.Refusals[0], "mine of p1") || !strings.Contains(p.Refusals[0], "halfway") {
		t.Error(p.Refusals)
	}
}

// Catches: an environment whose owner is blocked by the file, refused or not shown.
func TestABlockCleansUp(t *testing.T) {
	o := holds{}.person("1", Waiting, "x").team("blue").admins()
	c := cluster{Objects: o, Environments: map[string][2]string{"mine": {account("1"), "blue"}}}
	p := planned(t, c, onList(true, []string{"blue"}, filed("1", Blocked, false, "blue", Member)))
	if len(p.Refusals) != 0 || !slices.Equal(p.Cleaned, []string{"mine of p1"}) || p.Fates[0].NotGiven == "" {
		t.Error(p.Refusals, p.Cleaned, p.Fates[0].NotGiven)
	}
}

// Catches: environments that can't be listed and a restore goes on.
func TestNoListOfEnvironments(t *testing.T) {
	k, state, _ := fake(t, cluster{Broken: "namespaces"})
	_, err := Look(k, onList(false, nil, filed("1", Approved, false)), restoreTime)
	if err == nil || !strings.Contains(err.Error(), "nothing is written") || state().Writes != 0 {
		t.Error(err)
	}
}

// Catches: a role or an entry of admins that was left behind counts again with the approval.
func TestWhatWasLeftBehindGoes(t *testing.T) {
	o := holds{}.team("blue", "1", TeamAdmin).team("red", "1", Member).admins("1")
	k, state, _ := fake(t, cluster{Objects: o})
	r := onList(false, []string{"blue"}, filed("1", Approved, false, "blue", Member))
	p, err := Look(k, r, restoreTime)
	if err != nil {
		t.Fatal(err)
	}
	want := "admins{-1} team-blue{1=member} team-red{-1} " + strings.Replace(newAccount("1"), "%s", "approved", 1)
	if got := short(p.writes, "1"); got != want {
		t.Error(got)
	}
	put(t, k, r)
	d, err := Read(k)
	if err != nil || d.Admins[account("1")] || d.Teams["red"].Has(account("1")) || d.Teams["blue"].Roles[account("1")] != Member {
		t.Error(err, state().Objects)
	}
}

func lostTeam() (holds, Restoring, map[string][2]string) {
	o := holds{}.person("1", Approved, "x").person("2", Approved, "x").admins()
	r := onList(true, []string{"blue"}, filed("1", Approved, false, "blue", Member), filed("2", Approved, false, "blue", TeamAdmin))
	return o, r, map[string][2]string{"one": {account("1"), "blue"}, "two": {account("2"), "blue"}}
}

// Catches: a lost team put back with some of its people, which cleans up the environments of the others.
func TestALostTeam(t *testing.T) {
	o, r, envs := lostTeam()
	p := planned(t, cluster{Objects: o, Environments: envs}, giving(r, "p1"))
	if len(p.Refusals) != 1 || !strings.Contains(p.Refusals[0], "two of p2") || !strings.Contains(p.Refusals[0], "give p2 with --give too") {
		t.Error(p.Refusals)
	}
	p = planned(t, cluster{Objects: o, Environments: envs}, giving(r, "p1", "p2"))
	if got := short(p.writes, "1", "2"); got != "team-blue{1=member 2=admin}" || len(p.Refusals) != 0 {
		t.Error(got, p.Refusals)
	}
	if got := planned(t, cluster{Objects: o}, r).writes; len(got) != 0 {
		t.Error("a team without somebody given is made:", short(got))
	}
}

// Catches: a choice that can't be read and is gone from the next backup, which would give the default of the values.
func TestAnUnreadableChoiceStaysOneThroughABackup(t *testing.T) {
	o := holds{}.team("blue")
	o["team-blue"].Data["catalog"] = "not a choice!"
	k, _, _ := fake(t, cluster{Objects: o})
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	_, teams, missing := d.Kept()
	if teams["blue"].Repositories != "?" || len(missing) != 1 {
		t.Fatal(teams, missing)
	}
	r := onList(false, nil)
	r.Teams["blue"] = PuttingTeam{KeptTeam: teams["blue"]}
	k, _, _ = fake(t, cluster{})
	put(t, k, r)
	if d, err = Read(k); err != nil || !d.Teams["blue"].Choice.Unreadable {
		t.Error(err, d.Teams["blue"].Choice)
	}
}

// Catches: a blocked one who gets roles by an unknown field, or is a global admin again after an unblock.
func TestABlockLeavesNoRight(t *testing.T) {
	doubt := filed("1", Blocked, false, "blue", Member)
	doubt.Doubt = "a field"
	o := holds{}.person("2", Waiting, "x").team("blue").admins("2")
	p := planned(t, cluster{Objects: o}, onList(false, []string{"blue"}, doubt, filed("2", Blocked, false)))
	got := short(p.writes, "1", "2")
	if strings.Contains(got, "team-blue") || !strings.HasPrefix(got, "admins{-2} ") {
		t.Error(got)
	}
}

// Catches: advice without the number of who isn't here yet.
func TestTheAdviceNamesWhoIsNotHereYet(t *testing.T) {
	c := cluster{Objects: holds{}.admins(), Environments: map[string][2]string{"mine": {account("7"), "blue"}}}
	p := planned(t, c, onList(false, []string{"blue"}, filed("7", Approved, false)))
	if len(p.Refusals) != 1 || !strings.Contains(p.Refusals[0], "write one for number 7 at "+GitHub) {
		t.Error(p.Refusals)
	}
}

// Catches: advice to use --give where the file has nothing that --give could give.
func TestAnOwnerWhoTheFileCantKeepThere(t *testing.T) {
	o, r, envs := lostTeam()
	o.person("3", Approved, "x")
	envs["three"] = [2]string{account("3"), "blue"}
	for name, file := range map[string][]Putting{"not in the file": r.People, "without a role there": append(slices.Clone(r.People), filed("3", Approved, false))} {
		with := r
		with.People = file
		p := planned(t, cluster{Objects: o, Environments: envs}, giving(with, "p1", "p2"))
		if len(p.Refusals) != 1 || !strings.Contains(p.Refusals[0], "gives them no role there: write one for number 3 at "+GitHub+" into the file and give") {
			t.Error(name, p.Refusals)
		}
	}
	// A team that the file doesn't have needs its line too.
	o = holds{}.person("1", Approved, "x").team("new")
	p := planned(t, cluster{Objects: o, Environments: map[string][2]string{"mine": {account("1"), "new"}}}, onList(false, nil, filed("2", Approved, true)))
	if len(p.Refusals) != 1 || !strings.Contains(p.Refusals[0], "with team new under teams") {
		t.Error(p.Refusals)
	}
}

// Catches: a team that is made without its limits, the choice or what it has none of; and a choice of a team that says
// something unknown.
func TestATeamIsMadeWithWhatWasDecided(t *testing.T) {
	five := 5
	r := onList(false, nil)
	r.Teams["blue"] = PuttingTeam{KeptTeam: KeptTeam{Limits: &Limits{Environments: &five, NoLimit: []string{memoryGi}}, Repositories: "example, other/shop"}}
	r.Teams["red"] = PuttingTeam{KeptTeam: KeptTeam{Repositories: "example"}, Doubt: true}
	r.Teams["all"] = PuttingTeam{KeptTeam: KeptTeam{Repositories: "example"}}
	r.Teams["odd"] = PuttingTeam{KeptTeam: KeptTeam{Repositories: "not a choice!"}}
	r.Teams["none"] = PuttingTeam{Doubt: true}
	r.Teams["plain"] = PuttingTeam{}
	k, state, _ := fake(t, cluster{})
	put(t, k, r)
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	_, teams, _ := d.Kept()
	if !reflect.DeepEqual(teams["blue"], r.Teams["blue"].KeptTeam) || teams["red"].Repositories != "?" || state().Writes != 6 {
		t.Errorf("%+v %+v", teams, state())
	}
	// A text that isn't taken isn't kept either.
	for _, name := range []string{"red", "all", "odd", "none"} {
		if text, is := state().Objects["team-"+name].Data["catalog"]; !is || text != "" {
			t.Errorf("%s: %q", name, text)
		}
	}
	// What isn't taken is not the default of the values, which can be wider.
	for name, nothing := range map[string]bool{"blue": false, "red": true, "all": true, "odd": true, "none": true, "plain": false} {
		if d.Teams[name].Choice.Unreadable != nothing {
			t.Errorf("%s: %+v", name, d.Teams[name].Choice)
		}
	}
	// One that is here and differs is left, and named.
	r = onList(false, nil)
	r.Teams["blue"], r.Teams["red"] = PuttingTeam{}, PuttingTeam{KeptTeam: KeptTeam{Repositories: "example"}}
	p, err := Look(k, r, restoreTime)
	if err != nil || len(p.writes) != 0 || !slices.Equal(p.Differs, []string{"blue", "red"}) {
		t.Error(err, p.Differs, short(p.writes))
	}
}

// Catches: a blocked one who gets in, by --give or between the look and the write; and a second try that gives somebody
// who was removed meanwhile.
func TestWhatChangesMeanwhile(t *testing.T) {
	r := onList(false, nil, filed("1", Approved, false))
	blocked := holds{}.person("1", Blocked, "x")
	k, state, _ := fake(t, cluster{Meanwhile: map[int]map[string]stored{1: blocked}})
	put(t, k, r)
	if got := state().Objects["person-"+account("1")].Data["state"]; got != Blocked {
		t.Error(got)
	}

	// Approved at the first look, removed before the write: not let in by this run.
	o := holds{}.person("1", Approved, "x").team("blue").admins()
	r = onList(false, []string{"blue"}, filed("1", Approved, true, "blue", Member), filed("2", Approved, false))
	k, state, _ = fake(t, cluster{Objects: o})
	first, err := Look(k, giving(r, "p1"), restoreTime)
	if err != nil {
		t.Fatal(err)
	}
	c := state()
	delete(c.Objects, "person-"+account("1"))
	delete(c.Objects, "person-"+account("2"))
	c.Objects["team-blue"] = stored{kindTeam, 7, map[string]string{}}
	save(os.Getenv("FAKE_CLUSTER"), c)
	if _, err := PutBack(context.Background(), k, giving(r, "p1"), first, restoreTime); err != nil {
		t.Fatal(err)
	}
	if _, is := state().Objects["person-"+account("1")]; is {
		t.Error("let in, though the first look didn't")
	}
}

// Catches: a restore that stops halfway and gives more than was asked, or that the next run doesn't finish.
func TestStoppedAfterEachWrite(t *testing.T) {
	o := func() holds {
		return holds{}.person("1", Approved, "x").person("3", Waiting, "x").team("red", "1", Member)
	}
	r := giving(onList(true, []string{"blue", "red"},
		filed("1", Approved, true, "blue", Member, "red", TeamAdmin),
		filed("2", Approved, true, "blue", TeamAdmin, "red", Member),
		filed("3", Blocked, false, "blue", Member)), "p1", "p2")
	end := func(c cluster) string {
		var all []string
		for _, name := range slices.Sorted(maps.Keys(c.Objects)) {
			all = append(all, name, fmt.Sprint(c.Objects[name].Data))
		}
		return strings.Join(all, " ")
	}
	k, state, _ := fake(t, cluster{Objects: o()})
	put(t, k, r)
	whole, writes := end(state()), state().Writes
	if writes < 5 {
		t.Fatal(writes)
	}
	for n := 1; n <= writes; n++ {
		k, state, _ = fake(t, cluster{Objects: o(), Fail: map[int]string{n: "broken"}})
		p, err := Look(k, r, restoreTime)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = PutBack(context.Background(), k, r, p, restoreTime); err == nil {
			t.Fatal(n, "no error")
		}
		d, err := Read(k)
		if err != nil {
			t.Fatal(err)
		}
		if d.People[account("2")].State == Approved && (!d.Admins[account("2")] || d.Teams["blue"].Roles[account("2")] != TeamAdmin) {
			t.Error(n, "let in without all of theirs")
		}
		put(t, k, r)
		if got := end(state()); got != whole {
			t.Error(n, got, whole)
		}
	}
}

// Catches: a --give of somebody who isn't there, of two, or that gives nothing.
func TestGive(t *testing.T) {
	two := filed("2", Approved, false)
	two.Name = "p1"
	doubt := filed("3", Approved, false)
	doubt.Doubt = "a field"
	o := holds{}.person("4", Approved, "x")
	r := onList(false, nil, filed("1", Approved, false), two, doubt, filed("4", Approved, false))
	for give, says := range map[string]string{"nobody": "nobody with", "": "nobody with", "p1": "give the number", "3": "they get nothing", "4": "nothing that they don't have"} {
		k, _, _ := fake(t, cluster{Objects: o})
		p, err := Look(k, giving(r, give), restoreTime)
		text := strings.Join(p.Refusals, "; ")
		if err != nil {
			text = err.Error()
		}
		if !strings.Contains(text, says) {
			t.Errorf("%q: %s", give, text)
		}
	}
	p := planned(t, cluster{Objects: o}, giving(r, "2"))
	if len(p.Refusals) != 0 || strings.Contains(short(p.writes, "3"), "person-3{") {
		t.Error(p.Refusals, short(p.writes, "1", "2", "3"))
	}
}

// Catches: a person, a role, a limit or a choice that is lost or changed between a backup and a restore into an empty
// cluster.
func TestBackUpPutBackBackUp(t *testing.T) {
	o := holds{}.person("1", Approved, "x").person("2", Blocked, "x").admins("1").team("blue", "1", TeamAdmin, "2", Member)
	o["team-blue"].Data["limits"] = `{"environments":5,"sleepAfter":"2h","deleteAfter":"3d","by":"x","at":"2026-01-01T00:00:00Z"}`
	o["team-blue"].Data["no-limit"] = "memoryGi"
	o["team-blue"].Data["catalog"] = "example, other/shop"
	k, _, _ := fake(t, cluster{Objects: o})
	kept := func() ([]KeptPerson, map[string]KeptTeam) {
		d, err := Read(k)
		if err != nil {
			t.Fatal(err)
		}
		persons, teams, missing := d.Kept()
		if len(missing) != 0 {
			t.Fatal(missing)
		}
		return persons, teams
	}
	persons, teams := kept()
	r := Restoring{Teams: map[string]PuttingTeam{}}
	for _, p := range persons {
		r.People = append(r.People, Putting{KeptPerson: p})
	}
	for name, team := range teams {
		r.Teams[name] = PuttingTeam{KeptTeam: team}
	}
	k, _, _ = fake(t, cluster{})
	put(t, k, r)
	gotPersons, gotTeams := kept()
	if !reflect.DeepEqual(gotPersons, persons) || !reflect.DeepEqual(gotTeams, teams) {
		t.Errorf("%+v %+v", gotPersons, gotTeams)
	}
}
