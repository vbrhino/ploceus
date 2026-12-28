package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	noSettings = "{}\n"
	removed    = "Sign-in through the stand-in is off and the stand-in is removed"
	secretKept = "The cluster has a client secret and no sign-in settings for it. It stays."
)

// oldSecret is as an older local/up.sh made the client secret.
var oldSecret = strings.Repeat("0f", 24)

// noneOfTheStandIn says that nothing of the stand-in is in the cluster or the checkout, and that no run made any.
func noneOfTheStandIn(t *testing.T, dir, all, out string) {
	t.Helper()
	for _, not := range []string{"created ", "people add", "local/login.yaml", "login.address="} {
		if strings.Contains(all, not) {
			t.Errorf("%q in\n%s", not, all)
		}
	}
	for _, line := range strings.Split(all, "\n") {
		// "helm template" of the builder takes its settings, and installs nothing.
		if strings.Contains(line, "upgrade --install ploceus") && strings.Contains(line, "local/stand-in.yaml") {
			t.Errorf("installs the settings of the stand-in: %s", line)
		}
	}
	if has(t, dir, "client-secret") != "" || has(t, dir, "word") != "" || has(t, dir, ".state/stand-in-word") != "" {
		t.Errorf("a secret or a word:\n%s", all)
	}
	for _, not := range []string{"global admin", "gets in", "no client secret of the provider", "give the page the address", "alice"} {
		if strings.Contains(out, not) {
			t.Errorf("says %q:\n%s", not, out)
		}
	}
}

// saysHowToCouple says that a run ends with what is in the way of the address, and how to sign in with GitHub.
func saysHowToCouple(t *testing.T, out string) {
	t.Helper()
	inOrder(t, out, "stays closed until this is solved and local/up.sh ran again:\nsign-in is off\n",
		`"A GitHub App of your own" in docs/guide.md`, "local/sign-in.sh github <client ID>\n  local/up.sh\n",
		"Until then ./ploceus ui shows the environments.\n")
}

// Catches: a new cluster that gets a secret, a word, "alice", the pod or the settings of the stand-in without being asked,
// and a second run that takes the settings of none for those of GitHub.
func TestUpInstallsNoStandIn(t *testing.T) {
	dir, calls := cluster(t)
	for run := range 2 {
		was := len(calls())
		out := up(t, dir)
		all := calls()[was:]
		noneOfTheStandIn(t, dir, all, out)
		saysHowToCouple(t, out)
		if has(t, dir, "settings") != noSettings || !strings.Contains(all, "/.state/login-values.yaml:/login.yaml:ro") ||
			has(t, dir, ".state/login-values.yaml") != "login: {}\n" || present(dir, "ingress") || present(dir, "policy-address") ||
			strings.Contains(all, applied) || strings.Contains(out, removed) {
			t.Errorf("run %d: %q\n%s\n%s", run, has(t, dir, "settings"), out, all)
		}
	}
}

// Catches: a stand-in for a value of the variable that didn't ask for it.
func TestOnlyOneAsksForTheStandIn(t *testing.T) {
	for _, value := range []string{"0", "true", "yes", "11", " 1"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("PLOCEUS_STAND_IN", value)
			dir, calls := cluster(t)
			noneOfTheStandIn(t, dir, calls(), up(t, dir))
		})
	}
}

// Catches: a variable that goes on to the programs that up.sh starts, so that another run of it gets the stand-in.
func TestUpKeepsTheVariableToItself(t *testing.T) {
	withStandIn(t)
	dir, _ := cluster(t)
	write(t, filepath.Join(dir, "local/publish-infra.sh"), "#!/bin/sh\necho \"${PLOCEUS_STAND_IN-unset}\" > '"+dir+"/passed-on'\n")
	up(t, dir)
	if got := has(t, dir, "passed-on"); got != "unset\n" {
		t.Errorf("%q", got)
	}
}

