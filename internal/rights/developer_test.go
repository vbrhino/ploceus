package rights

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// older is an environment as an older version left it: olga's, right otherwise, with the account developer and its binding.
func older(s *cluster, ns string, e env) {
	if s.Envs == nil {
		s.Envs = map[string]env{}
	}
	if s.Old == nil {
		s.Old, s.Devs = map[string]rolebinding{}, map[string]developerAccount{}
	}
	s.Envs[ns], s.Bindings[ns] = e, bound("1", "2", "4")
	s.Old[ns], s.Devs[ns] = rolebinding{UID: "b-" + ns}, developerAccount{UID: "a-" + ns}
}

// deletions are the writes of the account developer and its binding.
func deletions(writes []string) []string {
	return slices.DeleteFunc(writes, func(c string) bool { return !strings.Contains(c, "/"+developer+" ") })
}

// Catches: an account developer that stays where there is a person, also one that a cluster admin closed; the binding
// deleted before the account; either of them touched where there is no person, or in a clean-up or a deletion; and an
// account without the binding, which is somebody's own, removed.
func TestTheRepairRemovesTheDeveloperOfAnOlderVersion(t *testing.T) {
	without := env{Labels: map[string]string{}}
	going := of("", "")
	going.Going = true
	foreign := of("", "")
	foreign.Unmanaged = true
	for name, c := range map[string]struct {
		env  env
		gone bool
	}{
		"with a person":             {of("", ""), true},
		"closed by a cluster admin": {of("true", ""), true},
		"without a person":          {without, false},
		"being cleaned up":          {of(kube.Cleaning, ""), false},
		"settling":                  {of(kube.Settling, ""), false},
		"clean":                     {of(kube.Clean, ""), false},
		"being deleted":             {going, false},
		"not an environment":        {foreign, false},
	} {
		s := team()
		older(&s, "alpha", c.env)
		writer, w := fake(t, s)
		w.round(writer, now)
		writes, state := deletions(w.writes()), w.state()
		if !c.gone {
			if len(writes) != 0 || len(state.Old) != 1 || len(state.Devs) != 1 {
				t.Errorf("%s: %q", name, writes)
			}
			continue
		}
		if len(writes) != 2 || !strings.Contains(writes[0], "/alpha/serviceaccounts/") || !strings.Contains(writes[1], "/alpha/rolebindings/") ||
			len(state.Old) != 0 || len(state.Devs) != 0 {
			t.Errorf("%s: %q, left %v %v", name, writes, state.Old, state.Devs)
		}
	}
	s := team()
	older(&s, "alpha", of("", ""))
	delete(s.Old, "alpha") // somebody's own
	older(&s, "beta", of("", ""))
	delete(s.Devs, "beta") // stopped in between, or removed by hand
	writer, w := fake(t, s)
	w.round(writer, now)
	if state := w.state(); len(state.Devs) != 1 || len(state.Old) != 0 {
		t.Error(state.Devs, state.Old)
	}
}

// Catches: an upgrade that waits for the people, which it doesn't go by, so that the old keys stay good.
func TestDoubtAboutThePeopleKeepsNoDeveloper(t *testing.T) {
	for name, doubt := range map[string]func(*cluster, *Writer){
		"no global admin":          func(s *cluster, _ *Writer) { s.Admins = nil },
		"the people can't be read": func(s *cluster, _ *Writer) { s.Broken = "people" },
		"the settings can't be read": func(_ *cluster, w *Writer) {
			w.Issuer = func() (string, error) { return "", fmt.Errorf("no file") }
		},
	} {
		s := team()
		older(&s, "alpha", of("", ""))
		writer, w := fake(t, s)
		doubt(&s, writer)
		w.change(s)
		said := w.round(writer, now)
		if state := w.state(); len(state.Old) != 0 || len(state.Devs) != 0 || len(said) < 2 {
			t.Errorf("%s: %v %v, said %q", name, state.Old, state.Devs, said)
		}
	}
}

// Catches: a list of those bindings that broke off taken for none, without a word.
func TestAListOfDevelopersThatBreaksOffIsSaid(t *testing.T) {
	s := team()
	older(&s, "alpha", of("", ""))
	s.Broken = "old"
	writer, w := fake(t, s)
	said := w.round(writer, now)
	if len(said) == 0 || !strings.Contains(said[0], "the list broke off") || len(w.state().Devs) != 1 {
		t.Error(said, w.state().Devs)
	}
}

