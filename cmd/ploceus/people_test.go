package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: the command not wired to its flags: an admin who isn't written, or is written under another number.
func TestPeopleAdd(t *testing.T) {
	calls := kubetest.Kubectl(t, "false")
	var out strings.Builder
	args := []string{"people", "add", "--id", "1001", "--issuer", "http://stand-in.test", "--admin", "alice"}
	err := dispatch(args, &out)
	// local/sign-in.sh tells by these words that the account was only shown.
	if err == nil || !strings.Contains(err.Error(), "nothing is written") || strings.Contains(calls(), "create -f -") || !strings.Contains(out.String(), "alice, number 1001 at http://stand-in.test") {
		t.Fatal(err, out.String())
	}
	out.Reset()
	if err := dispatch(append(args, "--yes"), &out); err != nil || !strings.Contains(out.String(), "alice is a global admin\n") {
		t.Fatal(err, out.String())
	}
	if n := strings.Count(calls(), "-n ploceus-people create -f -"); n != 2 {
		t.Error(n, calls())
	}
}

// Catches: a list that shows who isn't admin as one, in an order of chance, with what was written by hand as it is,
// with a request that is over or without the days that one has left,
// or with what is passed over left out or mixed into it; and a standard limit of the values that can't be used, unnamed.
func TestPeopleLists(t *testing.T) {
	kubetest.Kubectl(t, "false")
	dir := os.Getenv("PLOCEUS_HOME")
	object := func(number, login, state string) string {
		return `{"metadata":{"name":"person-` + people.Key(people.GitHub, number) + `","labels":{"ploceus.dev/people":"person"}},` +
			`"data":{"issuer":"https://github.com","subject":"` + number + `","login":"` + login + `","state":"` + state + `"}}`
	}
	aged := func(number, login, state, stamp string) string {
		return strings.Replace(object(number, login, state), `"data":{`, `"data":{`+stamp+`,`, 1)
	}
	ago := func(field string, days int) string {
		return `"` + field + `":"` + time.Now().Add(-time.Duration(days)*24*time.Hour).UTC().Format(time.RFC3339) + `"`
	}
	list := `{"items":[` + object("2", "zoe", `blocked\n\u001b[31m`) + `,` + object("1", "amy", "approved") + `,` +
		aged("3", "bo", "waiting", ago("asked", 1)) + `,` + aged("4", "cy", "waiting", ago("asked", 15)) + `,` +
		aged("5", "di", "refused", ago("decided", 13)) + `,` + aged("6", "ed", "refused", ago("decided", 15)) + `,` + object("7", "fy", "refused") + `,` +
		`{"metadata":{"name":"person-x","labels":{"ploceus.dev/people":"person"}}},` +
		`{"metadata":{"name":"admins","labels":{"ploceus.dev/people":"admins"}},"data":{"` + people.Key(people.GitHub, "1") + `":"{}"}}]}`
	script := "#!/bin/sh\ncase \"$*\" in *jsonpath=*server*) printf https://127.0.0.1:1;; *ploceus-defaults*) echo '{\"data\":{\"team-memory-gi\":\"2\"}}';; *) cat \"" + dir + "/list\";; esac\n"
	for name, text := range map[string]string{"list": list, "kubectl": script} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var out, problems strings.Builder
	if err := showPeople(&out, &problems); err != nil {
		t.Fatal(err)
	}
	want := "amy  1  https://github.com  approved               global admin\n" +
		"bo   3  https://github.com  waiting, 13 days left  -\n" +
		"di   5  https://github.com  refused, 1 day left    -\n" +
		"fy   7  https://github.com  refused                -\n" +
		"zoe  2  https://github.com  blocked [31m           -\n"
	if out.String() != want || !strings.Contains(problems.String(), "person-x") || !strings.Contains(problems.String(), "teamLimits.memoryGi") {
		t.Errorf("%q %q", out.String(), problems.String())
	}
	out.Reset()
	if err := dispatch([]string{"people"}, &out); err != nil || out.String() != want {
		t.Errorf("%v %q", err, out.String())
	}
}

// Catches: an installation with nobody on the list, and no word of what to do about it.
func TestAnEmptyListSaysHowToStart(t *testing.T) {
	kubetest.Kubectl(t, "false")
	script := "#!/bin/sh\ncase \"$*\" in *jsonpath=*server*) printf https://127.0.0.1:1;; *) echo '{\"items\":[]}';; esac\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var out, problems strings.Builder
	if err := showPeople(&out, &problems); err != nil || out.String() != "" || !strings.Contains(problems.String(), "ploceus people add <github name> --admin") {
		t.Errorf("%v %q %q", err, out.String(), problems.String())
	}
}

// Catches: a developer who is told nothing but that a file is missing.
func TestPeopleAreForClusterAdmins(t *testing.T) {
	kubetest.Kubectl(t, "false")
	if err := os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"people"}, {"people", "add", "--id", "1", "--yes", "bob"}} {
		var out strings.Builder
		if err := dispatch(args, &out); err == nil || !strings.HasPrefix(err.Error(), "people are for cluster admins") {
			t.Error(args, err)
		}
	}
}

// Catches: a cluster that can't be read shown as one without people.
func TestPeopleThatCantBeReadAreAnError(t *testing.T) {
	kubetest.Kubectl(t, "false")
	script := "#!/bin/sh\ncase \"$*\" in *jsonpath=*server*) printf https://127.0.0.1:1;; *) exit 1;; esac\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := dispatch([]string{"people"}, &out); err == nil {
		t.Error("no error")
	}
}
