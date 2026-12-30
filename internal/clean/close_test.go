package clean

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

const provider = "https://provider"

var bob, ann = people.Key(provider, "1"), people.Key(provider, "2")

// ring is an audit log: by the key of Begin, the entry as it stands.
type ring struct{ entries []audit.Entry }

func (r *ring) Begin(e audit.Entry) (string, error) {
	r.entries = append(r.entries, e)
	return string(rune('0' + len(r.entries) - 1)), nil
}

func (r *ring) End(key string, e audit.Entry) { r.entries[key[0]-'0'] = e }

// folk are the people, where bob is in this state and ann is admin of blue; inBlue: bob is a member of it.
func folk(state string, inBlue bool) []thing {
	person := func(key, subject, state string) thing {
		t := object("v1", "ConfigMap", "person-"+key)
		t.Metadata.Labels = map[string]string{"ploceus.dev/people": "person"}
		t.Data = map[string]any{"issuer": provider, "subject": subject, "login": subject, "state": state}
		return t
	}
	admins, blue := object("v1", "ConfigMap", "admins"), object("v1", "ConfigMap", "team-blue")
	admins.Metadata.Labels, blue.Metadata.Labels = map[string]string{"ploceus.dev/people": "admins"}, map[string]string{"ploceus.dev/people": "team"}
	blue.Data = map[string]any{ann: `{"role":"admin"}`}
	if inBlue {
		blue.Data[bob] = `{"role":"member"}`
	}
	return []thing{admins, blue, person(bob, "1", state), person(ann, "2", people.Approved)}
}

// bobs is lived, open, of bob in blue, with the people as given.
func bobs(who []thing) fake {
	s := lived()
	delete(s.Namespace.Metadata.Labels, kube.ClosedLabel)
	s.Namespace.Metadata.Annotations = map[string]string{}
	s.Namespace.Metadata.Labels[kube.PersonLabel], s.Namespace.Metadata.Labels[kube.TeamLabel] = bob, "blue"
	s.People = who
	return s
}

func closerOf(k kube.Cluster) (*Closer, *ring) {
	log := &ring{}
	return &Closer{People: &people.Cache{K: k}, Log: log, Issuer: func() (string, error) { return provider, nil }}, log
}

func patches(s fake) (n int) {
	for _, call := range s.Calls {
		if strings.HasPrefix(call, "patch namespace ") {
			n++
		}
	}
	return n
}

// Catches: what a block or a leave didn't close, such as when the server stopped right after it, left running; no entry
// in the log, one that doesn't say by whom or why, or one with every round.
func TestTheLoopClosesWhatTheBlockMissed(t *testing.T) {
	for why, who := range map[string][]thing{"its owner is blocked": folk(people.Blocked, true), "its owner is out of team blue": folk(people.Approved, false)} {
		k, state, _ := cluster(t, bobs(who))
		closer, log := closerOf(k)
		if err := round(k, closer); err != nil {
			t.Fatal(why, err)
		}
		if err := round(k, closer); err != nil {
			t.Fatal(why, err)
		}
		got := state()
		want := audit.Entry{Who: "ploceus", Checked: true, Action: "clean", Env: "alpha", Team: "blue", Detail: why, Outcome: "done"}
		if labels(got)[kube.ClosedLabel] == "" || got.Namespace.Metadata.Annotations[kube.CleanByNote] != kube.ByItself || !slices.Equal(log.entries, []audit.Entry{want}) {
			t.Errorf("%s: %v %v %+v", why, labels(got), got.Namespace.Metadata.Annotations, log.entries)
		}
	}
}

// Catches: a clean-up started on what was kept of the people, although they are a member again by now.
func TestTheFreshReadDecides(t *testing.T) {
	k, state, _ := cluster(t, bobs(folk(people.Approved, true)))
	closer, log := closerOf(k)
	stale, _ := closerOf(k)
	kept, err := stale.People.Read()
	if err != nil {
		t.Fatal(err)
	}
	closer.People = &people.Cache{K: k, Load: func() (people.Directory, error) {
		blocked := kept
		p := blocked.People[bob]
		p.State = people.Blocked
		blocked.People = map[string]people.Person{bob: p}
		return blocked, nil
	}}
	if err := round(k, closer); err != nil {
		t.Fatal(err)
	}
	if got := state(); patches(got) != 0 || len(log.entries) != 0 || !slices.ContainsFunc(got.Calls, func(c string) bool { return strings.HasPrefix(c, "get -o json namespace alpha") }) {
		t.Errorf("%v %+v", got.Calls, log.entries)
	}
}

// Catches: a start that keeps failing filling the log, one entry each round, and an entry that stays "failed" once it went.
func TestAClosingThatFailsIsOneEntry(t *testing.T) {
	s := bobs(folk(people.Blocked, true))
	s.Broken = "patch namespace"
	k, state, change := cluster(t, s)
	closer, log := closerOf(k)
	for range 3 {
		if err := round(k, closer); err == nil {
			t.Fatal("no error")
		}
	}
	if len(log.entries) != 1 || log.entries[0].Outcome != "failed" {
		t.Errorf("%+v", log.entries)
	}
	change(func(s *fake) { s.Broken = "" })
	if err := round(k, closer); err != nil || len(log.entries) != 1 || log.entries[0].Outcome != "done" || labels(state())[kube.ClosedLabel] == "" {
		t.Errorf("%v %+v", err, log.entries)
	}
}

