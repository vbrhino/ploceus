package platform

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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

// Catches: a script for the local cluster that changes the cluster elsewhere whose key "ploceus cluster use" put in the folder,
// or that writes its own key over that one.
func TestNoScriptTouchesAClusterElsewhere(t *testing.T) {
	for _, script := range []string{"bash local/up.sh", "bash local/chart.sh upgrade", "bash local/sign-in.sh stand-in", "bash test/load.sh 2"} {
		dir, calls := ready(t)
		folders(t, dir, "test")
		load, err := os.ReadFile("../test/load.sh")
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "test/load.sh"), string(load))
		write(t, filepath.Join(dir, ".state/cluster.json"), "{}")
		cmd := exec.Command("bash", "-c", script)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "ploceus cluster forget") || calls() != "" || has(t, dir, ".state/admin.yaml") != "x" {
			t.Errorf("%s: %v, called %q\n%s", script, err, calls(), out)
		}
	}
}

// Catches: a new cluster without what the stand-in needs, a secret or a word that isn't the one of the cluster, and a
// second run that makes others, so that other checkouts lose theirs.
func TestUpMakesTheSecretAndTheWordOnce(t *testing.T) {
	withStandIn(t)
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
			for _, not := range []string{"local/login.yaml", "people add", "created ", "delete secret ploceus-login", "delete --raw"} {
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

// Catches: a Secret that holds nothing taken for an admin's or for none: up.sh keeps it for good or says nothing of it,
// and at the stand-in nobody signs in.
func TestUpAndAnEmptySecret(t *testing.T) {
	dir, calls := cluster(t)
	write(t, filepath.Join(dir, "settings"), ofGitHub)
	write(t, filepath.Join(dir, "client-secret"), " \n")
	out := up(t, dir)
	if !strings.Contains(out, "the server signs nobody in: the client secret of the cluster is empty; for a GitHub App: local/sign-in.sh github <client ID> [organisation]") || has(t, dir, "client-secret") != " \n" ||
		strings.Contains(calls(), "patch secret ploceus-login") {
		t.Errorf("%s\n%s", out, calls())
	}
	withStandIn(t)
	dir, calls = cluster(t)
	write(t, filepath.Join(dir, "client-secret"), "\n")
	if out := up(t, dir); !strings.HasPrefix(has(t, dir, "client-secret"), "stand-in-") || strings.Contains(out, "sign-in is off") {
		t.Errorf("%q %s\n%s", has(t, dir, "client-secret"), out, calls())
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
	withStandIn(t)
	old := strings.Repeat("0f", 24)
	dir, calls := cluster(t)
	write(t, filepath.Join(dir, "settings"), atStandIn) // without them it could be somebody's own, and stays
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
	const none = "login: {}\n" // what Helm gets when sign-in is off
	for name, c := range map[string]struct{ settings, unreadable, gets, said string }{
		"none":                         {"", "", theirs, ""},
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
		} else if (name == "none" || name == "nothing set") != (has(t, dir, ".state/login-values.yaml") == none) {
			t.Errorf("%s: Helm gets %q", name, has(t, dir, ".state/login-values.yaml"))
		}
	}
}

const secretOfApp = "a-secret-of-the-app"

// Catches: settings for GitHub that the server refuses, a secret that isn't the one that was given or a Secret that can
// change, a server that keeps the one it mounted, and a stand-in that stays beside them.
func TestSignInWithGitHub(t *testing.T) {
	for name, secret := range map[string]string{"the stand-in's secret": "stand-in-0a", "no secret": "", "an empty one": " \n", "another one": real} {
		t.Run(name, func(t *testing.T) {
			dir, calls := ready(t)
			if secret != "" {
				write(t, filepath.Join(dir, "client-secret"), secret)
			}
			write(t, filepath.Join(dir, ".state/stand-in-word"), "w")
			out, err := given(dir, secretOfApp+"\n", "local/sign-in.sh", "github", "Iv1.abc", "my-org")
			if err != nil {
				t.Fatalf("%v: %s\n%s", err, out, calls())
			}
			all := calls()
			inOrder(t, all, "/.state/sign-in.yaml:/login.yaml:ro", "delete secret ploceus-login --ignore-not-found",
				"created ploceus-login immutable=true", "delete -f local/login.yaml --ignore-not-found", "delete pod server-0",
				"rollout status statefulset/server", "ploceus people", "get ingress/server")
			if strings.Count(all, "delete pod server-0") != 1 || has(t, dir, "client-secret") != secretOfApp || has(t, dir, ".state/stand-in-word") != "" ||
				!strings.Contains(out, "The address http://ui.ploceus.localhost:18088 is closed; local/up.sh opens it") ||
				!strings.Contains(out, "make the first one with: ./ploceus people add <name> --admin") ||
				strings.Contains(out, "Client secret of the app") || strings.Contains(out, secretOfApp) {
				t.Errorf("%q\n%s\n%s", has(t, dir, "client-secret"), out, all)
			}
			asTheServerReads(t, dir)
		})
	}
}

// asTheServerReads takes what sign-in.sh wrote, with the secret that the cluster got.
func asTheServerReads(t *testing.T, dir string) {
	t.Helper()
	var values struct{ Login map[string]any }
	if err := yaml.Unmarshal([]byte(has(t, dir, ".state/sign-in.yaml")), &values); err != nil {
		t.Fatal(err)
	}
	settings, err := yaml.Marshal(values.Login)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "written"), string(settings))
	s, err := login.Read(filepath.Join(dir, "written"), filepath.Join(dir, "client-secret"))
	if err != nil || s.Address != "http://ui.ploceus.localhost:18088" || s.ClientID != "Iv1.abc" || s.Issuer != "https://github.com" ||
		s.Secret != secretOfApp || strings.Join(s.Organisations, " ") != "my-org" {
		t.Errorf("%+v %v", s, err)
	}
}

