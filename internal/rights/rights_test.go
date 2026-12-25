package rights

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

var now = time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)

// team is bea, a global admin; olga, who owns; mo, a member; and lea, admin of the team.
func team() cluster {
	return cluster{Admins: []string{"bea"}, People: map[string]person{
		"bea":  {Subject: "1", State: people.Approved},
		"olga": {Subject: "2", State: people.Approved, Role: people.Member},
		"mo":   {Subject: "3", State: people.Approved, Role: people.Member},
		"lea":  {Subject: "4", State: people.Approved, Role: people.TeamAdmin},
	}, Envs: map[string]env{}, Bindings: map[string]rolebinding{}}
}

// of is an environment of olga in blue; closed is the value of its label, empty for an open one.
func of(closed, shared string) env {
	labels := map[string]string{kube.PersonLabel: key("2"), kube.TeamLabel: "blue"}
	if closed != "" {
		labels[kube.ClosedLabel] = closed
	}
	return env{Labels: labels, Shared: shared}
}

func bound(subjectsOf ...string) rolebinding {
	var keys []string
	for _, subject := range subjectsOf {
		keys = append(keys, key(subject))
	}
	slices.Sort(keys)
	return rolebinding{UID: "u1", Version: "7", Role: admin, Subjects: subjects(keys)}
}

// Catches: a binding written into a clean-up, which would never end, or one that stays there; a binding of who was
// dropped left in an environment that a cluster admin closed; and one written where nothing may be touched.
func TestWhatTheStateOfAnEnvironmentAsks(t *testing.T) {
	everybody := []string{"bea", "lea", "olga"}
	for name, c := range map[string]struct {
		env  env
		had  bool
		want []string // nil: no binding
	}{
		"open, none yet":                     {of("", ""), false, everybody},
		"open, too many":                     {of("", ""), true, everybody},
		"shared":                             {of("", key("3")), true, []string{"bea", "lea", "mo", "olga"}},
		"closed by a cluster admin":          {of("true", ""), true, everybody},
		"closed with a value nobody knows":   {of("why", ""), false, everybody},
		"cleaning":                           {of(kube.Cleaning, ""), true, nil},
		"settling":                           {of(kube.Settling, ""), true, nil},
		"clean":                              {of(kube.Clean, ""), true, nil},
		"clean, none":                        {of(kube.Clean, ""), false, nil},
		"without a person":                   {env{}, false, []string{"bea"}},
		"being deleted":                      {env{Going: true, Labels: of("", "").Labels}, true, []string{"bea", "lea", "mo", "olga"}},
		"a namespace that is no environment": {env{Unmanaged: true}, false, nil},
	} {
		s := team()
		s.Envs["alpha"] = c.env
		if c.had {
			s.Bindings["alpha"] = bound("1", "2", "3", "4")
		}
		writer, w := fake(t, s)
		w.round(writer, now)
		if got := w.who("alpha"); !slices.Equal(got, c.want) || (c.want == nil) != (w.state().Bindings["alpha"].UID == "") {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// Catches: a round that writes or deletes while the whole is in doubt, such as removing every account because the list
// of global admins is empty, or one that empties more than the person or team that is in doubt.
func TestInDoubtNothingIsWritten(t *testing.T) {
	// There is something of each kind to write: a binding to make, one to delete and an account to remove.
	start := func() cluster {
		s := team()
		s.Envs["alpha"], s.Envs["beta"] = of("", ""), of(kube.Cleaning, "")
		s.Bindings["beta"] = bound("2")
		s.Accounts = []string{"person-" + key("9")}
		return s
	}
	for name, c := range map[string]struct {
		doubt    func(*cluster, *Writer)
		accounts bool // only the list of accounts is in doubt
	}{
		"nothing is in doubt":            {nil, false},
		"the people can't be read":       {func(s *cluster, _ *Writer) { s.Broken = "people" }, false},
		"the namespaces break off":       {func(s *cluster, _ *Writer) { s.Broken = "namespaces" }, false},
		"the bindings break off":         {func(s *cluster, _ *Writer) { s.Broken = "bindings" }, false},
		"the accounts break off":         {func(s *cluster, _ *Writer) { s.Broken = "accounts" }, true},
		"the object of admins is gone":   {func(s *cluster, _ *Writer) { s.NoAdmins = true }, false},
		"nobody is named an admin":       {func(s *cluster, _ *Writer) { s.Admins = nil }, false},
		"the namespace of people is new": {func(s *cluster, _ *Writer) { s.People, s.Admins, s.NoAdmins = nil, nil, true }, false},
		"another provider signs in": {func(_ *cluster, w *Writer) {
			w.Issuer = func() (string, error) { return "http://other.test", nil }
		}, false},
		"the settings name no provider": {func(_ *cluster, w *Writer) { w.Issuer = func() (string, error) { return "", nil } }, false},
		"the settings can't be read": {func(_ *cluster, w *Writer) {
			w.Issuer = func() (string, error) { return issuer, errors.New("no file") }
		}, false},
	} {
		s := start()
		writer, w := fake(t, s)
		if c.doubt != nil {
			c.doubt(&s, writer)
			w.change(s)
		}
		said := w.round(writer, now)
		writes := w.writes()
		switch {
		case c.doubt == nil:
			if len(writes) != 3 {
				t.Errorf("%s: %q", name, writes)
			}
			continue
		case c.accounts:
			if slices.ContainsFunc(writes, func(call string) bool { return strings.Contains(call, "serviceaccounts") }) {
				t.Errorf("%s: %q", name, writes)
			}
		case len(writes) != 0:
			t.Errorf("%s: %q", name, writes)
		}
		if len(said) == 0 {
			t.Errorf("%s: nothing is said", name)
		}
		if _, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"alpha", "beta"}}); err == nil && !c.accounts {
			t.Errorf("%s: a handler goes on", name)
		}
		if writes := w.writes(); len(writes) != 0 && !c.accounts {
			t.Errorf("%s, a handler: %q", name, writes)
		}
	}
}

