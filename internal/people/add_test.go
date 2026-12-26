package people

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var alice = Account{Issuer: GitHub, Subject: "1001", Login: "alice", Made: time.Date(2011, 1, 25, 10, 0, 0, 0, time.UTC)}

func isAdmin(t *testing.T, c cluster, subject string) bool {
	t.Helper()
	p := c.Objects["person-"+Key(GitHub, subject)]
	return p.Data["state"] == Approved && c.Objects[kindAdmins].Data[Key(GitHub, subject)] != ""
}

// Catches: the wrong account made admin, because it was written before anybody saw which one it is.
func TestAddNeedsAYes(t *testing.T) {
	k, _, calls := fake(t, cluster{})
	var out strings.Builder
	err := Add(&out, k, alice, true, false)
	if err == nil || !strings.Contains(err.Error(), "--yes") || calls() != "" {
		t.Errorf("%v\n%s", err, calls())
	}
	if want := "alice, number 1001 at https://github.com; account made on 2011-01-25\n"; out.String() != want {
		t.Errorf("%q", out.String())
	}
}

// Catches: a first admin who is written wrong, or a repeat that writes or says something else than "already".
func TestAddNamesAnAdminOnce(t *testing.T) {
	k, state, _ := fake(t, cluster{})
	var out strings.Builder
	for range 2 {
		if err := Add(&out, k, alice, true, true); err != nil {
			t.Fatal(err)
		}
	}
	c := state()
	p, grant := c.Objects["person-"+Key(GitHub, "1001")], c.Objects[kindAdmins]
	want := map[string]string{"issuer": GitHub, "subject": "1001", "login": "alice", "state": Approved,
		"decided": "2001-02-03T04:05:06Z", "by": "installation"}
	if len(p.Data) != len(want) || p.Kind != kindPerson || grant.Kind != kindAdmins || c.Writes != 2 ||
		grant.Data[Key(GitHub, "1001")] != `{"at":"2001-02-03T04:05:06Z","by":"installation"}` {
		t.Errorf("%d writes, %+v %+v", c.Writes, p, grant)
	}
	for field, value := range want {
		if p.Data[field] != value {
			t.Errorf("%s: %q", field, p.Data[field])
		}
	}
	if said := out.String(); !strings.Contains(said, "alice is a global admin\n") || !strings.Contains(said, "alice is a global admin already\n") {
		t.Error(said)
	}
	out.Reset()
	if err := Add(&out, k, alice, false, true); err != nil || !strings.Contains(out.String(), "alice is a global admin already\n") {
		t.Error(err, out.String())
	}
}

// Catches: somebody let in who is made admin without being asked.
func TestAddWithoutAdminMakesNone(t *testing.T) {
	k, state, _ := fake(t, cluster{})
	var out strings.Builder
	err := Add(&out, k, alice, false, true)
	if c := state(); err != nil || len(c.Objects) != 1 || !strings.Contains(out.String(), "alice may use this installation\n") {
		t.Errorf("%v %+v %s", err, c.Objects, out.String())
	}
}

// Catches: a person without the right after a second try, when the first one stopped between the two writes.
func TestAddFinishesWhatWasBegun(t *testing.T) {
	k, state, _ := fake(t, cluster{Fail: map[int]string{2: "Unable to connect to the server"}})
	if err := Add(io.Discard, k, alice, true, true); err == nil || isAdmin(t, state(), "1001") || state().Objects["person-"+Key(GitHub, "1001")].Data == nil {
		t.Fatalf("%v %+v", err, state().Objects)
	}
	if err := Add(io.Discard, k, alice, true, true); err != nil || !isAdmin(t, state(), "1001") {
		t.Errorf("%v %+v", err, state().Objects)
	}
}

// Catches: a request that waits or was refused and stays so, although who installs names that person.
func TestAddApprovesWhoIsThere(t *testing.T) {
	for _, was := range []string{Waiting, Refused} {
		k, state, _ := fake(t, cluster{Objects: objects([2]string{"1001", was})})
		if err := Add(io.Discard, k, alice, true, true); err != nil || !isAdmin(t, state(), "1001") {
			t.Errorf("%s: %v %+v", was, err, state().Objects)
		}
	}
}

