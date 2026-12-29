package api

// The repositories of the organisations of the values, as who asks gets them.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/people"
)

// organised is the server of catalogued, whose values name these organisations at a fake GitHub with these repositories.
// read looks once at GitHub, for one organisation. The fake cluster gives no ploceus-defaults while a file "broken" is
// there.
func organised(t *testing.T, organisations string, repos map[string][]string) (s *Service, data map[string]string, read func(), calls func() string) {
	calls = world(t, `*"get -o json configmap ploceus-catalog"*) cat "$PLOCEUS_HOME/catalog";;`,
		`*"get -o json configmap ploceus-defaults"*) if [ -e "$PLOCEUS_HOME/broken" ]; then echo 'MARK: gone' >&2; exit 1; fi; cat "$PLOCEUS_HOME/defaults";;`,
		`*"create -f -"*) cat >> "$PLOCEUS_HOME/made";;`,
		`*"get -o json configmap ploceus-deploys"*) echo '{"metadata":{"resourceVersion":"1"}}';;`,
		`*"--dry-run=server"*) printf 2030-01-01T00:00:00Z;;`)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.Split(r.URL.Path, "/")[2]
		if name == "failing" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		list := []map[string]any{}
		for _, repo := range repos[name] {
			list = append(list, map[string]any{"name": repo, "private": false, "visibility": "public", "owner": map[string]any{"login": name}, "default_branch": "main"})
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	t.Cleanup(github.Close)
	data = map[string]string{"catalog-organisations": organisations, "catalog-github": github.URL}
	valued(t, data)
	put(t, "catalog", `{}`)
	put(t, "job", "")
	s = signed(&Service{Audit: &notes{}, Organisations: &catalog.Organisations{}})
	s.People = &people.Cache{Load: func() (people.Directory, error) { return everybody(), nil }}
	return s, data, func() {
		d, err := s.People.Read()
		if err != nil {
			t.Fatal(err)
		}
		s.Organisations.Step(context.Background(), data, d.Choices())
	}, calls
}

// valued writes ploceus-defaults.
func valued(t *testing.T, data map[string]string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		t.Fatal(err)
	}
	put(t, "defaults", string(raw))
}

func deploys(s *Service, role, ns, repo string) (int, string) {
	res := as(s, role, "POST", "/api/environments/"+ns, `{"action":"deploy","repo":"`+repo+`"}`)
	return res.Code, strings.TrimSpace(res.Body.String())
}

func names(t *testing.T, s *Service, role string) string {
	t.Helper()
	s.recent.drop() // no answer of a moment ago
	res := as(s, role, "GET", "/api/catalog", "")
	var items []Item
	if err := json.Unmarshal(res.Body.Bytes(), &items); err != nil {
		t.Fatal(role, res.Code, res.Body)
	}
	got := []string{}
	for _, i := range items {
		got = append(got, i.Name+"["+strings.Join(i.Teams, ",")+"]")
	}
	return strings.Join(got, " ")
}

// Catches: a team that gets through the organisation what an entry of ploceus-catalog gives to another, and a repository
// of an organisation that a member with a team can't deploy.
func TestAnEntryKeepsItsTeamsFromTheOrganisation(t *testing.T) {
	s, data, read, calls := organised(t, "Example", map[string][]string{"Example": {"shop", "other"}})
	put(t, "catalog", `{"data":{"shop-of-blue":"repository: `+strings.ToUpper(data["catalog-github"])+`/example/SHOP.git\ninsecure: true\nbranch: main\nteams: [blue]"}}`)
	read()
	if got := names(t, s, "elsewhere"); got != "other[all]" {
		t.Error("green:", got)
	}
	if got := names(t, s, "member"); got != "other[all] shop-of-blue[blue]" {
		t.Error("blue:", got)
	}
	for _, c := range []struct{ role, ns, repo string }{{"elsewhere", "beta", "shop"}, {"elsewhere", "beta", "shop-of-blue"}, {"global", "beta", "shop"}} {
		if code, said := deploys(s, c.role, c.ns, c.repo); code != http.StatusNotFound && code != http.StatusConflict {
			t.Errorf("%v: %d %s", c, code, said)
		}
	}
	if made := calls(); strings.Contains(made, "create -f -") {
		t.Fatal("a Job was made:", made)
	}
	if code, said := deploys(s, "elsewhere", "beta", "other"); code != http.StatusOK || !strings.Contains(calls(), "create -f -") {
		t.Error("a repository of the organisation:", code, said)
	}
}