// Catches: a secret that loses its last line or gets blanks or a second line with it, so that GitHub refuses every
// sign-in.
func TestSignInTakesOneLineOfStdin(t *testing.T) {
	for _, stdin := range []string{secretOfApp, secretOfApp + "\r\n", "  \t" + secretOfApp + " \r", secretOfApp + "\nanother line\n"} {
		dir, calls := ready(t)
		if out, err := given(dir, stdin, "local/sign-in.sh", "github", "Iv1.abc"); err != nil || has(t, dir, "client-secret") != secretOfApp {
			t.Errorf("%q: %q %v %s\n%s", stdin, has(t, dir, "client-secret"), err, out, calls())
		}
	}
}

// snapshot is everything in a folder.
func snapshot(t *testing.T, folder string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(folder, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		all[file] = read(t, file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

var changes = regexp.MustCompile(`(?m)^docker |\b(apply|create|delete|patch|restart|upgrade)\b`)

// Catches: a run without a secret that can be one, which changes the settings, the Secret or .state all the same and so
// leaves the cluster without sign-in.
func TestSignInRefusesWhatIsNoSecretOfAnApp(t *testing.T) {
	for stdin, said := range map[string]string{
		"": "the client secret is empty; nothing is changed", "\n": "the client secret is empty", " \t\r\n": "the client secret is empty",
		"stand-in-0a\n": "the client secret of the stand-in; nothing is changed",
	} {
		dir, calls := ready(t)
		write(t, filepath.Join(dir, "settings"), atGitHub)
		write(t, filepath.Join(dir, "client-secret"), real)
		before := snapshot(t, filepath.Join(dir, ".state"))
		out, err := given(dir, stdin, "local/sign-in.sh", "github", "Iv1.abc")
		if err == nil || !strings.Contains(out, said) || changes.MatchString(calls()) || has(t, dir, "client-secret") != real ||
			!maps.Equal(before, snapshot(t, filepath.Join(dir, ".state"))) {
			t.Errorf("%q: %v %s\n%s", stdin, err, out, calls())
		}
	}
}

// Catches: the secret in the arguments or the environment of a program, which others on the machine can read, in the
// output, or in a file that stays.
func TestSignInShowsTheSecretToNobody(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Fatal(err)
	}
	dir, calls := ready(t)
	write(t, filepath.Join(dir, "client-secret"), real)
	write(t, filepath.Join(dir, "bin/jq"), "#!/bin/sh\necho \"jq $*\" >> '"+dir+"/calls'\nenv >> '"+dir+"/environment'\nexec '"+jq+"' \"$@\"\n")
	write(t, filepath.Join(dir, "bin/kubectl"), strings.Replace(has(t, dir, "bin/kubectl"), "\nd=", "\nenv >> '"+dir+"/environment'\nd=", 1))
	t.Setenv("secret", "one-of-a-shell") // an exported variable stays exported when it is assigned
	out, err := given(dir, secretOfApp+"\n", "local/sign-in.sh", "github", "Iv1.abc")
	if err != nil || has(t, dir, "environment") == "" || !strings.Contains(calls(), "jq ") || strings.Contains(out, secretOfApp) {
		t.Fatalf("%v %s\n%s", err, out, calls())
	}
	for file, text := range snapshot(t, dir) {
		if file != filepath.Join(dir, "client-secret") && strings.Contains(text, secretOfApp) {
			t.Errorf("the secret is in %s:\n%s", file, text)
		}
	}
}

// Catches: a run that leaves the cluster without the secret, or a server that doesn't run, and says nothing that helps.
func TestSignInSaysWhatFailed(t *testing.T) {
	dir, calls := ready(t)
	write(t, filepath.Join(dir, "client-secret"), real)
	write(t, filepath.Join(dir, "refuses-create"), "")
	out, err := given(dir, secretOfApp, "local/sign-in.sh", "github", "Iv1.abc")
	if err == nil || !strings.Contains(out, "the cluster has no client secret now; run the same command again") || strings.Contains(calls(), "delete pod") {
		t.Errorf("%v %s\n%s", err, out, calls())
	}
	if err := os.Remove(filepath.Join(dir, "refuses-create")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "stuck"), "")
	out, err = given(dir, secretOfApp, "local/sign-in.sh", "github", "Iv1.abc")
	if err == nil || !strings.Contains(out, "the server didn't start again") || has(t, dir, "client-secret") != secretOfApp {
		t.Errorf("%v %s\n%s", err, out, calls())
	}
}

// Catches: a script that stops because the pod of the server is just being replaced, or goes on when it can't be deleted.
func TestAServerPodThatIsBeingReplaced(t *testing.T) {
	for name, c := range map[string]struct {
		stdin string
		args  []string
	}{
		"a restart":                  {secretOfApp, []string{"github", "Iv1.abc"}},
		"a server older than secret": {"", []string{"stand-in"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := ready(t)
			write(t, filepath.Join(dir, "secret-made"), "2030-05-06T07:00:00Z")
			write(t, filepath.Join(dir, "server-started"), "2030-05-01T07:00:00Z")
			write(t, filepath.Join(dir, "no-pod"), "")
			if out, err := given(dir, c.stdin, "local/sign-in.sh", c.args...); err != nil || !strings.Contains(calls(), "delete pod server-0") {
				t.Errorf("%v %s\n%s", err, out, calls())
			}
			write(t, filepath.Join(dir, "unreadable"), "delete pod server-0")
			if out, err := given(dir, c.stdin, "local/sign-in.sh", c.args...); err == nil {
				t.Errorf("goes on: %s\n%s", out, calls())
			}
		})
	}
}

// Catches: a secret that replaces the one of the cluster although the settings weren't changed.
func TestSignInStopsWhenTheSettingsCantBeSet(t *testing.T) {
	dir, calls := ready(t)
	write(t, filepath.Join(dir, "client-secret"), real)
	write(t, filepath.Join(dir, "bin/docker"), has(t, dir, "bin/docker")+`case "$*" in *'upgrade --install ploceus'*) exit 1;; esac`+"\n")
	out, err := given(dir, secretOfApp, "local/sign-in.sh", "github", "Iv1.abc")
	if err == nil || !strings.Contains(calls(), "upgrade --install ploceus") || has(t, dir, "client-secret") != real ||
		regexp.MustCompile(`\b(create|delete)\b`).MatchString(calls()) {
		t.Errorf("%v %s\n%s", err, out, calls())
	}
}

// Catches: a run that fails after the settings changed, and leaves a person with only the error of kubectl.
func TestSignInSaysThatTheSettingsAreSet(t *testing.T) {
	for _, refused := range []string{"delete secret ploceus-login", "delete -f local/login.yaml"} {
		dir, calls := ready(t)
		write(t, filepath.Join(dir, "client-secret"), real)
		write(t, filepath.Join(dir, "unreadable"), refused)
		out, err := given(dir, secretOfApp, "local/sign-in.sh", "github", "Iv1.abc")
		if err == nil || !strings.Contains(out, "the sign-in settings are GitHub's already; run the same command again\n") {
			t.Errorf("%s: %v %s\n%s", refused, err, out, calls())
		}
	}
}

// listed is the program of a checkout, whose list of people is the file "people" and can't be read with
// "people-unreadable". It adds as the real one does, unless there is "unknown".
func listed(t *testing.T, dir string) {
	t.Helper()
	write(t, filepath.Join(dir, "ploceus"), "#!/bin/sh\nd='"+dir+"'\necho \"ploceus $*\" >> $d/calls\n"+`case "$*" in
people) [ ! -f $d/people-unreadable ] || exit 1; cat $d/people 2>/dev/null; exit 0;;
'people add '*) [ ! -f $d/unknown ] || { echo "ploceus: GitHub has no account $3" >&2; exit 1; }
  case "$*" in *' --yes') [ ! -f $d/blocked ] || { echo "ploceus: $3 is blocked" >&2; exit 1; }; echo "$3 is a global admin";;
  *) echo "$3, number 7 at https://github.com; account made on 2020-01-02"; echo "ploceus: nothing is written; repeat with --yes" >&2; exit 1;; esac;;
esac
`)
}

const (
	githubAdmin = "bea  7  https://github.com  approved  global admin\n"
	addCommand  = "./ploceus people add <name> --admin"
)

// Catches: nothing said about the first admin when there is none of GitHub, something said when there is one, a failed
// run although sign-in is set, and a question where nobody can answer.
func TestSignInSaysWhetherThereIsAFirstAdmin(t *testing.T) {
	for name, c := range map[string]struct{ people, mark, said string }{
		"one of GitHub":             {githubAdmin, "", ""},
		"none":                      {"", "", "No global admin yet; make the first one with: " + addCommand},
		"one of another provider":   {"alice  1001  http://login.ploceus.localhost:18088  approved  global admin\n", "", "No global admin yet"},
		"one of GitHub who isn't":   {"bea  7  https://github.com  approved  -\n", "", "No global admin yet"},
		"a list that can't be read": {"", "people-unreadable", "whether there is a global admin isn't known: ./ploceus people. Without one: " + addCommand},
		"no program":                {"", "no program", "Make the first global admin with " + addCommand + ", once local/up.sh built ./ploceus."},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := ready(t)
			listed(t, dir)
			write(t, filepath.Join(dir, "people"), c.people)
			switch c.mark {
			case "no program":
				if err := os.Remove(filepath.Join(dir, "ploceus")); err != nil {
					t.Fatal(err)
				}
			case "":
			default:
				write(t, filepath.Join(dir, c.mark), "")
			}
			out, err := given(dir, secretOfApp, "local/sign-in.sh", "github", "Iv1.abc")
			if err != nil || c.said == "" && strings.Contains(out, "global admin") || !strings.Contains(out, c.said) ||
				c.mark == "people-unreadable" && strings.Contains(out, "No global admin") ||
				strings.Contains(out, "GitHub login of") || strings.Contains(calls(), "people add") {
				t.Errorf("%v %s\n%s", err, out, calls())
			}
		})
	}
}

