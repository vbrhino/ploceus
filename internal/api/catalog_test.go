package api

// Which team gets which repository of the catalog.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// catalogued is a server of everybody, with these also a member of team green, on the cluster of world with the catalog
// that the file "catalog" holds.
func catalogued(t *testing.T, alsoGreen ...string) (s *Service, calls func() string) {
	calls = world(t, `*"get -o json configmap ploceus-catalog"*) cat "$PLOCEUS_HOME/catalog";;`,
		`*"create -f -"*) cat > /dev/null;;`,
		`*"get -o json configmap ploceus-deploys"*) echo '{"metadata":{"resourceVersion":"1"}}';;`,
		`*"--dry-run=server"*) printf 2030-01-01T00:00:00Z;;`)
	d := everybody()
	for _, role := range alsoGreen {
		d.Teams["green"].Roles[keys[role]] = people.Member
	}
	s = signed(&Service{Audit: &notes{}})
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	s.recent.kept = time.Hour
	return s, calls
}

// listing writes the catalog: an entry for each name, with that line about its teams.
func listing(t *testing.T, teams map[string]string) {
	t.Helper()
	data := map[string]string{}
	for name, line := range teams {
		data[name] = "repository: https://git.example/team/" + name + "\nbranch: main\n" + line
	}
	raw, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		t.Fatal(err)
	}
	put(t, "catalog", string(raw))
}

// Catches: a repository or the name of a team shown to who is in none of its teams, also because the answer that is kept
// for everybody was cut down for the one who asked before, or because each is asked for anew.
func TestEachGetsTheCatalogOfTheirTeams(t *testing.T) {
	want := map[string]string{
		"member":   "five[blue] four[all] one[blue]",
		"shared":   "five[blue] four[all] one[blue] two[green]", // in blue and in green
		"outsider": "",
		"global":   "five[blue,secret] four[all] none[] one[blue] three[] two[green]",
	}
	order := []string{"member", "shared", "outsider", "global"}
	for range 2 {
		s, calls := catalogued(t, "shared")
		listing(t, map[string]string{"one": "teams: [blue]", "two": "teams: [green]", "three": "teams: blue", "four": "teams: [secret, all]",
			"five": "teams: [blue, secret]", "none": ""})
		for _, role := range order {
			res := as(s, role, "GET", "/api/catalog", "")
			var items []Item
			if err := json.Unmarshal(res.Body.Bytes(), &items); err != nil {
				t.Fatal(role, res.Code, res.Body)
			}
			got := []string{}
			for _, i := range items {
				got = append(got, i.Name+"["+strings.Join(i.Teams, ",")+"]")
			}
			if strings.Join(got, " ") != want[role] || role != "global" && strings.Contains(res.Body.String(), "secret") {
				t.Errorf("%s after %v: %s", role, order, res.Body)
			}
		}
		if n := strings.Count(calls(), "configmap ploceus-catalog"); n != 1 {
			t.Errorf("asked %d times", n)
		}
		slices.Reverse(order)
	}
}

