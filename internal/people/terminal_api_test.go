package people_test

// A command line that signs in, as the server does it.

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/people"
)

const secretOfTheCommand = "SECRET-of-a-command"

// terminal is bob, whose page and command line are at it.
type terminal struct {
	*installation
	bob, account string
	page         string
}

func bobAt(t *testing.T) terminal {
	t.Helper()
	in := installed(t, admin(people.Stored{Data: map[string]string{"subject": "2", "login": "bob", "state": people.Approved}}))
	key := people.Key(in.issuer, "2")
	return terminal{in, key, "person-" + key, in.signIn("bob:2")}
}

func (at terminal) post(session, path, body string) (int, string) {
	status, said := at.as(session, "POST", here, path, body)
	return status, strings.TrimSpace(said)
}

func (at terminal) grant(session string) (int, string, string) {
	status, body := at.post(session, "/api/terminal", `{"challenge":"`+people.Challenge(secretOfTheCommand)+`"}`)
	var answer struct{ Code string }
	_ = json.Unmarshal([]byte(body), &answer)
	return status, body, answer.Code
}

func (at terminal) redeem(code, secret string) (int, string, string) {
	status, body := at.post("", "/api/terminal/session", `{"code":"`+code+`","secret":"`+secret+`"}`)
	var answer struct{ Session string }
	_ = json.Unmarshal([]byte(body), &answer)
	return status, body, answer.Session
}

// login goes through the whole of `ploceus login`, and gives the code and the session.
func (at terminal) login() (code, session string) {
	at.t.Helper()
	status, body, code := at.grant(at.page)
	if status != 200 {
		at.t.Fatal(status, body)
	}
	status, body, session = at.redeem(code, secretOfTheCommand)
	if status != 200 || session == "" {
		at.t.Fatal(status, body)
	}
	return code, session
}

// change writes the cluster as somebody does with kubectl: what the server keeps of it stays.
func (at terminal) change(do func(c *people.FakeCluster)) {
	at.t.Helper()
	c := at.state()
	do(&c)
	raw, err := json.Marshal(c)
	if err == nil {
		err = os.WriteFile(filepath.Join(os.Getenv("FAKE_CLUSTER"), "state"), raw, 0o600)
	}
	if err != nil {
		at.t.Fatal(err)
	}
}

// stderr is what is printed there while do runs.
func stderr(t *testing.T, do func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = was }()
	do()
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Catches: a command line that can't sign in, another refusal than the one that says what to do, a line per key or none
// for a sign-in, and a code, secret, session or key in the log.
func TestACommandLineSignsIn(t *testing.T) {
	at := bobAt(t)
	var code, session, key string
	printed := stderr(t, func() {
		_, _, code = at.grant(at.page)
		if status, body := at.me(code); status != 401 {
			t.Error("a code as a session", status, body)
		}
		if status, body := at.post(at.page, "/api/key", "{}"); status != 403 || body != "a key is for a terminal: run ploceus login" {
			t.Error("a key for a page", status, body)
		}
		const bad = "this code is no longer good, or it belongs to another terminal; run ploceus login again"
		for name, c := range map[string][2]string{"another secret": {code, "other"}, "no such code": {at.bob + ".x", secretOfTheCommand}} {
			if status, body, _ := at.redeem(c[0], c[1]); status != 403 || body != bad {
				t.Error(name, status, body)
			}
		}
		status, body, got := at.redeem(code, secretOfTheCommand)
		session = got
		if status != 200 || body != `{"session":"`+session+`","login":"bob","seconds":43200,"cluster":"https://127.0.0.1:16443","authority":"CA","scheme":"http","port":":18088"}` {
			t.Fatal(status, body)
		}
		if status, body, _ := at.grant(session); status != 403 || body != "say yes on the page, in a browser" {
			t.Error("a code for a terminal", status, body)
		}
		status, body = at.post(session, "/api/key", "{}")
		key = "KEY-" + at.account + "-1"
		if status != 200 || body != `{"key":"`+key+`","seconds":3600}` {
			t.Error(status, body)
		}
		if status, body := at.me(session); status != 200 {
			t.Error("the terminal at the API", status, body)
		}
		if status, body := at.post(at.page, "/api/terminal", `{"challenge":"short"}`); status != 400 {
			t.Error("a challenge that is none", status, body)
		}
		if status, body := at.post(session, "/api/signout", "{}"); status != 200 || body != `{}` {
			t.Error(status, body)
		}
		if status, _ := at.post(session, "/api/key", "{}"); status != 401 || len(at.state().Accounts) != 0 {
			t.Error("after a logout", status, at.state().Accounts)
		}
	})
	log := at.out.String()
	if strings.Count(log, `"terminal"`) != 1 || len(at.ring.entries) != 0 {
		t.Errorf("%s %+v", log, at.ring.entries)
	}
	for _, mark := range []string{code, session, secretOfTheCommand, key} {
		if strings.Contains(log+printed, mark[:min(len(mark), 30)]) { // the log cuts long values
			t.Error("in the log:", mark, log, printed)
		}
	}
}

