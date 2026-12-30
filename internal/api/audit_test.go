package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// notes is a log that keeps what it is told, and marks in the calls of the fake kubectl when.
type notes struct {
	mu      sync.Mutex
	broken  error
	marks   bool
	entries []audit.Entry // as they stand in the log
	begun   []string      // the keys that Begin gave, which hold its moment, by the place of their entry
	lines   []audit.Entry // of what goes to the output only
	stuck   bool          // no entry can be taken out
}

func (n *notes) Drop(key string, _ audit.Entry) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stuck {
		return errors.New("no patch")
	}
	i := slices.Index(n.begun, key)
	if i < 0 {
		return errors.New("no entry of " + key)
	}
	n.entries, n.begun = slices.Delete(n.entries, i, i+1), slices.Delete(n.begun, i, i+1)
	return nil
}

func (n *notes) mark(text string) {
	if !n.marks {
		return
	}
	file, err := os.OpenFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		defer file.Close()
		_, _ = file.WriteString(text + "\n")
	}
}

func (n *notes) Begin(e audit.Entry) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.broken != nil {
		return "", n.broken
	}
	n.mark("BEGIN")
	e.Outcome = "asked"
	// A refusal has no key, so its place in begun stays empty.
	for len(n.begun) < len(n.entries) {
		n.begun = append(n.begun, "")
	}
	key := time.Now().UTC().Format(time.RFC3339Nano) + " " + strconv.Itoa(len(n.entries))
	n.entries, n.begun = append(n.entries, e), append(n.begun, key)
	return key, nil
}

func (n *notes) End(key string, e audit.Entry) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.mark("END")
	n.entries[slices.Index(n.begun, key)] = e
}

func (n *notes) Note(e audit.Entry) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lines = append(n.lines, e)
}

func (n *notes) Refused(e audit.Entry) {
	n.mu.Lock()
	defer n.mu.Unlock()
	e.Outcome = "refused"
	n.entries = append(n.entries, e)
}

// served is the server in the cluster with a log.
func served() *Service { return signed(&Service{Audit: &notes{}}) }

// changing matches the calls by which kubectl changes something.
var changing = regexp.MustCompile(`(^| )(patch|apply|delete|label|annotate|create|rollout restart) `)

// eve is the key of somebody who waits.
var eve = people.Key(issuer, "666")

// withEve is that server, where eve waits.
func withEve(s *Service) *Service {
	d := directory()
	d.People[eve] = people.Person{Key: eve, Issuer: issuer, Subject: "666", Login: "eve", State: people.Waiting,
		Asked: time.Now().UTC().Format(time.RFC3339)}
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	return s
}

type change struct{ path, body string }

