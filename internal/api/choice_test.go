package api

// What the admin of a team chooses of the catalog, and what each team then gets.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: a member, an admin of another team or who has no team changing blue, a team admin refused for want of a
// person, a choice that drops another entry, and a second admin who overwrites the first.
func TestWhoChoosesForATeam(t *testing.T) {
	d := everybody()
	blue := d.Teams["blue"]
	blue.Choice = people.Choice{Repositories: []string{"example"}}
	d.Teams["blue"] = blue
	const body = `{"action":"catalog","repositories":[" example/shop","other","OTHER"],"shown":["example"]}`
	for name, c := range map[string]struct {
		role, body string
		code       int
		patch      string // what the data of the patch is; empty: none
		what       string
	}{
		"a team admin":         {"admin", body, 200, `{"catalog":"example/shop, other"}`, "example/shop, other"},
		"a global admin":       {"global", body, 200, `{"catalog":"example/shop, other"}`, "example/shop, other"},
		"the default again":    {"admin", `{"action":"catalog","repositories":[],"shown":["example"]}`, 200, `{"catalog":null}`, "the default"},
		"the same":             {"admin", `{"action":"catalog","repositories":["example"],"shown":["example"]}`, 200, "", "example"},
		"a member":             {"member", body, 403, "", "example/shop, other"},
		"an admin of green":    {"elsewhere", body, 403, "", "example/shop, other"},
		"without a team":       {"outsider", body, 403, "", "example/shop, other"},
		"changed meanwhile":    {"admin", `{"action":"catalog","repositories":["other"]}`, 409, "", "other"},
		"no list":              {"admin", `{"action":"catalog"}`, 400, "", ""},
		"null":                 {"admin", `{"action":"catalog","repositories":null}`, 400, "", ""},
		"an empty name":        {"admin", `{"action":"catalog","repositories":[""]}`, 400, "", ""},
		"markup":               {"admin", `{"action":"catalog","repositories":["<img>"]}`, 400, "", ""},
		"a path":               {"admin", `{"action":"catalog","repositories":["example/.."]}`, 400, "", ""},
		"whole and one":        {"admin", `{"action":"catalog","repositories":["example","Example/shop"]}`, 400, "", ""},
		"eleven organisations": {"admin", `{"action":"catalog","repositories":["a","b","c","d","e","f","g","h","i","j","k"]}`, 400, "", ""},
	} {
		calls := cluster(t, `*"get -o json configmaps -l ploceus.dev/people"*) echo '`+storedAs(t, d)+`';;`)
		log := &notes{}
		s := signed(&Service{Audit: log})
		s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
		res := as(s, c.role, "POST", "/api/teams/blue", c.body)
		var patches []string
		for _, line := range strings.Split(calls(), "\n") {
			if changing.MatchString(line) && strings.Contains(line, "-n ploceus-people") {
				patches = append(patches, line)
			}
		}
		ok := c.patch == "" && len(patches) == 0 || c.patch != "" && len(patches) == 1 && strings.Contains(patches[0], "patch configmap team-blue") && strings.Contains(patches[0], `"data":`+c.patch)
		if res.Code != c.code || !ok {
			t.Errorf("%s: %d %s, patches %q", name, res.Code, res.Body, patches)
		}
		if c.code == 400 {
			continue
		}
		if len(log.entries) != 1 || log.entries[0].What != c.what || log.entries[0].Team != "blue" || log.entries[0].Action != "catalog" {
			t.Errorf("%s: %+v", name, log.entries)
		}
	}
}