// terminal types at a command as a person: for each step it waits for the words, and with a hidden one for a terminal
// without echo too.
const terminal = `import json, os, pty, select, signal, sys, termios, time
pid, fd = pty.fork()
if pid == 0:
    signal.signal(signal.SIGINT, signal.SIG_DFL)  # a test that runs in the background ignores it
    os.execvp(sys.argv[2], sys.argv[2:])
out, end = b'', time.time() + 60
def pump():
    global out
    if time.time() > end:
        sys.exit('too long: %r' % out)
    if select.select([fd], [], [], 0.05)[0]:
        try:
            data = os.read(fd, 4096)
        except OSError:
            return False
        out += data
        return bool(data)
    return True
seen = 0
for words, typed, hidden in json.loads(sys.argv[1]):
    while True:
        at = out.find(words.encode(), seen)
        if at >= 0 and not (hidden and termios.tcgetattr(fd)[3] & termios.ECHO):
            break
        if not pump():
            sys.exit('never asked %r: %r' % (words, out))
    seen = at + len(words)
    os.write(fd, typed.encode())
while pump():
    pass
os.waitpid(pid, 0)
sys.stdout.buffer.write(out)
`

type step struct {
	words, typed string
	hidden       bool
}

// typed is what a terminal shows of sign-in.sh, and at its end the status and whether the terminal echoes again.
func typed(t *testing.T, dir string, steps ...step) string {
	t.Helper()
	// A sandbox can refuse every terminal. CI never passes over this.
	if exec.Command("python3", "-I", "-c", "import pty; pty.openpty()").Run() != nil && os.Getenv("CI") == "" {
		t.Skip("no terminal can be opened here")
	}
	var list [][]any
	for _, s := range steps {
		list = append(list, []any{s.words, s.typed, s.hidden})
	}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	drive := filepath.Join(t.TempDir(), "drive.py")
	write(t, drive, terminal)
	// The outer shell lives through Ctrl-C, and looks at the terminal after the script.
	cmd := exec.Command("python3", "-I", drive, string(raw), "bash", "-c",
		`trap : INT; local/sign-in.sh github Iv1.abc; echo "status $?"; stty -a | tr ' ;' '\n\n' | grep -x -e echo -e -echo`)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.ReplaceAll(string(out), "\r", "")
}