// Catches: who waits, is refused, blocked or of another provider left in a binding, and a team that can't be read that
// empties the environments of other teams.
func TestDoubtAboutOnePersonOrTeam(t *testing.T) {
	for name, p := range map[string]person{
		"waiting":          {Subject: "3", State: people.Waiting, Role: people.Member},
		"refused":          {Subject: "3", State: people.Refused, Role: people.Member},
		"blocked":          {Subject: "3", State: people.Blocked, Role: people.TeamAdmin},
		"a state unknown":  {Subject: "3", State: "maybe", Role: people.TeamAdmin},
		"another provider": {Subject: "3", State: people.Approved, Role: people.TeamAdmin, Issuer: "http://other.test"},
	} {
		s := team()
		s.People["mo"] = p
		s.Envs["alpha"] = of("", key("3"))
		s.Bindings["alpha"] = bound("1", "2", "3", "4")
		writer, w := fake(t, s)
		w.round(writer, now)
		if got := w.who("alpha"); !slices.Equal(got, []string{"bea", "lea", "olga"}) {
			t.Errorf("%s: %v", name, got)
		}
	}
	s := team()
	s.People["gus"] = person{Subject: "5", State: people.Approved}
	s.Entry = "gus" // of team green, which can't be read
	s.Envs["alpha"], s.Envs["grass"] = of("", ""), env{Labels: map[string]string{kube.PersonLabel: key("5"), kube.TeamLabel: "green"}}
	writer, w := fake(t, s)
	w.round(writer, now)
	if a, g := w.who("alpha"), w.who("grass"); !slices.Equal(a, []string{"bea", "lea", "olga"}) || !slices.Equal(g, []string{"bea"}) {
		t.Errorf("a broken team: %v %v", a, g)
	}
}

// many is so many environments of olga, with no binding yet.
func many(n int) cluster {
	s := team()
	for i := range n {
		s.Envs[fmt.Sprintf("env-%02d", i)] = of("", "")
	}
	return s
}

// Catches: a handler whose own environment waits for the backlog, or whose change is counted off so that a block
// leaves who is blocked in some bindings.
func TestAHandlerWritesWhatItTouched(t *testing.T) {
	s := many(2 * atOnce)
	s.Envs["zulu"] = of("", "")
	writer, w := fake(t, s)
	if left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"zulu"}}); err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
	if writes := w.writes(); len(writes) != 1 || !strings.HasPrefix(writes[0], "-n zulu create") {
		t.Errorf("by name: %q", writes)
	}
	// By the person: everywhere they gain or lose, however many, and nothing else.
	s = many(2 * atOnce)
	for name := range s.Envs {
		s.Bindings[name] = bound("1", "2", "3", "4")
	}
	s.Envs["other"] = of("", "") // wants a binding, but mo has no part in it
	writer, w = fake(t, s)
	if left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Key: key("3")}); err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
	if writes := w.writes(); len(writes) != 2*atOnce || slices.ContainsFunc(writes, func(c string) bool { return strings.Contains(c, "other") }) {
		t.Errorf("by the person: %d %q", len(writes), writes)
	}
}

