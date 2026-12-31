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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

const issuer = "http://login.test"

var (
	bea   = people.Key(issuer, "1") // the key of who asks in the tests
	token = bea + ".a-token"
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
	s.Cluster = func() (string, string, string, string, error) {
		return "https://127.0.0.1:1", "CA", "http", ":18088", nil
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

// terminalBodies are what the rows of a command line take.
var terminalBodies = map[string]string{
	"/api/terminal":         `{"challenge":"` + strings.Repeat("A", 52) + `"}`,
	"/api/terminal/session": `{"code":"c","secret":"s"}`,
	"/api/key":              `{}`,
}

// each calls every row of the table, with a body that it takes.
func each(s *Service, call func(r Route, method, path, body string)) {
	paths := strings.NewReplacer("{ns}", "alpha", "{name}", "web", "{kind}", "Deployment", "{repo}", "shop", "{id}", "1", "{key}", bea, "{team}", "blue")
	for _, r := range s.Routes() {
		body := ""
		if r.Method == http.MethodPost {
			body = `{"action":"` + r.Action + `"}`
			if strings.HasPrefix(r.Path, "/api/people/") {
				body = `{"action":"` + r.Action + `","login":"eve"}`
			}
			if r.Action == "add" {
				body = `{"action":"add","login":"eve","number":"1"}`
			}
			if r.Action == "block" {
				body = `{"action":"block","login":"eve","confirm":"eve"}`
			}
			if r.Path == "/api/me" {
				body = `{"team":"blue"}`
			}
			if strings.HasPrefix(r.Path, "/api/teams/") {
				body = `{"action":"` + r.Action + `","person":"` + bea + `","login":"bea"}`
			}
			if r.Path == "/api/session" {
				body = `{"code":"c","state":"s","key":"k"}`
			}
			if terminal, is := terminalBodies[r.Path]; is {
				body = terminal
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
	if want := []string{"/api/place", "/api/login", "/api/session", "/api/terminal/session"}; !slices.Equal(open, want) {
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
	kubetest.Eventually(t, "four who sign in", func() bool { return s.signIns.asking() == signInsAtOnce })
	if res := start(); res.Code != 503 || res.Body.String() != "many are signing in at once; try again\n" {
		t.Errorf("the fifth: %d %s", res.Code, res.Body)
	}
	free.Do(func() { close(release) })
	wg.Wait()
	if res := start(); res.Code == 503 {
		t.Errorf("after the others: %d %s", res.Code, res.Body)
	}
}

// asking is how many ask the provider.
func (s *signIns) asking() int {
	s.join(noPlaceName)
	return len(s.all)
}

// readSettings are settings of a provider at that address.
func readSettings(t *testing.T, provider string) func() (login.Settings, error) {
	dir := t.TempDir()
	file, secret := filepath.Join(dir, "login.yaml"), filepath.Join(dir, "client-secret")
	for name, text := range map[string]string{file: "clientID: app\ninsecure: true\naddress: https://example.com\nauthorize: " + provider + "\ntoken: " + provider + "\napi: " + provider + "\n", secret: "stand-in-s"} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return func() (login.Settings, error) { return login.Read(file, secret) }
}

// Catches: a sign-in offered on a laptop, where there is nobody to be, and a page that can't say who it is there.
func TestALaptopHasNoSignIn(t *testing.T) {
	s := &Service{Laptop: &laptop{}}
	for _, c := range [][3]string{{"POST", "/api/login", "{}"}, {"POST", "/api/session", `{"code":"c","state":"s","key":"k"}`}, {"POST", "/api/signout", "{}"},
		{"GET", "/api/people", ""}, {"GET", "/api/people/decided", ""}, {"GET", "/api/people/account?name=eve", ""},
		{"POST", "/api/people", `{"action":"add","login":"eve","number":"1"}`}, {"POST", "/api/people/" + bea, `{"action":"approve","login":"eve"}`},
		{"POST", "/api/people/" + bea, `{"action":"refuse","login":"eve"}`}, {"POST", "/api/people/" + bea, `{"action":"unblock","login":"eve"}`},
		{"POST", "/api/people/" + bea, `{"action":"block","login":"eve","confirm":"eve"}`},
		{"GET", "/api/teams", ""}, {"POST", "/api/me", `{"team":"blue"}`},
		{"POST", "/api/teams/blue", `{"action":"drop","person":"` + bea + `","login":"bea"}`},
		{"POST", "/api/terminal", terminalBodies["/api/terminal"]}, {"POST", "/api/terminal/session", terminalBodies["/api/terminal/session"]},
		{"POST", "/api/key", "{}"}} {
		if res := ask(s, c[0], c[1], c[2]); res.Code != 409 || res.Body.String() != "there is no sign-in on your own machine\n" {
			t.Errorf("%s: %d %s", c[1], res.Code, res.Body)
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

// Catches: a row that checks "signed in" in place of "approved", a refusal that looks at what was asked first, a
// stranger who fills the log with what they may not, and a request that is over and still opens something. Refused and
// blocked ones here kept their sessions, as after a change with kubectl.
func TestWhoWaitsCanDoNothing(t *testing.T) {
	calls := cluster(t)
	signedIn := []string{"/api/place", "/api/login", "/api/session", "/api/signout", "/api/terminal/session", "/api/me"}
	anybody := []string{"/api/place", "/api/login", "/api/session", "/api/terminal/session"}
	for name, c := range map[string]struct {
		state string
		age   time.Duration
		said  string
		open  []string
	}{
		// Only who waits picks a team, so they alone have the second row of /api/me.
		"waiting":     {people.Waiting, time.Hour, "you aren't approved for this installation; ask an admin\n", append(slices.Clone(signedIn), "/api/me")},
		"a typo":      {"a typo", time.Hour, "you aren't approved for this installation; ask an admin\n", signedIn},
		"refused":     {people.Refused, time.Hour, "you aren't approved for this installation; ask an admin\n", signedIn},
		"blocked":     {people.Blocked, time.Hour, "you aren't approved for this installation; ask an admin\n", signedIn},
		"expired":     {people.Waiting, 15 * 24 * time.Hour, "sign in first\n", anybody},
		"expired too": {people.Refused, 15 * 24 * time.Hour, "sign in first\n", anybody},
	} {
		log := &notes{}
		s := with(func(d *people.Directory) {
			p := d.People[bea]
			p.State, p.Asked = c.state, time.Now().Add(-c.age).UTC().Format(time.RFC3339)
			p.Decided = p.Asked
			d.People[bea] = p
			d.People["x"] = people.Person{Key: "x", Issuer: issuer, State: people.Approved}
			d.Admins = map[string]bool{"x": true}
		}, log)
		status := http.StatusForbidden
		if len(c.open) == len(anybody) {
			status = http.StatusUnauthorized
		}
		var open []string
		each(s, func(r Route, method, path, body string) {
			if res := bare(s, method, path, body, "Bearer "+token); res.Code != status || res.Body.String() != c.said {
				open = append(open, r.Path)
			}
		})
		if !slices.Equal(open, c.open) {
			t.Errorf("%s may call %v", name, open)
		}
		if made := calls(); c.state == people.Waiting && (len(log.entries) != 0 || strings.Contains(made, "get -o json namespace")) {
			t.Errorf("%s: written down %+v, asked %s", name, log.entries, made)
		}
	}
}

// Catches: names of admins, members or environments, or anything else than the names of teams, told to who waits.
func TestMeTellsAStrangerNothing(t *testing.T) {
	cluster(t)
	s := with(func(d *people.Directory) {
		p := d.People[bea]
		p.State, p.Asked = people.Waiting, "2030-05-06T07:00:00Z" // never over in a test
		d.People[bea] = p
		d.People["x"] = people.Person{Key: "x", Issuer: issuer, State: people.Approved}
		d.Admins = map[string]bool{"x": true}
		d.Teams = map[string]people.Team{"blue": {Roles: map[string]string{"x": people.TeamAdmin}}}
	}, &notes{})
	res := bare(s, "GET", "/api/me", "", "Bearer "+token)
	if want := `{"login":"bea","state":"waiting","since":"2030-05-06T07:00:00Z","teams":["blue"]}` + "\n"; res.Code != 200 || res.Body.String() != want {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a block by a mistyped name, or one without the name once more.
func TestABlockNeedsTheNameOnceMore(t *testing.T) {
	calls := cluster(t)
	log := &notes{}
	s := withEve(signed(&Service{Audit: log}))
	for body, want := range map[string]string{
		`{"action":"block","login":"eve","confirm":"Eve"}`: "type the name of the person to confirm\n",
		`{"action":"block","login":"eve"}`:                 "missing argument: confirm\n",
	} {
		if res := send(s, change{"/api/people/" + eve, body}); res.Code != 400 || res.Body.String() != want {
			t.Errorf("%s: %d %s", body, res.Code, res.Body)
		}
	}
	if made := calls(); made != "" || len(log.entries) != 0 {
		t.Errorf("calls %s, log %+v", made, log.entries)
	}
}

// Catches: anything that isn't a key going to kubectl, and names of people that aren't there pushing into the log.
func TestOnlyAPersonCanBeApproved(t *testing.T) {
	calls := cluster(t)
	log := &notes{}
	s := signed(&Service{Audit: log})
	for path, status := range map[string]int{"/api/people/--all": 400, "/api/people/" + strings.Repeat("0", 20): 404} {
		for _, body := range []string{`{"action":"approve","login":"eve"}`, `{"action":"block","login":"eve","confirm":"eve"}`} {
			if res := send(s, change{path, body}); res.Code != status {
				t.Errorf("%s %s: %d %s", path, body, res.Code, res.Body)
			}
		}
	}
	if made := calls(); made != "" || len(log.entries) != 0 {
		t.Errorf("calls %s, log %+v", made, log.entries)
	}
}

// Catches: a decision that fails and tells what the cluster said, or says that it is done.
func TestADecisionThatCantBeWritten(t *testing.T) {
	cluster(t, `*"get -o json configmaps"*) echo 'MARK: no list' >&2; exit 1;;`)
	for action, noun := range map[string]string{"approve": "approval", "refuse": "refusal", "block": "block", "unblock": "unblock"} {
		body := `{"action":"` + action + `","login":"eve"}`
		if action == "block" {
			body = `{"action":"block","login":"eve","confirm":"eve"}`
		}
		res := send(withEve(signed(&Service{Audit: &notes{}})), change{"/api/people/" + eve, body})
		if res.Code != 503 || res.Body.String() != "the "+noun+" can't be written down; try again\n" {
			t.Errorf("%s: %d %s", action, res.Code, res.Body)
		}
	}
	res := send(withEve(signed(&Service{Audit: &notes{}})), change{"/api/teams/blue", `{"action":"make","person":"` + eve + `","login":"eve"}`})
	if res.Code != 503 || res.Body.String() != "the change of the team can't be written down; try again\n" {
		t.Errorf("a team: %d %s", res.Code, res.Body)
	}
}

// Catches: a list without what tells two alike names apart, a link to github.com for an account of another provider, and
// people in it who don't wait.
func TestTheListOfWhoWaits(t *testing.T) {
	cluster(t)
	for _, provider := range []string{people.GitHub, issuer} {
		s := withEve(signed(&Service{}))
		d, err := s.People.Read()
		if err != nil {
			t.Fatal(err)
		}
		for key, p := range d.People {
			p.Issuer, p.Asked = provider, "2030-05-06T07:00:00Z"
			d.People[key] = p
		}
		s.Login = func() (login.Settings, error) { return login.Settings{Issuer: provider}, nil }
		want := `[{"key":"` + eve + `","name":"eve","number":"666","state":"waiting","since":"2030-05-06T07:00:00Z"`
		if provider == people.GitHub {
			want += `,"profile":"https://github.com/eve"`
		}
		if res := bare(s, "GET", "/api/people", "", "Bearer "+token); res.Code != 200 || res.Body.String() != want+"}]\n" {
			t.Errorf("%s: %d %s", provider, res.Code, res.Body)
		}
	}
}

// Catches: the advice to add the first admin by name only, where the provider can't be asked for the number, and the other
// way around.
func TestNoAdminSaysWhatToRun(t *testing.T) {
	cluster(t)
	for provider, want := range map[string]string{
		people.GitHub: "No admin has been named yet: ploceus people add <name> --admin\n",
		issuer:        "No admin has been named yet: ploceus people add <name> --id <number or sub> --issuer '" + issuer + "' --admin\n",
	} {
		s := signed(&Service{})
		s.Login = func() (login.Settings, error) {
			return login.Settings{Issuer: provider, Address: "http://example.com"}, nil
		}
		s.People = &people.Cache{Load: func() (people.Directory, error) { return people.Directory{}, nil }}
		if res := bare(s, "POST", "/api/login", "{}", ""); res.Code != 503 || res.Body.String() != want {
			t.Errorf("%s: %d %s", provider, res.Code, res.Body)
		}
	}
}

// Catches: rows that share a path, asked about by the laxest of them before the body says which one is meant.
func TestTheStrictestOfAPathAsks(t *testing.T) {
	var needs []Access
	door := func(_ *http.Request, need Access) (Person, error) {
		needs = append(needs, need)
		return Person{}, Problem{http.StatusUnauthorized, "no"}
	}
	for _, order := range [][2]Access{{Approved, Anybody}, {Anybody, Approved}, {Anybody, SignedIn}} {
		rows := []Route{{Method: "GET", Path: "/x", Who: order[0], door: door}, {Method: "GET", Path: "/x", Who: order[1], door: door}}
		Mux(rows).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	}
	if want := []Access{Approved, Approved, SignedIn}; !slices.Equal(needs, want) {
		t.Errorf("asked for %v", needs)
	}
}

// Catches: made-up tokens or codes that fill the output of the server while the people can't be read.
func TestStrangersDontFillTheOutputWhileThePeopleCantBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := signed(&Service{})
		s.People = &people.Cache{Load: func() (people.Directory, error) { return people.Directory{}, errors.New("no list") }}
		mux := Mux(s.Routes())
		got := stderr(t, func() {
			for range 10 {
				for path, body := range map[string]string{"/api/terminal/session": terminalBodies["/api/terminal/session"], "/api/environments": ""} {
					method := http.MethodGet
					if body != "" {
						method = http.MethodPost
					}
					r := httptest.NewRequest(method, path, strings.NewReader(body))
					r.Header.Set("Authorization", "Bearer made-up")
					mux.ServeHTTP(httptest.NewRecorder(), r)
				}
			}
			time.Sleep(time.Minute)
			synctest.Wait()
		})
		if strings.Count(got, "\n") != 11 || !strings.HasSuffix(got, "the people can't be read: 10 more times within the minute\n") {
			t.Errorf("%q", got)
		}
	})
}

// Catches: somebody whom the provider lets through who fills the output while a session can't be written.
func TestASessionThatCantBeWrittenIsCountedInTheOutput(t *testing.T) {
	cluster(t, `*"get -o json configmaps -l ploceus.dev/people"*) exit 1;;`)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/user") {
			_, _ = w.Write([]byte(`{"id":1,"login":"bea"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"a","token_type":"bearer"}`))
	}))
	defer hub.Close()
	s := signed(&Service{})
	s.Login = readSettings(t, hub.URL)
	mux := Mux(s.Routes())
	got := stderr(t, func() {
		for range 12 {
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, httptest.NewRequest("POST", "/api/session", strings.NewReader(`{"code":"c","state":"`+hashed("state:k")+`","key":"k"}`)))
			if res.Code != 503 || res.Body.String() != "the sign-in can't be written down; try again\n" {
				t.Fatal(res.Code, res.Body)
			}
		}
	})
	if strings.Count(got, "a session can't be written:") != 10 {
		t.Errorf("%q", got)
	}
}

// Catches: the stand-in or another provider told as github.com; a stranger who makes the server ask an OpenID provider;
// and a page that gets no answer while the settings can't be read, or a laptop that is told of a sign-in.
func TestPlaceSaysWhereSignInGoes(t *testing.T) {
	var asked atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	defer provider.Close()
	const page = "clientID: app\naddress: https://example.com\n"
	overHTTP := "insecure: true\nauthorize: " + provider.URL + "/a\ntoken: " + provider.URL + "/t\napi: " + provider.URL + "\n"
	const github, plain = `{"cluster":true,"deploys":false,"signIn":"github"}`, `{"cluster":true,"deploys":false}`
	read := func(settings, secret string) func() (login.Settings, error) {
		dir := t.TempDir()
		file, secretFile := filepath.Join(dir, "login.yaml"), filepath.Join(dir, "client-secret")
		for name, text := range map[string]string{file: settings, secretFile: secret} {
			if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := login.Read(file, secretFile); err != nil && secret != "" {
			t.Fatal(err)
		}
		return func() (login.Settings, error) { return login.Read(file, secretFile) }
	}
	for name, c := range map[string]struct{ settings, secret, want string }{
		"github.com":             {page, "s", github},
		"github.com written out": {page + "authorize: https://github.com/login/oauth/authorize\n", "s", github},
		"the stand-in":           {page + overHTTP, "stand-in-s", plain},
		"like GitHub":            {page + "authorize: https://p.example/a\ntoken: https://p.example/t\napi: https://p.example\n", "s", plain},
		"OpenID Connect":         {page + "insecure: true\nissuer: " + provider.URL + "\n", "stand-in-s", plain},
		"settings that fail":     {page, "", plain},
	} {
		s := signed(&Service{})
		s.Login = read(c.settings, c.secret)
		if res := bare(s, "GET", "/api/place", "", ""); res.Code != 200 || strings.TrimSpace(res.Body.String()) != c.want {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Error("the provider was asked", n, "times")
	}
	own := &Service{Laptop: &laptop{}, People: signed(&Service{}).People, Login: read(page, "s")}
	if res := bare(own, "GET", "/api/place", "", ""); strings.Contains(res.Body.String(), "signIn") {
		t.Error("a laptop:", res.Body)
	}
}
