package kube

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// developing is a state folder with these files, and a kubectl that fails as told and notes whose file it got.
func developing(t *testing.T, said string, files ...string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
echo "$* ${KUBECONFIG##*/}" >> "` + dir + `/calls"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *) echo '` + said + `' >&2; exit 1;;
esac`
	for _, name := range append(files, "kubectl") {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
}

// Catches: the sign-in winning over a file that was made on purpose, no way in without a file, and a dead end that
// doesn't name the command.
func TestADeveloperTakesTheFileThenTheSignIn(t *testing.T) {
	for name, c := range map[string]struct {
		files   []string
		want    string
		byLogin bool
	}{
		"file":    {[]string{"alpha.yaml"}, "alpha.yaml", false},
		"sign-in": {[]string{"login_key.yaml"}, "login_key.yaml", true},
		"both":    {[]string{"alpha.yaml", "login_key.yaml"}, "alpha.yaml", false},
		"neither": {[]string{"beta.yaml"}, "", false},
	} {
		developing(t, "", c.files...)
		k, err := Developer("alpha")
		if c.want == "" {
			if err == nil || !strings.Contains(err.Error(), `no credentials for "alpha": run ploceus login`) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err != nil || filepath.Base(k.Config) != c.want || k.NS != "alpha" || k.ByLogin() != c.byLogin {
			t.Errorf("%s: %+v %v", name, k, err)
		}
	}
}

// Catches: a pod that lacks its file and goes on with a sign-in.
func TestAPodNeverSignsIn(t *testing.T) {
	developing(t, "", "login_key.yaml")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv(PodKubeconfig, "/not/there")
	if k, err := Developer("alpha"); err == nil || k.ByLogin() || strings.Contains(err.Error(), "ploceus login") {
		t.Errorf("%+v %v", k, err)
	}
}

// Catches: a refused file without what to do, or one that is passed over for another key; a refusal for want of a
// right without who can give it; and those words on what is something else.
func TestWhatToDoAboutARefusal(t *testing.T) {
	const (
		unknown = `error: You must be logged in to the server (Unauthorized)`
		rights  = `Error from server (Forbidden): configmaps is forbidden: User "system:serviceaccount:ploceus-people:person-ab" cannot list resource "configmaps"`
		quota   = `Error from server (Forbidden): pods "a" is forbidden: exceeded quota: ceiling`
		remove  = "remove that file, so that the key of your sign-in is used, and run ploceus login. " +
			"An environment without a person gets a new file from a cluster admin: ploceus env create alpha --owner <who>"
		may = "you may not change environment alpha: check its name, or ask its owner to share it with you, or an admin of its team"
	)
	for name, c := range map[string]struct {
		file, said, in, want string
	}{
		"a refused file":            {"alpha.yaml", unknown, "alpha", remove},
		"a session that ended":      {"login_key.yaml", unknown, "alpha", ""},
		"no right":                  {"login_key.yaml", rights, "alpha", may},
		"a quota":                   {"login_key.yaml", quota, "alpha", ""},
		"no right somewhere else":   {"login_key.yaml", rights, SharedNS, ""},
		"no right with a file":      {"alpha.yaml", rights, "alpha", ""},
		"an admin who isn't let in": {"admin.yaml", unknown, "", ""},
	} {
		calls := developing(t, c.said, c.file, "login_key.yaml")
		k, err := Developer("alpha")
		if c.in == "" {
			k, err = Admin()
		}
		if err != nil {
			t.Fatal(err)
		}
		if c.in != "" {
			k = k.In(c.in)
		}
		_, err = k.Run(nil, "get", "configmaps")
		if err == nil || !strings.Contains(err.Error(), c.said) {
			t.Fatalf("%s: %v", name, err)
		}
		added := strings.TrimPrefix(err.Error(), "kubectl get: "+c.said)
		if (c.want == "") != (added == "") || !strings.Contains(added, c.want) {
			t.Errorf("%s: added %q", name, added)
		}
		if c.file == "alpha.yaml" && strings.Contains(calls(), "get configmaps login_key.yaml") {
			t.Errorf("%s: asked with another key:\n%s", name, calls())
		}
	}
}