// Catches: a gain before a loss, a lock that is held for every environment at once, a round that stops at the limit for
// good, and one environment that fails and holds up or stops the others.
func TestTheRepairTakesLossesFirstAndAFewAtATime(t *testing.T) {
	s := many(atOnce + 5)
	s.Envs["zulu"] = of("", "")
	s.Bindings["zulu"] = bound("1", "2", "3", "4")
	s.Refuses = map[string]string{"create env-00": "Error from server (Forbidden): no"}
	writer, w := fake(t, s)
	said := w.round(writer, now)
	writes := w.writes()
	if len(writes) != atOnce || !strings.HasPrefix(writes[0], "-n zulu patch") || !strings.Contains(strings.Join(said, "\n"), "env-00: ") {
		t.Errorf("first round %q %q", writes, said)
	}
	w.round(writer, now)
	writes = w.writes()
	if len(writes) != 7 || !strings.HasPrefix(writes[len(writes)-1], "-n env-00 create") {
		t.Errorf("the one that fails comes last: %q", writes)
	}
	if got := len(w.state().Bindings); got != atOnce+5 {
		t.Errorf("%d bindings", got)
	}
	// What is held costs no write, so it takes no place of one.
	s = many(atOnce + 1)
	for i := range atOnce {
		b := bound("1", "2", "3", "4")
		b.Going = true
		s.Bindings[fmt.Sprintf("env-%02d", i)] = b
	}
	writer, w = fake(t, s)
	w.round(writer, now)
	if writes := w.writes(); len(writes) != 1 {
		t.Errorf("beside what is held: %q", writes)
	}
}

// Catches: a round whose calls grow with the number of environments, or one that writes what is right already, also
// when the subjects are in another order.
func TestARoundWithNothingToDoCostsTheSame(t *testing.T) {
	var costs []int
	for _, n := range []int{1, 30} {
		s := many(n)
		for name := range s.Envs {
			b := bound("1", "2", "4")
			slices.Reverse(b.Subjects)
			s.Bindings[name] = b
		}
		writer, w := fake(t, s)
		w.round(writer, now)
		w.calls()
		if said := w.round(writer, now.Add(time.Second)); len(said) != 0 {
			t.Error(said)
		}
		calls := w.calls()
		if slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "rolebinding ") || strings.Contains(c, "create") }) {
			t.Error(calls)
		}
		costs = append(costs, len(calls))
	}
	if costs[0] != costs[1] || costs[0] > 4 {
		t.Errorf("calls for 1 and 30 environments: %v", costs)
	}
}

// Catches: a write on what was read before somebody else wrote: a binding brought back into a clean-up that began, or a
// forged one with another role that stays.
func TestAConflictDecidesAgain(t *testing.T) {
	s := team()
	s.Envs["alpha"] = of("", "")
	s.Bindings["alpha"] = bound("1", "2", "3", "4")
	newer := bound("3")
	newer.Version = "8"
	s.Meanwhile = map[string]cluster{"alpha": {Envs: map[string]env{"alpha": of(kube.Cleaning, "")}, Bindings: map[string]rolebinding{"alpha": newer}}}
	writer, w := fake(t, s)
	if left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"alpha"}}); err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
	if _, there := w.state().Bindings["alpha"]; there {
		t.Error("written into a clean-up", w.writes())
	}
	s = team()
	s.Envs["alpha"] = of("", "")
	s.Bindings["alpha"] = bound("1", "2", "3", "4")
	gone := of("", "")
	gone.Unmanaged = true // its label is taken off: nothing may be touched there
	s.Meanwhile = map[string]cluster{"alpha": {Envs: map[string]env{"alpha": gone}, Bindings: map[string]rolebinding{"alpha": newer}}}
	writer, w = fake(t, s)
	w.round(writer, now)
	if got := w.who("alpha"); !slices.Equal(got, []string{"mo"}) {
		t.Error("written into what is no environment", got)
	}
	forged := bound("3")
	forged.UID, forged.Role = "forged", reference{APIGroup: admin.APIGroup, Kind: admin.Kind, Name: "view"}
	s = team()
	s.Envs["alpha"] = of("", "")
	s.Meanwhile = map[string]cluster{"alpha": {Bindings: map[string]rolebinding{"alpha": forged}}}
	writer, w = fake(t, s)
	w.round(writer, now)
	if b := w.state().Bindings["alpha"]; b.Role != admin || !slices.Equal(w.who("alpha"), []string{"bea", "lea", "olga"}) {
		t.Error(b)
	}
}