// Catches: a member who can tell from the list or a refusal that an entry which isn't theirs has the name.
func TestAHiddenEntryStaysHidden(t *testing.T) {
	for _, organisation := range [][]string{{"other"}, {"other", "shop"}} {
		answers := map[bool]string{}
		for _, hidden := range []bool{true, false} {
			s, _, read, _ := organised(t, "example", map[string][]string{"example": organisation})
			if hidden {
				listing(t, map[string]string{"shop": "teams: [secret]"})
			}
			read()
			code, said := deploys(s, "owner", "alpha", "shop")
			if code == http.StatusOK {
				said = "a job"
			}
			answers[hidden] = names(t, s, "owner") + " " + http.StatusText(code) + " " + said
		}
		if answers[true] != answers[false] || strings.Contains(answers[true], "Not Found") != (len(organisation) == 1) {
			t.Error(organisation, answers)
		}
	}
}

// Catches: one of two repositories of the same name deployed, which would replace what runs of the other.
func TestTheSameNameTwiceIsNotDeployed(t *testing.T) {
	for name, c := range map[string]struct {
		organisations string
		repos         map[string][]string
		repo          string
	}{
		"in two organisations": {"a,b", map[string][]string{"a": {"shop"}, "b": {"shop"}}, "shop"},
		"in one":               {"a", map[string][]string{"a": {"my.app", "my-app"}}, "my-app"},
	} {
		s, _, read, calls := organised(t, c.organisations, c.repos)
		read()
		read()
		code, said := deploys(s, "owner", "alpha", c.repo)
		if made := calls(); code != http.StatusConflict || !strings.Contains(said, "have the same name") || strings.Contains(made, "create -f -") {
			t.Errorf("%s: %d %s, calls %s", name, code, said, made)
		}
	}
}

// Catches: a deploy after a restart while one organisation of two has answered, or while the values can't be read, a
// refusal that says "not in the catalog" of what is just not read yet, and one that tells who has no team about the
// organisations.
func TestADeployWaitsUntilTheNamesAreSure(t *testing.T) {
	s, _, read, calls := organised(t, "a,b", map[string][]string{"a": {"shop"}, "b": {"web"}})
	listing(t, nil)
	read()
	put(t, "alpha", env("alpha", "1234abcd-0000", keys["owner"], "blue", keys["outsider"]))
	code, said := deploys(s, "owner", "alpha", "shop")
	if code != http.StatusServiceUnavailable || !strings.HasPrefix(said, "the repositories of b aren't read yet (b: not asked yet, asked again ") {
		t.Errorf("%d %s", code, said)
	}
	if code, said := deploys(s, "outsider", "alpha", "shop"); code != http.StatusNotFound {
		t.Error("without a team:", code, said)
	}
	if made := calls(); strings.Contains(made, "create -f -") {
		t.Fatal("a Job was made:", made)
	}
	read()
	put(t, "broken", "x")
	if code, said := deploys(s, "owner", "alpha", "shop"); code != http.StatusServiceUnavailable || !strings.Contains(said, "the values of the chart can't be read") {
		t.Error("the values can't be read:", code, said)
	}
	put(t, "broken", "")
	calls()
	if code, said := deploys(s, "owner", "alpha", "shop"); code != http.StatusOK || !strings.Contains(calls(), "create -f -") {
		t.Error("read:", code, said)
	}
}