// Catches: the binding removed although the account is still there, so that nothing says what is left to do, and a
// finalizer that isn't named.
func TestAnAccountThatStaysKeepsItsBinding(t *testing.T) {
	for name, c := range map[string]struct {
		break_ func(*cluster)
		says   string
	}{
		"refused": {func(s *cluster) {
			s.Refuses = map[string]string{"delete serviceaccounts alpha": "Error from server (Forbidden): no"}
		}, "alpha: kubectl delete: Error from server (Forbidden): no"},
		"held": {func(s *cluster) {
			s.Devs["alpha"] = developerAccount{UID: "a-alpha", Finalizers: []string{"example.com/hold"}}
		}, "alpha: serviceaccount developer has finalizer example.com/hold, which a cluster admin takes off"},
	} {
		s := team()
		older(&s, "alpha", of("", ""))
		c.break_(&s)
		writer, w := fake(t, s)
		said := w.round(writer, now)
		if state := w.state(); len(state.Old) != 1 || !slices.Contains(said, c.says) {
			t.Errorf("%s: %v, said %q", name, state.Old, said)
		}
	}
	// A held binding goes on being named, and isn't deleted over and over.
	s := team()
	older(&s, "alpha", of("", ""))
	s.Old["alpha"] = rolebinding{UID: "b-alpha", Finalizers: []string{"example.com/hold"}}
	writer, w := fake(t, s)
	w.round(writer, now)
	w.writes()
	said := w.round(writer, now)
	if writes := w.writes(); len(writes) != 0 || !slices.Contains(said, "alpha: rolebinding developer has finalizer example.com/hold, which a cluster admin takes off") {
		t.Errorf("%q %q", writes, said)
	}
}

// Catches: a lock held for every environment at once, and ones that fail taking every write of each round.
func TestDevelopersGoAFewAtATimeAndFailuresLast(t *testing.T) {
	s := team()
	for i := range atOnce {
		older(&s, fmt.Sprintf("env-%02d", i), of("", ""))
	}
	writer, w := fake(t, s)
	w.round(writer, now)
	if writes := deletions(w.writes()); len(writes) != atOnce {
		t.Errorf("first round %d", len(writes))
	}
	// As many that fail as one lock takes, before the one that works.
	s = team()
	s.Refuses = map[string]string{}
	for i := range atOnce {
		ns := fmt.Sprintf("env-%02d", i)
		older(&s, ns, of("", ""))
		s.Refuses["delete serviceaccounts "+ns] = "Error from server (Forbidden): no"
	}
	older(&s, "zulu", of("", ""))
	writer, w = fake(t, s)
	w.round(writer, now)
	w.round(writer, now)
	if _, there := w.state().Devs["zulu"]; there {
		t.Error("those that fail take every write")
	}
}

// Catches: failing ones that take turns at the front, so that one which works is never reached.
func TestEveryDeveloperIsReachedBesideThoseThatFail(t *testing.T) {
	for name, c := range map[string]struct {
		failing int
		says    string
	}{
		"two that time out":              {2, late},
		"more refused than a lock takes": {2 * atOnce, "Error from server (Forbidden): no"},
	} {
		s := team()
		s.Refuses = map[string]string{}
		for i := range c.failing {
			ns := fmt.Sprintf("env-%02d", i)
			older(&s, ns, of("", ""))
			s.Refuses["delete serviceaccounts "+ns] = c.says
		}
		older(&s, "zulu", of("", ""))
		writer, w := fake(t, s)
		for range 4 {
			w.round(writer, now)
		}
		if _, there := w.state().Devs["zulu"]; there {
			t.Errorf("%s: the one that works is never reached", name)
		}
	}
}