// Catches: a binding with another role that is patched, which the API server refuses, one that is deleted without its
// UID, and a finalizer that makes the repair delete the same one for ever, or say nothing.
func TestAWrongRoleIsReplaced(t *testing.T) {
	s := team()
	s.Envs["alpha"] = of("", "")
	wrong := bound("1", "2", "4")
	wrong.Role.Name = "view"
	s.Bindings["alpha"] = wrong
	writer, w := fake(t, s)
	w.round(writer, now)
	if writes := w.writes(); len(writes) != 2 || !strings.HasPrefix(writes[0], "delete --raw") || w.state().Bindings["alpha"].Role != admin {
		t.Errorf("%q", writes)
	}
	wrong.Finalizers = []string{"example.com/hold"}
	s.Bindings["alpha"] = wrong
	w.change(s)
	w.round(writer, now)
	w.writes()
	said := w.round(writer, now)
	if writes := w.writes(); len(writes) != 0 || len(said) != 1 || !strings.Contains(said[0], "has finalizer example.com/hold") {
		t.Errorf("%q %q", writes, said)
	}
	left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"alpha"}})
	if err != nil || len(left) != 1 {
		t.Error(left, err)
	}
	// In a clean-up one that is held is not deleted again.
	s.Envs["alpha"] = of(kube.Cleaning, "")
	wrong.Going = true
	s.Bindings["alpha"] = wrong
	w.change(s)
	w.writes()
	w.round(writer, now)
	if writes := w.writes(); len(writes) != 0 {
		t.Errorf("%q", writes)
	}
}

// Catches: a line that is written every five seconds for as long as something is wrong.
func TestTheSameFailureIsSaidOnce(t *testing.T) {
	var out strings.Builder
	said := say(&out, nil, []string{"alpha: no", "alpha: no"})
	said = say(&out, said, []string{"alpha: no"})
	said = say(&out, said, nil)
	say(&out, said, []string{"alpha: no"}) // again, after it was right
	if out.String() != "rights: alpha: no\nrights: alpha: no\n" {
		t.Errorf("%q", out.String())
	}
}

// Catches: the account of an invitation, of who is approved, or of who was approved between the list and the lock
// removed; one of who isn't approved that stays; and the accounts listed every few seconds.
func TestTheAccountsOfWhoIsNotApprovedGo(t *testing.T) {
	s := team()
	s.People["eve"] = person{Subject: "5", State: people.Waiting}
	s.People["nina"] = person{Subject: "6", State: people.Blocked}
	s.People["late"] = person{Subject: "7", State: people.Waiting}
	s.Approves = "late"
	s.Accounts = []string{"ana", "person-invited", "person-" + key("2"), "person-" + key("5"), "person-" + key("6"), "person-" + key("7"), "person-" + key("8")}
	writer, w := fake(t, s)
	w.round(writer, now)
	if want := []string{"ana", "person-invited", "person-" + key("2"), "person-" + key("7")}; !slices.Equal(w.state().Accounts, want) {
		t.Errorf("%v", w.state().Accounts)
	}
	listed := func(after time.Duration) bool {
		w.calls()
		w.round(writer, now.Add(after))
		return slices.ContainsFunc(w.calls(), func(c string) bool { return strings.Contains(c, "serviceaccounts") })
	}
	if listed(accountsEvery-time.Second) || !listed(accountsEvery) {
		t.Error("the accounts are listed once a minute")
	}
}

// Catches: accounts removed by a list of people that lost its global admins after the round looked.
func TestNoAccountGoesWhenTheAdminsGoMeanwhile(t *testing.T) {
	s := team()
	s.Accounts = []string{"person-" + key("9")}
	s.Unnames = true
	writer, w := fake(t, s)
	if said := w.round(writer, now); len(w.state().Accounts) != 1 || len(said) != 1 || !strings.Contains(said[0], "ploceus people add <name> --admin") {
		t.Error(w.state().Accounts, said)
	}
}

// Catches: more accounts than one lock takes, of which the rest waits a minute or for ever.
func TestMoreAccountsThanOneLockGoInTheNextRound(t *testing.T) {
	s := team()
	for i := range atOnce + 2 {
		s.Accounts = append(s.Accounts, fmt.Sprintf("person-%020d", i))
	}
	writer, w := fake(t, s)
	w.round(writer, now)
	if got := len(w.state().Accounts); got != 2 {
		t.Errorf("%d left", got)
	}
	w.round(writer, now.Add(every))
	if got := w.state().Accounts; len(got) != 0 {
		t.Error(got)
	}
}
