package platform

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/login"
	"sigs.k8s.io/yaml"
)

// Settings as the chart writes them in the cluster.
const (
	atStandIn = "address: http://127.0.0.1:18091\napi: http://login.ploceus-login.svc:8080\n" +
		"authorize: http://login.ploceus.localhost:18088/login/oauth/authorize\nclientID: ploceus-local\ninsecure: true\n" +
		"token: http://login.ploceus-login.svc:8080/login/oauth/access_token\n"
	atGitHub = "address: http://ui.ploceus.localhost:18088\nclientID: Iv1.of-an-admin\ninsecure: true\norganisations:\n- my-org\n"
	real     = "SECRET-of-an-admin"
)

func has(t *testing.T, dir, file string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// ready is a checkout that has built, for the scripts that install the chart.
func ready(t *testing.T) (dir string, calls func() string) {
	t.Helper()
	dir, calls = checkout(t, map[string]string{"docker": "", "kubectl": "", "openssl": fakeOpenssl})
	write(t, filepath.Join(dir, "bin/openssl"), "#!/bin/sh\n"+openssl+"\n")
	signedIn(t, dir)
	folders(t, dir, ".state/builder")
	for _, file := range []string{"tls.crt", "builder/daemon.pem", "registry-ca.pem", "admin.toolbox.yaml", "admin.yaml"} {
		write(t, filepath.Join(dir, ".state", file), "x")
	}
	write(t, filepath.Join(dir, ".state/image.json"), `{"containerimage.digest":"`+digest+`"}`)
	return dir, calls
}

// Catches: a new cluster without what the stand-in needs, a secret or a word that isn't the one of the cluster, and a
// second run that makes others, so that other checkouts lose theirs.
func TestUpMakesTheSecretAndTheWordOnce(t *testing.T) {
	dir, calls := cluster(t)
	out := up(t, dir)
	secret, word := has(t, dir, "client-secret"), has(t, dir, "word")
	if !strings.HasPrefix(secret, "stand-in-") || word == "" || has(t, dir, ".state/stand-in-word") != word {
		t.Fatalf("secret %q, word %q and %q\n%s", secret, word, has(t, dir, ".state/stand-in-word"), calls())
	}
	if info, err := os.Stat(filepath.Join(dir, ".state/stand-in-word")); err != nil || info.Mode().Perm() != 0o600 {
		t.Error(info, err)
	}
	all := calls()
	if !strings.Contains(all, "created ploceus-login immutable=true") || !strings.Contains(all, "/local/stand-in.yaml:/login.yaml:ro") {
		t.Errorf("%s", all)
	}
	for _, value := range []string{secret, word} {
		if strings.Contains(all, value) || strings.Contains(out, value) {
			t.Errorf("%q in an argument or the output:\n%s\n%s", value, all, out)
		}
	}
	// Another checkout: it takes them from the cluster.
	if err := os.Remove(filepath.Join(dir, ".state/stand-in-word")); err != nil {
		t.Fatal(err)
	}
	up(t, dir)
	if again := calls()[len(all):]; strings.Contains(again, "created ") || strings.Contains(again, "delete secret ploceus-login") ||
		has(t, dir, ".state/stand-in-word") != word {
		t.Errorf("a second run makes others:\n%s", again)
	}
}

// Catches: a run that puts the stand-in over what an admin made, and so leaves sign-in off or sends their secret to it.
func TestUpKeepsTheSignInThatAnAdminSet(t *testing.T) {
	for name, secret := range map[string]string{"with their secret": real, "without one": "", "with one like an old one": strings.Repeat("a1", 24)} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			write(t, filepath.Join(dir, "settings"), atGitHub)
			if secret != "" {
				write(t, filepath.Join(dir, "client-secret"), secret)
			}
			out := up(t, dir)
			up(t, dir)
			all := calls()
			if has(t, dir, "settings") != atGitHub || has(t, dir, "client-secret") != secret || has(t, dir, "word") != "" {
				t.Errorf("changed: %q %q %q", has(t, dir, "settings"), has(t, dir, "client-secret"), has(t, dir, "word"))
			}
			for _, not := range []string{"local/login.yaml", "people add", "created ", "delete secret ploceus-login"} {
				if strings.Contains(all, not) {
					t.Errorf("%q in\n%s", not, all)
				}
			}
			if !strings.Contains(all, "/.state/login-values.yaml:/login.yaml:ro") || has(t, dir, ".state/login-values.yaml") != "login:\n  "+strings.ReplaceAll(strings.TrimSuffix(atGitHub, "\n"), "\n", "\n  ")+"\n" {
				t.Errorf("Helm gets %q\n%s", has(t, dir, ".state/login-values.yaml"), all)
			}
			if strings.Contains(all, `patch secret ploceus-login --type=merge -p {"immutable":true}`) != (secret != "") {
				t.Errorf("immutable:\n%s", all)
			}
			if !strings.Contains(out, "No global admin yet; make the first one with: ./ploceus people add <name> --admin\n") || secret != "" && strings.Contains(out+all, secret) {
				t.Errorf("%s", out)
			}
		})
	}
}