// Catches: one that failed once and, by its name, stays behind those that fail every time; and marks that are never dropped.
func TestTheOneThatFailedLongestAgoIsTriedFirst(t *testing.T) {
	s := team()
	s.Refuses = map[string]string{}
	older(&s, "zulu", of("", ""))
	s.Envs["zulu-gain"] = of("", "")
	for i := range atOnce {
		ns := fmt.Sprintf("env-%02d", i)
		older(&s, ns, of("", ""))
		s.Refuses["delete serviceaccounts "+ns] = "Error from server (Forbidden): no"
		s.Envs[ns+"-gain"] = of("", "")
		s.Refuses["create "+ns+"-gain"] = "Error from server (Forbidden): no"
	}
	writer, w := fake(t, s)
	writer.stuck.add("zulu", errors.New("no"))
	writer.failed.add("zulu-gain", errors.New("no"))
	for i := range atOnce {
		ns := fmt.Sprintf("env-%02d", i)
		writer.stuck.add(ns, errors.New("no"))
		writer.failed.add(ns+"-gain", errors.New("no"))
	}
	writer.stuck.add("gone", errors.New("no"))
	writer.failed.add("gone", errors.New("no"))
	w.round(writer, now)
	_, stuck := writer.stuck.of["gone"]
	if _, failed := writer.failed.of["gone"]; stuck || failed {
		t.Error("an environment that is gone is remembered")
	}
	if _, there := w.state().Devs["zulu"]; there {
		t.Error("the account of zulu waits")
	}
	if len(w.who("zulu-gain")) == 0 {
		t.Error("the binding of zulu-gain waits")
	}
}

// Catches: a loss that times out in every round and keeps the repair from ever writing a gain.
func TestALossThatTimesOutHoldsNoGainForGood(t *testing.T) {
	s := team()
	s.Envs["a-gain"], s.Envs["b-loss"] = of("", ""), of("", "")
	s.Bindings["b-loss"] = bound("1", "2", "3", "4")
	s.Refuses = map[string]string{"patch b-loss": late}
	writer, w := fake(t, s)
	w.round(writer, now)
	w.round(writer, now)
	if got := w.who("a-gain"); len(got) == 0 {
		t.Error("the gain is never written")
	}
}

// Catches: a loss that ran out of time once and then waits for ever behind gains that are refused every round.
func TestALossThatTimedOutOnceGetsItsTurn(t *testing.T) {
	s := team()
	s.Envs["b-loss"], s.Bindings["b-loss"] = of("", ""), bound("1", "2", "3", "4")
	s.Refuses = map[string]string{"patch b-loss": late}
	for i := range atOnce {
		ns := fmt.Sprintf("env-%02d", i)
		s.Envs[ns] = of("", "")
		s.Refuses["create "+ns] = "Error from server (Forbidden): no"
	}
	writer, w := fake(t, s)
	w.round(writer, now)
	next := w.state()
	delete(next.Refuses, "patch b-loss")
	w.change(next)
	for range 3 {
		w.round(writer, now)
	}
	if got := w.who("b-loss"); !slices.Equal(got, []string{"bea", "lea", "olga"}) {
		t.Error("the loss waits", got)
	}
}

// Catches: losses that are refused in every round and take all its writes, so that a loss that timed out once, or a gain,
// is never written.
func TestRefusedLossesLeaveWritesForTheOthers(t *testing.T) {
	s := team()
	s.Envs["a-late"], s.Bindings["a-late"] = of("", ""), bound("1", "2", "3", "4")
	s.Envs["a-gain"] = of("", "")
	s.Refuses = map[string]string{"patch a-late": late}
	for i := range atOnce {
		ns := fmt.Sprintf("env-%02d", i)
		s.Envs[ns], s.Bindings[ns] = of("", ""), bound("1", "2", "3", "4")
		s.Refuses["patch "+ns] = "Error from server (Forbidden): no"
	}
	writer, w := fake(t, s)
	w.round(writer, now)
	next := w.state()
	delete(next.Refuses, "patch a-late")
	w.change(next)
	for range 3 {
		w.round(writer, now)
	}
	for _, ns := range []string{"a-late", "a-gain"} {
		if got := w.who(ns); !slices.Equal(got, []string{"bea", "lea", "olga"}) {
			t.Error(ns, "waits", got)
		}
	}
}

// Catches: losses that failed before of which only the first few are ever tried again, or that leave writes of a round unused.
func TestEveryRefusedLossGetsItsTurn(t *testing.T) {
	s := team()
	s.Refuses = map[string]string{}
	for i := range 2 * atOnce {
		ns := fmt.Sprintf("env-%02d", i)
		s.Envs[ns], s.Bindings[ns] = of("", ""), bound("1", "2", "3", "4")
		s.Refuses["patch "+ns] = "Error from server (Forbidden): no"
	}
	writer, w := fake(t, s)
	for range 2 {
		w.round(writer, now)
	}
	w.writes()
	w.round(writer, now)
	if tried := len(w.writes()); tried != atOnce {
		t.Error("with nothing else to write, a round tries", tried)
	}
	next := w.state()
	delete(next.Refuses, "patch env-19")
	w.change(next)
	for range 2 * atOnce / failedAtOnce {
		w.round(writer, now)
	}
	if got := w.who("env-19"); !slices.Equal(got, []string{"bea", "lea", "olga"}) {
		t.Error("the loss waits", got)
	}
}

