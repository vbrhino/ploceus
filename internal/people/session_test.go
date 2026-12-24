package people

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2030, 5, 6, 7, 0, 0, 0, time.UTC)

// standing is a cluster where alice, number 1001, is an approved admin of GitHub, and bob, number 2, is in that state.
func standing(state string) cluster {
	all := objects([2]string{"1001", Approved}, [2]string{"2", state})
	all[kindAdmins] = admins("1001")
	return cluster{Objects: all}
}

func sessionsOf(t *testing.T, c cluster, subject string) (all []Session) {
	t.Helper()
	if raw := c.Objects["person-"+Key(GitHub, subject)].Data["sessions"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &all); err != nil {
			t.Fatal(raw, err)
		}
	}
	return all
}

// Catches: a session that somebody else can make from what they see: the key of a person, or what the object holds.
func TestABadTokenIsNobody(t *testing.T) {
	k, state, _ := fake(t, standing(Approved))
	token, err := NewSession(k, GitHub, "1001", "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	key := Key(GitHub, "1001")
	if p, ok := d.Who(GitHub, token, now); !ok || p.Key != key {
		t.Fatal("the own session", p, ok)
	}
	hash := sessionsOf(t, state(), "1001")[0].Hash
	for _, bad := range []string{"", key, key + ".", Key(GitHub, "2") + token[len(key):], token + "x", hash, key + "." + hash, "." + token} {
		if _, ok := d.Who(GitHub, bad, now); ok {
			t.Error("accepted", bad)
		}
	}
	if _, ok := d.Who("http://stand-in.test", token, now); ok {
		t.Error("a session of GitHub counts at another provider")
	}
	if _, ok := d.Who(GitHub, token, now.Add(12*time.Hour-time.Second)); !ok {
		t.Error("over before its time")
	}
	if _, ok := d.Who(GitHub, token, now.Add(12*time.Hour)); ok {
		t.Error("goes on after 12 hours")
	}
	for name, o := range state().Objects {
		for field, value := range o.Data {
			if strings.Contains(value, token) || strings.Contains(value, token[len(key)+1:]) {
				t.Errorf("the token is in %s of %s", field, name)
			}
		}
	}
}

// Catches: somebody who gets a session without being approved, or before there is an admin of this provider.
func TestOnlyAnApprovedPersonGetsASession(t *testing.T) {
	for name, c := range map[string]struct {
		in   cluster
		want error
	}{
		"waiting":                 {standing(Waiting), ErrNotApproved},
		"blocked":                 {standing(Blocked), ErrNotApproved},
		"refused":                 {standing(Refused), ErrNotApproved},
		"a typo":                  {standing("Approved"), ErrNotApproved},
		"no admins":               {cluster{Objects: objects([2]string{"2", Approved})}, ErrNoAdmin},
		"an admin who is blocked": {cluster{Objects: map[string]stored{kindAdmins: admins("2"), "person-" + Key(GitHub, "2"): standing(Blocked).Objects["person-"+Key(GitHub, "2")]}}, ErrNoAdmin},
	} {
		k, state, _ := fake(t, c.in)
		token, err := NewSession(k, GitHub, "2", "bob", now)
		if !errors.Is(err, c.want) || token != "" || state().Writes != 0 {
			t.Errorf("%s: %q %v, %d writes", name, token, err, state().Writes)
		}
	}
	// A stranger leaves nothing behind.
	k, state, _ := fake(t, standing(Approved))
	if _, err := NewSession(k, GitHub, "666", "eve", now); !errors.Is(err, ErrNotApproved) || state().Writes != 0 {
		t.Error(err, state().Writes)
	}
	// The admins of GitHub can't sign in once the provider is another one, so they are none.
	k, _, _ = fake(t, standing(Approved))
	if _, err := NewSession(k, "http://stand-in.test", "1001", "alice", now); !errors.Is(err, ErrNoAdmin) {
		t.Error(err)
	}
}

// Catches: a block that is set while somebody signs in, and that the write of the session undoes or ignores.
func TestABlockDuringASignInCounts(t *testing.T) {
	name, blocked := person(GitHub, "2", Blocked)
	blocked.Version = 2
	c := standing(Approved)
	c.Meanwhile = map[int]map[string]stored{1: {name: blocked}}
	k, state, _ := fake(t, c)
	if _, err := NewSession(k, GitHub, "2", "bob", now); !errors.Is(err, ErrNotApproved) || state().Objects[name].Data["state"] != Blocked || len(sessionsOf(t, state(), "2")) != 0 {
		t.Error(err, state().Objects[name].Data)
	}
}

// Catches: an object that grows without end, old sessions that stay, a sign-out that ends more or less than its own
// session, or a name that stays as it was.
func TestSessionsOfOnePerson(t *testing.T) {
	k, state, _ := fake(t, standing(Approved))
	old, err := NewSession(k, GitHub, "2", "bob", now.Add(-13*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var tokens []string
	for i := range 11 {
		token, err := NewSession(k, GitHub, "2", "robert", now.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
	}
	kept := sessionsOf(t, state(), "2")
	if len(kept) != 10 || slices.ContainsFunc(kept, func(s Session) bool { return s.Hash == hashOf(old) || s.Hash == hashOf(tokens[0]) }) {
		t.Errorf("%d kept", len(kept))
	}
	if login := state().Objects["person-"+Key(GitHub, "2")].Data["login"]; login != "robert" {
		t.Error("the name is", login)
	}
	if err := SignOut(k, tokens[5], now); err != nil {
		t.Fatal(err)
	}
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Who(GitHub, tokens[5], now); ok {
		t.Error("goes on after signing out")
	}
	if _, ok := d.Who(GitHub, tokens[6], now); !ok || len(sessionsOf(t, state(), "2")) != 9 {
		t.Error("the other sessions are gone")
	}
	writes := state().Writes
	if err := SignOut(k, tokens[5], now); err != nil || state().Writes != writes {
		t.Error("signing out twice writes", err)
	}
}

// Catches: one object written by hand that keeps everybody out, or lets its person in without a session.
func TestUnreadableSessionsAreNone(t *testing.T) {
	c := standing(Approved)
	c.Objects["person-"+Key(GitHub, "2")].Data["sessions"] = `[{"hash":`
	k, _, _ := fake(t, c)
	token, err := NewSession(k, GitHub, "1001", "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Who(GitHub, token, now); !ok || len(d.People[Key(GitHub, "2")].Sessions) != 0 {
		t.Errorf("%v %+v", ok, d)
	}
	if len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "sessions can't be read") {
		t.Error(d.Problems)
	}
}