// changes are the changes of the server, each with its path and a body that it accepts, and a fake cluster in which each
// does something.
func changes(t *testing.T) (map[string]change, func() string) {
	// The first case that fits answers, so the list of this test goes before that of noBeta.
	calls := cluster(t, append(append([]string{`*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"get -o json namespace alpha"*) cat "$PLOCEUS_HOME/alpha" 2>/dev/null || echo '{"metadata":{"name":"alpha","uid":"1234abcd-0000","labels":{"ploceus.dev/env":"true"}}}';;`}, noBeta...),
		`*"get -o json job d0123456789-1"*) echo '{"metadata":{"name":"d0123456789-1","labels":{"ploceus.dev/environment":"alpha","ploceus.dev/environment-uid":"1234abcd-0000"},"annotations":{}}}';;`,
		`*"get -o json jobs -l ploceus.dev/run"*) echo '{"items":[{"metadata":{"name":"run-1","uid":"abcd1234-0000","resourceVersion":"1"},"spec":{"suspend":true}}]}';;`,
		`*"get -o json pods"*) echo '{"items":[]}';;`,
		`*"get -o json namespaces -l ploceus.dev/team="*) echo '{"items":[]}';;`,
		`*"get -o json namespaces -l"*) echo '{"items":[{"metadata":{"name":"alpha","uid":"1234abcd-0000"}}]}';;`,
		`*"get -o json deployments,statefulsets,daemonsets"*) echo '{"items":[]}';;`, // what a clean-up looks for
		`*"get -o json deployments,statefulsets"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"web"},"spec":{"replicas":1}}]}';;`,
		`*"get -o json configmap ploceus-catalog"*) printf '%s' '{"data":{"shop":"{repository: https://git.example/team/shop, branch: main, teams: [all]}"}}';;`,
		`*"get -o json configmap ploceus-deploys"*) echo '{"metadata":{"resourceVersion":"1"}}';;`,
		`*"get -o json configmap ploceus-repos"*) echo '{"data":{"shop":"{}"}}';;`, servers)...)
	t.Setenv("PLOCEUS_JOB_IMAGE", "registry.local:5000/ploceus/ploceus")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "moby/buildkit")
	all := map[string]change{}
	for _, r := range (signed(&Service{})).Routes() {
		if !r.Changes {
			continue
		}
		body := `{"action":"` + r.Action + `"}`
		switch r.Action {
		case "create":
			body = `{"action":"create","team":"blue"}`
		case "catalog":
			body = `{"action":"catalog","repositories":["example"]}`
		case "limit":
			body = `{"action":"limit","environments":2}`
		case "times":
			body = `{"action":"times","sleepAfter":"4h"}`
		case "set":
			body = `{"action":"set","sleepAfter":"4h","deleteAfter":"9d","warning":"2d","shown":{"sleepAfter":"8h","deleteAfter":"7d","warning":"3d"}}`
		case "restart":
			body = `{"action":"restart","workload":"web"}`
		case "delete", "clean":
			body = `{"action":"` + r.Action + `","confirm":"alpha"}`
		case "deploy":
			body = `{"action":"deploy","repo":"shop"}`
		case "destroy":
			body = `{"action":"destroy","repo":"shop","confirm":"shop"}`
		case "cancel":
			body = `{"action":"cancel","job":"d0123456789-1"}`
		case "stop":
			body = `{"action":"stop","run":"abcd1234"}`
		case "approve":
			body = `{"action":"approve","login":"eve","team":"blue"}`
		case "add":
			body = `{"action":"add","number":"66","login":"eve","team":"blue"}`
		case "refuse", "unblock":
			body = `{"action":"` + r.Action + `","login":"eve"}`
		case "make", "admin", "member", "drop":
			body = `{"action":"` + r.Action + `","person":"` + eve + `","login":"eve"}`
		case "give":
			body = `{"action":"give","person":"` + eve + `","login":"eve","team":"blue","confirm":"alpha"}`
		case "block", "appoint", "dismiss":
			body = `{"action":"` + r.Action + `","login":"eve","confirm":"eve"}`
		case "share", "unshare":
			body = `{"action":"` + r.Action + `","person":"` + eve + `","login":"eve"}`
		}
		ns := "alpha"
		if r.Action == "create" {
			ns = "beta"
		}
		if r.Action == people.Remove {
			body = `{"action":"remove"}`
		}
		all[r.Action] = change{strings.NewReplacer("{ns}", ns, "{key}", eve, "{team}", teamFor(r.Action)).Replace(r.Path), body}
	}
	return all, calls
}

// carl is the other admin of team blue: without one, "member" and "drop" are refused.
var carl = people.Key(issuer, "3")

// teamFor is the team that an action of these tests is about: one that exists, but for the one that is made.
func teamFor(action string) string {
	if action == people.Make {
		return "green"
	}
	return "blue"
}

// roleOf is that of eve in team blue before the action, so that the action has something to do.
func roleOf(action string) string {
	switch action {
	case people.MakeAdmin:
		return people.Member
	case people.MakeMember, people.Drop:
		return people.TeamAdmin
	case "share", "unshare", "give":
		return people.Member
	}
	return ""
}

// stateOf is that of eve before the action.
func stateOf(action string) string {
	switch action {
	case people.Unblock:
		return people.Blocked
	case people.Make, people.MakeAdmin, people.MakeMember, people.Drop, people.Appoint, people.Dismiss, "share", "unshare", "give":
		return people.Approved
	}
	return people.Waiting
}