// Catches: bindings that a finalizer holds, which cost no write, counted as writes, so that a loss waits behind gains.
func TestHeldBindingsTakeNoWriteFromALoss(t *testing.T) {
	s := team()
	for i := range failedAtOnce {
		ns := fmt.Sprintf("a-held-%d", i)
		b := bound("1", "2", "4")
		b.Going, b.Finalizers = true, []string{"example.com/hold"}
		s.Envs[ns], s.Bindings[ns] = of("", ""), b
	}
	s.Envs["b-loss"], s.Bindings["b-loss"] = of("", ""), bound("1", "2", "3", "4")
	s.Refuses = map[string]string{"patch b-loss": "Error from server (Forbidden): no"}
	writer, w := fake(t, s)
	w.round(writer, now)
	next := w.state()
	next.Refuses = nil
	for i := range atOnce {
		next.Envs[fmt.Sprintf("env-%02d", i)] = of("", "")
	}
	w.change(next)
	w.round(writer, now)
	if got := w.who("b-loss"); !slices.Equal(got, []string{"bea", "lea", "olga"}) {
		t.Error("the loss waits", got)
	}
}

// Catches: a handler that fails or waits for a list which only the repair needs.
func TestAHandlerLeavesTheDeveloperToTheRepair(t *testing.T) {
	s := team()
	older(&s, "alpha", of("", ""))
	writer, w := fake(t, s)
	if _, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"alpha"}}); err != nil {
		t.Fatal(err)
	}
	if calls := w.calls(); slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, developer) }) {
		t.Error(calls)
	}
}

const late = "Unable to connect to the server: context deadline exceeded (Client.Timeout exceeded while awaiting headers)"

// Catches: a pass of the loop that waits out every call while it holds the lock of the people.
func TestAPassStopsAtTheFirstCallThatTimesOut(t *testing.T) {
	s := many(3)
	s.Refuses = map[string]string{"create env-00": late, "create env-01": late, "create env-02": late}
	writer, w := fake(t, s)
	w.round(writer, now)
	if writes := w.writes(); len(writes) != 1 {
		t.Errorf("bindings: %q", writes)
	}
	s = team()
	s.Refuses = map[string]string{}
	for _, ns := range []string{"alpha", "beta"} {
		older(&s, ns, of("", ""))
		s.Refuses["delete serviceaccounts "+ns] = late
	}
	writer, w = fake(t, s)
	w.round(writer, now)
	if writes := w.writes(); len(writes) != 1 {
		t.Errorf("developers: %q", writes)
	}
}

// Catches: one environment that times out in every round, after which nothing else is ever repaired.
func TestATimeoutHoldsUpOnlyItsOwnPass(t *testing.T) {
	s := team()
	older(&s, "alpha", of("", ""))
	s.Envs["beta"], s.Bindings["beta"] = of("", ""), bound("1", "2", "3", "4")
	s.Accounts = []string{"person-" + key("9")}
	s.Refuses = map[string]string{"delete serviceaccounts alpha": late, "patch beta": late}
	writer, w := fake(t, s)
	w.round(writer, now)
	if got := w.state().Accounts; len(got) != 0 {
		t.Error("the accounts wait", got)
	}
	s.Refuses = map[string]string{"delete serviceaccounts alpha": late}
	writer, w = fake(t, s)
	w.round(writer, now)
	if got := w.who("beta"); !slices.Equal(got, []string{"bea", "lea", "olga"}) {
		t.Error("the bindings wait", got)
	}
}

// Catches: a handler that stops at a timeout and doesn't name what is left, and a pass of the loop that tries every
// account after one that timed out.
func TestOnlyTheLoopStopsAtATimeout(t *testing.T) {
	s := many(2)
	s.Refuses = map[string]string{"create env-00": late, "create env-01": late}
	writer, _ := fake(t, s)
	if left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"env-00", "env-01"}}); err != nil || len(left) != 2 {
		t.Error(left, err)
	}
	s = team()
	first, second := "person-"+key("8"), "person-"+key("9")
	s.Accounts = []string{first, second}
	s.Refuses = map[string]string{"delete " + first: late, "delete " + second: late}
	writer, w := fake(t, s)
	w.round(writer, now)
	if writes := w.writes(); slices.ContainsFunc(writes, func(c string) bool { return strings.HasSuffix(c, second) }) {
		t.Errorf("%q", writes)
	}
}