// Catches: an entry without an address that gives its repository to every team, a member who hears its name, one that
// stops the other entries, and a page that shows a list as offered while it is held back.
func TestAnEntryWithoutAnAddressHoldsTheOrganisationsBack(t *testing.T) {
	s, data, read, calls := organised(t, "a", map[string][]string{"a": {"shop"}})
	put(t, "catalog", `{"data":{"shop-of-blue":"repository: `+data["catalog-github"]+`/a/shop\nteams: [blue","own":"repository: https://git.example/own\nbranch: main\nteams: [all]"}}`)
	read()
	if got := names(t, s, "member"); got != "own[all]" {
		t.Error(got)
	}
	code, said := deploys(s, "owner", "alpha", "shop")
	if code != http.StatusServiceUnavailable || !strings.HasPrefix(said, "an entry of ploceus-catalog has no address") || strings.Contains(said, "of-blue") {
		t.Errorf("%d %s", code, said)
	}
	if made := calls(); strings.Contains(made, "create -f -") {
		t.Fatal("a Job was made:", made)
	}
	s.recent.drop()
	var list []Organisation
	res := as(s, "member", "GET", "/api/catalog/organisations", "")
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].Problem != said || list[0].NextAt != "" {
		t.Errorf("%s", res.Body)
	}
	if code, said := deploys(s, "owner", "alpha", "own"); code != http.StatusOK || !strings.Contains(calls(), "create -f -") {
		t.Error("an entry of the catalog:", code, said)
	}
}

// Catches: an organisation that left the values still deployed from memory, or one that is added emptying the catalog
// until it answers.
func TestTheValuesAreReadAtEveryQuestion(t *testing.T) {
	s, data, read, calls := organised(t, "a", map[string][]string{"a": {"shop"}, "b": {"web"}})
	listing(t, map[string]string{"own": "teams: [all]"})
	read()
	data["catalog-organisations"] = "a,b"
	valued(t, data)
	if got := names(t, s, "member"); got != "own[all] shop[all]" {
		t.Error("b is added:", got)
	}
	read()
	if got := names(t, s, "member"); got != "own[all] shop[all] web[all]" {
		t.Error("b is read:", got)
	}
	data["catalog-organisations"] = "b"
	valued(t, data)
	if got := names(t, s, "member"); got != "own[all] web[all]" {
		t.Error("a is out:", got)
	}
	calls()
	if code, said := deploys(s, "owner", "alpha", "shop"); code != http.StatusNotFound || strings.Contains(calls(), "create -f -") {
		t.Error("of a:", code, said)
	}
}

// Catches: the catalog that waits for GitHub.
func TestTheCatalogDoesNotWaitForGitHub(t *testing.T) {
	s, data, read, _ := organised(t, "a", nil)
	listing(t, map[string]string{"own": "teams: [all]"})
	asked, answer := make(chan struct{}), make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		asked <- struct{}{}
		<-answer
	}))
	defer silent.Close()
	data["catalog-github"] = silent.URL
	valued(t, data)
	done := make(chan struct{})
	go func() {
		defer close(done)
		read()
	}()
	defer func() {
		close(answer)
		<-done
	}()
	<-asked
	if got := names(t, s, "member"); got != "own[all]" {
		t.Error(got)
	}
}

// Catches: the organisations told to who has no team, a list that says nothing of when it was read, or one on a laptop.
func TestWhatIsKnownOfTheOrganisations(t *testing.T) {
	s, _, read, _ := organised(t, "a,failing", map[string][]string{"a": {"shop", "web"}})
	read()
	read() // failing
	row := func(s *Service, role string) []Organisation {
		s.recent.drop()
		res := as(s, role, "GET", "/api/catalog/organisations", "")
		var list []Organisation
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || list == nil {
			t.Fatal(role, res.Code, res.Body)
		}
		return list
	}
	for _, role := range []string{"member", "global"} {
		got := row(s, role)
		if len(got) != 2 || got[0].Name != "a" || got[0].Repositories != 2 || got[0].ReadAt == "" || got[0].NextAt == "" || got[1].ReadAt != "" || got[1].NextAt == "" || got[0].Problem != "" || got[1].Problem != "GitHub answers with status 500" {
			t.Errorf("%s: %+v", role, got)
		}
	}
	if got := row(s, "outsider"); len(got) != 0 {
		t.Errorf("without a team: %+v", got)
	}
	s.Laptop = &laptop{}
	if res := ask(s, "GET", "/api/catalog/organisations", ""); res.Body.String() != "[]\n" {
		t.Error("a laptop:", res.Code, res.Body)
	}
}
