package people_test

// Signing in as the server does it: the API, the settings, the stand-in for the provider and the people in a fake
// cluster.

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/local/login/standin"
)

const address = "http://127.0.0.1:18091"

// installation is a server with a stand-in for its provider, and what it printed.
type installation struct {
	t       *testing.T
	issuer  string
	service func() *api.Service // a new one, as after a restart
	server  *http.ServeMux
	state   func() people.FakeCluster
	out     *bytes.Buffer
	ring    *ringed
	missing error // why the server can't say where the cluster is

	mu sync.Mutex
	// What went over the line to the provider: the address of each exchange, and every token it gave.
	exchanged, tokens []string
}

// ringed is the audit log with a ring in memory: the fake cluster holds people only.
type ringed struct {
	*audit.Log
	mu      sync.Mutex
	entries []audit.Entry
}

func (r *ringed) Begin(e audit.Entry) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.Outcome = "asked"
	r.entries = append(r.entries, e)
	r.Note(e)
	return "", nil
}

func (r *ringed) End(_ string, e audit.Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[len(r.entries)-1] = e
	r.Note(e)
}

// locked takes the lines of requests that are answered at once: a buffer doesn't, the output of the server does.
type locked struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *locked) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func installed(t *testing.T, c func(issuer string) people.FakeCluster) *installation {
	t.Helper()
	in := &installation{t: t, out: &bytes.Buffer{}}
	stand := standin.Handler(standin.Config{ClientID: "app", Secret: "stand-in-SECRET-of-the-client", Back: address + "/"})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login/oauth/access_token" {
			stand.ServeHTTP(w, r)
			return
		}
		res := httptest.NewRecorder()
		stand.ServeHTTP(res, r)
		var answer struct {
			Token string `json:"access_token"`
		}
		_ = json.Unmarshal(res.Body.Bytes(), &answer)
		in.mu.Lock()
		in.exchanged = append(in.exchanged, r.PostFormValue("redirect_uri"))
		if answer.Token != "" {
			in.tokens = append(in.tokens, answer.Token)
		}
		in.mu.Unlock()
		_, _ = w.Write(res.Body.Bytes())
	}))
	t.Cleanup(provider.Close)
	in.issuer = provider.URL
	dir := t.TempDir()
	for name, text := range map[string]string{"login.yaml": "clientID: app\ninsecure: true\naddress: " + address + "\nauthorize: " + provider.URL +
		"/login/oauth/authorize\ntoken: " + provider.URL + "/login/oauth/access_token\napi: " + provider.URL + "\n", "client-secret": "stand-in-SECRET-of-the-client"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	k, state, _ := people.Fake(t, c(provider.URL))
	in.state = state
	log := &ringed{Log: audit.New(&locked{w: in.out})}
	in.ring = log
	in.service = func() *api.Service {
		return &api.Service{Audit: log, People: &people.Cache{K: k}, Cluster: func() (string, string, string, string, error) {
			if in.missing != nil {
				return "", "", "", "", in.missing
			}
			return ownCluster()
		}, Login: func() (login.Settings, error) {
			return login.Read(filepath.Join(dir, "login.yaml"), filepath.Join(dir, "client-secret"))
		}}
	}
	in.restart()
	return in
}

func (in *installation) restart() { in.server = api.Mux(in.service().Routes()) }