// Catches: a team admin who lost the role while waiting for the lock and writes all the same.
func TestWhoLostTheRoleChoosesNothing(t *testing.T) {
	now := everybody()
	then := everybody()
	delete(now.Teams["blue"].Roles, keys["admin"])
	calls := cluster(t, `*"get -o json configmaps -l ploceus.dev/people"*) echo '`+storedAs(t, now)+`';;`)
	s := signed(&Service{Audit: &notes{}})
	s.People = &people.Cache{Load: func() (people.Directory, error) { return then, nil }}
	res := as(s, "admin", "POST", "/api/teams/blue", `{"action":"catalog","repositories":["other"]}`)
	if made := calls(); res.Code != http.StatusForbidden || strings.Contains(made, "patch configmap team-blue") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// choosing is the server of organised in which the teams chose these.
func choosing(t *testing.T, repos map[string][]string, chose map[string]people.Choice) (s *Service, web string, calls func() string) {
	s, web, read, calls := chosen(t, repos, chose)
	for range 3 {
		read()
	}
	calls()
	return s, web, calls
}

// chosen is choosing before GitHub was asked; read asks about one organisation.
func chosen(t *testing.T, repos map[string][]string, chose map[string]people.Choice) (s *Service, web string, read func(), calls func() string) {
	s, data, read, calls := organised(t, "example", repos)
	d := everybody()
	for team, choice := range chose {
		one := d.Teams[team]
		one.Choice = choice
		d.Teams[team] = one
	}
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	return s, data["catalog-github"], read, calls
}

// Catches: after a start, a global admin who reads that the team of the environment doesn't get a repository, while
// that team only waits for GitHub.
func TestWhoWaitsForGitHubIsToldSo(t *testing.T) {
	s, _, read, calls := chosen(t, threeShops, map[string]people.Choice{"blue": {Repositories: []string{"other"}}})
	read() // the organisation of the values: green has its shop, blue waits for other
	if got := names(t, s, "elsewhere"); got != "docs[green] shop[green]" {
		t.Fatal(got)
	}
	calls()
	if code, said := deploys(s, "global", "alpha", "shop"); code != http.StatusServiceUnavailable || !strings.Contains(said, "other") || strings.Contains(calls(), "create -f -") {
		t.Error(code, said)
	}
}

var threeShops = map[string][]string{"example": {"shop", "docs"}, "other": {"shop"}, "secret": {"vault"}}

// Catches: blue's choice that reaches green, or green that hears of it in the catalog, the organisations or the teams.
func TestAChoiceIsOfOneTeam(t *testing.T) {
	s, _, _ := choosing(t, threeShops, map[string]people.Choice{"blue": {Repositories: []string{"other", "secret/gone", "example/gone"}}})
	get := func(role, path string) string {
		s.recent.drop()
		return as(s, role, "GET", path, "").Body.String()
	}
	for role, want := range map[string]string{"member": "shop[blue]", "elsewhere": "docs[green] shop[green]", "global": "docs[green] shop[green] shop[blue]"} {
		if got := names(t, s, role); got != want {
			t.Errorf("%s: %s", role, got)
		}
	}
	for role, want := range map[string][]string{"member": {"example", "other", "secret"}, "elsewhere": {"example"}, "global": {"example", "other", "secret"}} {
		var list []Organisation
		if err := json.Unmarshal([]byte(get(role, "/api/catalog/organisations")), &list); err != nil {
			t.Fatal(role, err)
		}
		var got []string
		for _, o := range list {
			got = append(got, o.Name)
			// Also of an organisation that green sees.
			if role == "elsewhere" && strings.Contains(o.Problem, "blue") {
				t.Errorf("green reads of %s: %q", o.Name, o.Problem)
			}
			if (o.Teams != nil) != (role == "global") {
				t.Errorf("%s: teams of %s: %v", role, o.Name, o.Teams)
			}
			if o.Name == "secret" && !strings.Contains(o.Problem, "team blue chose gone") {
				t.Errorf("%s: %q", role, o.Problem)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", role, got)
		}
	}
	green := get("elsewhere", "/api/teams")
	if !strings.Contains(green, `"standardRepositories":["example"]`) || strings.Contains(green, "secret") {
		t.Error(green)
	}
	if blue := get("member", "/api/teams"); !strings.Contains(blue, `"repositories":["other","secret/gone","example/gone"]`) {
		t.Error(blue)
	}
}

// Catches: a choice of what the list has no public repository of that says one text for one name and several for more,
// or that never says where to put the choice right.
func TestAChoiceOfWhatIsNotInTheList(t *testing.T) {
	const right = `; an admin of the team corrects it with "Repositories" on the page of the teams`
	for name, c := range map[string]struct {
		chose, want string
	}{
		"one":   {"example/gone", `team blue chose gone, which isn't a public repository of this list` + right},
		"two":   {"example/gone example/away", "team blue chose gone and away, which aren't public repositories of this list" + right},
		"three": {"example/gone example/away example/off", "team blue chose gone, away and off, which aren't public repositories of this list" + right},
	} {
		s, _, _ := choosing(t, threeShops, map[string]people.Choice{"blue": {Repositories: strings.Fields(c.chose)}})
		var list []Organisation
		if err := json.Unmarshal(as(s, "member", "GET", "/api/catalog/organisations", "").Body.Bytes(), &list); err != nil {
			t.Fatal(name, err)
		}
		said := []string{}
		for _, o := range list {
			if o.Name == "example" {
				said = append(said, o.Problem)
			}
		}
		if len(said) != 1 || said[0] != c.want {
			t.Errorf("%s: %q, want %q", name, said, c.want)
		}
	}
}

// Catches: the environment of one team that gets the repository of that name of another team, also for a global admin,
// and a page of before that deploys another repository than the one it showed.
func TestTheNameIsThatOfTheTeamOfTheEnvironment(t *testing.T) {
	for name, c := range map[string]struct {
		role, ns, repo, address string
		code                    int
		cloned                  string // what the Job gets, else what the refusal says
	}{
		"blue":                  {"owner", "alpha", "shop", "", 200, "/other/shop"},
		"blue, global admin":    {"global", "alpha", "shop", "", 200, "/other/shop"},
		"green":                 {"elsewhere", "beta", "shop", "", 200, "/example/shop"},
		"green, global admin":   {"global", "beta", "shop", "", 200, "/example/shop"},
		"the address shown":     {"owner", "alpha", "shop", "/other/shop", 200, "/other/shop"},
		"an address of before":  {"owner", "alpha", "shop", "/example/shop", 409, ""},
		"the default, not blue": {"owner", "alpha", "docs", "", 404, ""},
		"by a global admin":     {"global", "alpha", "docs", "", 409, "doesn't get docs"},
	} {
		t.Run(name, func(t *testing.T) {
			s, web, calls := choosing(t, threeShops, map[string]people.Choice{"blue": {Repositories: []string{"other"}}})
			put(t, "job", "")
			address := ""
			if c.address != "" {
				address = web + c.address
			}
			res := as(s, c.role, "POST", "/api/environments/"+c.ns, `{"action":"deploy","repo":"`+c.repo+`","repository":"`+address+`"}`)
			made, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "made"))
			calls()
			if res.Code != c.code || (len(made) > 0) != (c.code == 200) {
				t.Errorf("%d %s, made %s", res.Code, res.Body, made)
			}
			if c.code == 200 && !strings.Contains(string(made), web+c.cloned) {
				t.Errorf("the Job: %s", made)
			}
			said := c.cloned
			if c.cloned == "" && c.code == 409 {
				said = "shop is another repository now: " + web + "/other/shop; look at it again"
			}
			if c.code == 409 && !strings.Contains(res.Body.String(), said) {
				t.Errorf("%s", res.Body)
			}
		})
	}
}