// Catches: people that can't be read, or are all gone, taken for owners who left; or clean-ups that stop meanwhile.
func TestPeopleThatCantBeReadCloseNothing(t *testing.T) {
	open := bobs(nil).Namespace
	open.Metadata.Name = "beta"
	for name, broken := range map[string]string{"an empty list": "", "no list": "get -o json configmaps -l ploceus.dev/people"} {
		s := lived()
		s.Also, s.Broken = []thing{open}, broken
		k, state, _ := cluster(t, s)
		closer, log := closerOf(k)
		err := round(k, closer)
		got := state()
		if (err == nil) != (broken == "") || len(log.entries) != 0 || slices.ContainsFunc(got.Calls, func(c string) bool { return strings.HasPrefix(c, "patch namespace beta") }) {
			t.Errorf("%s: %v %v", name, err, got.Calls)
		}
		if got.Namespace.Metadata.Annotations[kube.DefaultNote] == "" {
			t.Errorf("%s: the clean-up of alpha didn't go on: %v", name, got.Calls)
		}
	}
}

// Catches: an environment that a team admin took over and opened closed again, for who owned it before.
func TestAnEnvironmentThatWasTakenOverStaysOpen(t *testing.T) {
	s := bobs(folk(people.Blocked, true))
	s.Namespace.Metadata.Labels[kube.ClosedLabel] = kube.Clean
	s.Namespace.Metadata.Annotations[kube.CleanByNote] = kube.ByItself
	k, state, _ := cluster(t, s)
	closer, log := closerOf(k)
	if err := Open(k, namespace(state()), &Holder{Person: ann, Owner: "ann"}, false); err != nil {
		t.Fatal(err)
	}
	if err := round(k, closer); err != nil {
		t.Fatal(err)
	}
	if got := labels(state()); got[kube.ClosedLabel] != "" || got[kube.PersonLabel] != ann || len(log.entries) != 0 {
		t.Errorf("%v %+v", got, log.entries)
	}
}

// Catches: something cleaned up of which the log knows nothing, as it couldn't be written.
func TestNothingIsClosedWithoutALog(t *testing.T) {
	k, state, _ := cluster(t, bobs(folk(people.Blocked, true)))
	closer, _ := closerOf(k)
	closer.Log = &full{}
	if err := round(k, closer); err == nil || patches(state()) != 0 {
		t.Errorf("%v %v", err, state().Calls)
	}
}

// full is a log that can't be written.
type full struct{ ring }

func (*full) Begin(audit.Entry) (string, error) { return "", errors.New("the log is full") }

// Catches: the people read every round, also where there is nothing that could be closed.
func TestNothingIsAskedWhereNothingCanClose(t *testing.T) {
	k, state, _ := cluster(t, lived())
	closer, _ := closerOf(k)
	if err := round(k, closer); err != nil {
		t.Fatal(err)
	}
	if calls := state().Calls; slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "ploceus.dev/people") }) {
		t.Error(calls)
	}
}

// Catches: a closing weeks later that writes over the entry of one that failed, as the environment no longer had to
// close in between.
func TestALaterClosingLeavesTheEarlierEntry(t *testing.T) {
	s := bobs(folk(people.Blocked, true))
	s.Broken = "patch namespace"
	k, _, change := cluster(t, s)
	closer, log := closerOf(k)
	if err := round(k, closer); err == nil {
		t.Fatal("no error")
	}
	first := log.entries[0]
	for _, state := range []string{people.Approved, people.Blocked} {
		change(func(s *fake) { s.People = folk(state, true) })
		closer.People = &people.Cache{K: k} // or what is kept answers for two seconds
		if err := round(k, closer); (err == nil) != (state == people.Approved) {
			t.Fatal(state, err)
		}
	}
	if len(log.entries) != 2 || log.entries[0] != first {
		t.Errorf("%+v", log.entries)
	}
}

// Catches: an environment that is gone remembered for ever; or a later one of its name that goes on in its entry.
func TestAnEnvironmentThatIsGoneIsForgotten(t *testing.T) {
	s := bobs(folk(people.Blocked, true))
	s.Broken = "patch namespace"
	k, _, change := cluster(t, s)
	closer, log := closerOf(k)
	remembered := func() (n int) {
		closer.begun.Range(func(any, any) bool { n++; return true })
		return n
	}
	fails := func() {
		t.Helper()
		if err := round(k, closer); err == nil {
			t.Fatal("no error")
		}
	}
	fails()
	change(func(s *fake) { s.Namespace.Metadata.UID = "another" })
	fails()
	if len(log.entries) != 2 {
		t.Errorf("another of its name: %+v", log.entries)
	}
	change(func(s *fake) { s.Namespace = thing{} })
	if err := round(k, closer); err != nil || remembered() != 0 || len(log.entries) != 2 {
		t.Errorf("gone: %v, %d remembered, %+v", err, remembered(), log.entries)
	}
}
