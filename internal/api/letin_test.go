package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

// provider points a server at a provider that speaks like GitHub, and counts what it is asked.
func provider(t *testing.T, s *Service, answer http.HandlerFunc) (asked *atomic.Int32) {
	t.Helper()
	asked = &atomic.Int32{}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		answer(w, r)
	}))
	t.Cleanup(hub.Close)
	s.Login = func() (login.Settings, error) {
		return login.Settings{Issuer: issuer, Address: "http://example.com", API: hub.URL}, nil
	}
	return asked
}

func lookedUp(s *Service, role, name string) *httptest.ResponseRecorder {
	return as(s, role, "GET", "/api/people/account?name="+name, "")
}

// Catches: the account of another provider, a key or a state that isn't that of the account, a token sent along, and
// markup or a second line of the provider passed on.
func TestTheAccountOfAName(t *testing.T) {
	s, _ := populated()
	provider(t, s, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/eve" || r.Header.Get("Authorization") != "" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":100,"login":"eve\n<b>","created_at":"2011-01-25T18:44:36Z"}`))
	})
	res := lookedUp(s, "global", "eve")
	want := `{"key":"` + keys["eve"] + `","name":"eve \u003cb\u003e","number":"100","made":"2011-01-25T18:44:36Z","state":"waiting"}`
	if res.Code != 200 || strings.TrimSpace(res.Body.String()) != want {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a name that goes elsewhere in the address, or a provider asked for who may not ask.
func TestWhatIsNotAskedOfTheProvider(t *testing.T) {
	s, _ := populated()
	asked := provider(t, s, func(http.ResponseWriter, *http.Request) {})
	for _, name := range []string{"", "a%2F..%2Fb", "a%3Fx", strings.Repeat("a", 40)} {
		if res := lookedUp(s, "global", name); res.Code != 400 || !strings.Contains(res.Body.String(), "is not a name at GitHub") {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
	for _, role := range []string{"member", "admin"} {
		if res := lookedUp(s, role, "eve"); res.Code != 403 {
			t.Errorf("%s: %d %s", role, res.Code, res.Body)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Error("asked", n)
	}
}

// Catches: a provider asked that has no such question.
func TestAnOpenIDProviderGivesNoAccount(t *testing.T) {
	s, _ := populated()
	if res := lookedUp(s, "global", "eve"); res.Code != 400 || !strings.Contains(res.Body.String(), "give its sub yourself") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: the status of the provider passed on, which the page reads as its own, or a refusal without a way on.
func TestAProviderThatDoesNotAnswer(t *testing.T) {
	for status, why := range map[int]string{403: "asked too often", 429: "asked too often", 401: "can't be asked about eve", 500: "can't be asked about eve"} {
		s, _ := populated()
		provider(t, s, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		res := lookedUp(s, "global", "eve")
		if body := res.Body.String(); res.Code != 502 || !strings.Contains(body, why) || !strings.Contains(body, `give the number instead, which is the "id" at http://`) ||
			!strings.HasSuffix(strings.TrimSpace(body), "/users/eve") || strings.Contains(body, "--id") {
			t.Errorf("%d: %d %s", status, res.Code, body)
		}
	}
	s, _ := populated()
	provider(t, s, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
	if res := lookedUp(s, "global", "eve"); res.Code != 400 || res.Body.String() != "GitHub has no account eve\n" {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a lookup that goes on after who asked hung up.
func TestALookupStopsWithWhoAsks(t *testing.T) {
	s, _ := populated()
	stopped := make(chan bool, 1)
	ctx, hangUp := context.WithCancel(context.Background())
	provider(t, s, func(_ http.ResponseWriter, r *http.Request) {
		hangUp()
		select {
		case <-r.Context().Done():
			stopped <- true
		case <-time.After(5 * time.Second):
			stopped <- false
		}
	})
	req := request("GET", "/api/people/account?name=eve", nil)
	req.Header.Set("Authorization", "Bearer "+keys["global"]+".t")
	Mux(s.Routes()).ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
	if !<-stopped {
		t.Error("the provider was still asked")
	}
}

func added(t *testing.T, s *Service, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	return posted(t, s, role, "/api/people", `{"action":"add",`+body+`}`)
}

// Catches: a number kept in another form than the sign-in keeps it, an answer that doesn't say what holds now, and a log
// that doesn't say who let whom in.
func TestLettingInIsAnsweredAndWrittenDown(t *testing.T) {
	s, written := cleaning(t, everybody(), closedAs("", keys["owner"]))
	log := &keyed{}
	s.Audit = log
	res := added(t, s, "global", `"number":"066","login":"new","team":"blue"`)
	key := people.Key(issuer, "66")
	entry := log.entries[0]
	if res.Code != 200 || strings.TrimSpace(res.Body.String()) != `{"result":"let in","role":"member"}` || !strings.Contains(written(), "team-blue") ||
		entry.Action != "add" || entry.What != "new" || entry.Team != "blue" || entry.Detail != key || entry.Who != "global" || entry.Outcome != "done" {
		t.Errorf("%d %s, %+v\n%s", res.Code, res.Body, entry, written())
	}
	for _, role := range []string{"member", "admin"} {
		res = added(t, s, role, `"number":"66","login":"new","team":"blue"`)
		entry = log.entries[len(log.entries)-1]
		if res.Code != 403 || entry.Outcome != "refused" || entry.Detail != key || entry.Who != role {
			t.Errorf("%s: %d %s, %+v", role, res.Code, res.Body, entry)
		}
	}
}

// Catches: somebody kept who can't be: a number that no sign-in has, a name of two lines, or a team that isn't one.
func TestWhatCantBeLetIn(t *testing.T) {
	s, written := cleaning(t, everybody(), closedAs("", keys["owner"]))
	for body, said := range map[string]string{
		`"number":"abc","login":"new"`:                                 "the number of an account is a number above 0",
		`"number":"0","login":"new"`:                                   "the number of an account is a number above 0",
		`"number":"","login":"new"`:                                    "missing argument: number",
		`"number":"5","login":""`:                                      "missing argument: login",
		`"number":"5","login":"a\nb"`:                                  "give the name of the account",
		`"number":"5","login":"` + strings.Repeat("a", 61) + `"`:       "give the name of the account",
		`"number":"5","login":"new","team":"No Team"`:                  "invalid team",
		`"number":"5","login":"new","team":"red"`:                      "there is no team red",
		`"number":"5","login":"new","issuer":"https://elsewhere.test"`: "issuer",
	} {
		if res := added(t, s, "global", body); res.Code != 400 || !strings.Contains(res.Body.String(), said) {
			t.Errorf("%s: %d %s", body, res.Code, res.Body)
		}
	}
	if strings.TrimSpace(written()) != "" {
		t.Error(written())
	}
}

// Catches: a sub of an OpenID provider read as a number, or one that no sign-in can have.
func TestASubOfAnOpenIDProvider(t *testing.T) {
	s, _ := cleaning(t, everybody(), closedAs("", keys["owner"]))
	s.Login = func() (login.Settings, error) {
		return login.Settings{Issuer: issuer, Address: "http://example.com", OpenID: issuer}, nil
	}
	log := &keyed{}
	s.Audit = log
	if res := added(t, s, "global", `"number":"010","login":"new"`); res.Code != 200 || log.entries[0].Detail != people.Key(issuer, "010") {
		t.Errorf("%d %s %+v", res.Code, res.Body, log.entries)
	}
	if res := added(t, s, "global", `"number":" x","login":"new"`); res.Code != 400 || !strings.HasPrefix(res.Body.String(), "a sub is ") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: no link to the page at GitHub, a date made up where none was said, and a request that expired shown as waiting.
func TestTheAccountAtGitHub(t *testing.T) {
	d := everybody()
	for key, p := range d.People {
		p.Issuer = people.GitHub
		d.People[key] = p
	}
	old := people.Key(people.GitHub, "5")
	d.People[old] = people.Person{Key: old, Issuer: people.GitHub, Login: "old", State: people.Waiting, Asked: "2000-01-02T03:04:05Z"}
	s, _ := populated()
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	provider(t, s, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"id":5,"login":"old"}`)) })
	api := s.Login
	s.Login = func() (login.Settings, error) {
		settings, err := api()
		settings.Issuer = people.GitHub
		return settings, err
	}
	res := lookedUp(s, "global", "old")
	want := `{"key":"` + old + `","name":"old","number":"5","profile":"https://github.com/old"}`
	if res.Code != 200 || strings.TrimSpace(res.Body.String()) != want {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}
