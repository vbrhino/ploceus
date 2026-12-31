package api

// Making an environment on the server: it belongs to who signed in, and to a team.

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// making is a cluster where beta can be made and the lock reads this list; what is made of the Namespace is kept.
func making(t *testing.T, list string, more ...string) (calls, made func() string) {
	calls = cluster(t, append(append(more, `*"create -f -"*) cat >> "$PLOCEUS_HOME/made";;`,
		`*"get -o json configmaps -l ploceus.dev/people"*) echo '`+list+`';;`), noBeta...)...)
	return calls, func() string {
		raw, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "made"))
		return string(raw)
	}
}

// Catches: an environment without its person or team, with the person or the name that was sent, with a name that no
// label or command line takes, or made by who lost their place or whose team went since the door looked.
func TestWhoAnEnvironmentBelongsTo(t *testing.T) {
	for name, c := range map[string]struct {
		login, state, role string
		code               int
		owner              string // of the Namespace; empty: none is made
		said               string
	}{
		"a global admin":   {"bea", "approved", "", 200, "bea", ""},
		"a member":         {"Bea_B[bot]", "approved", "member", 200, "bea-b-bot", ""},
		"a long name":      {strings.Repeat("a", 39) + "-b", "approved", "admin", 200, strings.Repeat("a", 39), ""},
		"no letter":        {"___", "approved", "member", 200, bea, ""},
		"dropped just now": {"bea", "approved", "none", 403, "", "you aren't in team blue"},
		"blocked just now": {"bea", "blocked", "member", 403, "", notApproved},
		"team gone":        {"bea", "approved", "", 400, "", "there is no team blue"},
	} {
		t.Run(name, func(t *testing.T) {
			list := blueList(c.login, c.state, c.role)
			if name == "team gone" {
				list = strings.Replace(list, "team-blue", "team-red", 1)
			}
			calls, made := making(t, list)
			res := create(inBlue(), 20*time.Second)
			doc := made()
			if res.Code != c.code || !strings.Contains(res.Body.String(), c.said) || (c.owner == "") != (doc == "") {
				t.Fatalf("%d %s, made %s, calls %s", res.Code, res.Body, doc, calls())
			}
			if c.owner == "" {
				return
			}
			for _, line := range []string{"kind: Namespace", `ploceus.dev/owner: "` + c.owner + `"`, `ploceus.dev/person: "` + bea + `"`, `ploceus.dev/team: "blue"`} {
				if !strings.Contains(doc, line) {
					t.Errorf("no %s: %s", line, doc)
				}
			}
		})
	}
}

// Catches: a member refused, or somebody who isn't in the team let through to the lock or left out of the log. Who is no
// global admin goes by the roles.
func TestOnlyOfATeamThatOneIsIn(t *testing.T) {
	for role, want := range map[string]int{people.Member: 200, people.TeamAdmin: 200, "": 403} {
		calls, _ := making(t, blueList("bea", "approved", "member"))
		log := &notes{}
		s := with(func(d *people.Directory) {
			d.Admins = map[string]bool{"x": true}
			d.People["x"] = people.Person{Key: "x", Issuer: issuer, State: people.Approved}
			d.Teams = map[string]people.Team{"blue": {Roles: map[string]string{bea: role}}}
		}, log)
		res := create(s, 20*time.Second)
		if made := calls(); res.Code != want || len(log.entries) != 1 || want == 403 && (made != "" || log.entries[0].Outcome != "refused" || log.entries[0].Team != "blue") {
			t.Errorf("%q: %d %s %+v, calls %s", role, res.Code, res.Body, log.entries, made)
		}
	}
}

// Catches: the entry of a change, or of a refused one, about an environment without the team that it belongs to, and one
// from before with a team.
func TestAnEntryHasTheTeamOfTheEnvironment(t *testing.T) {
	was := allowed
	t.Cleanup(func() { allowed = was })
	for team, labels := range map[string]string{"blue": `,"` + kube.TeamLabel + `":"blue"`, "": ""} {
		for _, refuse := range []bool{false, true} {
			cluster(t, `*"get -o json namespace alpha"*) echo '{"metadata":{"name":"alpha","labels":{"`+kube.EnvLabel+`":"true"`+labels+`}}}';;`)
			allowed = func(Person, Route, where) error {
				if refuse {
					return Problem{403, "not yours"}
				}
				return nil
			}
			log := &notes{}
			res := post(signed(&Service{Audit: log}), "alpha", `{"action":"sleep"}`)
			want := audit.Entry{Who: "bea", ID: bea, Checked: true, Action: "sleep", Env: "alpha", Team: team, Outcome: map[bool]string{true: "refused", false: "done"}[refuse]}
			if len(log.entries) != 1 || log.entries[0] != want {
				t.Errorf("%q: %d %s %+v", team, res.Code, res.Body, log.entries)
			}
		}
	}
}

