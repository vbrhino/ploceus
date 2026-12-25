package catalog

import (
	"strings"
	"testing"
)

// Catches: an entry that reaches another key or a local file, a password that the page shows, or a good entry refused.
func TestCatalogEntries(t *testing.T) {
	good := Entry{Name: "shop", Repository: "https://git.example/team/shop", Branch: "main", Credential: "git-shop", Teams: []string{"blue"}}
	if err := good.Problem(); err != nil || good.Link() != good.Repository {
		t.Errorf("%v %q", err, good.Link())
	}
	for name, c := range map[string]struct {
		change func(*Entry)
		link   bool
	}{
		"a password":           {func(e *Entry) { e.Repository = "https://bea:pw@git.example/shop" }, false},
		"a file":               {func(e *Entry) { e.Repository = "file:///etc" }, false},
		"a script":             {func(e *Entry) { e.Repository = "javascript:alert(1)" }, false},
		"http":                 {func(e *Entry) { e.Repository = "http://git.example/shop" }, false},
		"the key of another":   {func(e *Entry) { e.Credential = "builder-client" }, true},
		"a branch as option":   {func(e *Entry) { e.Branch = "-x" }, true},
		"a name with a slash":  {func(e *Entry) { e.Name = "a/b" }, true},
		"an entry with a typo": {func(e *Entry) { e.unreadable = true }, true},
	} {
		e := good
		c.change(&e)
		if e.Problem() == nil || (e.Link() != "") != c.link {
			t.Errorf("%s: %v %q", name, e.Problem(), e.Link())
		}
	}
	// Catches: http that stays closed for the server that an admin marked.
	open := good
	open.Repository, open.Insecure = "http://git.example/shop", true
	if err := open.Problem(); err != nil {
		t.Error(err)
	}
}

// Catches: a repository that an environment of the wrong team or of none gets, a "teams" that lets everybody in by
// being left out, or a wrong one that passes without a word.
func TestTeamsOfAnEntry(t *testing.T) {
	const missing, impossible = "add teams:", "can't be the name of a team"
	for name, c := range map[string]struct {
		teams         string
		blue, nothing bool // whether an environment of team blue gets it, and one without a team
		problem       string
	}{
		"missing":               {"", false, false, missing},
		"empty":                 {"teams: []", false, false, missing},
		"one":                   {"teams: [blue]", true, false, ""},
		"two":                   {"teams: [green, blue]", true, false, ""},
		"another":               {"teams: [green]", false, false, ""},
		"all":                   {"teams: [all]", true, false, ""},
		"all beside another":    {"teams: [green, all]", true, false, ""},
		"an impossible name":    {"teams: [green, Not_One]", false, false, impossible},
		"a text, not of a list": {"teams: blue", false, false, "and teams, a list"},
	} {
		e := read("shop", "repository: https://git.example/team/shop\n"+c.teams)
		said := ""
		if err := e.Problem(); err != nil {
			said = err.Error()
		}
		if e.Allows("blue") != c.blue || e.Allows("") != c.nothing || c.problem == "" && said != "" || !strings.Contains(said, c.problem) || strings.Contains(said, "Not_One") {
			t.Errorf("%s: %t %t %q", name, e.Allows("blue"), e.Allows(""), said)
		}
	}
}