// Catches: a cluster where sign-in is off that doesn't get the stand-in when it is asked for, or only half of it.
func TestUpPutsTheStandInWhereSignInIsOff(t *testing.T) {
	for name, secret := range map[string]string{"no secret": "", "an empty one": "\n", "that of the stand-in": "stand-in-0a"} {
		t.Run(name, func(t *testing.T) {
			withStandIn(t)
			dir, calls := cluster(t)
			write(t, filepath.Join(dir, "settings"), noSettings)
			if secret != "" {
				write(t, filepath.Join(dir, "client-secret"), secret)
			}
			out := up(t, dir)
			all := calls()
			inOrder(t, all, "/local/stand-in.yaml:/login.yaml:ro", "people add alice", "apply -f local/login.yaml", applied)
			if !strings.HasPrefix(has(t, dir, "client-secret"), "stand-in-") || has(t, dir, ".state/stand-in-word") == "" ||
				has(t, dir, "settings") != atStandIn || strings.Contains(out, "sign-in is off") {
				t.Errorf("%q\n%s\n%s", has(t, dir, "client-secret"), out, all)
			}
		})
	}
}

// standing is a cluster with the stand-in and an open address, and a run from here on doesn't ask for it.
func standing(t *testing.T) (dir string, calls func() string) {
	t.Helper()
	withStandIn(t)
	dir, calls = cluster(t)
	up(t, dir)
	if !present(dir, "ingress") || has(t, dir, "word") == "" {
		t.Fatalf("no stand-in:\n%s", calls())
	}
	t.Setenv("PLOCEUS_STAND_IN", "")
	return dir, calls
}

// gone says what a run leaves that removed the stand-in.
func gone(t *testing.T, dir, secret string) {
	t.Helper()
	if has(t, dir, "settings") != noSettings || has(t, dir, "client-secret") != secret || has(t, dir, ".state/stand-in-word") != "" ||
		present(dir, "ingress") || present(dir, "policy-address") {
		t.Errorf("settings %q, secret %q, word %q, ingress %v", has(t, dir, "settings"), has(t, dir, "client-secret"),
			has(t, dir, ".state/stand-in-word"), present(dir, "ingress"))
	}
}

// Catches: a stand-in that stays, an order that leaves the address open beside it, or takes the settings before what goes
// with them; a real secret, a person or an environment that goes with it; and a run that fails.
func TestUpRemovesTheStandInThatNobodyAskedFor(t *testing.T) {
	for name, c := range map[string]struct {
		secret string
		goes   bool
	}{
		"its secret":    {"stand-in-0a", true},
		"an old secret": {oldSecret, true},
		"no secret":     {"", false},
		"a real secret": {real, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := standing(t)
			if err := os.Remove(filepath.Join(dir, "client-secret")); err != nil {
				t.Fatal(err)
			}
			if c.secret != "" {
				write(t, filepath.Join(dir, "client-secret"), c.secret)
			}
			was := len(calls())
			out := up(t, dir)
			all := calls()[was:]
			left := c.secret
			steps := []string{"delete ingress server", "delete networkpolicy address"}
			if c.goes {
				left = ""
				steps = append(steps, "delete --raw /api/v1/namespaces/ploceus-system/secrets/ploceus-login -f -")
			}
			inOrder(t, all, append(steps, "delete -f local/login.yaml --ignore-not-found", "/.state/no-sign-in.yaml:/login.yaml:ro",
				"delete pod server-0", "rollout status statefulset/server")...)
			gone(t, dir, left)
			checkTheRemoval(t, all, out, c.goes, c.secret == real)
			if strings.Contains(out, secretKept) != (c.secret == real) || strings.Contains(out+all, real) {
				t.Errorf("%s", out)
			}
		})
	}
}

