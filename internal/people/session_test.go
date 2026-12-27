package people

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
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
	token, err := NewSession(t.Context(), k, GitHub, "1001", "alice", true, now)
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

// Catches: a session for who is blocked or refused, or before there is an admin of this provider.
func TestWhoGetsNoSession(t *testing.T) {
	for name, c := range map[string]struct {
		in   cluster
		want error
	}{
		"blocked":                 {standing(Blocked), ErrNotApproved},
		"refused":                 {standing(Refused), ErrNotApproved},
		"a typo":                  {standing("Approved"), ErrNotApproved},
		"no admins":               {cluster{Objects: objects([2]string{"2", Approved})}, ErrNoAdmin},
		"an admin who is blocked": {cluster{Objects: map[string]stored{kindAdmins: admins("2"), "person-" + Key(GitHub, "2"): standing(Blocked).Objects["person-"+Key(GitHub, "2")]}}, ErrNoAdmin},
	} {
		k, state, _ := fake(t, c.in)
		token, err := NewSession(t.Context(), k, GitHub, "2", "bob", true, now)
		if !errors.Is(err, c.want) || token != "" || state().Writes != 0 {
			t.Errorf("%s: %q %v, %d writes", name, token, err, state().Writes)
		}
	}
	// The admins of GitHub can't sign in once the provider is another one, so they are none.
	k, _, _ := fake(t, standing(Approved))
	if _, err := NewSession(t.Context(), k, "http://stand-in.test", "1001", "alice", true, now); !errors.Is(err, ErrNoAdmin) {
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
	if _, err := NewSession(t.Context(), k, GitHub, "2", "bob", true, now); !errors.Is(err, ErrNotApproved) || state().Objects[name].Data["state"] != Blocked || len(sessionsOf(t, state(), "2")) != 0 {
		t.Error(err, state().Objects[name].Data)
	}
}

// Catches: an object that grows without end, old sessions that stay, a sign-out that ends more or less than its own
// session, or a name that stays as it was.
func TestSessionsOfOnePerson(t *testing.T) {
	k, state, _ := fake(t, standing(Approved))
	old, err := NewSession(t.Context(), k, GitHub, "2", "bob", true, now.Add(-13*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var tokens []string
	for i := range 11 {
		token, err := NewSession(t.Context(), k, GitHub, "2", "robert", true, now.Add(time.Duration(i)*time.Second))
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
	if err := SignOut(t.Context(), k, tokens[5], now); err != nil {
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
	if err := SignOut(t.Context(), k, tokens[5], now); err != nil || state().Writes != writes {
		t.Error("signing out twice writes", err)
	}
}

// newer is a field of a later version. The number is one that doesn't survive being read as a float.
const newer = `"device":{"at":"phone","n":9007199254740993}`

// entry is a session as an object holds it, with more behind the hash.
func entry(token, more string) string {
	return `{"hash":"` + hashOf(token) + `",` + more + `}`
}

// Catches: a function that writes the sessions of a person and drops a field this version doesn't know.
func TestAFieldOfANewerVersionStaysAtEveryChange(t *testing.T) {
	key := Key(GitHub, "2")
	page, code, terminal := key+".page", key+".code", key+".terminal"
	const until = `"until":"2030-05-06T08:00:00Z"`
	held := "[" + strings.Join([]string{
		entry(key+".stays", until+","+newer),
		entry(page, until),
		entry(code, until+`,"for":"code","challenge":"`+Challenge("secret")+`"`),
		entry(terminal, until+`,"for":"terminal"`),
	}, ",") + "]"
	for name, change := range map[string]func(kube.Cluster) error{
		"a sign-in": func(k kube.Cluster) error {
			_, err := NewSession(t.Context(), k, GitHub, "2", "bob", true, now)
			return err
		},
		"a code": func(k kube.Cluster) error {
			_, err := Grant(t.Context(), k, GitHub, page, Challenge("other"), now)
			return err
		},
		"a redeemed code": func(k kube.Cluster) error {
			_, _, _, err := Redeem(t.Context(), k, GitHub, code, "secret", now)
			return err
		},
		"a sign-out of a page":     func(k kube.Cluster) error { return SignOut(t.Context(), k, page, now) },
		"a sign-out of a terminal": func(k kube.Cluster) error { return SignOut(t.Context(), k, terminal, now) },
	} {
		c := standing(Approved)
		c.Objects["person-"+key].Data["sessions"] = held
		k, state, _ := fake(t, c)
		if err := change(k); err != nil {
			t.Fatal(name, err)
		}
		if raw := state().Objects["person-"+key].Data["sessions"]; raw == held || !strings.Contains(raw, newer) {
			t.Errorf("%s: the field is gone, or nothing was written: %s", name, raw)
		}
	}
}

// Catches: a field of a newer version that ends a session, or that brings one to life, now or after a change.
func TestAFieldOfANewerVersionDecidesNothing(t *testing.T) {
	key := Key(GitHub, "2")
	const until = `"until":"2030-05-06T08:00:00Z",`
	c := standing(Approved)
	c.Objects["person-"+key].Data["sessions"] = "[" + strings.Join([]string{
		entry(key+".good", until+newer),
		entry(key+".over", `"until":"2030-05-06T06:00:00Z",`+newer),
		entry(key+".code", until+`"for":"code",`+newer),
		entry(key+".unknown", until+`"for":"later",`+newer),
		// JSON reads the last of the two: this is a page, however it is written back.
		entry(key+".spelled", until+`"FOR":"code","for":""`),
	}, ",") + "]"
	k, _, _ := fake(t, c)
	check := func(when string) {
		d, err := Read(k)
		if err != nil {
			t.Fatal(err)
		}
		for token, want := range map[string]bool{"good": true, "over": false, "code": false, "unknown": false, "spelled": true} {
			if _, ok := d.Who(GitHub, key+"."+token, now); ok != want {
				t.Errorf("%s: %s counts: %v", when, token, ok)
			}
		}
		if len(d.Problems) != 0 {
			t.Error(when, d.Problems)
		}
	}
	check("as read")
	if _, err := NewSession(t.Context(), k, GitHub, "2", "bob", true, now); err != nil {
		t.Fatal(err)
	}
	check("after a change")
}

// Catches: a known field that isn't listed as one, so what was read comes back when the field is emptied.
func TestNoKnownFieldOfASessionIsKeptAsAnUnknownOne(t *testing.T) {
	raw, err := json.Marshal(Session{Hash: "h", Until: now, For: forCode, Challenge: "c"})
	if err != nil {
		t.Fatal(err)
	}
	var read Session
	if err := json.Unmarshal(raw, &read); err != nil || len(read.more) != 0 {
		t.Error(err, read.more)
	}
	for i := range reflect.TypeFor[Session]().NumField() {
		if f := reflect.TypeFor[Session]().Field(i); f.IsExported() && !strings.Contains(string(raw), `"`+strings.Split(f.Tag.Get("json"), ",")[0]+`":`) {
			t.Error("not filled here:", f.Name)
		}
	}
}

// Catches: one object written by hand that keeps everybody out, or lets its person in without a session.
func TestUnreadableSessionsAreNone(t *testing.T) {
	key := Key(GitHub, "2")
	for name, held := range map[string]string{
		"cut off": `[{"hash":`,
		// Good JSON with a good hash and time: what can be read of it is no session either.
		"a field of another type": "[" + entry(key+".held", `"until":"2030-05-06T08:00:00Z","challenge":5`) + "]",
	} {
		c := standing(Approved)
		c.Objects["person-"+key].Data["sessions"] = held
		k, _, _ := fake(t, c)
		token, err := NewSession(t.Context(), k, GitHub, "1001", "alice", true, now)
		if err != nil {
			t.Fatal(name, err)
		}
		d, err := Read(k)
		if err != nil {
			t.Fatal(name, err)
		}
		if _, ok := d.Who(GitHub, token, now); !ok || len(d.People[key].Sessions) != 0 {
			t.Errorf("%s: %v %+v", name, ok, d)
		}
		if _, ok := d.Who(GitHub, key+".held", now); ok {
			t.Error(name, "counts")
		}
		if len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "sessions can't be read") {
			t.Error(name, d.Problems)
		}
	}
}