// Catches: an entry that was left in admins and makes a global admin of who is only let in.
func TestAddWithoutAdminRevivesNoEntry(t *testing.T) {
	for _, was := range []string{"", Waiting, Refused} { // "": the person was removed
		all := map[string]stored{}
		if was != "" {
			all = objects([2]string{"1001", was})
		}
		all[kindAdmins] = admins("1001")
		k, state, _ := fake(t, cluster{Objects: all})
		err := Add(io.Discard, k, alice, false, true)
		if got := state(); err == nil || !strings.Contains(err.Error(), `remove the entry "`+Key(GitHub, "1001")) || got.Writes != 0 {
			t.Errorf("%q: %v %+v", was, err, got.Objects)
		}
	}
}

// Catches: a repeat of the command, or a mistyped block, that is undone; with a date nobody can write lines into the message.
func TestABlockedPersonStaysBlocked(t *testing.T) {
	for _, c := range []struct{ state, decided, want string }{
		{Blocked, "2000-01-02T03:04:05Z", `alice is blocked since 2000-01-02T03:04:05Z; unblock first: a global admin does that on the page, under "Waiting"`},
		{Blocked, "", "alice is blocked since an unknown time; unblock first"},
		{Blocked, "a\x1b\nb", "alice is blocked since a b; unblock first"},
		{"blokced", "", `alice has the state "blokced"`},
	} {
		all := objects([2]string{"1001", c.state})
		all["person-"+Key(GitHub, "1001")].Data["decided"] = c.decided
		k, state, _ := fake(t, cluster{Objects: all})
		err := Add(io.Discard, k, alice, true, true)
		if got := state(); err == nil || !strings.Contains(err.Error(), c.want) || got.Writes != 0 {
			t.Errorf("%s: %v %+v", c.state, err, got.Objects)
		}
	}
}

// Catches: a block that somebody sets while the command runs, and that its write undoes.
func TestABlockMadeMeanwhileStays(t *testing.T) {
	name, blocked := person(GitHub, "1001", Blocked)
	blocked.Version = 2
	k, state, _ := fake(t, cluster{Objects: objects([2]string{"1001", Waiting}), Meanwhile: map[int]map[string]stored{1: {name: blocked}}})
	err := Add(io.Discard, k, alice, true, true)
	if got := state().Objects[name].Data["state"]; err == nil || got != Blocked {
		t.Errorf("%v %s", err, got)
	}
}

// Catches: an admin who disappears, or a command that gives up, when another one is named at the same time.
func TestTwoChangesAtOnce(t *testing.T) {
	name, bob := person(GitHub, "2", Approved)
	changed := admins("7", "2")
	changed.Version = 2
	for what, c := range map[string]cluster{
		"the first admins": {Meanwhile: map[int]map[string]stored{2: {name: bob, kindAdmins: admins("2")}}},
		"one more":         {Objects: map[string]stored{kindAdmins: admins("7")}, Meanwhile: map[int]map[string]stored{2: {name: bob, kindAdmins: changed}}},
		"the person too":   {Meanwhile: map[int]map[string]stored{1: objects([2]string{"1001", Waiting}), 2: {name: bob}}},
	} {
		k, state, _ := fake(t, c)
		err := Add(io.Discard, k, alice, true, true)
		got := state()
		if err != nil || !isAdmin(t, got, "1001") || (what == "the first admins" || what == "one more") && got.Objects[kindAdmins].Data[Key(GitHub, "2")] == "" {
			t.Errorf("%s: %v %+v", what, err, got.Objects)
		}
	}
}

// Catches: a command that gives up when admins is removed between its read and its write.
func TestAdminsRemovedMeanwhileAreMadeAgain(t *testing.T) {
	k, state, _ := fake(t, cluster{Objects: map[string]stored{kindAdmins: admins("7")},
		Fail: map[int]string{2: `Error from server (NotFound): configmaps "admins" not found`}})
	if err := Add(io.Discard, k, alice, true, true); err != nil || !isAdmin(t, state(), "1001") {
		t.Errorf("%v %+v", err, state().Objects)
	}
}

