package api

// Who may what: every row of the API, asked by every kind of person.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// The people of these tests, towards the environment alpha of team blue. "left" owns it and is out of the team,
// "elsewhere" is admin of team green.
var (
	roles = []string{"outsider", "member", "shared", "owner", "left", "admin", "elsewhere", "global", "blocked"}
	keys  = func() map[string]string {
		m := map[string]string{}
		for i, name := range append([]string{"eve"}, roles...) {
			m[name] = people.Key(issuer, strconv.Itoa(100+i))
		}
		return m
	}()
)

// everybody is a directory with all of them and eve, who waits.
func everybody() people.Directory {
	d := people.Directory{Admins: map[string]bool{keys["global"]: true}, People: map[string]people.Person{}, Teams: map[string]people.Team{
		"blue": {Roles: map[string]string{keys["member"]: people.Member, keys["shared"]: people.Member, keys["owner"]: people.Member,
			keys["admin"]: people.TeamAdmin}, Blocked: map[string]string{keys["blocked"]: people.TeamAdmin}},
		"green": {Roles: map[string]string{keys["elsewhere"]: people.TeamAdmin}},
	}}
	for name, key := range keys {
		state := map[string]string{"eve": people.Waiting, "blocked": people.Blocked}[name]
		if state == "" {
			state = people.Approved
		}
		d.People[key] = people.Person{Key: key, Issuer: issuer, Login: name, State: state, Team: map[string]string{"eve": "blue"}[name],
			Asked: time.Now().UTC().Format(time.RFC3339), Sessions: []people.Session{{Hash: hashed(key + ".t"), Until: time.Now().Add(time.Hour)},
				{Hash: hashed(key + ".c"), Until: time.Now().Add(time.Hour), For: "terminal"}}}
	}
	return d
}

// populated is a server of all of them, whose audit log takes nothing: a change that is allowed answers 503 and runs not.
func populated() (*Service, *notes) {
	log := &notes{broken: errors.New("full")}
	s := signed(&Service{Audit: log})
	s.People = &people.Cache{Load: func() (people.Directory, error) { return everybody(), nil }}
	return s, log
}

// as asks as one of them.
func as(s *Service, role, method, path, body string) *httptest.ResponseRecorder {
	return bare(s, method, path, body, "Bearer "+keys[role]+".t")
}

// stored is everybody as kubectl lists their ConfigMaps, for what reads past the directory that is kept.
func stored(t *testing.T) string { return storedAs(t, everybody()) }

// storedAs is that of another directory.
func storedAs(t *testing.T, d people.Directory) string {
	t.Helper()
	object := func(name, kind string, data map[string]string) any {
		return map[string]any{"data": data, "metadata": map[string]any{"name": name, "resourceVersion": "1", "labels": map[string]string{"ploceus.dev/people": kind}}}
	}
	admins := map[string]string{}
	for key := range d.Admins {
		admins[key] = `{"by":"installation"}`
	}
	items := []any{object("admins", "admins", admins)}
	for i, name := range append([]string{"eve"}, roles...) {
		p := d.People[keys[name]]
		sessions, err := json.Marshal(p.Sessions)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, object("person-"+p.Key, "person", map[string]string{"issuer": issuer, "subject": strconv.Itoa(100 + i), "login": name,
			"state": p.State, "asked": p.Asked, "team": p.Team, "sessions": string(sessions)}))
	}
	for name, team := range d.Teams {
		entries := map[string]string{}
		for _, roles := range []map[string]string{team.Roles, team.Blocked} {
			for key, role := range roles {
				entries[key] = `{"role":"` + role + `"}`
			}
		}
		switch limits := team.Limits; {
		case limits.Unreadable:
			entries["limits"] = "unreadable"
		case limits.Environments != nil || limits.MemoryGi != nil || limits.SleepAfter != "":
			raw, err := json.Marshal(limits)
			if err != nil {
				t.Fatal(err)
			}
			entries["limits"] = string(raw)
		}
		if chosen := team.Choice.Repositories; chosen != nil {
			entries["catalog"] = strings.Join(chosen, ", ")
		}
		items = append(items, object("team-"+name, "team", entries))
	}
	raw, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// env is a Namespace of an environment; a label that is empty isn't there.
func env(name, uid, person, team, shared string) string {
	labels := `"` + kube.EnvLabel + `":"true","` + kube.OwnerLabel + `":"olga"`
	for label, value := range map[string]string{kube.PersonLabel: person, kube.TeamLabel: team} {
		if value != "" {
			labels += `,"` + label + `":"` + value + `"`
		}
	}
	return `{"metadata":{"name":"` + name + `","uid":"` + uid + `","labels":{` + labels + `},"annotations":{"` + kube.SharedAnnotation + `":"` + shared + `"}}}`
}