// Catches: the first-admin command of another provider than the one of the settings, one when there is an admin, or none
// because of an admin of another provider.
func TestUpSaysHowToNameTheFirstAdmin(t *testing.T) {
	const other = "address: http://ui.ploceus.localhost:18088\nclientID: c\ninsecure: true\nissuer: https://id.example/tenant\n"
	const unread = "unread"
	for name, c := range map[string]struct{ settings, list, said string }{
		"another provider": {other, "alice  1001  http://login.ploceus.localhost:18088  approved  global admin",
			"./ploceus people add <name> --id <number or sub> --issuer 'https://id.example/tenant' --admin\n"},
		"a provider like GitHub":    {"authorize: https://git.example/login/oauth/authorize\nclientID: c\n", "", "--issuer 'https://git.example' --admin\n"},
		"one with an admin":         {other, "bea  u-1  https://id.example/tenant  approved  global admin", ""},
		"a list that can't be read": {other, unread, "the list of people can't be read, so whether there is a global admin isn't known"},
	} {
		dir, _ := cluster(t)
		write(t, filepath.Join(dir, "settings"), c.settings)
		does := "echo '" + c.list + "'"
		if c.list == unread {
			does = "exit 1"
		}
		write(t, filepath.Join(dir, "ploceus"), "#!/bin/sh\n[ \"$*\" != people ] || "+does+"\n")
		if out := up(t, dir); c.said == "" && strings.Contains(out, "global admin") || !strings.Contains(out, c.said) ||
			c.list == unread && strings.Contains(out, "No global admin") {
			t.Errorf("%s: %s", name, out)
		}
	}
}

// Catches: a secret of an older up.sh that stays, which the server then refuses over http, its file that stays behind, and
// a server that goes on with the secret it mounted before.
func TestUpReplacesTheSecretOfBefore(t *testing.T) {
	old := strings.Repeat("0f", 24)
	dir, calls := cluster(t)
	write(t, filepath.Join(dir, "client-secret"), old+"\n")
	write(t, filepath.Join(dir, ".state/login-secret"), old+"\n")
	write(t, filepath.Join(dir, "secret-made"), "2030-05-06T07:00:00Z")
	write(t, filepath.Join(dir, "server-started"), "2030-05-01T07:00:00Z")
	out := up(t, dir)
	if secret := has(t, dir, "client-secret"); !strings.HasPrefix(secret, "stand-in-") {
		t.Errorf("%q\n%s", secret, calls())
	}
	if has(t, dir, ".state/login-secret") != "" || strings.Contains(out+calls(), old) || !strings.Contains(calls(), "delete pod server-0") {
		t.Errorf("%q\n%s", has(t, dir, ".state/login-secret"), calls())
	}
	write(t, filepath.Join(dir, "server-started"), "2030-05-07T07:00:00Z")
	was := len(calls())
	up(t, dir)
	if again := calls()[was:]; strings.Contains(again, "delete pod server-0") {
		t.Errorf("restarts a server that is newer than the secret:\n%s", again)
	}
}

// Catches: a run that can't read what an admin made, goes on, and leaves it half changed.
func TestUpStopsWhenTheSignInCantBeRead(t *testing.T) {
	for _, read := range []string{"get configmap ploceus-login", "get secret ploceus-login"} {
		dir, calls := cluster(t)
		write(t, filepath.Join(dir, "settings"), atGitHub)
		write(t, filepath.Join(dir, "unreadable"), read)
		out, err := run(dir, "local/up.sh")
		if err == nil || !strings.Contains(out, "nothing is changed") {
			t.Errorf("%s: %v %s", read, err, out)
		}
		if changes := regexp.MustCompile(`(?m)^(go|helm) |\b(apply|create|delete|patch|restart|upgrade)\b|^docker (cp|run -d|buildx)`).FindString(
			strings.ReplaceAll(strings.ReplaceAll(calls(), "docker network create", ""), "docker run -d --name ploceus-", "")); changes != "" {
			t.Errorf("%s: %q in\n%s", read, changes, calls())
		}
	}
}