// Catches: a team removed between the look of create and its Namespace, so that an environment belongs to no team.
func TestAnEnvironmentNeverLandsInARemovedTeam(t *testing.T) {
	calls, _ := making(t, blueList("bea", "approved", ""),
		`*"create -f -"*) : > "$PLOCEUS_HOME/began"; sleep 0.5; : > "$PLOCEUS_HOME/there";;`,
		`*"get -o json namespaces -l ploceus.dev/team=blue"*) if [ -f "$PLOCEUS_HOME/there" ]; then echo '{"items":[{"metadata":{"name":"beta"}}]}'; else echo '{"items":[]}'; fi;;`)
	s := inBlue()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- create(s, 20*time.Second) }()
	kubetest.Eventually(t, "the Namespace on its way", func() bool {
		_, err := os.Stat(filepath.Join(os.Getenv("PLOCEUS_HOME"), "began"))
		return err == nil
	})
	removed := send(s, change{"/api/teams/blue", `{"action":"remove"}`})
	res := <-done
	if made := calls(); res.Code != 200 || removed.Code != 400 || !strings.Contains(removed.Body.String(), "has environments") || strings.Contains(made, "delete --raw") {
		t.Errorf("%d %s, removal %d %s, calls %s", res.Code, res.Body, removed.Code, removed.Body, made)
	}
}

// Catches: a lock kept while the variables of a new environment arrive, so that a block waits for minutes.
func TestTheLockIsFreeWhileVariablesArrive(t *testing.T) {
	making(t, blueList("bea", "approved", ""),
		`*" wait "*) : > "$PLOCEUS_HOME/waiting"; i=0; while [ ! -f "$PLOCEUS_HOME/go" ] && [ $i -lt 600 ]; do sleep 0.05; i=$((i+1)); done;;`)
	was := config.Current
	t.Cleanup(func() { config.Current = was })
	config.Current = config.Config{SecretStore: "vault", Variables: map[string]string{"TOKEN": "key"}}
	s := inBlue()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- create(s, 40*time.Second) }()
	at := func(name string) string { return filepath.Join(os.Getenv("PLOCEUS_HOME"), name) }
	kubetest.Eventually(t, "the wait", func() bool { _, err := os.Stat(at("waiting")); return err == nil })
	free := make(chan error, 1)
	go func() { free <- s.People.Hold(t.Context(), people.Itself, func(people.Directory) error { return nil }) }()
	select {
	case err := <-free:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the lock is held during the wait")
	}
	if err := os.WriteFile(at("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := <-done; res.Code != 200 {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a refusal of an environment of somebody else without its reason, or one that the page takes for "needs a
// laptop".
func TestAnEnvironmentOfSomebodyElseSaysWhy(t *testing.T) {
	calls, made := making(t, blueList("bea", "approved", ""),
		`*"get -o json namespace beta"*) echo '{"metadata":{"name":"beta","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"bea","ploceus.dev/person":"other","ploceus.dev/team":"blue"}}}';;`)
	res := create(inBlue(), 20*time.Second)
	if calls := calls(); res.Code != 502 || res.Body.String() != "environment \"beta\" belongs to another person, shown as bea; pick another name\n" || made() != "" || slices.ContainsFunc(strings.Split(calls, "\n"), changing.MatchString) {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, calls)
	}
}

// Catches: a team that isn't there, sent over and over by who is blocked, filling the log, and their try in a team that
// is there left out of it.
func TestWhoIsBlockedIsLoggedOnlyForATeam(t *testing.T) {
	cluster(t)
	for team, want := range map[string]int{"blue": 1, "red": 0} {
		log := &notes{}
		s := with(func(d *people.Directory) {
			p := d.People[bea]
			p.State = people.Blocked
			d.People[bea] = p
			d.People["x"] = people.Person{Key: "x", Issuer: issuer, State: people.Approved}
			d.Admins = map[string]bool{"x": true}
			d.Teams = map[string]people.Team{"blue": {}}
		}, log)
		res := bare(s, "POST", "/api/environments/beta", `{"action":"create","team":"`+team+`"}`, "Bearer "+token)
		if res.Code != 403 || res.Body.String() != notApproved+"\n" || len(log.entries) != want || want == 1 && (log.entries[0].Team != "blue" || log.entries[0].Outcome != "refused") {
			t.Errorf("%s: %d %s %+v", team, res.Code, res.Body, log.entries)
		}
	}
}

// Catches: a Namespace that stays without binding, network policy and quota, because the policy was read only after it
// was made.
func TestNoNamespaceIsMadeWithoutThePolicy(t *testing.T) {
	calls, made := making(t, blueList("bea", "approved", ""), `*"get -o json configmap ploceus-policy"*) echo '{"data":{"sleep-after":"soon"}}';;`)
	res := create(inBlue(), 20*time.Second)
	if calls := calls(); res.Code == 200 || !strings.Contains(res.Body.String(), "ploceus-policy") || made() != "" || slices.ContainsFunc(strings.Split(calls, "\n"), changing.MatchString) {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, calls)
	}
}