// put writes a file that the fake cluster reads; no text takes it away.
func put(t *testing.T, name, text string) {
	t.Helper()
	path := filepath.Join(os.Getenv("PLOCEUS_HOME"), name)
	err := os.WriteFile(path, []byte(text), 0o600)
	if err == nil && text == "" {
		err = os.Remove(path)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// world is a cluster with alpha, of owner in blue and shared with shared, a beta of who is elsewhere in green, and a
// Job of alpha. Each is a file, which a test can change.
func world(t *testing.T, more ...string) (calls func() string) {
	absent := func(kind, file string) string {
		return `if [ -e "$PLOCEUS_HOME/` + file + `" ]; then cat "$PLOCEUS_HOME/` + file + `"; else echo 'Error from server (NotFound): ` + kind + ` not found' >&2; exit 1; fi;;`
	}
	calls = cluster(t, append(more,
		`*"get -o json namespace alpha"*) `+absent("namespaces", "alpha"),
		`*"get -o json namespace beta"*) `+absent("namespaces", "beta"),
		`*"get -o json namespaces -l"*) printf '{"items":['; c=; for f in alpha beta; do [ ! -e "$PLOCEUS_HOME/$f" ] || { printf %s "$c"; cat "$PLOCEUS_HOME/$f"; c=,; }; done; printf ']}';;`,
		`*"get -o json job `+jobID+`"*) `+absent("jobs.batch", "job"),
		`*"get -o json job "*) echo 'Error from server (NotFound): jobs.batch not found' >&2; exit 1;;`,
		`*"get -o json jobs -l"*) printf '{"items":['; cat "$PLOCEUS_HOME/job"; printf ']}';;`)...)
	t.Setenv("PLOCEUS_JOB_IMAGE", "platform")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "buildkit")
	put(t, "alpha", env("alpha", "1234abcd-0000", keys["owner"], "blue", keys["shared"]))
	put(t, "beta", env("beta", "5678abcd-0000", keys["elsewhere"], "green", ""))
	put(t, "job", aJob(jobID, "1234abcd-0000", ""))
	return calls
}

// open are the rows that anybody uses, or who is signed in.
var open = []string{"GET /api/place", "POST /api/login", "POST /api/session", "POST /api/signout", "POST /api/terminal/session",
	"GET /api/me", "POST /api/me"}

func rowName(r Route) string { return strings.TrimSpace(r.Method + " " + r.Path + " " + r.Action) }

// address and body are a request that a row takes.
func address(r Route) string {
	key := keys["eve"]
	return strings.NewReplacer("{ns}", "alpha", "{name}", "web", "{kind}", "Deployment", "{repo}", "shop", "{id}", jobID, "{key}", key, "{team}", "blue").Replace(r.Path) + queries[r.Path]
}

// queries are those of the rows that check theirs before they ask who it is.
var queries = map[string]string{"/api/policy/deletions": "?sleepAfter=8h&deleteAfter=7d&warning=3d"}

func bodyOf(r Route) string {
	if r.Method != http.MethodPost {
		return ""
	}
	if terminal, is := terminalBodies[r.Path]; is {
		return terminal
	}
	fields := map[string]string{
		"create": `,"team":"blue"`, "restart": `,"workload":"web"`, "deploy": `,"repo":"shop"`, "destroy": `,"repo":"shop","confirm":"shop"`,
		"cancel": `,"job":"` + jobID + `"`, "delete": `,"confirm":"alpha"`, "clean": `,"confirm":"alpha"`,
		"give":    `,"person":"` + keys["member"] + `","login":"member","team":"blue","confirm":"alpha"`,
		"approve": `,"login":"eve","team":"blue"`, "refuse": `,"login":"eve"`, "block": `,"login":"eve","confirm":"eve"`, "unblock": `,"login":"eve"`,
		"add": `,"login":"eve","number":"1"`, "appoint": `,"login":"eve","confirm":"eve"`, "dismiss": `,"login":"eve","confirm":"eve"`,
		"catalog": `,"repositories":[]`,
		"set":     `,"sleepAfter":"8h","deleteAfter":"7d","warning":"3d","shown":{"sleepAfter":"8h","deleteAfter":"7d","warning":"3d"}`,
	}[r.Action]
	switch {
	case r.Action == "share" || r.Action == "unshare":
		fields = `,"person":"` + keys["member"] + `","login":"member"`
	case strings.HasPrefix(r.Path, "/api/teams/") && r.Action == people.Make:
		fields = `,"person":"` + keys["eve"] + `","login":"eve"`
	case strings.HasPrefix(r.Path, "/api/teams/") && r.Action != people.Remove && r.Action != people.Limit && r.Action != people.Catalog: // somebody who is in the team
		fields = `,"person":"` + keys["member"] + `","login":"member"`
	}
	return `{"action":"` + r.Action + `"` + fields + `}`
}

// Catches: a wrong right on a row or in the table, or a cell that nobody thought of.
func TestEveryRightOfEveryRole(t *testing.T) {
	// In the order of roles. 503: allowed to change, and stopped for want of a log; 409: only on a laptop.
	const (
		approved = "200 200 200 200 200 200 200 200 403"
		laptop   = "409 409 409 409 409 409 409 409 403"
		see      = "404 200 200 200 404 200 404 200 403"
		change   = "404 403 503 503 404 503 404 503 403"
		own      = "404 403 403 503 404 503 404 503 403"
		times    = "404 403 403 403 404 503 404 503 403"
		global   = "403 403 403 403 403 403 403 503 403"
		// Of who waits for blue, of somebody who is in blue, and the lists.
		applicant = "403 403 403 403 403 503 404 503 403"
		teammate  = "403 403 403 403 403 503 403 503 403"
		listing   = "403 403 403 403 403 200 200 200 403"
		reading   = "403 403 403 403 403 403 403 200 403" // of global admins only
	)
	const one, ns = "/api/environments/{ns}", "POST /api/environments/{ns} "
	table := map[string]string{
		"GET /api/catalog": approved, "GET /api/catalog/organisations": approved, "GET /api/teams": approved, "GET /api/environments": approved, "GET /api/jobs": approved,
		"GET /api/branches": laptop, ns + "connect": laptop, ns + "disconnect": laptop,
		"GET /api/jobs/{id}": see, "GET " + one: see, "GET " + one + "/logs/{name}": see, "GET " + one + "/yaml/{kind}/{name}": see,
		"GET " + one + "/deploylog/{repo}": see,
		ns + "create":                      "403 503 503 503 403 503 403 503 403",
		ns + "persist":                     times, ns + "unpersist": times, ns + "times": times,
		ns + "extend": change, ns + "sleep": change, ns + "wake": change, ns + "restart": change, ns + "deploy": change,
		ns + "destroy": change, ns + "cancel": change,
		ns + "give":   global,
		ns + "delete": own, ns + "share": own, ns + "unshare": own, ns + "clean": own, ns + "open": own,
		"GET /api/people/account": "403 403 403 403 403 403 403 400 403", "POST /api/people add": global,
		"GET /api/people": listing, "GET /api/people/decided": listing, "GET /api/audit": listing,
		"GET /api/policy": reading, "GET /api/policy/deletions": reading, "POST /api/policy set": global,
		"GET /api/shared": reading, "POST /api/shared install": global, "POST /api/shared cancel": global,
		"POST /api/people/{key} approve": applicant, "POST /api/people/{key} refuse": applicant, "POST /api/people/{key} block": global,
		"POST /api/people/{key} unblock": global,
		"POST /api/people/{key} appoint": global, "POST /api/people/{key} dismiss": global,
		"POST /api/teams/{team} make": global, "POST /api/teams/{team} admin": teammate, "POST /api/teams/{team} member": teammate,
		"POST /api/teams/{team} drop": teammate, "POST /api/teams/{team} remove": global, "POST /api/teams/{team} limit": global, "POST /api/teams/{team} catalog": teammate,
		// Of the session of a page and of a terminal in turn: the other kind gets 403, see below.
		"POST /api/terminal": approved, "POST /api/key": approved,
	}
	// The session that a row takes, when not that of the page, and one of the wrong kind for it.
	kinds := map[string][2]string{"POST /api/terminal": {".t", ".c"}, "POST /api/key": {".c", ".t"}}
	// What stands in a list, and who of these may see it.
	sees := []string{"member", "shared", "owner", "admin", "global"}
	lists := map[string]struct {
		mark string
		by   []string
	}{
		"GET /api/environments": {`"name":"alpha"`, sees}, "GET /api/jobs": {jobID, sees},
		"GET /api/people": {`"name":"eve"`, []string{"admin", "global"}}, "GET /api/people/decided": {`"name":"member"`, []string{"admin", "global"}},
	}

	world(t, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"create token person-"*) echo '{"spec":{"expirationSeconds":3600},"status":{"token":"a-key"}}';;`,
		`*"configmap ploceus-audit-0"*) echo '{"items":[{"metadata":{"name":"ploceus-audit-0"}}]}';;`)
	put(t, "people", stored(t))
	s, _ := populated()
	rows := s.Routes()
	cells := 0
	for i, role := range roles {
		person := keys["owner"]
		if role == "left" {
			person = keys["left"]
		}
		put(t, "alpha", env("alpha", "1234abcd-0000", person, "blue", keys["shared"]))
		s, _ := populated()
		for _, r := range rows {
			if slices.Contains(open, rowName(r)) {
				continue
			}
			want, listed := table[rowName(r)]
			if !listed {
				t.Fatalf("no line in this table for %s", rowName(r))
			}
			res := as(s, role, r.Method, address(r), bodyOf(r))
			if kind, is := kinds[rowName(r)]; is {
				res = bare(s, r.Method, address(r), bodyOf(r), "Bearer "+keys[role]+kind[0])
				if wrong := bare(s, r.Method, address(r), bodyOf(r), "Bearer "+keys[role]+kind[1]); wrong.Code != 403 {
					t.Errorf("%s, %s, the other kind of session: %d %s", rowName(r), role, wrong.Code, wrong.Body)
				}
			}
			if strconv.Itoa(res.Code) != strings.Fields(want)[i] {
				t.Errorf("%s, %s: %d %s", rowName(r), role, res.Code, res.Body)
			}
			if l, is := lists[rowName(r)]; is && res.Code == 200 && strings.Contains(res.Body.String(), l.mark) != slices.Contains(l.by, role) {
				t.Errorf("%s, %s: %s", rowName(r), role, res.Body)
			}
			cells++
		}
	}
	if want := len(table) * len(roles); cells != want {
		t.Errorf("tried %d cells of %d: a line has no row", cells, want)
	}
}

// Catches: a row that somebody forgot to give a right, or one that is opened to everybody without notice.
func TestEveryRowHasARight(t *testing.T) {
	var opened []string
	for _, s := range []*Service{signed(&Service{}), {Laptop: &laptop{}}} {
		opened = nil
		for _, r := range s.Routes() {
			if r.Right == people.RightNone {
				t.Errorf("without a right: %s", rowName(r))
			}
			if r.Right == people.RightOpen {
				opened = append(opened, rowName(r))
			}
		}
		if !slices.Equal(opened, open) {
			t.Errorf("open: %v", opened)
		}
	}
}

// Catches: a row without a right that anybody gets through, a global admin and a laptop included.
func TestARowWithoutARightIsRefused(t *testing.T) {
	calls := world(t)
	server, _ := populated()
	for name, s := range map[string]*Service{"a global admin": server, "a laptop": {Laptop: &laptop{}}} {
		rows := s.Routes()
		for i := range rows {
			rows[i].Right = people.RightNone
		}
		mux := Mux(rows)
		for _, r := range rows {
			body := bodyOf(r)
			if r.Path == "/api/me" || r.Path == "/api/session" {
				body = map[string]string{"/api/me": `{"team":"blue"}`, "/api/session": `{"code":"c","state":"s","key":"k"}`}[r.Path]
			}
			if r.Action == "create" && s.Laptop != nil {
				body = `{"action":"create","owner":"olga"}`
			}
			if s.Laptop == nil && r.Laptop {
				continue // what needs a laptop is answered before anything is asked
			}
			res := httptest.NewRecorder()
			req := httptest.NewRequest(r.Method, address(r), strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+keys["global"]+".t")
			mux.ServeHTTP(res, req)
			if res.Code != http.StatusForbidden || res.Body.String() != "nobody may do that\n" {
				t.Errorf("%s, %s: %d %s", rowName(r), name, res.Code, res.Body)
			}
		}
	}
	if made := calls(); slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
		t.Errorf("calls %s", made)
	}
}

// Catches: a refusal that doesn't say whom to ask, or that says it of another right.
func TestARefusalSaysWhomToAsk(t *testing.T) {
	world(t)
	s, _ := populated()
	for _, c := range []struct{ role, action, said string }{
		{"member", `"sleep"`, "environment alpha is of olga: ask them to share it with you, or an admin of team blue"},
		{"member", `"delete","confirm":"alpha"`, "only the owner of environment alpha and the admins of team blue may do that"},
		{"owner", `"persist"`, "only an admin of team blue decides when environment alpha sleeps and is deleted, and whether it is kept"},
	} {
		if res := as(s, c.role, "POST", "/api/environments/alpha", `{"action":`+c.action+`}`); res.Code != 403 || res.Body.String() != c.said+"\n" {
			t.Errorf("%s: %d %s", c.action, res.Code, res.Body)
		}
	}
}

// Catches: input that can't be read answered as a want of the right, and written down as refused.
func TestWrongInputIsSaidBeforeTheRight(t *testing.T) {
	world(t)
	s, _ := populated()
	log := &notes{}
	s.Audit = log
	res := as(s, "outsider", "POST", "/api/environments/alpha", `{"action":"create","team":"blue","owner":"olga"}`)
	if res.Code != 400 || !strings.Contains(res.Body.String(), "leave out the owner") || len(log.entries) != 0 {
		t.Errorf("%d %s, %+v", res.Code, res.Body, log.entries)
	}
}

// Catches: a list, a job or a team of somebody else, or the answer that was kept for a global admin.
func TestAListHasNothingOfOthers(t *testing.T) {
	world(t)
	put(t, "beta", env("beta", "5678abcd-0000", keys["owner"], "blue", ""))
	s, _ := populated()
	s.recent.kept = time.Hour
	same := func(global, other string) bool { return global == other }
	nothing := func(_, other string) bool { return other == "[]\n" }
	// About who asks alone: no word of anybody else.
	alone := func(_, other string) bool { return !strings.Contains(other, keys["global"]) }
	// By row, what who is in another team gets right after a global admin asked the same.
	cases := map[string]func(global, other string) bool{
		"GET /api/catalog":               same, // the same for everybody
		"GET /api/catalog/organisations": same, // of the values, the same for everybody with a team
		"GET /api/branches":              same, // the same for everybody
		"GET /api/environments":          nothing,
		"GET /api/jobs":                  nothing,
		"POST /api/terminal":             alone,
		"POST /api/key":                  alone,
		"GET /api/jobs/{id}":             func(_, other string) bool { return other == noJob(jobID).Error()+"\n" },
		"GET /api/teams": func(_, other string) bool {
			return strings.HasPrefix(other, `[{"name":"green"`) && !strings.Contains(other, "blue")
		},
	}
	for _, r := range s.Routes() {
		if r.Right != people.RightEach {
			continue
		}
		leaks, listed := cases[rowName(r)]
		if !listed {
			t.Errorf("no case of what may leak for %s", rowName(r))
			continue
		}
		first := as(s, "global", r.Method, address(r), bodyOf(r))
		second := as(s, "elsewhere", r.Method, address(r), bodyOf(r))
		if !leaks(first.Body.String(), second.Body.String()) {
			t.Errorf("%s: %d %s, then %d %s", rowName(r), first.Code, first.Body, second.Code, second.Body)
		}
	}
}

// Catches: a different status, word or name for what is hidden than for what isn't there.
func TestHiddenIsAsAbsent(t *testing.T) {
	const one = "/api/environments/alpha"
	cancel := `{"action":"cancel","job":"` + jobID + `"}`
	nobody := strings.Repeat("0", 20)
	teamed := func(person string) string { return `{"action":"member","person":"` + person + `","login":"eve"}` }
	for name, c := range map[string]struct {
		role, method, path, body string
		// what takes the thing away, or the request for one that isn't there
		gone         string
		path2, body2 string
		status       int
	}{
		"an environment": {"elsewhere", "GET", one, "", "alpha", one, "", 404},
		"its logs":       {"elsewhere", "GET", one + "/logs/web", "", "alpha", one + "/logs/web", "", 404},
		"its YAML":       {"elsewhere", "GET", one + "/yaml/Deployment/web", "", "alpha", one + "/yaml/Deployment/web", "", 404},
		"its deploy log": {"elsewhere", "GET", one + "/deploylog/shop", "", "alpha", one + "/deploylog/shop", "", 404},
		"a change":       {"elsewhere", "POST", one, `{"action":"sleep"}`, "alpha", one, `{"action":"sleep"}`, 404},
		"a cancel":       {"elsewhere", "POST", one, cancel, "alpha", one, cancel, 404},
		"a Job":          {"elsewhere", "GET", "/api/jobs/" + jobID, "", "job", "/api/jobs/" + jobID, "", 404},
		"a person": {"elsewhere", "POST", "/api/people/" + keys["eve"], `{"action":"refuse","login":"eve"}`, "",
			"/api/people/" + nobody, `{"action":"refuse","login":"eve"}`, 404},
		"somebody for a team": {"admin", "POST", "/api/teams/blue", teamed(keys["elsewhere"]), "", "/api/teams/blue", teamed(nobody), 404},
	} {
		t.Run(name, func(t *testing.T) {
			world(t)
			s, _ := populated()
			hidden := as(s, c.role, c.method, c.path, c.body)
			if c.gone != "" {
				put(t, c.gone, "")
			}
			s, _ = populated()
			absent := as(s, c.role, c.method, c.path2, c.body2)
			if hidden.Code != c.status || absent.Code != c.status || hidden.Body.String() != absent.Body.String() {
				t.Errorf("hidden %d %s, absent %d %s", hidden.Code, hidden.Body, absent.Code, absent.Body)
			}
		})
	}
}

// Catches: a cancel that says that the Job of another environment exists, or that asks about that environment and names
// it to who may see it.
func TestTheJobOfAnotherEnvironmentIsUnknown(t *testing.T) {
	calls := world(t)
	// beta is one of blue too: its owner is admin there, so the owner of alpha may see it and not change it.
	put(t, "beta", env("beta", "5678abcd-0000", keys["admin"], "blue", ""))
	put(t, "job", strings.Replace(aJob(jobID, "5678abcd-0000", ""), `environment":"alpha"`, `environment":"beta"`, 1))
	s, _ := populated()
	s.Audit = &notes{}
	res := as(s, "owner", "POST", "/api/environments/alpha", `{"action":"cancel","job":"`+jobID+`"}`)
	if made := calls(); res.Code != 404 || res.Body.String() != noJob(jobID).Error()+"\n" || strings.Contains(made, " patch job ") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: a name that is free or taken told apart by a stranger of the environment: who has it, or that it is deleted
// or no environment at all. Who sees it keeps the sentences.
func TestATakenNameSaysNothingToWhoMayNotSee(t *testing.T) {
	const taken = "the name beta is taken; pick another one\n"
	other := env("beta", "5678abcd-0000", keys["elsewhere"], "green", "")
	for name, c := range map[string]struct {
		namespace string
		status    int
		said      string
	}{
		"of another team": {other, 409, taken},
		"being deleted":   {strings.Replace(other, `"name":"beta",`, `"name":"beta","deletionTimestamp":"2030-01-01T00:00:00Z",`, 1), 409, taken},
		"no environment":  {`{"metadata":{"name":"beta"}}`, 409, taken},
		"no environment, with the labels of a teammate": {strings.Replace(env("beta", "5678abcd-0000", keys["owner"], "blue", ""), `"`+kube.EnvLabel+`":"true",`, "", 1), 409, taken},
		"of a teammate": {env("beta", "5678abcd-0000", keys["owner"], "blue", ""), 502,
			"environment \"beta\" belongs to another person, shown as olga; pick another name\n"},
	} {
		t.Run(name, func(t *testing.T) {
			person := func(who, subject string) string {
				return `{"metadata":{"name":"person-` + who + `","resourceVersion":"1","labels":{"ploceus.dev/people":"person"}},"data":{"issuer":"` +
					issuer + `","subject":"` + subject + `","login":"m","state":"approved"}}`
			}
			member := keys["member"]
			list := `{"items":[` + person(member, "102") + `,{"metadata":{"name":"team-blue","resourceVersion":"1","labels":{"ploceus.dev/people":"team"}},"data":{"` +
				member + `":"{\"role\":\"member\"}"}}]}`
			calls := world(t, `*"get -o json configmaps -l ploceus.dev/people"*) echo '`+list+`';;`,
				`*"get -o json configmap ploceus-policy"*) echo '{"data":{}}';;`)
			put(t, "beta", c.namespace)
			s, _ := populated()
			s.Audit = &notes{}
			res := as(s, "member", "POST", "/api/environments/beta", `{"action":"create","team":"blue"}`)
			if made := calls(); res.Code != c.status || res.Body.String() != c.said || slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
				t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
			}
		})
	}
}