// eveIs writes the list of the cluster: bea, the admin of everything and of team blue, and eve as the action takes her.
func eveIs(t *testing.T, action string) {
	t.Helper()
	// For sharing alpha is carl's in blue, and for an unshare shared with eve; else it has no person and no team.
	_ = os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "alpha"))
	if action == "share" || action == "unshare" {
		shared := ""
		if action == "unshare" {
			shared = eve
		}
		put(t, "alpha", env("alpha", "1234abcd-0000", carl, "blue", shared))
	}
	if action == "deploy" { // only into an environment of a team
		put(t, "alpha", `{"metadata":{"name":"alpha","uid":"1234abcd-0000","labels":{"ploceus.dev/env":"true","ploceus.dev/team":"blue"}}}`)
	}
	if action == "give" { // a clean one takes the second write only; this fake wouldn't close an open one
		put(t, "alpha", `{"metadata":{"name":"alpha","uid":"1234abcd-0000","labels":{"ploceus.dev/env":"true","ploceus.dev/closed":"clean"}}}`)
	}
	if action == "open" { // of one that is clean; an open one is left as it is
		put(t, "alpha", `{"metadata":{"name":"alpha","uid":"1234abcd-0000","labels":{"ploceus.dev/env":"true","ploceus.dev/closed":"clean"}}}`)
	}
	object := func(name, kind, data string) string {
		return `{"metadata":{"name":"` + name + `","resourceVersion":"1","labels":{"ploceus.dev/people":"` + kind + `"}},"data":{` + data + `}}`
	}
	person := func(key, subject, login, state string) string {
		return object("person-"+key, "person", `"issuer":"`+issuer+`","subject":"`+subject+`","login":"`+login+`","state":"`+state+
			`","team":"blue","asked":"`+time.Now().UTC().Format(time.RFC3339)+`"`)
	}
	blue := `"` + bea + `":"{\"role\":\"admin\"}","` + carl + `":"{\"role\":\"admin\"}"`
	if role := roleOf(action); role != "" {
		blue += `,"` + eve + `":"{\"role\":\"` + role + `\"}"`
	}
	admins := `"` + bea + `":"{}"`
	if action == people.Dismiss {
		admins += `,"` + eve + `":"{}"`
	}
	list := `{"items":[` + person(eve, "666", "eve", stateOf(action)) + `,` + person(bea, "1", "bea", people.Approved) + `,` +
		person(carl, "3", "carl", people.Approved) + `,` +
		object("admins", "admins", admins) + `,` + object("team-blue", "team", blue) + `]}`
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "people"), []byte(list), 0o600); err != nil {
		t.Fatal(err)
	}
}

// eveSees is the server where the directory too has eve as the action takes her, and team blue.
func eveSees(s *Service, action string) *Service {
	d := directory()
	d.People[eve] = people.Person{Key: eve, Issuer: issuer, Subject: "666", Login: "eve", State: stateOf(action), Team: "blue",
		Asked: time.Now().UTC().Format(time.RFC3339)}
	d.People[carl] = people.Person{Key: carl, Issuer: issuer, Subject: "3", Login: "carl", State: people.Approved}
	roles := map[string]string{bea: people.TeamAdmin, carl: people.TeamAdmin}
	if role := roleOf(action); role != "" {
		roles[eve] = role
	}
	d.Teams = map[string]people.Team{"blue": {Roles: roles}}
	if action == people.Dismiss {
		d.Admins[eve] = true
	}
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	return s
}

func send(s *Service, c change) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	Mux(s.Routes()).ServeHTTP(res, request("POST", c.path, strings.NewReader(c.body)))
	return res
}

func post(s *Service, ns, body string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	req := request("POST", "/api/environments/"+ns, strings.NewReader(body))
	Mux(s.Routes()).ServeHTTP(res, req)
	return res
}

// Catches: a change of the table without a trace, or one that is written down only after it happened.
func TestEveryChangeIsLoggedBeforeItHappens(t *testing.T) {
	bodies, calls := changes(t)
	for action, c := range bodies {
		eveIs(t, action)
		log := &notes{marks: true}
		res := send(eveSees(signed(&Service{Audit: log}), action), c)
		made := strings.Split(calls(), "\n")
		begin, end := slices.Index(made, "BEGIN"), slices.Index(made, "END")
		first := slices.IndexFunc(made, changing.MatchString)
		if res.Code != 200 || begin < 0 || first < begin || end < first {
			t.Errorf("%s: %d %s, calls %q", action, res.Code, res.Body, made)
		}
		ns := "alpha"
		if action == "create" {
			ns = "beta"
		}
		want := audit.Entry{Who: "bea", ID: bea, Checked: true, Action: action, Env: ns, Outcome: "done"}
		if action == "create" || action == "deploy" {
			want.Team = "blue"
		}
		if action == "share" || action == "unshare" {
			want.Team, want.Detail = "blue", eve
		}
		if action == "give" {
			want.Detail, want.What = eve+" to team blue", "eve"
		}
		want.What = cmp.Or(want.What, map[string]string{"restart": "web", "deploy": "shop", "destroy": "shop", "cancel": "d0123456789-1", "stop": "abcd1234", "share": "eve", "unshare": "eve",
			"times": "sleep after: 4h"}[action])
		if strings.HasPrefix(c.path, "/api/people/") {
			want.Env, want.What, want.Detail = "", "eve", eve
			// Of who is approved no team was asked for any more.
			if action != people.Unblock && action != people.Appoint && action != people.Dismiss {
				want.Team = "blue"
			}
		}
		if action == "add" {
			want.Env, want.Team, want.What, want.Detail = "", "blue", "eve", people.Key(issuer, "66")
		}
		if strings.HasPrefix(c.path, "/api/teams/") {
			want.Env, want.Team, want.What, want.Detail = "", teamFor(action), "eve", eve
			if action == people.Remove {
				want.What, want.Detail = "", ""
			}
			if action == people.Limit {
				want.What, want.Detail = "environments: 2", ""
			}
		}
		if action == people.Catalog {
			want.What, want.Detail = "example", ""
		}
		if c.path == "/api/shared" {
			want.Env, want.What = "", "shared infra newest"
		}
		if c.path == "/api/policy" {
			want.Env, want.What = "", "sleep after: 4h, delete after: 9d, warning: 2d"
		}
		if len(log.entries) != 1 || log.entries[0] != want {
			t.Errorf("%s: %+v", action, log.entries)
		}
	}
}