// checkTheRemoval says what a run that removes the stand-in says, deletes and makes.
func checkTheRemoval(t *testing.T, all, out string, secretGoes, secretStays bool) {
	t.Helper()
	// The variable alone is refused while a real secret stays.
	back, other := "PLOCEUS_STAND_IN=1 local/up.sh brings it back.", "run local/sign-in.sh stand-in, which first says how to remove the client secret that stays."
	if secretStays {
		back, other = other, back
	}
	if strings.Contains(out, other) || strings.Contains(all, "patch secret ploceus-login") != secretStays {
		t.Errorf("%s\n%s", out, all)
	}
	for _, said := range []string{removed, "who was in the list of people stays in it", back} {
		if !strings.Contains(out, said) {
			t.Errorf("no %q in\n%s", said, out)
		}
	}
	saysHowToCouple(t, out)
	for _, not := range []string{"created ", "people add", applied, "delete namespace", "-n ploceus-people delete"} {
		if strings.Contains(all, not) {
			t.Errorf("%q in\n%s", not, all)
		}
	}
	if strings.Contains(all, "secrets/ploceus-login") != secretGoes || strings.Contains(all, "delete secret ploceus-login") {
		t.Errorf("the secret:\n%s", all)
	}
}

// Catches: a removal that is stopped and that the next run takes for done.
func TestARemovalThatWasStoppedIsFinishedByTheNext(t *testing.T) {
	for _, step := range []string{"delete ingress server", "delete --raw", "delete -f local/login.yaml", "no-sign-in.yaml"} {
		t.Run(step, func(t *testing.T) {
			dir, calls := standing(t)
			docker := read(t, filepath.Join(dir, "bin/docker"))
			if step == "no-sign-in.yaml" { // the upgrade of the chart
				before(t, dir, "*'"+step+"'*) exit 1;;")
			} else {
				write(t, filepath.Join(dir, "unreadable"), step)
			}
			if out, err := run(dir, "local/up.sh"); err == nil || has(t, dir, "settings") != atStandIn {
				t.Fatalf("%v %s\n%s", err, out, calls())
			}
			write(t, filepath.Join(dir, "bin/docker"), docker)
			write(t, filepath.Join(dir, "unreadable"), "nothing of that name")
			if out := up(t, dir); !strings.Contains(out, removed) {
				t.Error(out)
			}
			gone(t, dir, "")
		})
	}
}

// untouched says that a refused run made, changed and removed nothing of sign-in or of the chart.
func untouched(t *testing.T, dir, all, settings, secret string) {
	t.Helper()
	for _, not := range []string{"created ", "webhook-tls", "upgrade --install ploceus", "delete secret", "delete --raw", "patch secret", "local/login.yaml", "people add"} {
		if strings.Contains(all, not) {
			t.Errorf("%q in\n%s", not, all)
		}
	}
	if has(t, dir, "settings") != settings || has(t, dir, "client-secret") != secret {
		t.Errorf("changed: %q %q", has(t, dir, "settings"), has(t, dir, "client-secret"))
	}
}

// refused runs up.sh, which has to refuse the stand-in over what is there.
func refused(t *testing.T, dir, over string) {
	t.Helper()
	out, err := run(dir, "local/up.sh")
	want := "the cluster has " + over + ", so the stand-in of PLOCEUS_STAND_IN=1 is not installed and sign-in is not changed. " +
		"Run local/up.sh without the variable to keep what is there, or local/sign-in.sh stand-in first"
	if err == nil || !strings.Contains(out, want) {
		t.Errorf("%v: %s", err, out)
	}
}