// Catches: a message that leaves who installs without a next step, or a write beside an object that is in the way.
func TestAWriteThatCanNeverWorkSaysWhy(t *testing.T) {
	name, _ := person(GitHub, "1001", Approved)
	for what, c := range map[string]struct {
		in     cluster
		want   string
		writes int
	}{
		"no server":           {cluster{NoNamespace: true}, `the server isn't installed here yet, see "Install with the chart"`, 1},
		"wrong person there":  {cluster{Objects: map[string]stored{name: {Kind: kindPerson}}}, name + " in ploceus-people is in the way", 0},
		"wrong admins there":  {cluster{Objects: map[string]stored{kindAdmins: {Kind: kindPerson}}}, "admins in ploceus-people is in the way", 0},
		"admins has no label": {cluster{Objects: map[string]stored{kindAdmins: {}}}, "admins in ploceus-people can't be written: it keeps changing, or it has no label", 11},
		"refused":             {cluster{Fail: map[int]string{1: "Error from server (Forbidden): no"}}, "(Forbidden)", 1},
	} {
		k, state, _ := fake(t, c.in)
		err := Add(io.Discard, k, alice, true, true)
		if got := state().Writes; err == nil || !strings.Contains(err.Error(), c.want) || got != c.writes {
			t.Errorf("%s: %d writes, %v", what, got, err)
		}
	}
}

// Catches: an account made by a caller that can't say who somebody is.
func TestAddRefusesAProviderWithTwoLines(t *testing.T) {
	k, _, calls := fake(t, cluster{})
	err := Add(io.Discard, k, Account{Issuer: "https://a\n1", Subject: "2"}, true, true)
	if err == nil || calls() != "" {
		t.Error(err)
	}
}

// Catches: another account than the one that was meant: asked wrong, or a number read in the wrong base or provider.
func TestFind(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/octoCat" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":583231,"login":"octocat","created_at":"2011-01-25T18:44:36Z"}`))
	}))
	defer hub.Close()
	got, err := Find(hub.URL, "octoCat", "", "")
	if want := (Account{GitHub, "583231", "octocat", time.Date(2011, 1, 25, 18, 44, 36, 0, time.UTC)}); err != nil || got != want {
		t.Errorf("%v %+v", err, got)
	}
	for _, c := range []struct {
		number, issuer string
		want           Account
	}{
		{"010", "", Account{Issuer: GitHub, Subject: "10", Login: "bob"}},
		{"7", other, Account{Issuer: other, Subject: "7", Login: "bob"}},
		{"010", other, Account{Issuer: other, Subject: "010", Login: "bob"}},
		{"-AbC|x y", other + "/", Account{Issuer: other, Subject: "-AbC|x y", Login: "bob"}},
		{"010", "https://GitHub.com/", Account{Issuer: GitHub, Subject: "10", Login: "bob"}},
	} {
		if got, err := Find("http://127.0.0.1:1", "bob", c.number, c.issuer); err != nil || got != c.want {
			t.Errorf("%s: %v %+v", c.number, err, got)
		}
	}
}

// Catches: an answer that isn't the account taken for one, a name that goes elsewhere in the address, and a wait without end.
func TestFindRefuses(t *testing.T) {
	var asked atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch strings.TrimPrefix(r.URL.Path, "/users/") {
		case "gone":
			w.WriteHeader(http.StatusNotFound)
		case "limited":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"id":1}`))
		case "nobody":
			_, _ = w.Write([]byte(`{"login":"nobody"}`))
		case "huge":
			_, _ = w.Write([]byte(`{"pad":"` + strings.Repeat("x", 2<<20) + `","id":1}`))
		case "slow":
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				_, _ = w.Write([]byte(`{"id":1}`))
			}
		default:
			_, _ = w.Write([]byte(`{"id":1}`))
		}
	}))
	defer hub.Close()
	defer func(was time.Duration) { lookupTime = was }(lookupTime)
	for _, c := range []struct{ name, number, issuer, want string }{
		{"gone", "", "", "GitHub has no account gone"},
		{"limited", "", "", "can't look up limited; give the number with --id (403 Forbidden)"},
		{"nobody", "", "", "no account number"},
		{"huge", "", "", "can't look up huge"},
		{"slow", "", "", "can't look up slow"},
		{"a/../b", "", "", "is not a name at GitHub"},
		{strings.Repeat("a", 40), "", "", "is not a name at GitHub"},
		{"", "7", "", "needs the name"},
		{"bob", "", other, "--issuer needs --id"},
		{"bob", "0", "", "--id is the number"},
		{"bob", "-3", "", "--id is the number"},
		{"bob", "0x10", "", "--id is the number"},
		{"bob", "abc", GitHub, "--id is the number"},
		{"bob", " abc", other, "--id is the sub"},
		{"bob", "abc ", other, "--id is the sub"},
		{"bob", "a\nb", other, "--id is the sub"},
		{"bob", "bé", other, "--id is the sub"},
		{"bob", strings.Repeat("a", 256), other, "--id is the sub"},
	} {
		lookupTime = 10 * time.Second
		if c.name == "slow" { // only here: a busy machine would miss a short time elsewhere
			lookupTime = 500 * time.Millisecond
		}
		if got, err := Find(hub.URL, c.name, c.number, c.issuer); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: %v %+v", c.name, c.number, err, got)
		}
	}
	if n := asked.Load(); n != 5 {
		t.Error("asked", n)
	}
}