// Catches: a deploy into an environment of a team that may not get the repository, also by a global admin; a Job made
// although it is refused; or a refusal that tells who can't see the repository that it is there.
func TestTheTeamOfTheEnvironmentDecidesADeploy(t *testing.T) {
	const deploy = `{"action":"deploy","repo":"shop"}`
	blue := func() string { return env("alpha", "1234abcd-0000", keys["owner"], "blue", "") }
	teamless := func() string { return env("alpha", "1234abcd-0000", "", "", "") }
	const (
		unknown = `"shop" is not in the catalog`
		other   = "environment alpha is of team blue, which may not deploy shop; a cluster admin adds blue to its teams in the catalog"
		noTeam  = "the server deploys only into environments of a team, which alpha isn't; on your own machine: ploceus deploy <folder> -n alpha"
	)
	for name, c := range map[string]struct {
		role, teams string
		env         func() string
		code        int
		says        string
	}{
		"of the team":                    {"owner", "teams: [blue]", blue, 200, ""},
		"of every team":                  {"owner", "teams: [all]", blue, 200, ""},
		"a member, of another team":      {"owner", "teams: [green]", blue, 409, other},
		"a team admin, of another team":  {"admin", "teams: [green]", blue, 409, other},
		"a global admin, of another":     {"global", "teams: [green]", blue, 409, other},
		"an environment without a team":  {"global", "teams: [blue]", teamless, 409, noTeam},
		"without a team, for every team": {"global", "teams: [all]", teamless, 409, noTeam},
		"no teams, a global admin":       {"global", "", blue, 409, "add teams:"},
		"not seen":                       {"owner", "teams: [secret]", blue, 404, unknown},
		"not seen, no teams":             {"owner", "", blue, 404, unknown},
		"not seen, a wrong entry":        {"owner", "teams: [secret]\ncredential: nothing", blue, 404, unknown},
		"not there":                      {"owner", "absent", blue, 404, unknown},
	} {
		t.Run(name, func(t *testing.T) {
			s, calls := catalogued(t, "owner", "admin")
			if c.teams == "absent" {
				listing(t, nil)
			} else {
				listing(t, map[string]string{"shop": c.teams})
			}
			put(t, "alpha", c.env())
			put(t, "job", "") // none of the repository runs
			res := as(s, c.role, "POST", "/api/environments/alpha", deploy)
			made := calls()
			said := strings.TrimSpace(res.Body.String())
			if res.Code != c.code || strings.Contains(made, "create -f -") != (c.code == http.StatusOK) ||
				c.code == http.StatusNotFound && said != c.says || !strings.Contains(said, strings.ReplaceAll(c.says, "<", `\u003c`)) && !strings.Contains(said, c.says) {
				t.Errorf("%d %s, calls %s", res.Code, said, made)
			}
		})
	}
}

// Catches: a closed page that ends a deploy which began, at the read of the team.
func TestADeployGoesOnWhenThePageIsClosed(t *testing.T) {
	calls := world(t, `*"get -o json configmap ploceus-catalog"*) : > "$PLOCEUS_HOME/began"; sleep 0.3; cat "$PLOCEUS_HOME/catalog";;`,
		`*"create -f -"*) cat > /dev/null;;`,
		`*"get -o json configmap ploceus-deploys"*) echo '{"metadata":{"resourceVersion":"1"}}';;`,
		`*"--dry-run=server"*) printf 2030-01-01T00:00:00Z;;`)
	listing(t, map[string]string{"shop": "teams: [blue]"})
	put(t, "job", "")
	s := signed(&Service{Audit: &notes{}})
	s.People = &people.Cache{Load: func() (people.Directory, error) { return everybody(), nil }}
	ctx, leave := context.WithCancel(context.Background())
	req := httptest.NewRequest("POST", "/api/environments/alpha", strings.NewReader(`{"action":"deploy","repo":"shop"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+keys["global"]+".t")
	res, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(done)
		Mux(s.Routes()).ServeHTTP(res, req)
	}()
	kubetest.Eventually(t, "the read of the catalog", func() bool {
		_, err := os.Stat(filepath.Join(os.Getenv("PLOCEUS_HOME"), "began"))
		return err == nil
	})
	leave()
	<-done
	if made := calls(); res.Code != http.StatusOK || !strings.Contains(made, "create -f -") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: a deploy that goes by the team of the environment or the entry as they were a moment ago, from an answer that
// is kept for the page.
func TestADeployGoesByWhatIsThereNow(t *testing.T) {
	for name, change := range map[string]func(*testing.T){
		"the team of the environment": func(t *testing.T) { put(t, "alpha", env("alpha", "1234abcd-0000", keys["owner"], "green", "")) },
		"the entry":                   func(t *testing.T) { listing(t, map[string]string{"shop": "teams: [green]"}) },
	} {
		t.Run(name, func(t *testing.T) {
			s, calls := catalogued(t)
			listing(t, map[string]string{"shop": "teams: [blue]"})
			put(t, "job", "") // one that runs would refuse the deploy too
			as(s, "global", "GET", "/api/catalog", "")
			as(s, "global", "GET", "/api/environments/alpha", "")
			change(t)
			calls()
			res := as(s, "global", "POST", "/api/environments/alpha", `{"action":"deploy","repo":"shop"}`)
			if made := calls(); res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "may not deploy shop") || strings.Contains(made, "create -f -") {
				t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
			}
		})
	}
}