// Catches: a code that is used up by a server that can't say where the cluster is, so that the person has to start anew.
func TestACodeStaysGoodWithoutTheCluster(t *testing.T) {
	at := bobAt(t)
	_, _, code := at.grant(at.page)
	at.missing = errors.New("MARK: no address")
	if status, body, _ := at.redeem(code, secretOfTheCommand); status != 501 || body != "MARK: no address" || len(at.state().Accounts) != 0 {
		t.Fatal(status, body)
	}
	at.missing = nil
	if status, body, session := at.redeem(code, secretOfTheCommand); status != 200 || session == "" {
		t.Error("the code is gone", status, body)
	}
}

// Catches: a stranger who fills the output of a server that can't read its authority.
func TestAStrangerCantFillTheOutputWithTheCluster(t *testing.T) {
	at := bobAt(t)
	at.missing = api.Untold{Said: "the server can't say", Why: errors.New("MARK: no file")}
	printed := stderr(t, func() {
		for range 15 {
			if status, body, _ := at.redeem("made.up", secretOfTheCommand); status != 501 || body != "the server can't say" {
				t.Fatal(status, body)
			}
		}
	})
	if n := strings.Count(printed, "MARK: no file"); n != 10 {
		t.Error(n, printed)
	}
}

// Catches: words of the cluster told to who asks, a failure that doesn't say to try again, and a session that ended or
// lost its rights since the server last looked, answered as something else.
func TestWhatACommandLineIsToldWhenItCantBeDone(t *testing.T) {
	refused := func(at terminal, status int, said string, ask func() (int, string)) {
		at.t.Helper()
		var got int
		var body string
		printed := stderr(at.t, func() { got, body = ask() })
		if got != status || body != said || status == 503 && !strings.Contains(printed, "MARK") && strings.HasSuffix(said, "; try again") {
			at.t.Error(got, body, printed)
		}
	}
	fails := func(at terminal) {
		at.change(func(c *people.FakeCluster) { c.Fail = map[int]string{c.Writes + 1: "MARK: no rights"} })
	}
	at := bobAt(t)
	fails(at)
	refused(at, 503, "the code can't be written down; try again", func() (int, string) { s, b, _ := at.grant(at.page); return s, b })
	_, _, code := at.grant(at.page)
	fails(at)
	refused(at, 503, "the sign-in can't be written down; try again", func() (int, string) { s, b, _ := at.redeem(code, secretOfTheCommand); return s, b })
	_, session := at.login()
	key := func() (int, string) { return at.post(session, "/api/key", "{}") }
	if status, body := key(); status != 200 { // the server looks at the people, and keeps that
		t.Fatal(status, body)
	}
	at.change(func(c *people.FakeCluster) { c.TokenFails = "MARK: no token" })
	refused(at, 503, "the key can't be made; try again", key)
	person := func(c *people.FakeCluster) map[string]string { return c.Objects[at.account].Data }
	at.me(session)
	at.change(func(c *people.FakeCluster) { c.TokenFails, person(c)["state"] = "", people.Blocked })
	refused(at, 403, "you aren't approved for this installation; ask an admin", key)
	at.change(func(c *people.FakeCluster) { delete(person(c), "sessions") })
	refused(at, 401, "sign in first", key)

	at = bobAt(t)
	_, _, code = at.grant(at.page)
	at.change(func(c *people.FakeCluster) { delete(c.Objects, "admins") })
	if status, body, _ := at.redeem(code, secretOfTheCommand); status != 503 || !strings.HasPrefix(body, "No admin has been named yet: ") {
		t.Error(status, body)
	}
}

// Catches: a block or a logout that fails because an account stays, or says nothing of it, or keeps the cluster's words
// from who reads the output of the server.
func TestAnAccountThatStaysIsNamed(t *testing.T) {
	for name, c := range map[string]struct {
		end  func(at terminal, session string) (int, string)
		want string
	}{
		"a block": {func(at terminal, _ string) (int, string) {
			return at.decide(at.signIn("alice:1001"), "block", "2", "bob")
		},
			`"Their key for Kubernetes works for an hour at most: kubectl -n ploceus-people delete serviceaccount %s"]}`},
		"a logout": {func(at terminal, session string) (int, string) { return at.post(session, "/api/signout", "{}") },
			`{"left":["Your key for Kubernetes works for an hour at most; an admin can end it: kubectl -n ploceus-people delete serviceaccount %s"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			at := bobAt(t)
			_, session := at.login()
			at.post(session, "/api/key", "{}")
			at.change(func(cl *people.FakeCluster) { cl.DeletionsFail = 2 })
			var status int
			var body string
			printed := stderr(t, func() { status, body = c.end(at, session) })
			if want := strings.Replace(c.want, "%s", at.account, 1); status != 200 || !strings.HasSuffix(strings.TrimSpace(body), want) || strings.Contains(body, "no removal") {
				t.Error(status, body)
			}
			if !strings.Contains(printed, "no removal") {
				t.Error("printed", printed)
			}
			if status, _ := at.post(session, "/api/key", "{}"); status != 401 {
				t.Error("the session stays", status)
			}
		})
	}
}