// Catches: a cluster that can't be asked taken for one without people or without a time, and written to all the same.
func TestAClusterThatCantBeAskedIsAnError(t *testing.T) {
	for broken, want := range map[string]string{"get": "no list", "clock": "no time"} {
		k, state, _ := fake(t, cluster{Broken: broken})
		err := Add(io.Discard, k, alice, true, true)
		if got := state().Writes; err == nil || !strings.Contains(err.Error(), want) || got != 0 {
			t.Errorf("%s: %d writes, %v", broken, got, err)
		}
	}
}

// Catches: no answer of GitHub without the way around it, or taken for an account.
func TestFindWithoutGitHub(t *testing.T) {
	hub := httptest.NewServer(http.NotFoundHandler())
	hub.Close()
	got, err := Find(hub.URL, "bob", "", "")
	if err == nil || !strings.Contains(err.Error(), "can't look up bob; give the number with --id") {
		t.Errorf("%v %+v", err, got)
	}
}

// Catches: somebody of another provider written as one of GitHub, or without the issuer that their key is made of.
func TestAddOfAnotherProvider(t *testing.T) {
	k, state, _ := fake(t, cluster{})
	if err := Add(io.Discard, k, Account{Issuer: other, Subject: "1001", Login: "alice"}, true, true); err != nil {
		t.Fatal(err)
	}
	key := Key(other, "1001")
	c := state()
	p := c.Objects["person-"+key]
	if p.Data["issuer"] != other || p.Data["subject"] != "1001" || p.Data["state"] != Approved || c.Objects[kindAdmins].Data[key] == "" || len(c.Objects) != 2 {
		t.Errorf("%+v", c.Objects)
	}
}

// Catches: a list that keeps the name a person had, or a repeat that writes although nothing changed.
func TestAddRenewsAName(t *testing.T) {
	k, state, _ := fake(t, cluster{Objects: objects([2]string{"1001", Approved})})
	renamed := alice
	renamed.Login = "alicia"
	var out strings.Builder
	for range 2 {
		if err := Add(&out, k, renamed, false, true); err != nil {
			t.Fatal(err)
		}
	}
	p := state().Objects["person-"+Key(GitHub, "1001")]
	if p.Data["login"] != "alicia" || p.Data["state"] != Approved || state().Writes != 1 || strings.Count(out.String(), "alicia may use this installation already\n") != 2 {
		t.Errorf("%d writes, %+v %s", state().Writes, p, out.String())
	}
}