// Catches: a change that goes on while the log is full, missing or not there at all.
func TestNothingChangesWithoutALog(t *testing.T) {
	bodies, calls := changes(t)
	for action, c := range bodies {
		for _, s := range []*Service{signed(signed(&Service{})), signed(&Service{Audit: &notes{broken: errors.New("etcd is full")}})} {
			res := send(eveSees(s, action), c)
			if made := calls(); res.Code != 503 || !strings.Contains(res.Body.String(), "nothing was changed") || slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
				t.Errorf("%s: %d %s, calls %s", action, res.Code, res.Body, made)
			}
		}
	}
}

// Catches: the most telling entries missing: who tried what they may not.
func TestARefusalIsLogged(t *testing.T) {
	calls := cluster(t)
	was := allowed
	t.Cleanup(func() { allowed = was })
	allowed = func(Person, Route, where) error { return Problem{http.StatusForbidden, "not yours"} }
	log := &notes{}
	res := post(signed(&Service{Audit: log}), "alpha", `{"action":"restart","workload":"web"}`)
	want := audit.Entry{Who: "bea", ID: bea, Checked: true, Action: "restart", Env: "alpha", What: "web", Outcome: "refused"}
	if made := calls(); res.Code != 403 || len(log.entries) != 1 || log.entries[0] != want || slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
		t.Errorf("%d %s, %+v, calls %s", res.Code, res.Body, log.entries, made)
	}
}

// Catches: names that lead nowhere, sent over and over, pushing real entries out of the ring.
func TestWhatCanNeverHappenIsNotLogged(t *testing.T) {
	cluster(t)
	was := allowed
	t.Cleanup(func() { allowed = was })
	log := &notes{}
	s := eveSees(signed(&Service{Audit: log}), "create")
	for _, refuse := range []bool{false, true} {
		allowed = func(Person, Route, where) error {
			if refuse {
				return Problem{http.StatusForbidden, "not yours"}
			}
			return nil
		}
		for _, c := range [][2]string{{"gone", `{"action":"sleep"}`}, {"alpha", `{"action":"restart","workload":"No"}`},
			{"alpha", `{"action":"delete","confirm":"x"}`}, {"alpha", `{"action":"create","owner":""}`},
			{"beta", `{"action":"create","team":"red"}`}, {"beta", `{"action":"create","owner":"bob","team":"blue"}`}, {"beta", `{"action":"create","owner":"bob"}`}} {
			if res := post(s, c[0], c[1]); res.Code < 400 {
				t.Errorf("%v: %d %s", c, res.Code, res.Body)
			}
		}
	}
	if len(log.entries) != 0 {
		t.Errorf("%+v", log.entries)
	}
}

// Catches: every entry reading "done", or one that holds the text of an error, which may hold a secret.
func TestTheEntrySaysHowItEndedButNotWhy(t *testing.T) {
	cluster(t, `*"get -o json deployments,statefulsets"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"web"},"spec":{"replicas":1}}]}';;`,
		`*"rollout restart"*) echo 'token s3cret is wrong' >&2; exit 1;;`)
	log := &notes{}
	res := post(signed(&Service{Audit: log}), "alpha", `{"action":"restart","workload":"web"}`)
	raw, err := json.Marshal(log.entries)
	if res.Code != 502 || !strings.Contains(res.Body.String(), "s3cret") || err != nil || len(log.entries) != 1 || log.entries[0].Outcome != "failed" || strings.Contains(string(raw), "s3cret") {
		t.Errorf("%d %s, %s", res.Code, res.Body, raw)
	}
}