// Catches: a handler that holds the lock of the people for a limit at each environment, and one that leaves out whom an
// environment that it didn't try still lets change it.
func TestAHandlerWritesNothingMoreAfterATimeout(t *testing.T) {
	s := team()
	s.Refuses = map[string]string{}
	all := []string{"a", "b", "c"}
	for _, ns := range all {
		s.Envs[ns], s.Bindings[ns] = of("", ""), bound("1", "2", "3", "4")
		s.Refuses["patch "+ns] = late
	}
	writer, w := fake(t, s)
	left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: all})
	if writes := w.writes(); err != nil || len(writes) != 1 || len(left) != 3 {
		t.Fatal(err, writes, left)
	}
	for _, l := range left {
		if len(l.Stale) == 0 {
			t.Error(l.Namespace.Metadata.Name, l.Err)
		}
	}
}

// Catches: a loss that failed before and holds up new losses, or waits behind every gain.
func TestAFailedLossComesAfterNewLossesAndBeforeGains(t *testing.T) {
	s := team()
	for _, ns := range []string{"b-failed", "c-new"} {
		s.Envs[ns], s.Bindings[ns] = of("", ""), bound("1", "2", "3", "4")
	}
	s.Envs["a-gain"] = of("", "")
	s.Refuses = map[string]string{"patch b-failed": "Error from server (Forbidden): no"}
	writer, w := fake(t, s)
	writer.failed.add("b-failed", errors.New("no"))
	w.round(writer, now)
	var order []string
	for _, call := range w.writes() {
		order = append(order, strings.Fields(call)[1])
	}
	if !slices.Equal(order, []string{"c-new", "b-failed", "a-gain"}) {
		t.Error(order)
	}
}

// Catches: a binding that a finalizer keeps after its deletion was asked for, told as removed.
func TestARemovalThatAFinalizerKeepsIsNotDone(t *testing.T) {
	s := team()
	s.Envs["alpha"] = of(kube.Cleaning, "")
	b := bound("2")
	b.Finalizers = []string{"example.com/hold"}
	s.Bindings["alpha"] = b
	writer, _ := fake(t, s)
	left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"alpha"}})
	if err != nil || len(left) != 1 || left[0].Finalizer != "example.com/hold" || !slices.Equal(left[0].Stale, []string{key("2")}) {
		t.Error(left, err)
	}
}

// Catches: a binding that can't be read on the second look taken for none, and made over what is there; and one that is
// gone already counted as a deletion that failed.
func TestTheSecondLookAndTheDeletionThatIsDone(t *testing.T) {
	s := team()
	s.Envs["alpha"] = of("", "")
	s.Bindings["alpha"] = bound("1", "2", "3", "4")
	s.Refuses = map[string]string{"patch alpha": "Error from server (Conflict): the object has been modified", "get alpha": "Error from server (InternalError): no"}
	writer, w := fake(t, s)
	left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"alpha"}})
	if writes := w.writes(); err != nil || len(left) != 1 || len(writes) != 1 {
		t.Error(left, err, writes)
	}
	s.Envs["alpha"] = of(kube.Cleaning, "")
	s.Refuses = map[string]string{"delete alpha": "Error from server (NotFound): gone"}
	writer, _ = fake(t, s)
	if left, err := writer.Write(kube.Cluster{}, people.Itself, Touched{Namespaces: []string{"alpha"}}); err != nil || len(left) != 0 {
		t.Error(left, err)
	}
}

// Catches: a loop that repairs once and ends.
func TestTheLoopGoesOnAfterARound(t *testing.T) {
	s := team()
	s.Envs["alpha"] = of("", "")
	writer, w := fake(t, s)
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv(kube.PodKubeconfig, "")
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { Tend(ctx, io.Discard, writer); close(ended) }()
	defer func() { cancel(); <-ended }()
	bindings := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(3 * every); len(w.state().Bindings) != n; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d bindings, want %d", len(w.state().Bindings), n)
			}
		}
	}
	bindings(1)
	next := w.state()
	next.Envs["beta"] = of("", "")
	w.change(next)
	bindings(2)
}