// Catches: a refusal that was set with kubectl, and whose old sessions count again once the command lets the person in.
func TestAddingWhoWasRefusedEndsTheirSessions(t *testing.T) {
	all := objects([2]string{"1001", Refused})
	all["person-"+Key(GitHub, "1001")].Data["sessions"] = `[{"hash":"h","until":"2031-01-01T00:00:00Z"}]`
	k, state, _ := fake(t, cluster{Objects: all})
	if err := Add(io.Discard, k, alice, true, true); err != nil || len(sessionsOf(t, state(), "1001")) != 0 {
		t.Error(err, state().Objects["person-"+Key(GitHub, "1001")].Data)
	}
}

const letInAt = "2001-02-03T04:05:06Z"

func letIn(t *testing.T, c cluster, team, by string) (Admitted, cluster, error) {
	t.Helper()
	k, state, _ := fake(t, c)
	got, err := LetIn(context.Background(), k, alice, team, by, time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC))
	return got, state(), err
}

// withBoss has a global admin, and team blue in which these have a role.
func withBoss(roles map[string]string, more map[string]stored) map[string]stored {
	name, boss := person(GitHub, "7", Approved)
	entries := map[string]string{}
	for subject, role := range roles {
		entries[Key(GitHub, subject)] = `{"role":"` + role + `"}`
	}
	all := map[string]stored{name: boss, kindAdmins: admins("7"), "team-blue": {Kind: kindTeam, Version: 1, Data: entries}}
	maps.Copy(all, more)
	return all
}

var boss = Key(GitHub, "7")

// Catches: who let in by the page written as the installation or made admin, and a role that the team doesn't get.
func TestLetInOnThePage(t *testing.T) {
	got, c, err := letIn(t, cluster{Objects: withBoss(nil, nil)}, "blue", boss)
	key := Key(GitHub, "1001")
	p := c.Objects["person-"+key].Data
	if err != nil || got != (Admitted{LetNow, Member}) || p["state"] != Approved || p["by"] != boss || p["decided"] != letInAt ||
		c.Objects[kindAdmins].Data[key] != "" || !strings.Contains(c.Objects["team-blue"].Data[key], `"role":"member"`) {
		t.Errorf("%v %+v %+v", err, got, c.Objects)
	}
}

// Catches: a role that is lowered or a write for nothing, and a role left behind for who wasn't approved that counts again.
func TestLetInAndTheRoleThatIsThere(t *testing.T) {
	name, approved := person(GitHub, "1001", Approved)
	got, c, err := letIn(t, cluster{Objects: withBoss(map[string]string{"1001": TeamAdmin}, map[string]stored{name: approved})}, "blue", boss)
	if err != nil || got != (Admitted{Renamed, TeamAdmin}) || c.Writes != 1 ||
		!strings.Contains(c.Objects["team-blue"].Data[Key(GitHub, "1001")], `"role":"admin"`) {
		t.Errorf("%v %+v %+v", err, got, c.Objects)
	}
	got, c, err = letIn(t, cluster{Objects: withBoss(map[string]string{"1001": TeamAdmin}, nil)}, "blue", boss)
	if err != nil || got != (Admitted{LetNow, Member}) || !strings.Contains(c.Objects["team-blue"].Data[Key(GitHub, "1001")], `"role":"member"`) {
		t.Errorf("%v %+v %+v", err, got, c.Objects)
	}
}

// Catches: an answer that says somebody was let in who was in already, or that hides that only the name changed.
func TestLetInSaysWhatWasThere(t *testing.T) {
	for login, want := range map[string]string{"alice": WasIn, "alicia": Renamed} {
		name, approved := person(GitHub, "1001", Approved)
		approved.Data["login"] = login
		got, c, err := letIn(t, cluster{Objects: withBoss(nil, map[string]stored{name: approved})}, "", boss)
		if err != nil || got != (Admitted{Result: want}) || c.Objects[name].Data["login"] != "alice" {
			t.Errorf("%s: %v %+v", login, err, got)
		}
	}
}