// Catches: settings of an admin taken for the stand-in's and overwritten, the stand-in's kept as an admin's, and an upgrade
// that goes on when it can't tell.
func TestAnUpgradeKeepsTheSettingsOfTheCluster(t *testing.T) {
	const standIn, theirs = "/local/stand-in.yaml:/login.yaml:ro", "/.state/login-values.yaml:/login.yaml:ro"
	for name, c := range map[string]struct{ settings, unreadable, gets, said string }{
		"none":                         {"", "", standIn, ""},
		"the stand-in's":               {atStandIn, "", standIn, ""},
		"an issuer at the stand-in":    {"issuer: \"http://login.ploceus-login.svc:8080\" # of OpenID Connect\n", "", standIn, ""},
		"github.com":                   {atGitHub, "", theirs, ""},
		"nothing set":                  {"{}\n", "", theirs, ""},
		"a host that starts like it":   {"issuer: https://login.ploceus.localhost.example\n", "", theirs, ""},
		"a user that looks like it":    {"issuer: https://login.ploceus.localhost@id.example/a\n", "", theirs, ""},
		"a path that looks like it":    {"issuer: https://id.example/@login.ploceus.localhost\n", "", theirs, ""},
		"partly":                       {strings.Replace(atStandIn, "token: http://login.ploceus-login.svc:8080", "token: https://p.example", 1), "", "", "only partly at the stand-in"},
		"written another way":          {"{clientID: c, issuer: 'https://id.example'}\n", "", "", "can't read"},
		"an address on the next line":  {"issuer:\n  https://id.example\n", "", "", "can't read"},
		"a ConfigMap without the file": {"", "", "", "has no login.yaml"},
		"an API server that fails":     {atGitHub, "get configmap", "", "can't read"},
	} {
		dir, calls := ready(t)
		if c.settings != "" {
			write(t, filepath.Join(dir, "settings"), c.settings)
		}
		if c.unreadable != "" {
			write(t, filepath.Join(dir, "unreadable"), c.unreadable)
		}
		if strings.HasSuffix(name, "without the file") {
			write(t, filepath.Join(dir, "settings"), "")
		}
		out, err := run(dir, "local/chart.sh", "upgrade")
		if c.gets == "" {
			if err == nil || !strings.Contains(out, c.said) || !strings.Contains(out, "nothing is changed") || strings.Contains(calls(), "docker") {
				t.Errorf("%s: %v %s\n%s", name, err, out, calls())
			}
		} else if err != nil || !strings.Contains(calls(), c.gets) {
			t.Errorf("%s: %v %s\n%s", name, err, out, calls())
		}
	}
}

// Catches: settings for GitHub that the server refuses, a stand-in that stays beside them, and a secret that is removed.
func TestSignInWithGitHub(t *testing.T) {
	for name, c := range map[string]struct {
		secret, said string
		removeFirst  bool
	}{
		"the stand-in's secret": {"stand-in-0a", "Now give the client secret of the app", true},
		"no secret":             {"", "Now give the client secret of the app", false},
		"a secret of theirs":    {real, "The cluster has a client secret already. It has to be the one of this app; if it isn't, replace it", true},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := ready(t)
			if c.secret != "" {
				write(t, filepath.Join(dir, "client-secret"), c.secret)
			}
			write(t, filepath.Join(dir, ".state/stand-in-word"), "w")
			out, err := run(dir, "local/sign-in.sh", "github", "Iv1.abc", "my-org")
			if err != nil {
				t.Fatalf("%v: %s\n%s", err, out, calls())
			}
			all := calls()
			if upgrade, gone := strings.Index(all, "/.state/sign-in.yaml:/login.yaml:ro"), strings.Index(all, "delete -f local/login.yaml --ignore-not-found"); upgrade < 0 || gone < upgrade {
				t.Errorf("settings first, then the stand-in goes:\n%s", all)
			}
			if strings.Contains(all, `patch secret ploceus-login --type=merge -p {"immutable":true}`) != (c.secret != "") {
				t.Errorf("immutable:\n%s", all)
			}
			if has(t, dir, "client-secret") != c.secret || has(t, dir, ".state/stand-in-word") != "" || !strings.Contains(out, "The address http://ui.ploceus.localhost:18088 is closed") ||
				!strings.Contains(out, c.said) || !strings.Contains(out, "create secret generic ploceus-login --from-file=client-secret=<file>") ||
				strings.Contains(out, "already") != (c.secret == real) || !strings.Contains(out, "delete pod server-0") ||
				strings.Contains(out, "delete secret ploceus-login") != c.removeFirst || strings.Contains(out+all, real) {
				t.Errorf("%q\n%s\n%s", has(t, dir, "client-secret"), out, all)
			}
			// What it wrote, as the server reads it with a secret of GitHub.
			var values struct{ Login map[string]any }
			if err := yaml.Unmarshal([]byte(has(t, dir, ".state/sign-in.yaml")), &values); err != nil {
				t.Fatal(err)
			}
			settings, err := yaml.Marshal(values.Login)
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "written"), string(settings))
			write(t, filepath.Join(dir, "real"), real)
			s, err := login.Read(filepath.Join(dir, "written"), filepath.Join(dir, "real"))
			if err != nil || s.Address != "http://ui.ploceus.localhost:18088" || s.ClientID != "Iv1.abc" || s.Issuer != "https://github.com" ||
				strings.Join(s.Organisations, " ") != "my-org" {
				t.Errorf("%+v %v", s, err)
			}
		})
	}
}

