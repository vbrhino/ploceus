package api

// Cleaning up and opening: who may, what it takes, and what is written when.

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// closedAs is alpha in blue with this value of the label and a resourceVersion.
func closedAs(value, person string) string {
	alpha := strings.Replace(env("alpha", "1234abcd-0000", person, "blue", keys["shared"]), `"uid"`, `"resourceVersion":"7","uid"`, 1)
	if value == "" {
		return alpha
	}
	return strings.Replace(alpha, `"labels":{`, `"labels":{"`+kube.ClosedLabel+`":"`+value+`",`, 1)
}

// cleaning is a cluster where alpha is as given and "found" is what is still in it. It gives the server and the calls that
// wrote, in order.
func cleaning(t *testing.T, d people.Directory, alpha string) (s *Service, written func() string) {
	t.Helper()
	calls := world(t, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"get -o json deployments,statefulsets,daemonsets"*) cat "$PLOCEUS_HOME/found" 2>/dev/null || echo '{"items":[]}';;`,
		`*"apply -f -"*) cat >/dev/null; if [ -e "$PLOCEUS_HOME/slow" ]; then : > "$PLOCEUS_HOME/applying"; i=0; while [ ! -f "$PLOCEUS_HOME/go" ] && [ $i -lt 600 ]; do sleep 0.05; i=$((i+1)); done; fi; if [ -e "$PLOCEUS_HOME/meanwhile" ]; then cp "$PLOCEUS_HOME/meanwhile" "$PLOCEUS_HOME/alpha"; fi; if [ -e "$PLOCEUS_HOME/refuses" ]; then echo 'error: the server is away' >&2; exit 1; fi;;`,
		`*"patch configmap "*) if [ -e "$PLOCEUS_HOME/after" ]; then cp "$PLOCEUS_HOME/after" "$PLOCEUS_HOME/people"; fi; echo '{}';;`,
		`*"patch namespace alpha"*) if [ -e "$PLOCEUS_HOME/stuck" ]; then echo 'error: the server is away' >&2; exit 1; fi; for last; do :; done; printf '%s\n' "$last" >> "$PLOCEUS_HOME/patches";;`)
	put(t, "people", storedAs(t, d))
	put(t, "alpha", alpha)
	s, _ = populated()
	// As read from the cluster: only that says whether the object of the global admins was there.
	s.People = &people.Cache{}
	s.Audit = &notes{}
	return s, func() string {
		var wrote []string
		for _, call := range strings.Split(calls(), "\n") {
			if changing.MatchString(call) {
				wrote = append(wrote, call)
			}
		}
		raw, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "patches"))
		_ = os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "patches"))
		return strings.Join(wrote, "\n") + "\n" + string(raw)
	}
}

func opening(s *Service, role string) *httptest.ResponseRecorder {
	return as(s, role, "POST", "/api/environments/alpha", `{"action":"open"}`)
}

func cleanUp(s *Service, role string) *httptest.ResponseRecorder {
	return as(s, role, "POST", "/api/environments/alpha", `{"action":"clean","confirm":"alpha"}`)
}

// Catches: a clean-up of an open environment or of one that a cluster admin closed that doesn't start, or one that runs
// started again, which forgets what it noted.
func TestACleanUpStarts(t *testing.T) {
	for value, starts := range map[string]bool{"": true, "true": true, "cleaning": false, "settling": false, "clean": false} {
		s, written := cleaning(t, everybody(), closedAs(value, keys["owner"]))
		res := cleanUp(s, "owner")
		made := written()
		if res.Code != 200 || strings.Contains(made, `"ploceus.dev/closed":"cleaning"`) != starts {
			t.Errorf("%q: %d %s %s", value, res.Code, res.Body, made)
		}
		if starts && (!strings.Contains(made, `"`+kube.CleanByNote+`":"owner"`) || !strings.Contains(made, `"resourceVersion":"7"`)) {
			t.Errorf("%q: %s", value, made)
		}
	}
}

// Catches: the label off before the environment is whole, or before what opens it came through.
func TestOpenTakesTheLabelOffLast(t *testing.T) {
	s, written := cleaning(t, everybody(), closedAs("clean", keys["owner"]))
	put(t, "refuses", "x")
	if res, made := opening(s, "owner"), written(); res.Code == 200 || strings.Contains(made, "patch namespace") {
		t.Errorf("it failed halfway: %d %s %s", res.Code, res.Body, made)
	}
	put(t, "refuses", "")
	// What the one that stopped left doesn't count.
	put(t, "found", `{"items":[{"kind":"ServiceAccount","metadata":{"name":"developer"}},{"kind":"RoleBinding","metadata":{"name":"developer"}}]}`)
	res, made := opening(s, "owner"), written()
	lines := strings.Split(strings.TrimSpace(made), "\n")
	if res.Code != 200 || !strings.Contains(made, "apply -f -") || !strings.Contains(lines[len(lines)-1], `"ploceus.dev/closed":null`) {
		t.Errorf("%d %s %s", res.Code, res.Body, made)
	}
	if strings.Contains(made, kube.PersonLabel) {
		t.Errorf("the owner stays: %s", made)
	}
}

// Catches: an environment opened by the note of the loop instead of by what is there now, a value that nobody here wrote
// taken off, or one opened while it is being cleaned.
func TestOpenDecidesOnAFreshRead(t *testing.T) {
	for name, c := range map[string]struct{ value, found, said, patch string }{
		"something is back":         {"clean", `{"items":[{"kind":"Pod","metadata":{"name":"bare","creationTimestamp":"2999-01-01T00:00:00Z"}}]}`, "isn't clean yet: pod bare comes back", `"ploceus.dev/closed":"cleaning"`},
		"closed by a cluster admin": {"true", "", "was closed by a cluster admin; clean it up first, or ask a cluster admin to open it", ""},
		"being cleaned":             {"cleaning", `{"items":[{"kind":"Pod","metadata":{"name":"bare"}}]}`, "isn't clean yet: pod bare is still there", ""},
		"almost":                    {"settling", "", "isn't clean yet: it is being cleaned up", ""},
	} {
		s, written := cleaning(t, everybody(), closedAs(c.value, keys["owner"]))
		put(t, "found", c.found)
		if c.found == "" {
			_ = os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "found"))
		}
		res, made := opening(s, "owner"), written()
		if res.Code != 409 || !strings.Contains(res.Body.String(), c.said) || strings.Contains(made, "apply -f -") {
			t.Errorf("%s: %d %s %s", name, res.Code, res.Body, made)
		}
		if strings.Contains(made, "patch namespace") != (c.patch != "") || !strings.Contains(made, c.patch) {
			t.Errorf("%s: %s", name, made)
		}
	}
}

// Catches: an environment taken from an owner who is still there, one of who left opened under their name or by who is no
// admin of the team, or one that stays shared with who the owner chose.
func TestOpenTakesOverOnlyFromWhoLeft(t *testing.T) {
	for name, c := range map[string]struct {
		left        bool
		role, takes string
		status      int
	}{
		"the owner is there":                  {false, "admin", "", 200},
		"the owner left":                      {true, "admin", keys["admin"], 200},
		"a global admin without a role there": {true, "global", "", 409},
	} {
		d := everybody()
		if c.left {
			delete(d.Teams["blue"].Roles, keys["owner"])
		}
		s, written := cleaning(t, d, closedAs("clean", keys["owner"]))
		res, made := opening(s, c.role), written()
		if res.Code != c.status || strings.Contains(made, "apply -f -") != (c.status == 200) {
			t.Errorf("%s: %d %s %s", name, res.Code, res.Body, made)
		}
		taken := strings.Contains(made, `"`+kube.PersonLabel+`":"`+c.takes+`"`) && strings.Contains(made, `"`+kube.OwnerLabel+`":"admin"`) &&
			strings.Contains(made, `"`+kube.SharedAnnotation+`":null`)
		if taken != (c.takes != "") || c.takes == "" && strings.Contains(made, kube.PersonLabel) {
			t.Errorf("%s: %s", name, made)
		}
	}
}

// Catches: the page offering to open what is then refused, or saying nothing of an environment that becomes theirs.
func TestTheListSaysWhatOpeningDoes(t *testing.T) {
	for name, c := range map[string]struct {
		left          bool
		role, takes   string
		refused, told bool
		unknown       bool
	}{
		"the owner":            {false, "owner", "", false, false, false},
		"an admin, owner gone": {true, "admin", "admin", false, true, false},
		"a global admin":       {true, "global", "", true, false, false},
		// Refused too, but nothing says that they left.
		"nothing kept of them": {false, "admin", "", false, false, true},
	} {
		d := everybody()
		if c.left {
			delete(d.Teams["blue"].Roles, keys["owner"])
		}
		if c.unknown {
			delete(d.People, keys["owner"])
		}
		s, _ := cleaning(t, d, closedAs("clean", keys["owner"]))
		body := as(s, c.role, "GET", "/api/environments", "").Body.String()
		if strings.Contains(body, `"ownerLeft":true`) != c.left || strings.Contains(body, `"notOpen":"the owner of environment alpha is out of team blue`) != c.refused ||
			strings.Contains(body, `"takesOver":"`+c.takes+`"`) != c.told {
			t.Errorf("%s: %s", name, body)
		}
	}
}