// Catches: a secret in the log through a field of an input that nobody chose to write down.
func TestAnEntryHoldsOnlyWhatIsTagged(t *testing.T) {
	var rows []Route
	for _, r := range (&Service{Laptop: &laptop{}}).Routes() {
		if r.Method == http.MethodPost {
			rows = append(rows, r)
		}
	}
	chosen := []string{"owner", "repo", "workload", "ref", "job", "run", "login", "team", "person", "sleepAfter", "deleteAfter", "warning", "version", "repositories"}
	var seen []string
	for _, r := range rows {
		body := `{"action":"` + r.Action + `"`
		for name := range fields(r.in) {
			switch name {
			case "environments", "memoryGi", "shown", "noLimit", "deploy": // no text
			case "repositories":
				body += `,"repositories":["mark-repositories"]`
			default:
				body += `,"` + name + `":"mark-` + name + `"`
			}
		}
		if r.Path == "/api/policy" { // it can't be left out
			body += `,"shown":{}`
		}
		same := slices.DeleteFunc(slices.Clone(rows), func(other Route) bool { return other.Path != r.Path })
		_, c, err := read(same, request("POST", "/api/environments/alpha", strings.NewReader(body+"}")))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(entryOf(Person{Login: "bea"}, r, "alpha", c))
		if err != nil {
			t.Fatal(err)
		}
		for name := range fields(r.in) {
			there := strings.Contains(string(raw), "mark-"+name)
			if there != slices.Contains(chosen, name) {
				t.Errorf("%s: field %s in the entry: %v, %s", r.Action, name, there, raw)
			}
			seen = append(seen, name)
		}
	}
	if !slices.Contains(seen, "confirm") {
		t.Errorf("no field that stays out: %v", seen)
	}
}

// Catches: one person who pushes the log out by asking a lot, who is counted for another one, or a change after the
// refusals, another error or an entry that can't be taken out that loses its entry; and a list of who is counted that
// grows without end.
func TestOnePersonIsTurnedAwayIntoOneEntryAnHour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &notes{}
		row := Route{log: log, turnedAway: &lately{}}
		ask := func(times int, who string, err error) {
			for range times {
				_, _ = logged(t.Context(), row, audit.Entry{ID: who}, func(context.Context) (any, error) { return nil, err })
			}
		}
		entries := func(want int, when string) {
			t.Helper()
			if len(log.entries) != want {
				t.Errorf("%s: %d entries, not %d", when, len(log.entries), want)
			}
		}
		ask(20, "bea", tooMany)
		entries(1, "twenty times")
		ask(20, "carl", tooMany)
		entries(2, "of another person")
		first := log.entries[0]
		time.Sleep(time.Second)
		ask(1, "bea", nil)
		entries(3, "a change after it")
		if last := len(log.entries) - 1; log.entries[last].Outcome != "done" || log.begun[last] <= log.begun[0] || log.entries[0] != first {
			t.Errorf("a change after it: %v %+v", log.begun, log.entries)
		}
		ask(2, "bea", noSuchPerson)
		entries(5, "another error")
		time.Sleep(time.Hour - 2*time.Second) // a second short of the hour of the first one
		ask(1, "bea", tooMany)
		entries(5, "within the hour")
		time.Sleep(time.Second)
		ask(2, "bea", tooMany)
		entries(6, "an hour later")
		if len(row.turnedAway.at) != 1 {
			t.Error("still counted:", row.turnedAway.at)
		}
		log.stuck = true
		ask(1, "bea", tooMany)
		entries(7, "can't be taken out")
		if len(log.entries) == 7 && log.entries[6].Outcome != "failed" {
			t.Errorf("%+v", log.entries[6])
		}
	})
}

// Catches: a count that begins anew with every request or is one of each action, or a refusal of the lock that the route doesn't give as the one
// that is counted.
func TestARouteThatIsTurnedAwayKeepsOneEntry(t *testing.T) {
	cluster(t)
	s, log := populated()
	log.broken = nil
	gone, cancel := context.WithCancel(t.Context())
	cancel() // who hung up gets no turn
	for i, role := range []string{"global", "admin", "global", "admin", "global"} {
		body := []string{`{"action":"approve","login":"eve","team":"blue"}`, `{"action":"refuse","login":"eve"}`}[i%2]
		r := httptest.NewRequestWithContext(gone, "POST", "/api/people/"+keys["eve"], strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+keys[role]+".t")
		res := httptest.NewRecorder()
		Mux(s.Routes()).ServeHTTP(res, r)
		if res.Code != 429 {
			t.Fatal(res.Code, res.Body)
		}
	}
	if len(log.entries) != 2 || log.entries[0].Outcome != "failed" || log.entries[1].Outcome != "failed" {
		t.Errorf("%+v", log.entries)
	}
}

