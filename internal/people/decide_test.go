package people

import (
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// byAlice is a decision of the admin of standing.
func byAlice(action, key, login string) Decision {
	return Decision{Action: action, Key: key, Login: login, By: Key(GitHub, "1001"), Issuer: GitHub}
}

// aged is standing, where bob's request or refusal is that old, with a session.
func aged(state string, age time.Duration) cluster {
	c := standing(state)
	data := c.Objects["person-"+Key(GitHub, "2")].Data
	stamp := now.Add(-age).Format(time.RFC3339)
	switch state {
	case Waiting:
		data["asked"] = stamp
	case Refused:
		data["decided"], data["by"] = stamp, Key(GitHub, "1001")
	}
	data["sessions"] = `[{"hash":"h","until":"2031-01-01T00:00:00Z"}]`
	return c
}

// Catches: a blocked person who asks again or is let in by approving, a refused one who never can, a request or refusal
// that lasts for ever or a block that doesn't, sessions that survive a decision, and a second admin who isn't told.
func TestTransitions(t *testing.T) {
	const day = 24 * time.Hour
	const expired = "this request has expired; they can sign in again"
	bob := Key(GitHub, "2")
	// Catches: "doesn't wait", which says neither who blocked nor what helps.
	const lockedOut = "n2 was blocked by somebody on 2000-01-02T03:04:05Z; Unblock is the way to let them in again"
	mistyped := `n2 has the state "Blocked" in configmap person-` + bob + ` of ploceus-people, which means nothing; correct it first`
	for name, c := range map[string]struct {
		state string
		age   time.Duration
		// What each action makes: the new state, or why not. For "sign in": the state after it, or the error.
		approve, refuse, block, unblock, signIn string
	}{
		"waiting":          {Waiting, 13 * day, Approved, Refused, Blocked, `n2 isn't blocked: the state is "waiting"`, Waiting},
		"waiting too long": {Waiting, 15 * day, expired, expired, expired, expired, "asks"},
		"refused":          {Refused, 13 * day, Approved, "n2 was refused by n1001 on 2030-04-23T07:00:00Z", Blocked, `n2 isn't blocked: the state is "refused"`, "no"},
		"refused long ago": {Refused, 15 * day, expired, expired, expired, expired, "asks"},
		"approved": {Approved, 15 * day, "n2 was approved by somebody on 2000-01-02T03:04:05Z",
			"n2 was approved by somebody on 2000-01-02T03:04:05Z", Blocked, `n2 isn't blocked: the state is "approved"`, Approved},
		"blocked": {Blocked, 400 * day, lockedOut, lockedOut, "n2 was blocked by somebody on 2000-01-02T03:04:05Z", Approved, "no"},
		"a typo":  {"Blocked", 0, mistyped, mistyped, mistyped, `n2 isn't blocked: the state is "Blocked"`, "no"},
	} {
		for action, want := range map[string]string{Approve: c.approve, Refuse: c.refuse, Block: c.block, Unblock: c.unblock} {
			k, state, _ := fake(t, aged(c.state, c.age))
			err := Decide(t.Context(), k, byAlice(action, bob, "n2"), now)
			got := state().Objects["person-"+bob].Data
			if want != Approved && want != Refused && want != Blocked {
				var denied Denial
				if !errors.As(err, &denied) || err.Error() != want || state().Writes != 0 {
					t.Errorf("%s, %s: %v, %d writes", name, action, err, state().Writes)
				}
				continue
			}
			// Only who waited for the approval keeps their sessions: the page they wait on goes on.
			_, kept := got["sessions"]
			if err != nil || got["state"] != want || got["by"] != Key(GitHub, "1001") || got["decided"] != "2030-05-06T07:00:00Z" ||
				kept != (action == Approve && c.state == Waiting) {
				t.Errorf("%s, %s: %v %v", name, action, err, got)
			}
		}
		k, state, _ := fake(t, aged(c.state, c.age))
		_, err := NewSession(t.Context(), k, GitHub, "2", "n2", false, now)
		switch c.signIn {
		case "asks":
			if !errors.Is(err, ErrRequest) || state().Writes != 0 {
				t.Errorf("%s: a request that nobody logged: %v, %d writes", name, err, state().Writes)
			}
		case "no":
			var denied NotApproved
			if !errors.As(err, &denied) || denied.State != c.state || state().Writes != 0 {
				t.Errorf("%s: %v, %d writes", name, err, state().Writes)
			}
		default:
			if err != nil || state().Objects["person-"+bob].Data["state"] != c.signIn {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

// Catches: somebody who was no admin any more when their decision was made, or who is one of another provider.
func TestOnlyAnAdminDecides(t *testing.T) {
	bob := Key(GitHub, "2")
	for name, c := range map[string]struct {
		Decision
		said string
	}{
		"no admin":         {Decision{Action: Block, Key: Key(GitHub, "1001"), Login: "n1001", By: bob, Issuer: GitHub}, OnlyAdmins},
		"another provider": {Decision{Action: Approve, Key: bob, Login: "n2", By: Key(GitHub, "1001"), Issuer: other}, OnlyAdminsOrTeam},
	} {
		k, state, _ := fake(t, standing(Waiting))
		if err := Decide(t.Context(), k, c.Decision, now); err == nil || err.Error() != c.said || state().Writes != 0 {
			t.Errorf("%s: %v, %d writes", name, err, state().Writes)
		}
	}
}

// admins2 is a cluster where 1001 and 2 are global admins, bob in that state.
func admins2(state string) cluster {
	c := standing(state)
	c.Objects[kindAdmins] = admins("1001", "2")
	return c
}

// Catches: nobody left who can approve: the last admin blocked, also when another one is blocked already, is one of
// another provider, or two block each other at once; a block that leaves the right of admin for an unblock to bring back.
func TestOneAdminRemains(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	const only = "you are the only global admin; a cluster admin names another one with: ploceus people add <name> --admin"
	foreign := standing(Approved)
	name, o := person(other, "7", Approved)
	foreign.Objects[name] = o
	foreign.Objects[kindAdmins] = admins("1001")
	foreign.Objects[kindAdmins].Data[Key(other, "7")] = "{}"
	for what, c := range map[string]cluster{"the last one": standing(Approved), "another one is blocked": admins2(Blocked), "one of another provider": foreign} {
		k, state, _ := fake(t, c)
		if err := Decide(t.Context(), k, byAlice(Block, alice, "n1001"), now); err == nil || err.Error() != only || state().Writes != 0 {
			t.Errorf("%s: %v, %d writes", what, err, state().Writes)
		}
	}

	k, state, _ := fake(t, admins2(Approved))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []Decision{byAlice(Block, bob, "n2"), {Action: Block, Key: alice, Login: "n1001", By: bob, Issuer: GitHub}} {
		wg.Go(func() { errs[i] = Decide(t.Context(), k, c, now) })
	}
	wg.Wait()
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Admins) != 1 || (errs[0] == nil) == (errs[1] == nil) || !strings.Contains(errors.Join(errs...).Error(), OnlyAdmins) {
		t.Errorf("%v %v, admins %v", errs, state().Writes, d.Admins)
	}

	k, state, calls := fake(t, admins2(Approved))
	if err := Decide(t.Context(), k, byAlice(Block, bob, "n2"), now); err != nil {
		t.Fatal(err)
	}
	if made := calls(); strings.Index(made, "patch configmap admins ") > strings.Index(made, "patch configmap person-"+bob) || !strings.Contains(made, `"`+bob+`":null`) {
		t.Errorf("admins first: %s", made)
	}
	if err := Decide(t.Context(), k, byAlice(Unblock, bob, "n2"), now); err != nil {
		t.Fatal(err)
	}
	if _, named := state().Objects[kindAdmins].Data[bob]; named || state().Objects["person-"+bob].Data["state"] != Approved {
		t.Error("an unblock brings the right back", state().Objects[kindAdmins].Data)
	}
}

// Catches: an entry that was left behind for somebody blocked, which makes them an admin again with the unblock.
func TestABlockRemovesAnyEntry(t *testing.T) {
	bob := Key(GitHub, "2")
	k, state, _ := fake(t, admins2(Waiting))
	if err := Decide(t.Context(), k, byAlice(Block, bob, "n2"), now); err != nil {
		t.Fatal(err)
	}
	if _, named := state().Objects[kindAdmins].Data[bob]; named {
		t.Error("still named")
	}
	k, state, _ = fake(t, admins2(Blocked)) // blocked with kubectl
	err := Decide(t.Context(), k, byAlice(Unblock, bob, "n2"), now)
	if err == nil || !strings.Contains(err.Error(), "so unblocking would make them one") || state().Writes != 0 {
		t.Error(err)
	}
}

// Catches: who blocks themselves and is stopped between the two writes: no admin any more, so nobody who can finish it.
func TestNobodyBlocksThemselves(t *testing.T) {
	k, state, _ := fake(t, admins2(Approved))
	err := Decide(t.Context(), k, byAlice(Block, Key(GitHub, "1001"), "n1001"), now)
	if err == nil || err.Error() != "you can't block yourself; ask another admin" || state().Writes != 0 {
		t.Error(err, state().Writes)
	}
}

// Catches: a patch of admins without the version that was read, so that who was taken out meanwhile still blocks, and
// nobody is left.
func TestABlockReadsAdminsAgain(t *testing.T) {
	bob := Key(GitHub, "2")
	c := admins2(Approved)
	without := admins("2")
	without.Version = 2
	c.Meanwhile = map[int]map[string]stored{1: {kindAdmins: without}}
	k, state, _ := fake(t, c)
	err := Decide(t.Context(), k, byAlice(Block, bob, "n2"), now)
	if err == nil || err.Error() != OnlyAdmins || state().Objects["person-"+bob].Data["state"] != Approved || len(state().Objects[kindAdmins].Data) != 1 {
		t.Error(err, state().Objects["person-"+bob].Data, state().Objects[kindAdmins].Data)
	}
}

// Catches: state first and the sessions a moment later, or never, so that an old session works after an unblock.
func TestABlockEndsAllSessions(t *testing.T) {
	bob := Key(GitHub, "2")
	k, state, calls := fake(t, standing(Approved))
	for range 2 {
		if _, err := NewSession(t.Context(), k, GitHub, "2", "n2", false, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := Decide(t.Context(), k, byAlice(Block, bob, "n2"), now); err != nil {
		t.Fatal(err)
	}
	patch := calls()[strings.LastIndex(calls(), "patch configmap"):]
	if !strings.Contains(patch, `"state":"blocked"`) || !strings.Contains(patch, `"sessions":null`) || len(sessionsOf(t, state(), "2")) != 0 {
		t.Error(patch)
	}
}

// Catches: a session of a request that is over, a list full of dead requests, one that a broken object fills for ever,
// a refusal that a broken date lifts, and an expired one who is made anew in place of written again.
func TestExpiredIsGone(t *testing.T) {
	bob := Key(GitHub, "2")
	long := aged(Waiting, 15*24*time.Hour)
	long.Objects["person-"+bob].Data["sessions"] = `[{"hash":"` + hashOf(bob+".t") + `","until":"2031-01-01T00:00:00Z"}]`
	long.Objects["person-"+bob].Data["by"] = "somebody"
	k, state, _ := fake(t, long)
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Who(GitHub, bob+".t", now); ok || len(d.Waiting(GitHub, now)) != 0 {
		t.Error("an expired request counts")
	}
	if _, ok := d.Who(GitHub, bob+".t", now.Add(-2*24*time.Hour)); !ok {
		t.Error("gone before its time")
	}
	if err := Decide(t.Context(), k, byAlice(Approve, bob, "another name"), now); err == nil || !strings.HasPrefix(err.Error(), "this request has expired") {
		t.Error(err)
	}
	token, err := NewSession(t.Context(), k, GitHub, "2", "n2", true, now)
	if err != nil {
		t.Fatal(err)
	}
	o := state().Objects["person-"+bob]
	if o.Version != 2 || o.Data["state"] != Waiting || o.Data["asked"] != "2030-05-06T07:00:00Z" || o.Data["by"] != "" || o.Data["decided"] != "" {
		t.Errorf("%+v", o)
	}
	if got := sessionsOf(t, state(), "2"); len(got) != 1 || got[0].Hash != hashOf(token) {
		t.Error("an old session stays", got)
	}

	full := crowd(openRequests)
	for i := range 2 {
		data := full.Objects["person-"+Key(GitHub, strconv.Itoa(100+i))].Data
		data["asked"] = []string{"yesterday", now.Add(-openFor).Format(time.RFC3339)}[i]
	}
	k, _, _ = fake(t, full)
	for i := range 3 {
		_, err := NewSession(t.Context(), k, GitHub, strconv.Itoa(900+i), "eve", true, now)
		if (i < 2) != (err == nil) || i == 2 && !errors.Is(err, ErrFull) {
			t.Error(i, err)
		}
	}

	refused := standing(Refused)
	refused.Objects["person-"+bob].Data["decided"] = "long ago"
	k, _, _ = fake(t, refused)
	if _, err := NewSession(t.Context(), k, GitHub, "2", "n2", true, now); !errors.Is(err, ErrNotApproved) {
		t.Error("a broken date lifts a refusal", err)
	}
}

// Catches: the limit and the list of one provider filled by those of another, and a list in an order of chance.
func TestEachProviderHasItsOwnList(t *testing.T) {
	c := crowd(openRequests - 1)
	for i := range openRequests {
		name, p := person(other, strconv.Itoa(500+i), Waiting)
		c.Objects[name] = p
	}
	c.Objects["person-"+Key(GitHub, "103")].Data["asked"] = now.Add(-48 * time.Hour).Format(time.RFC3339)
	k, _, _ := fake(t, c)
	if _, err := NewSession(t.Context(), k, GitHub, "900", "eve", true, now); err != nil {
		t.Fatal(err)
	}
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	list := d.Waiting(GitHub, now)
	if len(list) != openRequests || list[0].Subject != "103" || list[len(list)-1].Subject != "900" ||
		slices.ContainsFunc(list, func(p Person) bool { return p.Issuer != GitHub }) {
		t.Errorf("%d, first %s, last %s", len(list), list[0].Subject, list[len(list)-1].Subject)
	}
}

// expiredToo is standing with that many requests that are over, and one refusal and one block that are as old.
func expiredToo(n int) cluster {
	c := standing(Approved)
	long := now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	for i := range n {
		name, p := person(GitHub, strconv.Itoa(100+i), Waiting)
		p.Data["asked"] = long
		c.Objects[name] = p
	}
	name, p := person(GitHub, "7", Blocked)
	c.Objects[name] = p
	return c
}

// Catches: objects that pile up, a request that removes all of them at once, a block that goes with them, and a sign-in of
// who is approved that removes anything.
func TestWhatIsExpiredIsRemovedByWhoAsks(t *testing.T) {
	k, state, _ := fake(t, expiredToo(25))
	if _, err := NewSession(t.Context(), k, GitHub, "1001", "n1001", false, now); err != nil || len(state().Objects) != 29 {
		t.Fatal(err, len(state().Objects))
	}
	if _, err := NewSession(t.Context(), k, GitHub, "900", "eve", true, now); err != nil {
		t.Fatal(err)
	}
	// 29 before, one asks, 20 go.
	if got := state().Objects; len(got) != 10 || got["person-"+Key(GitHub, "7")].Data["state"] != Blocked {
		t.Error(len(got))
	}
}

// Catches: somebody who is approved, or asks again, in the second in which their old object is removed, and disappears;
// a removal that fails and takes the sign-in with it, or says nothing of it; and a complaint about one that was not
// needed.
func TestTheObjectThatIsRemovedIsTheOneThatWasRead(t *testing.T) {
	gone := "person-" + Key(GitHub, "100")
	name, approved := person(GitHub, "100", Approved)
	approved.Version = 2
	for what, c := range map[string]cluster{
		"changed": {Meanwhile: map[int]map[string]stored{2: {name: approved}}},
		"refused": {Fail: map[int]string{2: "Error from server (Forbidden): no"}},
	} {
		in := expiredToo(1)
		in.Meanwhile, in.Fail = c.Meanwhile, c.Fail
		k, state, _ := fake(t, in)
		var token string
		var err error
		said := stderr(t, func() { token, err = NewSession(t.Context(), k, GitHub, "900", "eve", true, now) })
		if strings.Contains(said, "an expired request isn't removed") != (what == "refused") {
			t.Errorf("%s: said %q", what, said)
		}
		if _, there := state().Objects[gone]; err != nil || token == "" || !there || state().Writes != 2 {
			t.Errorf("%s: %v, there %v, %d writes", what, err, there, state().Writes)
		}
	}
}

// Catches: a block that waits while expired requests are removed, one call after another.
func TestTheLockIsFreeWhileExpiredRequestsGo(t *testing.T) {
	c := expiredToo(2)
	c.Hold = "delete"
	k, state, _ := fake(t, c)
	done := make(chan error, 1)
	go func() {
		_, err := NewSession(t.Context(), k, GitHub, "900", "eve", true, now)
		done <- err
	}()
	held := held(t)
	other := make(chan error, 1)
	go func() { other <- Change(t.Context(), k, For(""), func(Directory) ([]Write, error) { return nil, nil }) }()
	select {
	case err := <-other:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the lock is held while an expired request is removed")
	}
	held()
	if err := <-done; err != nil || len(state().Objects) != 5 {
		t.Error(err, len(state().Objects))
	}
}

// stderr is what is printed there while run runs.
func stderr(t *testing.T, run func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = write
	defer func() { os.Stderr = was }()
	run()
	write.Close()
	said, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	return string(said)
}
