package catalog

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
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

// Catches: a credential that names a Secret that something else put beside the repository, and a good one refused.
func TestCredentialOfAnEntry(t *testing.T) {
	entry := func(credential string) Entry {
		return Entry{Name: "shop", Repository: "https://git.example/shop", Credential: credential, Teams: []string{"blue"}}
	}
	for _, credential := range []string{"git-shop", "git-9", "git-a-b", "git-" + strings.Repeat("x", 52)} {
		if err := entry(credential).Problem(); err != nil {
			t.Errorf("%s: %v", credential, err)
		}
	}
	for _, credential := range []string{"git-", "git--x", "git-shop-", "Git-shop", "git-shop.key", "xgit-shop", "git-" + strings.Repeat("x", 53)} {
		if err := entry(credential).Problem(); err == nil {
			t.Errorf("%q: nothing is said about it", credential)
		}
	}
}

// Catches: an entry with a typo half-read, so that a page links to a repository that was never read as a whole.
func TestAnEntryWithATypoIsNotHalfRead(t *testing.T) {
	e := read("shop", "repository: https://git.example/shop\ncolour: blue\n")
	if e.Link() != "" {
		t.Errorf("a page would link to %q", e.Link())
	}
	if err := e.Problem(); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Error(err)
	}
}

// Catches: the catalog read from another namespace, an error of the API server taken for no catalog, a list that comes
// in another order to every reader.
func TestReadingTheCatalog(t *testing.T) {
	// fake puts a kubectl on the PATH that logs what it was asked and runs the body given.
	fake := func(body string) (kube.Cluster, func() string) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(dir+"/kubectl", []byte("#!/bin/sh\necho \"$*\" >> "+dir+"/calls\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		return kube.Cluster{}, func() string { b, _ := os.ReadFile(dir + "/calls"); return string(b) }
	}
	k, calls := fake("printf '%s' " +
		`'` + `{"data":{"beta":"repository: https://git.example/beta\nteams: [blue]","alpha":"repository: https://git.example/alpha\nteams: [blue]"}}` + `'`)
	entries, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	if !slices.Equal(names, []string{"alpha", "beta"}) {
		t.Error(names)
	}
	if said := calls(); !strings.Contains(said, "-n ploceus-system get -o json configmap ploceus-catalog") {
		t.Error(said)
	}
	// No catalog is no error; the API server refusing one is.
	k, _ = fake("echo 'Error from server (NotFound): configmaps \"ploceus-catalog\" not found' >&2; exit 1")
	if entries, err := Read(k); err != nil || len(entries) != 0 {
		t.Error(err, entries)
	}
	k, _ = fake("echo 'Error from server (Forbidden): no right to read configmaps' >&2; exit 1")
	if entries, err := Read(k); err == nil {
		t.Error(err, entries)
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