// Catches: the label taken off although somebody started a clean-up again while the environment was made.
func TestOpenLooksAgainBeforeItTakesTheLabelOff(t *testing.T) {
	s, written := cleaning(t, everybody(), closedAs("clean", keys["owner"]))
	put(t, "meanwhile", closedAs("cleaning", keys["owner"]))
	res, made := opening(s, "owner"), written()
	if res.Code != 409 || !strings.Contains(made, "apply -f -") || strings.Contains(made, "patch namespace") {
		t.Errorf("%d %s %s", res.Code, res.Body, made)
	}
}

// Catches: a list that says nothing of how far a clean-up is, of what is left, or of what to deploy again.
func TestTheListShowsACleanUp(t *testing.T) {
	noted := `"annotations":{"` + kube.LeftNote + `":"pod bare comes back","` + kube.ReposNote + `":"blog,shop",`
	s, _ := cleaning(t, everybody(), strings.Replace(closedAs("cleaning", keys["owner"]), `"annotations":{`, noted, 1))
	body := as(s, "owner", "GET", "/api/environments", "").Body.String()
	for _, want := range []string{`"cleanup":"cleaning"`, `"left":"pod bare comes back"`, `"cleaned":["blog","shop"]`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s: %s", want, body)
		}
	}
}

// Catches: an owner who is a global admin without a role in the team taken for one who left.
func TestAGlobalAdminKeepsWhatTheyOwn(t *testing.T) {
	for _, role := range []string{"global", "admin"} {
		s, written := cleaning(t, everybody(), closedAs("clean", keys["global"]))
		res, made := opening(s, role), written()
		if res.Code != 200 || !strings.Contains(made, `"`+kube.ClosedLabel+`":null`) || strings.Contains(made, kube.PersonLabel) {
			t.Errorf("%s: %d %s %s", role, res.Code, res.Body, made)
		}
	}
}

