package login

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: an id that names another account or nobody at all, and a wrong one that turns sign-in off.
func TestTheAccountOfTheFirstAdmin(t *testing.T) {
	const github = "clientID: c\naddress: https://ploceus.example\n"
	const openid = github + "issuer: https://id.example\n"
	for what, c := range map[string]struct {
		settings, admin string
		want            *people.Account
		refused         bool
	}{
		"none":               {github, "", nil, false},
		"a number":           {github, `{name: octocat, id: "583231"}`, &people.Account{Issuer: people.GitHub, Subject: "583231", Login: "octocat"}, false},
		"a leading zero":     {github, `{name: octocat, id: "010"}`, &people.Account{Issuer: people.GitHub, Subject: "10", Login: "octocat"}, false},
		"a sub":              {openid, `{name: octocat, id: "010"}`, &people.Account{Issuer: "https://id.example", Subject: "010", Login: "octocat"}, false},
		"not a number":       {github, `{name: octocat, id: octocat}`, nil, true},
		"an empty sub":       {openid, `{name: octocat, id: ""}`, nil, true},
		"a sub with a space": {openid, `{name: octocat, id: " x"}`, nil, true},
		"no name":            {github, `{name: "", id: "1"}`, nil, true},
		"no id at GitHub":    {github, `{name: octocat}`, nil, true},
	} {
		dir := t.TempDir()
		settings := c.settings
		if c.admin != "" {
			settings += "admin: " + c.admin + "\n"
		}
		s, err := Read(write(t, filepath.Join(dir, "login.yaml"), settings), write(t, filepath.Join(dir, "secret"), "s"))
		if err != nil {
			t.Fatalf("%s turns sign-in off: %v", what, err)
		}
		got, err := s.FirstAdmin()
		if (err != nil) != c.refused || (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %+v %v", what, got, err)
		}
	}
}

func write(t *testing.T, file, text string) string {
	t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}