// Catches: an environment made while the people can't be read under the lock, or the words of the cluster in the answer.
func TestNothingIsMadeWithoutThePeople(t *testing.T) {
	calls := cluster(t, `*"get -o json configmaps -l ploceus.dev/people"*) echo 'MARK: no list' >&2; exit 1;;`)
	res := create(inBlue(), 20*time.Second)
	if made := calls(); res.Code != 503 || res.Body.String() != "who may sign in can't be read; try again\n" || slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: a new environment without a team or an owner answered as something else than a mistake of the input, and a
// laptop that takes a team for an owner.
func TestANewEnvironmentNeedsATeamOrAnOwner(t *testing.T) {
	calls := cluster(t)
	for name, c := range map[string]struct {
		s          *Service
		body, said string
	}{
		"server, neither": {inBlue(), `{"action":"create"}`, "give a team, or on your own machine an owner\n"},
		"laptop, neither": {&Service{Laptop: &laptop{}}, `{"action":"create"}`, "give a team, or on your own machine an owner\n"},
		"laptop, a team":  {&Service{Laptop: &laptop{}}, `{"action":"create","team":"blue"}`, "give an owner: a team is for the server\n"},
	} {
		res := httptest.NewRecorder()
		Mux(c.s.Routes()).ServeHTTP(res, request("POST", "/api/environments/beta", strings.NewReader(c.body)))
		if made := calls(); res.Code != 400 || res.Body.String() != c.said || made != "" {
			t.Errorf("%s: %d %s, calls %s", name, res.Code, res.Body, made)
		}
	}
}

// Catches: an environment made in the namespace of the ingress controller, or refused as a failure of the cluster.
func TestTheNameOfTheIngressNamespaceIsRefused(t *testing.T) {
	t.Setenv("PLOCEUS_INGRESS", `{"namespace":"beta","labels":{"app":"door"}}`)
	calls, made := making(t, blueList("bea", "approved", ""), "")
	res := create(inBlue(), 20*time.Second)
	if res.Code != 409 || !strings.Contains(res.Body.String(), "it is the namespace of the ingress controller") || strings.Contains(calls(), "create -f -") {
		t.Errorf("%d %s, made %s, calls %s", res.Code, res.Body, made(), calls())
	}
}

// Catches: an environment whose addresses could be of another one, and an answer that names that other one, which who
// asks may not see.
func TestANameThatEndsAnotherIsRefusedWithoutNamingIt(t *testing.T) {
	calls, made := making(t, blueList("bea", "approved", ""),
		`*"get -o json namespaces -l ploceus.dev/env=true"*) echo '{"items":[{"metadata":{"name":"their-beta"}}]}';;`)
	res := create(inBlue(), 20*time.Second)
	if said := res.Body.String(); res.Code != 409 || !strings.Contains(said, "the name beta can't be told apart from another one in addresses; pick another one") ||
		strings.Contains(said, "their") || made() != "" {
		t.Errorf("%d %s, made %s, calls %s", res.Code, said, made(), calls())
	}
}