var (
	atSecret = step{"(not shown): ", secretOfApp + "\n", true}
	atName   = "(Enter skips): "
	atYes    = "[y/N] "
)

// Catches: a question that shows the secret or hides that it replaces one, a terminal that stays without echo, and an
// admin that nobody said yes to, or none although somebody did.
func TestSignInAsks(t *testing.T) {
	for name, c := range map[string]struct {
		secret, mark string
		steps        []step
		said         []string
		adds         int // calls of "people add"
	}{
		"skipped":            {"", "", []step{{atName, "\n", false}}, []string{"Client secret of the app (not shown): ", addCommand}, 0},
		"a yes":              {real, "", []step{{atName, " octo \n", false}, {atYes, "y\n", false}}, []string{"which replaces the one that the cluster has", "octo, number 7", "octo is a global admin"}, 2},
		"a no":               {"", "", []step{{atName, "octo\n", false}, {atYes, "\n", false}}, []string{"octo, number 7", addCommand}, 1},
		"a write that fails": {"", "blocked", []step{{atName, "octo\n", false}, {atYes, "y\n", false}}, []string{"octo is blocked", addCommand}, 2},
		"no such account":    {"", "unknown", []step{{atName, "octo\n", false}}, []string{"GitHub has no account octo", addCommand}, 1},
		"a flag":             {"", "", []step{{atName, "-yes\n", false}}, []string{"that is no GitHub login", addCommand}, 0},
		"two words":          {"", "", []step{{atName, "a b\n", false}}, []string{"that is no GitHub login", addCommand}, 0},
		"a name too long":    {"", "", []step{{atName, strings.Repeat("a", 40) + "\n", false}}, []string{"that is no GitHub login"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := ready(t)
			listed(t, dir)
			if c.secret != "" {
				write(t, filepath.Join(dir, "client-secret"), c.secret)
			}
			if c.mark != "" {
				write(t, filepath.Join(dir, c.mark), "")
			}
			out := typed(t, dir, append([]step{atSecret}, c.steps...)...)
			for _, said := range append(c.said, "status 0\necho\n") {
				if !strings.Contains(out, said) {
					t.Errorf("no %q in\n%s", said, out)
				}
			}
			all := calls()
			if strings.Contains(out, secretOfApp) || has(t, dir, "client-secret") != secretOfApp || strings.Count(all, "people add ") != c.adds ||
				strings.Contains(out, "that is no GitHub login") != slices.Contains(c.said, "that is no GitHub login") ||
				strings.Contains(all, "--yes") != (c.adds == 2) || strings.Contains(out, "replaces") != (c.secret != "") ||
				c.adds == 2 && (!strings.Contains(all, "ploceus people add octo --admin --yes\n") || strings.Contains(out, "nothing is written") ||
					strings.Contains(out, addCommand) != (c.mark == "blocked")) {
				t.Errorf("%s\n%s", out, all)
			}
		})
	}
}