// Catches: a name that is taken told with the role of when the door looked, not with that of the lock.
func TestATakenNameGoesByTheRoleUnderTheLock(t *testing.T) {
	lost := everybody()
	door := everybody()
	door.Teams["green"].Roles[keys["member"]] = people.TeamAdmin
	calls := world(t, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"get -o json configmap ploceus-policy"*) echo '{"data":{}}';;`)
	put(t, "people", storedAs(t, lost))
	s, _ := populated()
	s.Audit = &notes{}
	s.People = &people.Cache{Load: func() (people.Directory, error) { return door, nil }}
	res := as(s, "member", "POST", "/api/environments/beta", `{"action":"create","team":"blue"}`)
	if made := calls(); res.Code != 409 || res.Body.String() != "the name beta is taken; pick another one\n" || slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: who is blocked learns which names exist.
func TestWhoIsBlockedLearnsNoNames(t *testing.T) {
	world(t)
	s, _ := populated()
	there := as(s, "blocked", "GET", "/api/environments/alpha", "")
	gone := as(s, "blocked", "GET", "/api/environments/nothing", "")
	if there.Code != 403 || there.Body.String() != notApproved+"\n" || gone.Code != 403 || gone.Body.String() != there.Body.String() {
		t.Errorf("%d %s, %d %s", there.Code, there.Body, gone.Code, gone.Body)
	}
}

// Catches: an environment with half a place that opens, or a share that counts for who left the team, is of another
// team, or is no key.
func TestHalfALabelAndAStaleShareOpenNothing(t *testing.T) {
	for name, c := range map[string]struct {
		person, team, shared, role string
		status                     int
	}{
		"only a person":             {keys["owner"], "", "", "owner", 404},
		"only a team":               {"", "blue", "", "admin", 404},
		"neither, global":           {"", "", "", "global", 200},
		"shared with who left":      {keys["owner"], "blue", keys["left"], "left", 404},
		"shared with another team":  {keys["owner"], "blue", keys["elsewhere"], "elsewhere", 404},
		"a share among other texts": {keys["owner"], "blue", "x, ," + keys["shared"], "shared", 200},
	} {
		world(t)
		put(t, "alpha", env("alpha", "1234abcd-0000", c.person, c.team, c.shared))
		s, _ := populated()
		if res := as(s, c.role, "GET", "/api/environments/alpha", ""); res.Code != c.status {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: a list that doesn't say what may be done, one that leaves "may" out when that is nothing, so the page can't
// tell, or one that names whom it is shared with to who can't delete it, or a text that is no key among them.
func TestTheListSaysWhatMayBeDone(t *testing.T) {
	world(t)
	put(t, "alpha", env("alpha", "1234abcd-0000", keys["owner"], "blue", "nonsense,"+keys["shared"]))
	with := `"shared":[{"key":"` + keys["shared"] + `","name":"shared"}]`
	for role, want := range map[string]struct {
		may    string
		shared bool
	}{
		"member": {`"may":[]`, false}, "shared": {`"may":["change"]`, false}, "owner": {`"may":["change","own"]`, true},
		"admin": {`"may":["change","own","times"]`, true}, "global": {`"may":["change","own","times"]`, true},
	} {
		s, _ := populated()
		res := as(s, role, "GET", "/api/environments", "")
		body := res.Body.String()
		owner := strings.Contains(body, `"person":"`+keys["owner"]+`"`)
		if res.Code != 200 || !strings.Contains(body, `"team":"blue",`+want.may) || strings.Contains(body, with) != want.shared || owner != want.shared || strings.Contains(body, "nonsense") {
			t.Errorf("%s: %d %s", role, res.Code, body)
		}
	}
	res := ask(&Service{Laptop: &laptop{}}, "GET", "/api/environments", "")
	if body := res.Body.String(); res.Code != 200 || !strings.Contains(body, `"name":"alpha"`) || strings.Contains(body, `"may"`) ||
		strings.Contains(body, `"team"`) || strings.Contains(body, `"shared"`) {
		t.Errorf("laptop: %d %s", res.Code, body)
	}
}

// Catches: a change that goes on with the right of before the wait, or a refusal there that isn't written down.
func TestTheRightIsAskedAgainAfterTheWait(t *testing.T) {
	for name, c := range map[string]struct {
		meanwhile func(t *testing.T, s *Service, gone *bool)
		status    int
		team      string
	}{
		"the Namespace changes hands": {func(t *testing.T, _ *Service, _ *bool) {
			put(t, "alpha", env("alpha", "1234abcd-0000", keys["elsewhere"], "green", ""))
		}, 404, "green"},
		"the environment is closed": {func(t *testing.T, _ *Service, _ *bool) {
			put(t, "alpha", shutAlpha())
		}, 409, "blue"},
		"the person is blocked": {func(_ *testing.T, s *Service, gone *bool) {
			*gone = true
			_ = s.People.Decide(t.Context(), people.Decision{}, time.Now()) // whatever it says, the next question reads the people anew
		}, 403, "blue"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := world(t)
			log := &notes{}
			gone := false // written before the slots are free, read after
			s, _ := populated()
			s.Audit = log
			s.People = &people.Cache{Load: func() (people.Directory, error) {
				d := everybody()
				if gone {
					p := d.People[keys["owner"]]
					p.State = people.Blocked
					d.People[keys["owner"]] = p
				}
				return d, nil
			}}
			s.recent.kept = time.Hour
			as(s, "owner", "GET", "/api/environments/alpha", "") // what says where alpha is, is kept: the wait comes later
			var release []func()
			for range atOnce {
				free, err := s.recent.slot(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				release = append(release, free)
			}
			was := allowed
			t.Cleanup(func() { allowed = was })
			passed, once := make(chan struct{}), sync.Once{}
			allowed = func(who Person, row Route, at where) error {
				defer once.Do(func() { close(passed) })
				return was(who, row, at)
			}
			done := make(chan *httptest.ResponseRecorder)
			go func() { done <- as(s, "owner", "POST", "/api/environments/alpha", `{"action":"sleep"}`) }()
			<-passed
			c.meanwhile(t, s, &gone)
			calls()
			for _, free := range release {
				free()
			}
			res := <-done
			if made := calls(); res.Code != c.status || len(log.entries) != 1 || log.entries[0].Outcome != "refused" || log.entries[0].Team != c.team ||
				slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
				t.Errorf("%d %s, %+v, calls %s", res.Code, res.Body, log.entries, made)
			}
		})
	}
}

// Catches: a change that waits for a second slot while it holds one, so that eight at once never end.
func TestChangesDoNotWaitForEachOther(t *testing.T) {
	world(t)
	s, _ := populated()
	s.Audit = &notes{}
	s.recent.kept = time.Nanosecond // nothing is kept, so every kept question takes a slot
	for range atOnce - 1 {
		free, err := s.recent.slot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer free()
	}
	ctx, leave := context.WithTimeout(context.Background(), 10*time.Second)
	defer leave()
	res := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/environments/alpha", strings.NewReader(`{"action":"sleep"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+keys["owner"]+".t")
	Mux(s.Routes()).ServeHTTP(res, req)
	if res.Code != 200 {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a change that is made in the name of who asked before the wait, such as a cancel with their old name.
func TestAChangeRunsAsThePersonAfterTheWait(t *testing.T) {
	calls := world(t)
	renamed := false
	s, _ := populated()
	s.Audit = &notes{}
	s.People = &people.Cache{Load: func() (people.Directory, error) {
		d := everybody()
		if renamed {
			p := d.People[keys["owner"]]
			p.Login = "olga-now"
			d.People[keys["owner"]] = p
		}
		return d, nil
	}}
	s.recent.kept = time.Hour
	as(s, "owner", "GET", "/api/environments/alpha", "") // what says where alpha is, is kept: the wait comes later
	var release []func()
	for range atOnce {
		free, err := s.recent.slot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		release = append(release, free)
	}
	was := allowed
	t.Cleanup(func() { allowed = was })
	passed, once := make(chan struct{}), sync.Once{}
	allowed = func(who Person, row Route, at where) error {
		defer once.Do(func() { close(passed) })
		return was(who, row, at)
	}
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		done <- as(s, "owner", "POST", "/api/environments/alpha", `{"action":"cancel","job":"`+jobID+`"}`)
	}()
	<-passed
	renamed = true
	_ = s.People.Decide(t.Context(), people.Decision{}, time.Now()) // whatever it says, the next question reads the people anew
	calls()
	for _, free := range release {
		free()
	}
	res := <-done
	if made := calls(); res.Code != 200 || !strings.Contains(made, "olga-now") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: a list that names nobody it is shared with, or half of it, because the people couldn't be read.
func TestAListFailsWithoutThePeople(t *testing.T) {
	world(t)
	s, _ := populated()
	broken := false
	s.People = &people.Cache{Load: func() (people.Directory, error) {
		if broken {
			return people.Directory{}, errors.New("MARK: gone")
		}
		return everybody(), nil
	}}
	was := allowed
	t.Cleanup(func() { allowed = was })
	allowed = func(who Person, row Route, at where) error {
		if !broken && at.ns == "alpha" { // past the door, at the list
			_ = s.People.Decide(t.Context(), people.Decision{}, time.Now())
			broken = true
		}
		return was(who, row, at)
	}
	if res := as(s, "owner", "GET", "/api/environments", ""); res.Code != 503 || strings.Contains(res.Body.String(), "alpha") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: who sees an environment that couldn't be read told nothing, or who sees only others told of it.
func TestOnlyWhoSeesWhatCantBeReadIsTold(t *testing.T) {
	stamp := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	activity := `{"items":[{"metadata":{"namespace":"alpha"},"data":{"last":"` + stamp(-90*24*time.Hour) + `","delete-at":"` + stamp(48*time.Hour) + `"}}]}`
	const some, ask = "some environments couldn't be read; the output of the server says which\n", "some environments couldn't be read; ask an admin\n"
	for name, broken := range map[string]string{
		"its volumes":   `*"-n alpha get -o json persistentvolumeclaims"*) echo 'MARK' >&2; exit 1;;`,
		"the deletions": `*"get -o json configmaps --all-namespaces"*) echo 'MARK' >&2; exit 1;;`,
	} {
		world(t, broken, `*"get -o json configmaps --all-namespaces"*) echo '`+activity+`';;`)
		for role, want := range map[string]int{"owner": 502, "global": 502, "elsewhere": map[string]int{"its volumes": 200, "the deletions": 502}[name]} {
			s, _ := populated()
			var res *httptest.ResponseRecorder
			stderr(t, func() { res = as(s, role, "GET", "/api/environments", "") })
			// Who isn't a global admin can't read the output of the server.
			if res.Code != want || want == 502 && res.Body.String() != map[bool]string{true: some, false: ask}[role == "global"] {
				t.Errorf("%s, %s: %d %s", name, role, res.Code, res.Body)
			}
		}
	}
}

// Catches: lists and logs that are filtered before they are kept, so each person asks the cluster.
func TestTwoPeopleAskTheClusterOnce(t *testing.T) {
	calls := world(t, `*"get -o json namespaces -l"*) sleep 0.3; printf '{"items":['; cat "$PLOCEUS_HOME/alpha"; printf ']}';;`)
	s, _ := populated()
	s.recent.kept = time.Hour
	for path, once := range map[string][]string{
		"/api/environments":  {"get -o json namespaces -l"},
		"/api/jobs/" + jobID: {"get -o json namespaces -l", "get -o json job "},
	} {
		s.recent.drop()
		calls()
		var wg sync.WaitGroup
		for _, role := range []string{"member", "owner"} {
			wg.Go(func() {
				if res := as(s, role, "GET", path, ""); res.Code != 200 {
					t.Errorf("%s: %d %s", path, res.Code, res.Body)
				}
			})
		}
		wg.Wait()
		made := calls()
		for _, call := range once {
			// A log reads its Job once to say who may have it, and once with its output.
			want := 1
			if call == "get -o json job " {
				want = 2
			}
			if n := strings.Count(made, call); n != want {
				t.Errorf("%s: %d times %q: %s", path, n, call, made)
			}
		}
	}
}

// Catches: the error of an environment of somebody else in the answer, or one that nobody is told of.
func TestTheErrorOfAHiddenEnvironmentStaysInTheOutput(t *testing.T) {
	labels := map[string]string{kube.PersonLabel: keys["owner"], kube.TeamLabel: "blue"}
	now := kubetest.Aged(labels, nil)
	kubetest.Expiring(t, now, "true", map[string]string{
		"last": kubetest.Stamp(time.Now().Add(-16 * kubetest.Day)), "delete-at": kubetest.Stamp(time.Now().Add(2 * kubetest.Day))})
	broken := `#!/bin/sh
case "$*" in
  *"-n alpha get"*persistentvolumeclaims*) echo 'MARK: no volumes of alpha' >&2; exit 1;;
esac
exec "$KUBECTL" "$@"`
	dir := t.TempDir()
	path := os.Getenv("PATH")
	fake, _, _ := strings.Cut(path, ":")
	t.Setenv("KUBECTL", filepath.Join(fake, "kubectl"))
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(broken), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+path)
	const some = "some environments couldn't be read; the output of the server says which\n"
	for role, want := range map[string]struct {
		status int
		body   string
	}{"global": {502, some}, "member": {502, "some environments couldn't be read; ask an admin\n"}, "elsewhere": {200, "[]\n"}} {
		s, _ := populated()
		var res *httptest.ResponseRecorder
		printed := stderr(t, func() { res = as(s, role, "GET", "/api/environments", "") })
		body := res.Body.String()
		if res.Code != want.status || !strings.Contains(body, want.body) || strings.Contains(body, "MARK") || !strings.Contains(printed, "MARK: no volumes of alpha") {
			t.Errorf("%s: %d %s, printed %s", role, res.Code, body, printed)
		}
	}
}

// stderr is what run writes to the output of the server.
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
	out, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// Catches: a refusal of the lists of people that names global admins only.
func TestWhoMaySeeWhoIsLetIn(t *testing.T) {
	err := allowed(Person{}, Route{Right: people.RightPeopleList}, where{})
	if err == nil || err.Error() != "only admins may see who is let in" {
		t.Error(err)
	}
}