// Catches: the stand-in put over what somebody set up, before the run or while the images were built.
func TestUpRefusesTheStandInOverWhatSomebodySetUp(t *testing.T) {
	const another, secretAlone = "the sign-in settings of another provider", "a client secret that isn't the stand-in's"
	for name, c := range map[string]struct{ settings, secret, over string }{
		"GitHub":                           {atGitHub, real, another},
		"GitHub without a secret":          {atGitHub, "", another},
		"GitHub with the stand-in's":       {atGitHub, "stand-in-0a", another},
		"a real secret without settings":   {"", real, secretAlone},
		"an old secret without settings":   {"", oldSecret, secretAlone},
		"a real secret and empty settings": {noSettings, real, secretAlone},
	} {
		for _, when := range []string{"before the run", "while it builds"} {
			t.Run(name+" "+when, func(t *testing.T) {
				withStandIn(t)
				dir, calls := cluster(t)
				appear := ""
				for file, text := range map[string]string{"settings": c.settings, "client-secret": c.secret} {
					if text == "" {
						continue
					}
					if when == "before the run" {
						write(t, filepath.Join(dir, file), text)
						continue
					}
					write(t, filepath.Join(dir, "theirs-"+file), text)
					appear += "cp $d/theirs-" + file + " $d/" + file + "; "
				}
				if appear != "" {
					before(t, dir, "*--metadata-file*) "+appear+";;")
				}
				refused(t, dir, c.over)
				untouched(t, dir, calls(), c.settings, c.secret)
				if built := strings.Contains(calls(), "--metadata-file"); built != (when == "while it builds") {
					t.Errorf("built: %v\n%s", built, calls())
				}
			})
		}
	}
}

// Catches: a secret without settings that a run without the variable removes, changes the value of, or says nothing about.
func TestUpKeepsASecretWithoutSettings(t *testing.T) {
	for name, secret := range map[string]string{"a real one": real, "an old one": oldSecret} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			write(t, filepath.Join(dir, "client-secret"), secret)
			out := up(t, dir)
			if has(t, dir, "client-secret") != secret || !strings.Contains(out, secretKept) || strings.Contains(out+calls(), secret) ||
				strings.Contains(calls(), "delete --raw") || strings.Contains(calls(), "delete secret ploceus-login") || strings.Contains(calls(), "local/login.yaml") {
				t.Errorf("%s\n%s", out, calls())
			}
		})
	}
}