// Catches: a Ctrl-C at the question that changes something, or that leaves the terminal without echo.
func TestSignInStoppedAtTheQuestion(t *testing.T) {
	dir, calls := ready(t)
	write(t, filepath.Join(dir, "client-secret"), real)
	before := snapshot(t, filepath.Join(dir, ".state"))
	out := typed(t, dir, step{"(not shown): ", "\x03", true})
	if !strings.Contains(out, "status 130\necho\n") || changes.MatchString(calls()) || has(t, dir, "client-secret") != real ||
		!maps.Equal(before, snapshot(t, filepath.Join(dir, ".state"))) {
		t.Errorf("%s\n%s", out, calls())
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
		"from GitHub with an empty secret":       {atGitHub, " \n", true},
		"from GitHub with its secret":            {atGitHub, real, false},
		"at the stand-in with a real secret":     {atStandIn, real, false},
		"from GitHub with one like an old one":   {atGitHub, strings.Repeat("0f", 24), false},
		"from nothing with one like an old one":  {"{}\n", strings.Repeat("0f", 24), false},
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
			if !strings.Contains(out, "local/up.sh removes the stand-in again; PLOCEUS_STAND_IN=1 local/up.sh keeps it.\n") ||
				!strings.Contains(out, "is closed; PLOCEUS_STAND_IN=1 local/up.sh opens it") {
				t.Errorf("%s", out)
			}
			if err != nil || !strings.HasPrefix(secret, "stand-in-") || has(t, dir, "word") == "" || has(t, dir, ".state/stand-in-word") != has(t, dir, "word") ||
				!strings.Contains(all, "/local/stand-in.yaml:/login.yaml:ro") || !strings.Contains(all, "apply -f local/login.yaml") ||
				!strings.Contains(all, `patch secret ploceus-login`) || !strings.Contains(all, "delete pod server-0") {
				t.Errorf("%v: %q %s\n%s", err, secret, out, all)
			}
		})
	}
}