// Catches: a decision of who lost the right, or never had it, between the lookup and the write.
func TestLetInByWhoIsNoGlobalAdmin(t *testing.T) {
	name, member := person(GitHub, "7", Approved)
	taken := admins()
	taken.Version = 2
	for what, c := range map[string]cluster{
		"never one":      {Objects: map[string]stored{name: member, "team-blue": {Kind: kindTeam, Data: map[string]string{boss: `{"role":"admin"}`}}}},
		"no more one":    {Objects: map[string]stored{name: member, kindAdmins: taken}},
		"gone meanwhile": {Objects: withBoss(nil, nil), Meanwhile: map[int]map[string]stored{1: {kindAdmins: taken, "person-" + Key(GitHub, "1001"): {Kind: kindPerson, Version: 2, Data: map[string]string{"state": Waiting}}}}},
	} {
		_, got, err := letIn(t, c, "blue", boss)
		var barred NoRight
		if !errors.As(err, &barred) || got.Objects["person-"+Key(GitHub, "1001")].Data["state"] == Approved {
			t.Errorf("%s: %v %+v", what, err, got.Objects)
		}
	}
}

// Catches: a team that isn't there made, or somebody let in although what was asked can't be done.
func TestLetInToNoTeam(t *testing.T) {
	_, c, err := letIn(t, cluster{Objects: withBoss(nil, nil)}, "red", boss)
	var denied Denial
	if !errors.As(err, &denied) || err.Error() != "there is no team red" || c.Writes != 0 {
		t.Errorf("%v %+v", err, c.Objects)
	}
}

// Catches: a block that the page lifts, a grant that was left behind revived, and words of the command on the page.
func TestLetInRefuses(t *testing.T) {
	name, blocked := person(GitHub, "1001", Blocked)
	_, left := person(GitHub, "1001", "blokced")
	for want, all := range map[string]map[string]stored{
		"unblock first: a global admin does that on the page":                       {name: blocked},
		"so letting them in would make them one: a cluster admin removes the entry": {kindAdmins: admins("7", "1001")},
		"a cluster admin has to correct it first":                                   {name: left},
	} {
		_, c, err := letIn(t, cluster{Objects: withBoss(nil, all)}, "blue", boss)
		var denied Denial
		if !errors.As(err, &denied) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "--") || c.Writes != 0 {
			t.Errorf("%s: %v %+v", want, err, c.Objects)
		}
	}
}

// Catches: a second try that leaves a role missing or refuses, when the first one stopped before the person was written.
func TestLetInFinishesWhatWasBegun(t *testing.T) {
	k, state, _ := fake(t, cluster{Objects: withBoss(nil, nil), Fail: map[int]string{2: "Unable to connect to the server"}})
	if _, err := LetIn(context.Background(), k, alice, "blue", boss, time.Now()); err == nil || state().Objects["person-"+Key(GitHub, "1001")].Data != nil {
		t.Fatalf("%v %+v", err, state().Objects)
	}
	if got, err := LetIn(context.Background(), k, alice, "blue", boss, time.Now()); err != nil || got != (Admitted{LetNow, Member}) ||
		state().Objects["person-"+Key(GitHub, "1001")].Data["state"] != Approved {
		t.Errorf("%v %+v %+v", err, got, state().Objects)
	}
}

// Catches: a list that is kept from before, so that who was just let in is refused at the sign-in.
func TestWhoIsLetInIsReadAtOnce(t *testing.T) {
	k, _, _ := fake(t, cluster{Objects: withBoss(nil, nil)})
	c := &Cache{K: k}
	if _, err := c.Read(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.LetIn(context.Background(), alice, "", boss, time.Now()); err != nil {
		t.Fatal(err)
	}
	if d, err := c.Read(); err != nil || d.People[Key(GitHub, "1001")].State != Approved {
		t.Errorf("%v %+v", err, d.People)
	}
}

// Catches: a provider that sends the server to another address for the number of a name, which would then be let in.
func TestLookUpFollowsNoRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":7,"login":"somebody"}`)
	}))
	t.Cleanup(other.Close)
	moved := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	t.Cleanup(moved.Close)
	a, err := LookUp(context.Background(), moved.URL, GitHub, "somebody")
	var not NotLooked
	if !errors.As(err, &not) || not.Status != http.StatusFound || a.Subject != "" {
		t.Errorf("%+v %v", a, err)
	}
}
