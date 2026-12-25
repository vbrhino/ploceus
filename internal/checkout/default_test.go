package checkout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Catches: the key file of a deploy taken for an environment, a push into an environment of a person that goes on to the
// only other one that has a file, and a list of choices that is empty.
func TestTheEnvironmentOfAFolderIsNeverGuessedWithoutItsFile(t *testing.T) {
	for name, c := range map[string]struct {
		files      []string
		last, want string
	}{
		"the only one":        {[]string{"alpha.toolbox.yaml", "deploy-key-1/config", "login_key.yaml"}, "", "alpha"},
		"only a sign-in":      {[]string{"deploy-key-1/config", "login_key.yaml"}, "", ""},
		"the remembered one":  {[]string{"alpha.toolbox.yaml", "beta.toolbox.yaml"}, "beta", "beta"},
		"remembered, no file": {[]string{"alpha.toolbox.yaml"}, "of-a-person", ""},
	} {
		home := t.TempDir()
		t.Setenv("PLOCEUS_HOME", home)
		for _, file := range c.files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(home, file)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, file), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if c.last != "" {
			if err := os.WriteFile(rememberedFile(), []byte(`{"/repo":"`+c.last+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := DefaultEnvironment("/repo")
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: %q %v", name, got, err)
		}
		if name == "only a sign-in" && (!strings.Contains(err.Error(), "add -n <ns>") || strings.Contains(err.Error(), "Available")) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
