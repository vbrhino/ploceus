package catalog

import "testing"

// Catches: an entry that reaches another key or a local file, a password that the page shows, or a good entry refused.
func TestCatalogEntries(t *testing.T) {
	good := Entry{Name: "shop", Repository: "https://git.example/team/shop", Branch: "main", Credential: "git-shop"}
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
