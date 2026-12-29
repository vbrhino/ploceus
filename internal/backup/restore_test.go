package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

func firstFile(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// changed is the file of version 1 with one piece replaced.
func changed(t *testing.T, old, with string) string {
	t.Helper()
	text := firstFile(t)
	if !strings.Contains(text, old) {
		t.Fatal("not in the file:", old)
	}
	return strings.Replace(text, old, with, 1)
}

// wholeFile is the file as this version writes it, with environments and the shared infra.
func wholeFile(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/v1-environments.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// changedIn is the file of this version with one piece replaced.
func changedIn(t *testing.T, old, with string) string {
	t.Helper()
	text := wholeFile(t)
	if !strings.Contains(text, old) {
		t.Fatal("not in the file:", old)
	}
	return strings.Replace(text, old, with, 1)
}

// Catches: a file that is cut off and read all the same.
func TestACutOffFileIsRefused(t *testing.T) {
	lines := strings.SplitAfter(firstFile(t), "\n")
	for n := range len(lines) - 2 { // the last is empty, the one before it the last line
		if _, err := parse([]byte(strings.Join(lines[:n], ""))); err == nil || !strings.Contains(err.Error(), "no last line") {
			t.Error(n, err)
		}
	}
	if _, err := parse([]byte("---\n" + firstFile(t) + "\n\n")); err != nil {
		t.Error(err)
	}
}

// Catches: a file that is read in part, or that makes somebody else of a person.
func TestRefusedAsAWhole(t *testing.T) {
	for says, text := range map[string]string{
		"more than one":     changed(t, "catalog:\n", "---\ncatalog:\n"),
		"one YAML document": changed(t, foot, "...\npeople: []\n"+foot),
		"can't be read: ya": changed(t, "catalog:\n", "a: [\ncatalog:\n"),
		"already set":       changed(t, "  version: 1\n", "  version: 1\n  version: 1\n"),
		"newer Ploceus":     changed(t, "  version: 1\n", "  version: 2\n  surprise: yes\n"),
		"no version":        changed(t, "  version: 1\n", "  version: 0\n"),
		"no list":           changed(t, "  list: 6f0c-list\n", "  list: \"\"\n"),
		"no head":           changed(t, "backup:\n", "packup:\n"),
		"in it twice":       changed(t, `  number: "1005"`, `  number: "1001"`),
		"is written":        changed(t, "  provider: https://github.com\n", "  provider: https://GitHub.com/\n"),
		"not the number":    changed(t, `  number: "1005"`, `  number: ""`),
		"lowercase letters": changed(t, "  green: {}\n", "  Green: {}\n"),
		"limits of team":    changed(t, "environments: 5\n", "environments: -1\n"),
		"doesn't have":      changed(t, "    blue: admin\n", "    red: admin\n"),
		"can't be read":     changed(t, "- admin: true\n", "- admin: often\n"),
		"larger than":       strings.Repeat("#", mostBytes) + "\n" + foot,
	} {
		if _, err := parse([]byte(text)); err == nil || !strings.Contains(err.Error(), says) {
			t.Error(says, err)
		}
	}
}

// Catches: a field, state or role that isn't known and is passed over in silence, or read as one that is.
func TestWhatIsntKnownIsNamed(t *testing.T) {
	for name, row := range map[string]struct {
		old, with, named    string
		doubtPerson, doubts bool
	}{
		"at the top":        {"backup:\n", "extra: 1\nbackup:\n", `the file: the field "extra"`, false, false},
		"in the head":       {"  version: 1\n", "  version: 1\n  by: x\n", `backup: the field "by"`, false, false},
		"of a person":       {"- admin: true\n", "- admin: true\n  until: x\n", `person 1 of the file: the field "until"`, true, false},
		"by another case":   {"- admin: true\n", "- Admin: true\n", `the field "Admin"`, true, false},
		"of a team":         {"    repositories:", "    only: x\n    repositories:", `team blue: the field "only"`, false, true},
		"of limits":         {"      environments: 5\n", "      environments: 5\n      cpus: 1\n", `the limits of team blue: the field "cpus"`, false, true},
		"a state":           {"  state: approved\n", "  state: asleep\n", `the state "asleep"`, false, false},
		"a role":            {"    blue: admin\n", "    blue: owner\n", `the role "owner"`, false, false},
		"nothing is amiss":  {"  version: 1\n", "  version: 1\n  missing: [x]\n", "", false, false},
		"a doubt of no one": {"  green: {}\n", "  green: {}\n  red: {}\n", "", false, false},
	} {
		f, err := parse([]byte(changed(t, row.old, row.with)))
		if err != nil {
			t.Fatal(name, err)
		}
		r, unknown := f.putting(true, nil)
		if said := strings.Join(unknown, "; "); row.named == "" && said != "" || !strings.Contains(said, row.named) {
			t.Error(name, said)
		}
		if (r.People[0].Doubt != "") != row.doubtPerson || r.Teams["blue"].Doubt != row.doubts {
			t.Error(name, r.People[0].Doubt, r.Teams["blue"].Doubt)
		}
		if name == "by another case" && r.People[0].Admin {
			t.Error("read as admin")
		}
		if name == "a role" && len(r.People[0].Teams) != 0 {
			t.Error(r.People[0].Teams)
		}
	}
}

// ran is one run of the command against the fake.
type ran struct {
	out, calls string
	argv       string   // the calls with their arguments alone
	writes     []string // every write; of a patch the object and what it sets
	created    string   // what the last create was given
	err        error
}

func run(t *testing.T, c cluster, text string, yes bool, give []string, take ...string) (r ran) {
	t.Helper()
	calls := fake(t, c, "")
	var said strings.Builder
	r.err = Restore(&said, kube.Cluster{}, []byte(text), give, take, yes)
	r.out, r.calls = said.String(), calls()
	// The fake keeps it beside itself.
	raw, _ := os.ReadFile(filepath.Join(strings.Split(os.Getenv("PATH"), ":")[0], "created"))
	r.created = string(raw)
	raw, _ = os.ReadFile(filepath.Join(strings.Split(os.Getenv("PATH"), ":")[0], "argv"))
	r.argv = string(raw)
	for _, call := range strings.Split(r.calls, "\n") {
		if _, patch, is := strings.Cut(call, " patch configmap "); is {
			r.writes = append(r.writes, strings.Replace(patch, " --type=merge -p", "", 1))
		} else if strings.Contains(call, "create -f -") && !strings.Contains(call, "--dry-run") {
			r.writes = append(r.writes, "create")
		}
	}
	return r
}

func restore(t *testing.T, c cluster, text string, yes bool, give ...string) (out string, writes int, err error) {
	t.Helper()
	r := run(t, c, text, yes, give)
	return r.out, len(r.writes), r.err
}

// Catches: a write without --yes or beside a refusal, and an output that doesn't say what would happen.
func TestRestore(t *testing.T) {
	// The file is of the list 6f0c-list, as the fake is. Its catalog and times are here.
	full := everything()
	empty := cluster{catalog: full.catalog, policy: full.policy}
	out, writes, err := restore(t, empty, firstFile(t), false)
	for _, part := range []string{"made on 2026-12-29T10:00:00Z, 0 days ago, and is of this list", "people of https://github.com in the file: 3",
		"blocked again:\n  bob, number 1002 at https://github.com: blocked; not given: the roles of the file: member of blue",
		"only with --give:\n  alice, number 1001 at https://github.com; here: not on the list; the file: let in, admin of blue, global admin"} {
		if !strings.Contains(out, part) {
			t.Error(part, out)
		}
	}
	if err == nil || !strings.Contains(err.Error(), "repeat with --yes") || writes != 0 || strings.Contains(out, "gets in") {
		t.Error(err, writes, out)
	}
	out, writes, err = restore(t, empty, firstFile(t), true)
	if err != nil || writes != 1 || !strings.HasSuffix(out, "put back\n") {
		t.Error(err, writes, out)
	}
	if out, writes, err = restore(t, empty, firstFile(t), true, "alice"); err == nil || writes != 0 || !strings.Contains(err.Error(), "give the number") {
		t.Error(err, writes, out)
	}
	if out, writes, err = restore(t, empty, firstFile(t), true, "1002"); err == nil || writes != 0 || !strings.Contains(out, "refused:\n  --give bob") {
		t.Error(err, writes, out)
	}
	// Another list.
	other := changed(t, "  list: 6f0c-list\n", "  list: gone\n")
	out, writes, err = restore(t, cluster{catalog: data{}}, other, true)
	for _, part := range []string{"of another list", "isn't known to this file and gets in again", "gets in:\n  alice, number 1001 at https://github.com: let in, admin of blue, global admin",
		"teams made anew:\n  blue\n  green", "goes back:\n  time/delete-after: 14d\n  time/sleep-after: 4h\n", "catalog/shop: https://git.example/shop, teams blue"} {
		if !strings.Contains(out, part) {
			t.Error(part, out)
		}
	}
	if err != nil || writes == 0 {
		t.Error(err, writes, out)
	}
}

// Catches: a restore that has nothing left and says nothing of it, or ends badly.
func TestEverythingIsHere(t *testing.T) {
	out, writes, err := restore(t, everything(), firstFile(t), true)
	if err != nil || writes != 0 || !strings.HasSuffix(out, "everything of the file is here\n") {
		t.Error(err, writes, out)
	}
}

// Catches: an output without what stays, what needs --give or what is cleaned up.
func TestWhatStaysAndWhatIsCleanedUp(t *testing.T) {
	c := everything()
	text := changed(t, "    blue: admin\n", "    blue: member\n")
	out, writes, err := restore(t, c, text, true)
	if err != nil || writes != 0 || !strings.Contains(out, "stays as it is here:\n  alice, number 1001 at https://github.com: approved here, with more than the file has: admin of blue") {
		t.Error(err, writes, out)
	}
	text = changed(t, "    blue: admin\n", "    blue: admin\n    green: member\n")
	out, writes, err = restore(t, c, text, true)
	if err != nil || writes != 0 || !strings.HasSuffix(out, "nothing to write: what the file has more needs --give\n") {
		t.Error(err, writes, out)
	}
	// bob waits here and has an environment; the file blocks them.
	c = everything()
	c.people[1] = person("1002", "bob", "waiting", nil)
	c.environments = []any{map[string]any{"metadata": map[string]any{"name": "mine",
		"labels": data{"ploceus.dev/env": "true", "ploceus.dev/team": "blue", "ploceus.dev/person": key("1002")}}}}
	out, _, err = restore(t, c, firstFile(t), false)
	if !strings.Contains(out, "will be cleaned up:\n  mine of bob") {
		t.Error(err, out)
	}
}

// Catches: a right that is cut off a long line, or hidden behind a long name.
func TestNothingOfTheRightsIsCut(t *testing.T) {
	name := strings.Repeat("n", 500)
	teams, in := "", ""
	for i := range 8 {
		team := fmt.Sprintf("t%d-%s", i, strings.Repeat("x", 37))
		teams, in = teams+"  "+team+": {}\n", in+"    "+team+": admin\n"
	}
	text := "backup: {list: gone, made: \"2026-12-29T10:00:00Z\", version: 1}\npeople:\n- admin: true\n  name: " + name +
		"\n  number: \"7\"\n  provider: https://github.com\n  state: approved\n  teams:\n" + in + "teams:\n" + teams + foot
	out, _, err := restore(t, cluster{}, text, false)
	if !strings.Contains(out, "number 7 at https://github.com: let in, admin of t0-") || !strings.Contains(out, "admin of t7-"+strings.Repeat("x", 37)+", global admin\n") || strings.Contains(out, name) {
		t.Error(err, out)
	}
}

// Catches: repositories that are dropped without a word; and "everything is here" beside what differs.
func TestWhatIsNotTakenIsSaid(t *testing.T) {
	out, _, err := restore(t, cluster{}, changed(t, "example, other/shop", "not a choice!"), false)
	if !strings.Contains(out, "team blue: its repositories can't be read") {
		t.Error(err, out)
	}
	out, _, err = restore(t, cluster{}, changed(t, "    repositories:", "    only: x\n    repositories:"), false)
	if !strings.Contains(out, "team blue: its repositories aren't taken") {
		t.Error(err, out)
	}
	out, _, err = restore(t, cluster{}, changed(t, "  green: {}\n", "  all: {repositories: example}\n  green: {}\n"), false)
	if !strings.Contains(out, "team all: its repositories aren't taken, as a team of that name can't choose") {
		t.Error(err, out)
	}
	c := everything()
	c.catalog = data{}
	out, writes, err := restore(t, c, firstFile(t), true)
	if err != nil || writes != 0 || !strings.HasSuffix(out, "nothing to write: what the file has more needs --take\n") {
		t.Error(err, writes, out)
	}
}

// Catches: control characters of the file in the terminal.
func TestNoControlCharacters(t *testing.T) {
	text := changed(t, "  name: alice\n", "  name: \"al\\e[31mice\\nroot\"\n")
	text = strings.Replace(text, "  version: 1\n", "  version: 1\n  missing: [\"a\\e[2Jb\"]\n  \"x\\ey\": 1\n", 1)
	out, _, _ := restore(t, cluster{}, text, false)
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\nroot") || !strings.Contains(out, "al[31mice root, number 1001") {
		t.Errorf("%q", out)
	}
	if _, _, err := restore(t, cluster{}, text, false, "\x1b[31m"); err == nil || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("%v", err)
	}
}

// Catches: a name of an environment of the file that carries colour or a second line into the output.
func TestAnOddNameOfAnEnvironmentIsPrintedPlainly(t *testing.T) {
	text := changedIn(t, "    owner:\n      name: alice\n", "    owner:\n      name: \"al\\e[31mice\\nroot\"\n")
	out, _, _ := restore(t, cluster{}, text, false)
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\nroot") || !strings.Contains(out, "demo of al[31mice root") {
		t.Errorf("%q", out)
	}
}

// Catches: a restore that makes an environment of the file, or that says nothing of one that isn't here, or that names
// one that is.
func TestAnEnvironmentOfTheFileIsNotHere(t *testing.T) {
	c := everything()
	// demo is gone; solo is here.
	c.environments = []any{env("solo", data{kube.EnvLabel: "true", kube.OwnerLabel: "carol"}, nil)}
	r := run(t, c, wholeFile(t), true, nil)
	want := "\nnot here, and not made: their data isn't in the file. Make them again and deploy:\n" +
		"  demo of alice, number 1001 at https://github.com, team blue: shop at " + shopCommit + " (main)\n"
	if r.err != nil || !strings.Contains(r.out, want) || strings.Contains(r.out, "solo of carol") {
		t.Error(r.err, r.out)
	}
	if len(r.writes) != 0 || !strings.HasSuffix(r.out, "everything of the file is here, but for what is named above\n") {
		t.Error(r.writes, r.out)
	}
	// Nothing of the file writes a namespace.
	for _, call := range strings.Split(r.argv, "\n") {
		if strings.Contains(call, "namespace") && !strings.Contains(call, "get -o json ") {
			t.Error(call)
		}
	}
}

// Catches: an environment of the file without a team, without repositories, or of a working copy without a commit.
func TestHowAnEnvironmentThatIsNotHereIsSaid(t *testing.T) {
	one := func(env string) string {
		return "backup: {list: 6f0c-list, version: 1}\nenvironments:\n" + env + foot
	}
	for name, row := range map[string]struct{ env, says string }{
		"of nobody the list knows": {"  solo:\n    owner: {name: carol}\n", "  solo of carol: nothing deployed\n"},
		"of a working copy": {
			"  solo:\n    owner: {name: carol, number: \"1003\", provider: https://github.com}\n" +
				"    repositories: {web: {}}\n",
			"  solo of carol, number 1003 at https://github.com: web from a working copy\n"},
		"a team and two repositories": {
			"  solo:\n    owner: {name: carol}\n    team: green\n" +
				"    repositories: {web: {commit: " + webCommit + "}, shop: {commit: " + shopCommit + ", ref: fix(x)}}\n",
			"  solo of carol, team green: shop at " + shopCommit + " (fix(x)), web from a working copy of " + webCommit + "\n"},
	} {
		r := run(t, cluster{}, one(row.env), false, nil)
		if !strings.Contains(r.out, "\nnot here, and not made: their data isn't in the file. Make them again and deploy:\n"+row.says) {
			t.Error(name, r.err, r.out)
		}
	}
}

// Catches: the shared infra of the file that isn't so here, named as one that goes back, or not named at all.
func TestTheSharedInfra(t *testing.T) {
	for name, row := range map[string]struct {
		shared    data
		old, with string
		says      string
	}{
		"none here":                 {shared: nil, says: "1.4.0 in the file, none here: ploceus shared install --version 1.4.0"},
		"the same here":             {shared: data{"version": "1.4.0", "components": `{"redis":["redis"]}`}},
		"another here":              {shared: data{"version": "1.5.0"}, says: "1.4.0 in the file, 1.5.0 here; it stays"},
		"none can be read":          {shared: data{"version": "1.5.0", "components": "hand-made"}, says: "1.4.0 in the file; the one here can't be read"},
		"not a version in the file": {old: "  version: 1.4.0\n", with: "  version: \"not a version!\"\n", says: "the version in the file can't be read"},
	} {
		c := everything()
		c.shared = row.shared
		text := wholeFile(t)
		if row.old != "" {
			text = changedIn(t, row.old, row.with)
		}
		r := run(t, c, text, true, nil)
		if row.says == "" {
			if r.err != nil || strings.Contains(r.out, "\nthe shared infra:\n") || !strings.HasSuffix(r.out, "everything of the file is here\n") {
				t.Error(name, r.err, r.out)
			}
			continue
		}
		if r.err != nil || !strings.Contains(r.out, "\nthe shared infra:\n  "+row.says+"\n") ||
			!strings.HasSuffix(r.out, "everything of the file is here, but for what is named above\n") {
			t.Error(name, r.err, r.out)
		}
	}
}

// Catches: a file of before environments that is no longer read, and one that asks the cluster about environments it
// says nothing of.
func TestTheFileOfVersion1SaysNothingOfEnvironments(t *testing.T) {
	r := run(t, everything(), firstFile(t), true, nil)
	if r.err != nil || len(r.writes) != 0 || !strings.HasSuffix(r.out, "everything of the file is here\n") {
		t.Error(r.err, r.writes, r.out)
	}
	for _, part := range []string{"not here, and not made", "the shared infra"} {
		if strings.Contains(r.out, part) {
			t.Error(part, r.out)
		}
	}
	for _, call := range strings.Split(r.calls, "\n") {
		if strings.Contains(call, "namespaces") || strings.Contains(call, "ploceus-repos") || strings.Contains(call, "ploceus-shared") {
			t.Error(call)
		}
	}
}

// Catches: a field of an environment, its owner, a repository or the shared infra that is passed over in silence, and
// the rest of the file then read as another one.
func TestWhatOfAnEnvironmentIsntKnownIsNamed(t *testing.T) {
	for name, row := range map[string]struct{ old, with, named string }{
		"an environment": {"    closed: true\n", "    until: x\n    closed: true\n", `environment demo: the field "until"`},
		"its owner":      {"      name: alice\n", "      until: x\n      name: alice\n", `the owner of environment demo: the field "until"`},
		"a repository": {
			"        commit: " + shopCommit + "\n", "        until: x\n        commit: " + shopCommit + "\n",
			`repository shop of environment demo: the field "until"`},
		"the shared infra": {"  version: 1.4.0\n", "  until: x\n  version: 1.4.0\n", `sharedInfra: the field "until"`},
	} {
		f, err := parse([]byte(changedIn(t, row.old, row.with)))
		if err != nil {
			t.Fatal(name, err)
		}
		if _, unknown := f.putting(true, nil); !strings.Contains(strings.Join(unknown, "; "), row.named) {
			t.Error(name, unknown)
		}
		demo := f.Environments["demo"]
		if demo.Owner.Name != "alice" || demo.Repositories["shop"].Ref != "main" || f.SharedInfra == nil || f.SharedInfra.Version != "1.4.0" {
			t.Error(name, demo, f.SharedInfra)
		}
	}
}

// Catches: "shared install" advised in a folder of a cluster elsewhere, which refuses it.
func TestTheSharedInfraElsewhere(t *testing.T) {
	kubetest.Recorded(t, kubetest.ThereServer)
	c := everything()
	c.shared = nil
	r := run(t, c, wholeFile(t), true, nil)
	want := "\nthe shared infra:\n  1.4.0 in the file, none here: a global admin installs that version on the page of the server\n"
	if r.err != nil || !strings.Contains(r.out, want) {
		t.Error(r.err, r.out)
	}
}