// Catches: an environment taken from an owner of whom only nothing can be read.
func TestAnOwnerWhoCantBeReadIsNotGone(t *testing.T) {
	owner := keys["owner"]
	for name, damage := range map[string][2]string{
		// The server passes over a person whose object doesn't have their key as its name.
		"the person":              {`"person-` + owner + `"`, `"person-damaged"`},
		"their entry in the team": {`"` + owner + `":"{\"role\":\"member\"}"`, `"` + owner + `":"{"`},
	} {
		s, written := cleaning(t, everybody(), closedAs("clean", owner))
		list := storedAs(t, everybody())
		if !strings.Contains(list, damage[0]) {
			t.Fatal(name, "can't be damaged:", list)
		}
		put(t, "people", strings.Replace(list, damage[0], damage[1], 1))
		k, err := s.keeper()
		if err != nil {
			t.Fatal(err)
		}
		// As the server reads them, not as the test holds them.
		s.People = &people.Cache{K: k, Load: func() (people.Directory, error) { return people.Read(k) }}
		res, made := opening(s, "admin"), written()
		if res.Code != 409 || !strings.Contains(res.Body.String(), "can't be read") || strings.Contains(made, "apply -f -") || strings.Contains(made, "patch namespace") {
			t.Errorf("%s: %d %s %s", name, res.Code, res.Body, made)
		}
	}
}
