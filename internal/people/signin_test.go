package people_test

// Signing in as the server does it: the API, the settings, the stand-in for the provider and the people in a fake
// cluster.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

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

	mu sync.Mutex
	// What went over the line to the provider: the address of each exchange, and every token it gave.
	exchanged, tokens []string
}

func installed(t *testing.T, c func(issuer string) people.FakeCluster) *installation {
	t.Helper()
	in := &installation{t: t, out: &bytes.Buffer{}}
	stand := standin.Handler(standin.Config{ClientID: "app", Secret: "SECRET-of-the-client", Back: address + "/"})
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
		"/login/oauth/authorize\ntoken: " + provider.URL + "/login/oauth/access_token\napi: " + provider.URL + "\n", "client-secret": "SECRET-of-the-client"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	k, state, _ := people.Fake(t, c(provider.URL))
	in.state = state
	log := audit.New(in.out)
	in.service = func() *api.Service {
		return &api.Service{Audit: log, People: &people.Cache{K: k}, Login: func() (login.Settings, error) {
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
	if status, body := in.me(session); status != 200 || body != `{"login":"alice"}` {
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

// Catches: rights that go by name: a person who was renamed and is out, or somebody who took their old name and is in.
func TestARenamedAccount(t *testing.T) {
	in := installed(t, admin())
	session := in.signIn("alicia:1001")
	if status, body := in.me(session); status != 200 || body != `{"login":"alicia"}` {
		t.Error(status, body)
	}
	before := in.state().Writes
	status, body, got := in.finish(in.approve("alice:2002"))
	want := "alice isn't approved for this installation; ask an admin to run: ploceus people add alice --id 2002 --issuer " + in.issuer + "\n"
	if status != 403 || got != "" || body != want || in.state().Writes != before {
		t.Errorf("%d %q, %d writes", status, body, in.state().Writes-before)
	}
}

// Catches: an installation that whoever comes first takes over.
func TestNobodyBeforeTheFirstAdmin(t *testing.T) {
	in := installed(t, func(issuer string) people.FakeCluster {
		c := admin()(issuer)
		delete(c.Objects, "admins")
		return c
	})
	const want = "No admin has been named yet: ploceus people add <name> --admin\n"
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
	in := installed(t, admin())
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
	stranger := in.approve("eve:666")
	for _, try := range []attempt{a, stranger, {code: "CODE-made-up", state: a.state, key: a.key}, {code: a.code, state: "STATE-made-up", key: "KEY-made-up"}} {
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
	secret, _ := strings.CutPrefix(session, people.Key(in.issuer, "1001")+".")
	for _, value := range append([]string{"SECRET-of-the-client", secret, a.code, a.key, stranger.code, stranger.key, "CODE-made-up", "KEY-made-up", "STATE-made-up"}, in.tokens...) {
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