// Catches: a choice that can't be read followed by the default, or one that stops the other teams.
func TestAChoiceThatCantBeReadGivesNothing(t *testing.T) {
	s, _, calls := choosing(t, threeShops, map[string]people.Choice{"blue": {Unreadable: true}})
	listing(t, map[string]string{"own": "teams: [all]"})
	if got := names(t, s, "member"); got != "own[all]" {
		t.Error(got)
	}
	code, said := deploys(s, "owner", "alpha", "shop")
	if code != http.StatusServiceUnavailable || !strings.Contains(said, "can't be read") || strings.Contains(calls(), "create -f -") {
		t.Error(code, said)
	}
	// Green gets shop: that isn't why a global admin doesn't get it in an environment of blue.
	if code, said := deploys(s, "global", "alpha", "shop"); code != http.StatusServiceUnavailable || !strings.Contains(said, "can't be read") {
		t.Error(code, said)
	}
	s.recent.drop()
	if body := as(s, "member", "GET", "/api/teams", "").Body.String(); !strings.Contains(body, `"repositoriesProblem":"its choice`) || strings.Contains(body, `"repositories":`) {
		t.Error(body)
	}
	if got := names(t, s, "elsewhere"); got != "docs[green] own[all] shop[green]" {
		t.Error(got)
	}
}

// Catches: the default for a team whose choice can't be asked for, as the people can't be read.
func TestWithoutThePeopleNoTeamGetsTheDefault(t *testing.T) {
	s, _, calls := choosing(t, threeShops, nil)
	s.People = &people.Cache{Load: func() (people.Directory, error) { return people.Directory{}, errors.New("no answer") }}
	k, err := s.keeper()
	if err != nil {
		t.Fatal(err)
	}
	entries, unread := s.withOrganisations(k, nil)
	calls()
	if len(entries) != 0 || unread.Of("green") == nil {
		t.Errorf("%+v, %v", entries, unread)
	}
}

// Catches: the longest choice that can be saved over another such one refused as too big a request, or cut on its way to
// the team or to the log.
func TestTheLongestChoiceReplacesAnother(t *testing.T) {
	longest := func(first byte) []string {
		var all []string
		for i := range 200 {
			all = append(all, fmt.Sprintf("%c%s%d/%s%03d", first, strings.Repeat("o", 37), i%10, strings.Repeat("r", 97), i))
		}
		return all
	}
	was, to := longest('a'), longest('b')
	d := everybody()
	blue := d.Teams["blue"]
	blue.Choice = people.Choice{Repositories: was}
	d.Teams["blue"] = blue
	calls := cluster(t, `*"get -o json configmaps -l ploceus.dev/people"*) echo '`+storedAs(t, d)+`';;`)
	log := &notes{}
	s := signed(&Service{Audit: log})
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	body, err := json.Marshal(map[string]any{"action": "catalog", "repositories": to, "shown": was})
	if err != nil {
		t.Fatal(err)
	}
	res := as(s, "admin", "POST", "/api/teams/blue", string(body))
	what := strings.Join(to, ", ")
	if res.Code != 200 || !strings.Contains(calls(), `"data":{"catalog":"`+what+`"}`) || len(log.entries) != 1 || log.entries[0].What != what {
		t.Errorf("%d %s, %d bytes asked", res.Code, res.Body, len(body))
	}
}