// meanwhile makes the fake cluster run this shell command when it is asked for what the pattern of "case" matches.
func meanwhile(t *testing.T, dir, pattern, command string) {
	t.Helper()
	file := filepath.Join(dir, "bin/kubectl")
	write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n", "f=${0%/*}/..\ncase \"$*\" in "+pattern+") "+command+";; esac\n", 1))
}

// signsInWithGitHub is what local/sign-in.sh github does in another terminal: settings and secret of its own.
func signsInWithGitHub(t *testing.T, dir, secret string) (command string) {
	t.Helper()
	write(t, filepath.Join(dir, "theirs-settings"), atGitHub)
	write(t, filepath.Join(dir, "theirs-secret"), secret)
	return "cp $d/theirs-settings $d/settings; cp $d/theirs-secret $d/client-secret"
}

// theirsStays says that what signsInWithGitHub set is still there, and that no settings were written over it.
func theirsStays(t *testing.T, dir, all, out, secret string) {
	t.Helper()
	if has(t, dir, "settings") != atGitHub || has(t, dir, "client-secret") != secret || strings.Contains(all, "no-sign-in.yaml") ||
		strings.Contains(out, removed) || strings.Contains(out+all, secret) {
		t.Errorf("%q %q\n%s\n%s", has(t, dir, "settings"), has(t, dir, "client-secret"), out, all)
	}
}

// Catches: a removal that writes over, or deletes, the sign-in that somebody else sets while it runs; a secret that is
// judged by settings of before; and a chart that isn't upgraded then.
func TestUpLeavesTheSignInThatIsSetWhileItRemoves(t *testing.T) {
	const changed = "The sign-in settings were changed while this ran, and stay as they are."
	// Once: after the first of the two reads that follow the closing of the address, whichever it is.
	between := func(t *testing.T, dir, command string) {
		meanwhile(t, dir, "*'get configmap ploceus-login'*|*'get secret ploceus-login'*'-o json'", "if [ -e $d/closed ] && [ ! -e $d/done ]; then touch $d/done; trap '"+
			strings.ReplaceAll(command, "$d", dir)+"' EXIT; fi")
		meanwhile(t, dir, "*'delete networkpolicy address'*", "touch $d/closed")
	}
	at := func(pattern string) func(*testing.T, string, string) {
		return func(t *testing.T, dir, command string) { meanwhile(t, dir, pattern, command) }
	}
	for name, c := range map[string]struct {
		when          func(*testing.T, string, string)
		secret        string
		keepsStandIns bool // the pod of the stand-in isn't deleted by this run
	}{
		"while the address closes":    {at("*'delete networkpolicy address'*"), real, true},
		"between the two reads":       {between, oldSecret, true},
		"while the stand-in goes":     {at("*'delete -f local/login.yaml'*"), real, false},
		"an old secret while it goes": {at("*'delete -f local/login.yaml'*"), oldSecret, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := standing(t)
			c.when(t, dir, signsInWithGitHub(t, dir, c.secret))
			was := len(calls())
			out := up(t, dir)
			all := calls()[was:]
			theirsStays(t, dir, all, out, c.secret)
			if !strings.Contains(out, changed) || !strings.Contains(all, "/.state/login-values.yaml:/login.yaml:ro") ||
				c.keepsStandIns && (strings.Contains(all, "delete --raw") || strings.Contains(all, "delete -f local/login.yaml")) {
				t.Errorf("%s\n%s", out, all)
			}
		})
	}
}

// Catches: a deletion of whatever secret is there by then, and a run that goes on after it was refused.
func TestUpDeletesOnlyTheSecretThatItRead(t *testing.T) {
	dir, calls := standing(t)
	meanwhile(t, dir, "*'delete --raw'*", signsInWithGitHub(t, dir, real))
	was := len(calls())
	out, err := run(dir, "local/up.sh")
	all := calls()[was:]
	theirsStays(t, dir, all, out, real)
	if err == nil || !strings.Contains(out, "the client secret of the cluster changed while this ran, or can't be deleted: run local/up.sh again") ||
		strings.Contains(all, "upgrade --install ploceus") || strings.Contains(all, "delete -f local/login.yaml") {
		t.Errorf("%v %s\n%s", err, out, all)
	}
}

// Catches: the settings of the stand-in written over those that somebody set while its secret was made.
func TestUpRefusesTheStandInOverWhatIsSetWhileItMakesTheSecret(t *testing.T) {
	withStandIn(t)
	dir, calls := cluster(t)
	meanwhile(t, dir, "*'create -f -'*", "trap '"+strings.ReplaceAll(signsInWithGitHub(t, dir, real), "$d", dir)+"' EXIT")
	refused(t, dir, "the sign-in settings of another provider")
	all := calls()
	if has(t, dir, "settings") != atGitHub || has(t, dir, "client-secret") != real || strings.Contains(all, "webhook-tls") ||
		strings.Contains(all, "upgrade --install ploceus") {
		t.Errorf("%q\n%s", has(t, dir, "settings"), all)
	}
}

// Catches: a run that nobody asked for the stand-in and that finishes one that sign-in.sh starts meanwhile, with "alice"
// as global admin and an open address.
func TestUpRemovesTheStandInThatIsSetWhileItRuns(t *testing.T) {
	for name, before := range map[string]string{"sign-in was off": noSettings, "GitHub was set": atGitHub} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			write(t, filepath.Join(dir, "settings"), before)
			write(t, filepath.Join(dir, "client-secret"), "stand-in-0a")
			write(t, filepath.Join(dir, "theirs-settings"), atStandIn)
			// The patch is between the two reads of the settings.
			const between = "patch secret ploceus-login"
			meanwhile(t, dir, "*'"+between+"'*", "cp $d/theirs-settings $d/settings")
			out := up(t, dir)
			_, all, found := strings.Cut(calls(), between)
			if !found {
				t.Fatalf("no %q in\n%s", between, calls())
			}
			inOrder(t, all, "delete ingress server", "delete --raw", "delete -f local/login.yaml", "/.state/no-sign-in.yaml:/login.yaml:ro")
			gone(t, dir, "")
			checkTheRemoval(t, all, out, true, false)
		})
	}
}