// Catches: a count that begins only after the wait for a place that everybody shares, so that one person never reaches
// the limit and fills the ring and the queue; one limit for everybody or one for each action; and a place that is never
// given back, also after a change that ended with an error.
func TestOnePersonHasOnlySoManyChangesInProgress(t *testing.T) {
	bodies, _ := changes(t)
	log := &notes{}
	s := signed(&Service{Audit: log})
	d, carls := directory(), carl+".t"
	d.Admins[carl] = true
	d.People[carl] = people.Person{Key: carl, Issuer: issuer, Login: "carl", State: people.Approved,
		Sessions: []people.Session{{Hash: hashed(carls), Until: time.Now().Add(time.Hour)}}}
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	mux := Mux(s.Routes())
	var waiting sync.WaitGroup
	said := map[int]int{} // by status
	var mu sync.Mutex
	count := func(status int) int {
		mu.Lock()
		defer mu.Unlock()
		return said[status]
	}
	send := func(ctx context.Context, action, session string) *httptest.ResponseRecorder {
		c, res := bodies[action], httptest.NewRecorder()
		r := request("POST", c.path, strings.NewReader(c.body)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+session)
		mux.ServeHTTP(res, r)
		return res
	}
	ask := func(ctx context.Context, action, session string) {
		waiting.Go(func() {
			status := send(ctx, action, session).Code
			mu.Lock()
			defer mu.Unlock()
			said[status]++
		})
	}
	// Where the environment is has been asked: that question waits for a shared place too.
	s.recent.kept = time.Hour
	if _, err := s.isEnvironment(t.Context(), "alpha"); err != nil {
		t.Fatal(err)
	}
	var places []func()
	for range atOnce {
		release, err := s.recent.slot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		places = append(places, sync.OnceFunc(release))
	}
	leave, gone := context.WithCancel(t.Context())
	free := func() {
		for _, release := range places {
			release()
		}
	}
	t.Cleanup(func() { gone(); free(); waiting.Wait() })
	for i := range 3 * changesAtOnce {
		ask(leave, []string{"wake", "sleep"}[i%2], token)
	}
	kubetest.Eventually(t, "the refusals", func() bool { return count(429) == 2*changesAtOnce })
	res := send(t.Context(), "restart", token)
	if res.Code != 429 || res.Body.String() != "you have 20 changes in progress, the most at once; try again when one has ended\n" {
		t.Error("one more:", res.Code, res.Body)
	}
	log.mu.Lock()
	if last := log.lines[len(log.lines)-1]; len(log.entries) != 0 || len(log.lines) != 2*changesAtOnce+1 ||
		last.Action != "change" || last.Outcome != "refused" || last.Who != "bea" || last.What != "restart" {
		t.Errorf("the ring %+v, the output %+v", log.entries, log.lines)
	}
	log.mu.Unlock()
	ask(t.Context(), "wake", carls)
	gone() // those of bea end with an error
	kubetest.Eventually(t, "their end", func() bool {
		s.running.mu.Lock()
		defer s.running.mu.Unlock()
		return s.running.of[bea] == 0 && s.running.of[carl] == 1
	})
	free()
	waiting.Wait()
	if count(200) != 1 || count(429) != 2*changesAtOnce {
		t.Error("another person:", said)
	}
	if res := send(t.Context(), "wake", token); res.Code != 200 || len(s.running.of) != 0 {
		t.Error("after they ended:", res.Code, res.Body, s.running.of)
	}
	log.broken = errors.New("MARK")
	for range changesAtOnce + 1 {
		if res := send(t.Context(), "wake", token); res.Code != 503 {
			t.Fatal("without a log:", res.Code, res.Body)
		}
	}
}

// Catches: who has no key, as on a laptop, held to the limit of one person.
func TestWhoHasNoKeyHasNoLimit(t *testing.T) {
	var count running
	for range changesAtOnce + 1 {
		if _, ok := count.take(""); !ok {
			t.Fatal("refused")
		}
	}
}