// Catches: a Secret without the key client-secret taken for an admin's, so that the way back stops at it.
func TestSignInWithASecretWithoutItsKey(t *testing.T) {
	dir, calls := ready(t)
	write(t, filepath.Join(dir, "settings"), atGitHub)
	write(t, filepath.Join(dir, "client-secret"), "not under that key")
	write(t, filepath.Join(dir, "keyless"), "")
	if out, err := run(dir, "local/sign-in.sh", "stand-in"); err != nil || !strings.HasPrefix(has(t, dir, "client-secret"), "stand-in-") {
		t.Errorf("%v: %s\n%s", err, out, calls())
	}
}

// Catches: a secret that was made without the name of its key, taken for an empty Secret and so removed: GitHub shows it
// only once. And a Secret with nothing under another key that stops the way back.
func TestASecretUnderAnotherKeyStays(t *testing.T) {
	for name, c := range map[string]struct{ settings, value string }{
		"from GitHub":     {atGitHub, real},
		"at the stand-in": {atStandIn, real},
		"nothing in it":   {atGitHub, " \n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := ready(t)
			write(t, filepath.Join(dir, "settings"), c.settings)
			write(t, filepath.Join(dir, "client-secret"), c.value)
			write(t, filepath.Join(dir, "under"), "secret.txt")
			out, err := run(dir, "local/sign-in.sh", "stand-in")
			if c.value != real {
				if err != nil || !strings.HasPrefix(has(t, dir, "client-secret"), "stand-in-") {
					t.Errorf("%v: %s\n%s", err, out, calls())
				}
				return
			}
			if err == nil || has(t, dir, "client-secret") != real || !strings.Contains(out, "delete secret ploceus-login") || changes.MatchString(calls()) {
				t.Errorf("%v: %s\n%s", err, out, calls())
			}
		})
	}
	withStandIn(t)
	dir, calls := cluster(t)
	write(t, filepath.Join(dir, "settings"), atStandIn)
	write(t, filepath.Join(dir, "client-secret"), real)
	write(t, filepath.Join(dir, "under"), "secret.txt")
	if out := up(t, dir); has(t, dir, "client-secret") != real || !strings.Contains(out, "sign-in is off") || strings.Contains(calls(), "delete secret ploceus-login") ||
		strings.Contains(calls(), "delete --raw") {
		t.Errorf("%s\n%s", out, calls())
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
		"settings without a provider":  {"issuer: http://login.ploceus-login.svc:8080\n", real, true},
		"the stand-in's secret":        {atStandIn, "stand-in-0a", false},
	} {
		t.Run(name, func(t *testing.T) {
			withStandIn(t)
			dir, calls := cluster(t)
			if c.settings != "" {
				write(t, filepath.Join(dir, "settings"), c.settings)
			}
			write(t, filepath.Join(dir, "client-secret"), c.secret)
			out := up(t, dir)
			if has(t, dir, "client-secret") != c.secret || strings.Contains(out, said) != c.off || strings.Contains(out, remove) != c.off ||
				strings.Contains(out, "and PLOCEUS_STAND_IN=1 local/up.sh again") != c.off ||
				!strings.Contains(out, "Ploceus is up") || strings.Contains(out+calls(), c.secret) {
				t.Errorf("%q\n%s\n%s", has(t, dir, "client-secret"), out, calls())
			}
		})
	}
}