// Catches: a way back that removes the secret of an admin or sends it to the stand-in, and one that leaves no stand-in,
// secret or word.
func TestSignInWithTheStandInAgain(t *testing.T) {
	for name, c := range map[string]struct {
		settings, secret string
		goes             bool
	}{
		"from GitHub, after removing its secret": {atGitHub, "", true},
		"from GitHub with the stand-in's secret": {atGitHub, "stand-in-0a", true},
		"at the stand-in with an old secret":     {atStandIn, strings.Repeat("0f", 24), true},
		"from GitHub with its secret":            {atGitHub, real, false},
		"at the stand-in with a real secret":     {atStandIn, real, false},
		"from GitHub with one like an old one":   {atGitHub, strings.Repeat("0f", 24), false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := ready(t)
			write(t, filepath.Join(dir, "settings"), c.settings)
			if c.secret != "" {
				write(t, filepath.Join(dir, "client-secret"), c.secret)
			}
			write(t, filepath.Join(dir, "secret-made"), "2030-05-06T07:00:00Z")
			write(t, filepath.Join(dir, "server-started"), "2030-05-01T07:00:00Z")
			out, err := run(dir, "local/sign-in.sh", "stand-in")
			all, secret := calls(), has(t, dir, "client-secret")
			if !c.goes {
				if err == nil || secret != c.secret || !strings.Contains(out, "delete secret ploceus-login") || strings.Contains(out+all, c.secret) ||
					regexp.MustCompile(`docker|apply|create|delete|patch`).MatchString(all) {
					t.Errorf("%v: %s\n%s", err, out, all)
				}
				return
			}
			if err != nil || !strings.HasPrefix(secret, "stand-in-") || has(t, dir, "word") == "" || has(t, dir, ".state/stand-in-word") != has(t, dir, "word") ||
				!strings.Contains(all, "/local/stand-in.yaml:/login.yaml:ro") || !strings.Contains(all, "apply -f local/login.yaml") ||
				!strings.Contains(all, `patch secret ploceus-login`) || !strings.Contains(all, "delete pod server-0") {
				t.Errorf("%v: %q %s\n%s", err, secret, out, all)
			}
		})
	}
}

// Catches: an argument that becomes a setting of its own in the file of the settings.
func TestSignInTakesNamesOnly(t *testing.T) {
	for _, args := range [][]string{{"github", "a\"\nissuer: https://id.example"}, {"github", "a", "o\"]\nissuer: x"}, {"github"}, {"stand-in", "x"}, {}} {
		dir, calls := ready(t)
		if out, err := run(dir, "local/sign-in.sh", args...); err == nil || calls() != "" {
			t.Errorf("%q: %v %s\n%s", args, err, out, calls())
		}
	}
}

// Catches: a secret of an admin that up.sh removes because it takes it for one of an older up.sh, a run with it that says
// nothing while sign-in is off, and that advice where the secret is the stand-in's.
func TestUpSaysThatARealSecretLeavesTheStandInOff(t *testing.T) {
	const said = "sign-in is off"
	const remove = "kubectl --kubeconfig .state/admin.yaml -n ploceus-system delete secret ploceus-login\n"
	for name, c := range map[string]struct {
		settings, secret string
		off              bool
	}{
		"the settings of the stand-in": {atStandIn, real, true},
		"no settings":                  {"", real, true},
		"the stand-in's secret":        {atStandIn, "stand-in-0a", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			if c.settings != "" {
				write(t, filepath.Join(dir, "settings"), c.settings)
			}
			write(t, filepath.Join(dir, "client-secret"), c.secret)
			out := up(t, dir)
			if has(t, dir, "client-secret") != c.secret || strings.Contains(out, said) != c.off || strings.Contains(out, remove) != c.off ||
				!strings.Contains(out, "Ploceus is up") || strings.Contains(out+calls(), c.secret) {
				t.Errorf("%q\n%s\n%s", has(t, dir, "client-secret"), out, calls())
			}
		})
	}
}
