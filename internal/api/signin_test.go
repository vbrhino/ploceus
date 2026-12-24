package api

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

const (
	issuer = "http://login.test"
	bea    = "0123456789abcdef0123" // the key of who asks in the tests
	token  = bea + ".a-token"
)

func hashed(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// directory holds one approved global admin with a session.
func directory() people.Directory {
	return people.Directory{Admins: map[string]bool{bea: true}, People: map[string]people.Person{bea: {Key: bea, Issuer: issuer, Login: "bea", State: people.Approved,
		Sessions: []people.Session{{Hash: hashed(token), Until: time.Now().Add(time.Hour)}}}}}
}

// signed gives a server its sign-in, with bea on the list, without asking a cluster.
func signed(s *Service) *Service {
	s.People = &people.Cache{Load: func() (people.Directory, error) { return directory(), nil }}
	s.Login = func() (login.Settings, error) {
		return login.Settings{Issuer: issuer, Address: "http://example.com"}, nil // the host of a request of httptest
	}
	return s
}

// request is one of bea's page.
func request(method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

// bare sends a request of the server with that session, or without one.
func bare(s *Service, method, path, body, session string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if session != "" {
		r.Header.Set("Authorization", session)
	}
	Mux(s.Routes()).ServeHTTP(res, r)
	return res
}

// each calls every row of the table, with a body that it takes.
func each(s *Service, call func(r Route, method, path, body string)) {
	paths := strings.NewReplacer("{ns}", "alpha", "{name}", "web", "{kind}", "Deployment", "{repo}", "shop", "{id}", "1")
	for _, r := range s.Routes() {
		body := ""
		if r.Method == http.MethodPost {
			body = `{"action":"` + r.Action + `"}`
			if r.Path == "/api/session" {
				body = `{"code":"c","state":"s","key":"k"}`
			}
		}
		call(r, r.Method, paths.Replace(r.Path), body)
	}
}

// Catches: a new row that is open, or a path that says something of the server to who has no session.
func TestNothingWithoutASession(t *testing.T) {
	calls := cluster(t)
	s := signed(&Service{Audit: &notes{}})
	var open []string
	each(s, func(r Route, method, path, body string) {
		if res := bare(s, method, path, body, ""); res.Code != http.StatusUnauthorized {
			open = append(open, r.Path)
		} else if res.Body.String() != "sign in first\n" {
			t.Errorf("%s: %s", path, res.Body)
		}
	})
	if want := []string{"/api/place", "/api/login", "/api/session"}; !slices.Equal(open, want) {
		t.Errorf("open without a session: %v", open)
	}
	// Nor with something that can't be read, or that only works on a laptop.
	for _, c := range [][2]string{{`{"action":"x"}`, ""}, {`{`, ""}, {`{"action":"connect"}`, ""}, {`{"action":"sleep"}`, "Bearer "}, {`{"action":"sleep"}`, token},
		{`{"action":"sleep"}`, "Basic " + token}, {`{"action":"sleep"}`, "Bearer " + bea + ".other"}, {`{"action":"sleep"}`, "Bearer " + hashed(token)}} {
		if res := bare(s, "POST", "/api/environments/alpha", c[0], c[1]); res.Code != http.StatusUnauthorized {
			t.Errorf("%v: %d %s", c, res.Code, res.Body)
		}
	}
	if made := calls(); made != "" {
		t.Errorf("calls %s", made)
	}
}

// Catches: settings that are missing or wrong, or a server that nobody gave its sign-in, taken as "everybody".
func TestWithoutSettingsNothingIsOpen(t *testing.T) {
	calls := cluster(t)
	wrong := signed(&Service{})
	wrong.Login = func() (login.Settings, error) { return login.Settings{}, errors.New("sign-in is off: no secret") }
	noPeople, noSettings := signed(&Service{}), signed(&Service{})
	noPeople.People, noSettings.Login = nil, nil
	for name, c := range map[string]struct {
		s    *Service
		said string
	}{
		"wrong settings": {wrong, "sign-in is off: no secret\n"},
		"nothing":        {&Service{}, "sign-in is off: this server has none\n"},
		"no people":      {noPeople, "sign-in is off: this server has none\n"},
		"no settings":    {noSettings, "sign-in is off: this server has none\n"},
	} {
		each(c.s, func(r Route, method, path, body string) {
			res := bare(c.s, method, path, body, "Bearer "+token)
			if r.Path == "/api/place" {
				if res.Code != 200 {
					t.Errorf("%s: place %d %s", name, res.Code, res.Body)
				}
			} else if res.Code != http.StatusServiceUnavailable || res.Body.String() != c.said {
				t.Errorf("%s: %s %s: %d %s", name, method, path, res.Code, res.Body)
			}
		})
	}
	if made := calls(); made != "" {
		t.Errorf("calls %s", made)
	}
}

// with gives a server with a directory that a test changed.
func with(change func(*people.Directory), log *notes) *Service {
	s := signed(&Service{Audit: log})
	d := directory()
	change(&d)
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	return s
}

// Catches: a session that goes on for who was blocked, or after the last admin is gone or the provider is another one.
func TestWhatASessionNeeds(t *testing.T) {
	cluster(t)
	block := func(d *people.Directory) {
		p := d.People[bea]
		p.State = people.Blocked
		d.People[bea] = p
		d.People["x"] = people.Person{Key: "x", Issuer: issuer, State: people.Approved}
		d.Admins = map[string]bool{"x": true}
	}
	log := &notes{}
	s := with(block, log)
	res := bare(s, "POST", "/api/environments/alpha", `{"action":"restart","workload":"web"}`, "Bearer "+token)
	want := audit.Entry{Who: "bea", ID: bea, Checked: true, Action: "restart", Env: "alpha", What: "web", Outcome: "refused"}
	if res.Code != 403 || !strings.Contains(res.Body.String(), "aren't approved") || len(log.entries) != 1 || log.entries[0] != want {
		t.Errorf("blocked: %d %s %+v", res.Code, res.Body, log.entries)
	}
	if res := bare(s, "GET", "/api/environments", "", "Bearer "+token); res.Code != 403 {
		t.Errorf("blocked: %d %s", res.Code, res.Body)
	}
	if res := bare(s, "GET", "/api/me", "", "Bearer "+token); res.Code != 200 {
		t.Errorf("who am I: %d %s", res.Code, res.Body)
	}
	log = &notes{}
	s = with(func(d *people.Directory) { d.Admins = map[string]bool{} }, log)
	if res := bare(s, "GET", "/api/environments", "", "Bearer "+token); res.Code != 503 || !strings.Contains(res.Body.String(), "No admin has been named yet") || len(log.entries) != 0 {
		t.Errorf("no admin: %d %s", res.Code, res.Body)
	}
	s = signed(&Service{})
	s.Login = func() (login.Settings, error) { return login.Settings{Issuer: "https://github.com"}, nil }
	if res := bare(s, "GET", "/api/environments", "", "Bearer "+token); res.Code != 401 {
		t.Errorf("another provider: %d %s", res.Code, res.Body)
	}
}

// Catches: a cluster that can't be asked, read as "let them in", or its words told to a stranger.
func TestPeopleThatCantBeReadCloseTheServer(t *testing.T) {
	cluster(t)
	s := signed(&Service{})
	s.People = &people.Cache{Load: func() (people.Directory, error) { return people.Directory{}, errors.New("kubectl: MARK") }}
	res := bare(s, "GET", "/api/environments", "", "Bearer "+token)
	if res.Code != 503 || res.Body.String() != "who may sign in can't be read; try again\n" {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: strangers that keep the server busy asking the provider, without end.
func TestOnlyAFewSignInsAtATime(t *testing.T) {
	cluster(t)
	s := signed(&Service{})
	s.Login = func() (login.Settings, error) { return login.Read("", "") }
	// The settings are asked first: they are what is wrong here.
	if res := bare(s, "POST", "/api/session", `{"code":"c","state":"s","key":"k"}`, ""); res.Code != 503 {
		t.Fatal(res.Code, res.Body)
	}
	release := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { <-release }))
	defer provider.Close()
	var free sync.Once
	defer free.Do(func() { close(release) })
	s = signed(&Service{})
	s.Login = readSettings(t, provider.URL)
	mux := Mux(s.Routes())
	start := func() *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		key := "k"
		mux.ServeHTTP(res, httptest.NewRequest("POST", "/api/session", strings.NewReader(`{"code":"c","state":"`+hashed("state:"+key)+`","key":"`+key+`"}`)))
		return res
	}
	var wg sync.WaitGroup
	for range signInsAtOnce {
		wg.Go(func() { start() })
	}
	kubetest.Eventually(t, "four who sign in", func() bool { return s.signIns.Load() == signInsAtOnce })
	if res := start(); res.Code != 503 || res.Body.String() != "many are signing in at once; try again\n" {
		t.Errorf("the fifth: %d %s", res.Code, res.Body)
	}
	free.Do(func() { close(release) })
	wg.Wait()
	if res := start(); res.Code == 503 {
		t.Errorf("after the others: %d %s", res.Code, res.Body)
	}
}

// readSettings are settings of a provider at that address.
func readSettings(t *testing.T, provider string) func() (login.Settings, error) {
	dir := t.TempDir()
	file, secret := filepath.Join(dir, "login.yaml"), filepath.Join(dir, "client-secret")
	for name, text := range map[string]string{file: "clientID: app\ninsecure: true\naddress: http://example.com\nauthorize: " + provider + "\ntoken: " + provider + "\napi: " + provider + "\n", secret: "s"} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return func() (login.Settings, error) { return login.Read(file, secret) }
}

// Catches: a sign-in offered on a laptop, where there is nobody to be, and a page that can't say who it is there.
func TestALaptopHasNoSignIn(t *testing.T) {
	s := &Service{Laptop: &laptop{}}
	for _, c := range [][2]string{{"/api/login", "{}"}, {"/api/session", `{"code":"c","state":"s","key":"k"}`}, {"/api/signout", "{}"}} {
		if res := ask(s, "POST", c[0], c[1]); res.Code != 409 || res.Body.String() != "there is no sign-in on your own machine\n" {
			t.Errorf("%s: %d %s", c[0], res.Code, res.Body)
		}
	}
	if res := ask(s, "GET", "/api/me", ""); res.Code != 200 || strings.TrimSpace(res.Body.String()) != `{"login":""}` {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a row that was made outside Routes, without the way in, and is open for that.
func TestARowWithoutADoorIsClosed(t *testing.T) {
	rows := signed(&Service{}).Routes()
	for i := range rows {
		rows[i].door = nil
	}
	res := httptest.NewRecorder()
	Mux(rows).ServeHTTP(res, httptest.NewRequest("GET", "/api/environments", nil))
	if res.Code != 503 {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}