// admin is a cluster where alice, number 1001 of the provider, is the global admin, and these are there too.
func admin(more ...people.Stored) func(string) people.FakeCluster {
	return func(issuer string) people.FakeCluster {
		object := func(number, name, state string) (string, people.Stored) {
			return "person-" + people.Key(issuer, number), people.Stored{Kind: "person", Version: 1,
				Data: map[string]string{"issuer": issuer, "subject": number, "login": name, "state": state}}
		}
		all := map[string]people.Stored{"admins": {Kind: "admins", Version: 1, Data: map[string]string{people.Key(issuer, "1001"): `{"by":"installation"}`}}}
		name, alice := object("1001", "alice", people.Approved)
		all[name] = alice
		for _, o := range more {
			name, person := object(o.Data["subject"], o.Data["login"], o.Data["state"])
			switch o.Data["state"] {
			case people.Waiting:
				person.Data["asked"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
			case people.Refused:
				person.Data["decided"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
			}
			maps.Copy(person.Data, o.Data)
			all[name] = person
		}
		return people.FakeCluster{Objects: all}
	}
}

// as is what a browser sends: from a page at that address, with that session.
func (in *installation) as(session, method, host, path, body string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = host
	if session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	res := httptest.NewRecorder()
	in.server.ServeHTTP(res, req)
	if res.Header().Get("Cache-Control") != "no-store" {
		in.t.Errorf("%s %s may be kept: %v", method, path, res.Header())
	}
	return res.Code, res.Body.String()
}

const here = "127.0.0.1:18091"

type attempt struct{ code, state, key string }

// approve starts a sign-in and comes back from the provider as that account.
func (in *installation) approve(account string) attempt {
	in.t.Helper()
	status, body := in.as("", "POST", here, "/api/login", "{}")
	var start struct{ URL, Key string }
	if err := json.Unmarshal([]byte(body), &start); err != nil || status != 200 {
		in.t.Fatal(status, body)
	}
	return in.visit(start.URL, account, start.Key)
}

// visit goes to the provider as that account, and gives what comes back.
func (in *installation) visit(to, account, key string) attempt {
	in.t.Helper()
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(to + "&as=" + account)
	if err != nil {
		in.t.Fatal(err)
	}
	defer res.Body.Close()
	back, err := res.Location()
	if err != nil {
		body, _ := io.ReadAll(res.Body)
		in.t.Fatal(res.Status, string(body))
	}
	return attempt{back.Query().Get("code"), back.Query().Get("state"), key}
}

func (in *installation) finish(a attempt) (status int, body, session string) {
	raw, err := json.Marshal(map[string]string{"code": a.code, "state": a.state, "key": a.key})
	if err != nil {
		in.t.Fatal(err)
	}
	status, body = in.as("", "POST", here, "/api/session", string(raw))
	var answer struct{ Session string }
	_ = json.Unmarshal([]byte(body), &answer)
	return status, body, answer.Session
}

func (in *installation) signIn(account string) string {
	in.t.Helper()
	status, body, session := in.finish(in.approve(account))
	if status != 200 || session == "" {
		in.t.Fatal(status, body)
	}
	return session
}

func (in *installation) me(session string) (int, string) {
	status, body := in.as(session, "GET", here, "/api/me", "")
	return status, strings.TrimSpace(body)
}

// Catches: a sign-in that doesn't work from start to end, a code that works again, a session that a restart or another
// person's sign-out ends, and one that goes on after signing out.
func TestASessionFromStartToEnd(t *testing.T) {
	in := installed(t, admin())
	a := in.approve("alice:1001")
	status, body, session := in.finish(a)
	if status != 200 || !strings.HasPrefix(session, people.Key(in.issuer, "1001")+".") {
		t.Fatal(status, body)
	}
	if status, body, again := in.finish(a); status != 403 || again != "" {
		t.Error("the same code again", status, body)
	}
	other := in.signIn("alice:1001")
	in.restart()
	if status, body := in.me(session); status != 200 || body != `{"login":"alice","admin":true}` {
		t.Error("after a restart", status, body)
	}
	if status, body := in.as(session, "POST", here, "/api/signout", "{}"); status != 200 {
		t.Fatal(status, body)
	}
	// At once, not only when what was kept of the people has run out.
	if status, body := in.me(session); status != 401 {
		t.Error("after signing out", status, body)
	}
	if status, _ := in.me(other); status != 200 {
		t.Error("the other session is gone")
	}
	for _, line := range []string{`"action":"session","outcome":"done"`, `"action":"signout","outcome":"done"`, `"action":"session","outcome":"failed"`, `"action":"login"`, `"id":"` + people.Key(in.issuer, "1001") + `"`} {
		if !strings.Contains(in.out.String(), line) {
			t.Errorf("no %s in %s", line, in.out)
		}
	}
}

// Catches: the session of an admin for who has a service on another port, or another name of this machine.
func TestTheRedirectAddressIsFixed(t *testing.T) {
	in := installed(t, admin())
	for _, host := range []string{"evil.example", "127.0.0.1:1234", "localhost:18091", "127.0.0.1"} {
		status, body := in.as("", "POST", host, "/api/login", "{}")
		if status != 409 || body != "sign in at "+address+"\n" {
			t.Errorf("%s: %d %s", host, status, body)
		}
	}
	a := in.approve("alice:1001")
	raw, _ := json.Marshal(map[string]string{"code": a.code, "state": a.state, "key": a.key})
	if status, body := in.as("", "POST", "evil.example", "/api/session", string(raw)); status != 200 {
		t.Fatal(status, body)
	}
	status, body := in.as("", "POST", here, "/api/login", "{}")
	var start struct{ URL string }
	if err := json.Unmarshal([]byte(body), &start); err != nil || status != 200 {
		t.Fatal(status, body)
	}
	to, err := url.Parse(start.URL)
	if err != nil || to.Query().Get("redirect_uri") != address+"/" || len(in.exchanged) != 1 || in.exchanged[0] != address+"/" {
		t.Errorf("%v %s, exchanged with %q", err, start.URL, in.exchanged)
	}
}

// waits is what me answers of who waits.
func (in *installation) waits(session, login string) {
	in.t.Helper()
	status, body := in.me(session)
	var me struct{ Login, State, Since string }
	if err := json.Unmarshal([]byte(body), &me); err != nil || status != 200 || me.Login != login || me.State != "waiting" || me.Since == "" {
		in.t.Error(status, body)
	}
}

// Catches: rights that go by name: a person who was renamed and is out, or somebody who took their old name and is in.
func TestARenamedAccount(t *testing.T) {
	in := installed(t, admin())
	session := in.signIn("alicia:1001")
	if status, body := in.me(session); status != 200 || body != `{"login":"alicia","admin":true}` {
		t.Error(status, body)
	}
	before := in.state().Writes
	other := in.signIn("alice:2002")
	in.waits(other, "alice")
	if status, body := in.as(other, "GET", here, "/api/environments", ""); status != 403 || in.state().Writes != before+1 {
		t.Errorf("%d %q, %d writes", status, body, in.state().Writes-before)
	}
	key := people.Key(in.issuer, "2002")
	want := audit.Entry{Who: "alice", ID: key, Checked: true, Action: "ask", What: "alice", Detail: key, Outcome: "done"}
	if len(in.ring.entries) != 1 || in.ring.entries[0] != want {
		t.Errorf("%+v", in.ring.entries)
	}
}

// Catches: a page that can't go on after the approval, somebody who lets themself in, an approved person who approves
// without being an admin, and a second admin who isn't told.
func TestFromAskingToApproved(t *testing.T) {
	in := installed(t, admin())
	alice, eve := in.signIn("alice:1001"), in.signIn("eve:666")
	bob := in.signIn("bob:2")
	in.waits(eve, "eve")
	approve := func(session, number, login string) (int, string) {
		return in.as(session, "POST", here, "/api/people/"+people.Key(in.issuer, number), `{"action":"approve","login":"`+login+`"}`)
	}
	if status, body := approve(eve, "666", "eve"); status != 403 {
		t.Error("lets themself in", status, body)
	}
	status, body := in.as(alice, "GET", here, "/api/people", "")
	if status != 200 || !strings.Contains(body, `"name":"eve","number":"666"`) || !strings.Contains(body, `"name":"bob","number":"2"`) || strings.Contains(body, "alice") {
		t.Error(status, body)
	}
	if status, body := approve(alice, "666", "eve"); status != 200 {
		t.Fatal(status, body)
	}
	if status, body := in.me(eve); status != 200 || body != `{"login":"eve"}` {
		t.Error("after the approval", status, body)
	}
	if status, body := approve(eve, "2", "bob"); status != 403 || body != "only a global admin or an admin of the team may do that\n" {
		t.Error("approved without being admin", status, body)
	}
	if status, body := in.as(eve, "GET", here, "/api/people", ""); status != 403 || body != "only admins may see who is let in\n" {
		t.Error(status, body)
	}
	in.waits(bob, "bob")
	if status, body := approve(alice, "666", "eve"); status != 400 || !strings.HasPrefix(body, "eve was approved by alice on 2") {
		t.Error("twice", status, body)
	}
}

// Catches: a team that the server can't make, pick or approve for, or an approval that doesn't give the role that the
// page then shows.
func TestATeamFromAskingToMember(t *testing.T) {
	in := installed(t, admin())
	alice := in.signIn("alice:1001")
	post := func(session, path, body string) (int, string) { return in.as(session, "POST", here, path, body) }
	key := func(number string) string { return people.Key(in.issuer, number) }
	if status, body := post(alice, "/api/teams/blue", `{"action":"make","person":"`+key("1001")+`","login":"alice"}`); status != 200 {
		t.Fatal(status, body)
	}
	eve := in.signIn("eve:666")
	if status, body := in.me(eve); status != 200 || !strings.Contains(body, `"teams":["blue"]`) || strings.Contains(body, "alice") {
		t.Fatal(status, body)
	}
	// Catches: a pick that takes a place in the ring of the log, or that the output says nothing of.
	logged := len(in.ring.entries)
	if status, body := post(eve, "/api/me", `{"team":"blue"}`); status != 200 {
		t.Fatal(status, body)
	}
	if len(in.ring.entries) != logged || !strings.Contains(in.out.String(), `"action":"team"`) {
		t.Error(in.ring.entries, in.out)
	}
	if status, body := post(alice, "/api/people/"+key("666"), `{"action":"approve","login":"eve"}`); status != 400 || body != "eve asked for team blue meanwhile; look at the list again\n" {
		t.Fatal(status, body)
	}
	if status, body := post(alice, "/api/people/"+key("666"), `{"action":"approve","login":"eve","team":"blue"}`); status != 200 {
		t.Fatal(status, body)
	}
	// Catches: a second team that takes the place of the first.
	if status, body := post(alice, "/api/teams/green", `{"action":"make","person":"`+key("666")+`","login":"eve"}`); status != 200 {
		t.Fatal(status, body)
	}
	if status, body := in.me(eve); status != 200 || body != `{"login":"eve","teams":["blue","green"],"adminOf":["green"]}` {
		t.Error(status, body)
	}
}

// Catches: a list without end, colleagues who are locked out by a full one, and strangers who push the rest out of the log
// by asking when it is full.
func TestTheListIsFull(t *testing.T) {
	var fifty []people.Stored
	for i := range 50 {
		fifty = append(fifty, people.Stored{Data: map[string]string{"subject": strconv.Itoa(100 + i), "login": "w" + strconv.Itoa(i), "state": people.Waiting}})
	}
	in := installed(t, admin(fifty...))
	status, body, session := in.finish(in.approve("eve:666"))
	if status != 503 || body != "Too many people are waiting. Ask an admin to look at the requests.\n" || session != "" || in.state().Writes != 0 || len(in.ring.entries) != 0 {
		t.Error(status, body, in.state().Writes, in.ring.entries)
	}
	in.signIn("alice:1001")
	in.waits(in.signIn("w0:100"), "w0") // who waits already
}

// Catches: a request that is made without a trace when the log can't be written.
func TestNoRequestWithoutALog(t *testing.T) {
	in := installed(t, admin())
	s := in.service()
	s.Audit = nil
	in.server = api.Mux(s.Routes())
	status, body, session := in.finish(in.approve("eve:666"))
	if status != 503 || session != "" || in.state().Writes != 0 {
		t.Error(status, body, in.state().Writes)
	}
}

// Catches: an installation that whoever comes first takes over.
func TestNobodyBeforeTheFirstAdmin(t *testing.T) {
	in := installed(t, func(issuer string) people.FakeCluster {
		c := admin()(issuer)
		delete(c.Objects, "admins")
		return c
	})
	want := "No admin has been named yet: ploceus people add <name> --id <number or sub> --issuer '" + in.issuer + "' --admin\n"
	if status, body := in.as("", "POST", here, "/api/login", "{}"); status != 503 || body != want {
		t.Error(status, body)
	}
	// Who skips the first step gets no further.
	settings, err := in.service().Login()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := settings.Provider()
	if err != nil {
		t.Fatal(err)
	}
	key := login.NewKey()
	status, body, session := in.finish(in.visit(provider.SignInURL(key), "alice:1001", key))
	if status != 503 || body != want || session != "" || in.state().Writes != 0 {
		t.Error(status, body, session)
	}
}

// Catches: a secret, a code, a key, a token of the provider or a session in a log or an error.
func TestNoSecretInTheOutput(t *testing.T) {
	in := installed(t, admin(people.Stored{Data: map[string]string{"subject": "13", "login": "mallory", "state": people.Blocked}}))
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = write
	defer func() { os.Stderr = was }()
	var said []string
	a := in.approve("alice:1001")
	status, _, session := in.finish(a)
	if status != 200 {
		t.Fatal(status)
	}
	stranger, blocked := in.approve("eve:666"), in.approve("mallory:13")
	status, _, waiting := in.finish(stranger)
	if status != 200 {
		t.Fatal(status)
	}
	for _, try := range []attempt{a, stranger, blocked, {code: "CODE-made-up", state: a.state, key: a.key}, {code: a.code, state: "STATE-made-up", key: "KEY-made-up"}} {
		_, body, _ := in.finish(try)
		said = append(said, body)
	}
	_, body := in.as(session+"x", "GET", here, "/api/me", "")
	said = append(said, body)
	os.Stderr = was
	write.Close()
	errs, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	all := in.out.String() + string(errs) + strings.Join(said, "")
	_, secret, _ := strings.Cut(session, ".")
	_, theirs, _ := strings.Cut(waiting, ".")
	for _, value := range append([]string{"stand-in-SECRET-of-the-client", secret, theirs, a.code, a.key, blocked.code, blocked.key, stranger.code, stranger.key, "CODE-made-up", "KEY-made-up", "STATE-made-up"}, in.tokens...) {
		// Its start: the log cuts long names.
		if value == "" || strings.Contains(all, value[:min(len(value), 16)]) {
			t.Errorf("%q in %s", value, all)
		}
	}
	if len(in.tokens) == 0 || !strings.Contains(in.out.String(), `"outcome":"refused"`) {
		t.Errorf("tokens %v, output %s", in.tokens, in.out)
	}
}

// Catches: a write that fails and tells a stranger what the cluster said, or gives a session that isn't written down.
func TestASessionThatCantBeWritten(t *testing.T) {
	in := installed(t, func(issuer string) people.FakeCluster {
		c := admin()(issuer)
		c.Fail = map[int]string{1: "MARK: no rights"}
		return c
	})
	status, body, session := in.finish(in.approve("alice:1001"))
	if status != 503 || body != "the sign-in can't be written down; try again\n" || session != "" {
		t.Error(status, body, session)
	}
}

// Catches: a sign-out that fails and says that it is done, or tells what the cluster said.
func TestASessionThatCantBeEnded(t *testing.T) {
	in := installed(t, func(issuer string) people.FakeCluster {
		c := admin()(issuer)
		c.Fail = map[int]string{2: "MARK: no rights"} // the first write is the session
		return c
	})
	session := in.signIn("alice:1001")
	status, body := in.as(session, "POST", here, "/api/signout", "{}")
	if status != 503 || body != "the session can't be ended; try again\n" {
		t.Error(status, body)
	}
}

// decide is what the button of an admin sends.
func (in *installation) decide(session, action, number, login string) (int, string) {
	body := `{"action":"` + action + `","login":"` + login + `"}`
	if action == "block" {
		body = `{"action":"block","login":"` + login + `","confirm":"` + login + `"}`
	}
	return in.as(session, "POST", here, "/api/people/"+people.Key(in.issuer, number), body)
}

// open are the rows of the API that a session, of anybody or of nobody, doesn't get 401 for.
func (in *installation) open(session string) (rows []string) {
	paths := strings.NewReplacer("{ns}", "alpha", "{name}", "web", "{kind}", "Deployment", "{repo}", "shop", "{id}", "1", "{key}", strings.Repeat("0", 20), "{team}", "blue")
	for _, r := range in.service().Routes() {
		body := ""
		if r.Method == http.MethodPost {
			body = `{"action":"` + r.Action + `"}`
		}
		if status, said := in.as(session, r.Method, here, paths.Replace(r.Path), body); status != 401 || said != "sign in first\n" {
			rows = append(rows, r.Path)
		}
	}
	return rows
}

// Catches: the directory of up to 2 s old that still lets in who was just blocked, a session that a block leaves, one
// that an unblock brings back, and an answer to a block that says nothing of what it doesn't reach.
func TestABlockWorksAtTheNextRequest(t *testing.T) {
	in := installed(t, admin(people.Stored{Data: map[string]string{"subject": "2", "login": "bob", "state": people.Approved}}))
	alice, bob := in.signIn("alice:1001"), in.signIn("bob:2")
	if status, body := in.me(bob); status != 200 {
		t.Fatal(status, body)
	}
	const reach = `{"left":["Keys that an admin gave out as files keep working where nothing is cleaned up: ploceus env create",` +
		`"What they started in environments of others goes on, and so do the keys of the pods there, which they may have copied: cleaning one up ends both"]}` + "\n"
	if status, body := in.decide(alice, "block", "2", "bob"); status != 200 || body != reach {
		t.Fatal(status, body)
	}
	if rows, want := in.open(bob), []string{"/api/place", "/api/login", "/api/session", "/api/terminal/session"}; !slices.Equal(rows, want) {
		t.Error("who is blocked can call", rows)
	}
	if status, body, session := in.finish(in.approve("bob:2")); status != 403 || body != "You have no access\n" || session != "" {
		t.Error(status, body)
	}
	if status, body := in.decide(alice, "unblock", "2", "bob"); status != 200 {
		t.Fatal(status, body)
	}
	if status, _ := in.me(bob); status != 401 {
		t.Error("the old session works after the unblock", status)
	}
	if status, _ := in.me(in.signIn("bob:2")); status != 200 {
		t.Error("no new session", status)
	}
	key := people.Key(in.issuer, "2")
	var want []audit.Entry
	for _, action := range []string{"block", "unblock"} {
		want = append(want, audit.Entry{Who: "alice", ID: people.Key(in.issuer, "1001"), Checked: true, Action: action, What: "bob", Detail: key, Outcome: "done"})
	}
	if !slices.Equal(in.ring.entries, want) {
		t.Errorf("%+v", in.ring.entries)
	}
}

// Catches: somebody refused who is told to run a command, given a reason or the name of the admin, or a session.
func TestWhoIsRefusedReadsSince(t *testing.T) {
	in := installed(t, admin(people.Stored{Data: map[string]string{"subject": "3", "login": "carol", "state": people.Refused, "decided": "not a date"}}))
	alice, eve := in.signIn("alice:1001"), in.signIn("eve:666")
	if status, body := in.decide(alice, "refuse", "666", "eve"); status != 200 {
		t.Fatal(status, body)
	}
	if status, _ := in.me(eve); status != 401 {
		t.Error("the session of who waited goes on", status)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	if status, body, session := in.finish(in.approve("eve:666")); status != 403 || body != "Your request was refused on "+today+"\n" || session != "" {
		t.Error(status, body)
	}
	if status, body, _ := in.finish(in.approve("carol:3")); status != 403 || body != "Your request was refused\n" {
		t.Error(status, body)
	}
}

// Catches: a list without who can be blocked or unblocked, one with who waits or with a refusal that is over, and one
// that anybody may read.
func TestTheListOfWhoDoesntWait(t *testing.T) {
	stored := func(number, name, state string) people.Stored {
		return people.Stored{Data: map[string]string{"subject": number, "login": name, "state": state}}
	}
	old := stored("5", "dan", people.Refused)
	old.Data["decided"] = time.Now().Add(-15 * 24 * time.Hour).UTC().Format(time.RFC3339)
	blocked := stored("4", "carl", people.Blocked)
	blocked.Data["decided"] = "2030-05-06T07:00:00Z"
	in := installed(t, admin(stored("2", "bob", people.Approved), blocked, old, stored("6", "eve", people.Waiting)))
	status, body := in.as(in.signIn("alice:1001"), "GET", here, "/api/people/decided", "")
	var list []api.Applicant
	if err := json.Unmarshal([]byte(body), &list); err != nil || status != 200 {
		t.Fatal(status, body)
	}
	var got []string
	for _, p := range list {
		got = append(got, strings.Join([]string{p.Name, p.State, p.Since, strconv.FormatBool(p.Admin)}, " "))
	}
	if want := []string{"alice approved  true", "bob approved  false", "carl blocked 2030-05-06T07:00:00Z false"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if status, body := in.as(in.signIn("bob:2"), "GET", here, "/api/people/decided", ""); status != 403 {
		t.Error(status, body)
	}
}

// Catches: a request that is written without its entry, because the one who signs in was known a moment ago: one whose
// request is over asks again, and that is a new request.
func TestAskingAgainIsWrittenDown(t *testing.T) {
	long := people.Stored{Data: map[string]string{"subject": "666", "login": "eve", "state": people.Waiting,
		"asked": time.Now().Add(-15 * 24 * time.Hour).UTC().Format(time.RFC3339)}}
	in := installed(t, admin(long))
	in.waits(in.signIn("eve:666"), "eve")
	if len(in.ring.entries) != 1 || in.ring.entries[0].Action != "ask" || in.ring.entries[0].Outcome != "done" {
		t.Errorf("%+v", in.ring.entries)
	}
}

// Catches: a request that wasn't made and stands in the log as done.
func TestAnAskThatCantBeWritten(t *testing.T) {
	in := installed(t, func(issuer string) people.FakeCluster {
		c := admin()(issuer)
		c.Fail = map[int]string{1: "MARK: no rights"}
		return c
	})
	status, body, _ := in.finish(in.approve("eve:666"))
	if status != 503 || len(in.ring.entries) != 1 || in.ring.entries[0].Outcome != "failed" {
		t.Errorf("%d %s %+v", status, body, in.ring.entries)
	}
}

// ownCluster is what the server tells a command line of its cluster.
func ownCluster() (string, string, string, string, error) {
	return "https://127.0.0.1:16443", "CA", "http", ":18088", nil
}
