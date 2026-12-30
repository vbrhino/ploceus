package backup

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

// small is a file of one time, one entry and one team.
func small(list string) string {
	return "backup: {list: " + list + ", made: \"2026-12-26T10:00:00Z\", version: 1}\n" +
		"times: {sleep-after: 4h}\n" +
		"catalog:\n  shop: \"repository: https://git.example/shop\\ncredential: git-shop\\nteams: [blue]\\n\"\n" +
		"teams:\n  blue: {limits: {environments: 5}, repositories: example}\n" + foot
}

// hereIs is a cluster with a team blue that holds these entries, and the Secret of the entry.
func hereIs(team, catalog, policy data) cluster {
	return cluster{people: []any{object("team-blue", "team", team)}, catalog: catalog, policy: policy, secrets: []string{"git-shop"}}
}

const (
	shop     = "repository: https://git.example/shop\ncredential: git-shop\nteams: [blue]\n"
	setTime  = `ploceus-policy {"data":{"sleep-after":"4h"},"metadata":{"resourceVersion":"41"}}`
	setEntry = `ploceus-catalog {"data":{"shop":"repository: https://git.example/shop\ncredential: git-shop\nteams: [blue]\n"},"metadata":{"resourceVersion":"41"}}`
	entry    = `\"at\":\"2026-12-29T10:00:00Z\",\"by\":\"restore\",\"environments\":5}`
	setBoth  = `team-blue {"data":{"catalog":"example","limits":"{` + entry + `"},"metadata":{"labels":{"ploceus.dev/keep":"true"},"resourceVersion":"7"}}`
)

// Catches: a cell of what goes back that is the other way round, on either list.
func TestWhatGoesBack(t *testing.T) {
	all := []string{"time/sleep-after", "catalog/shop", "limits/blue", "repositories/blue"}
	differs := hereIs(data{"limits": `{"environments":1}`, "catalog": "other"}, data{"shop": "repository: https://git.example/old\n"}, data{"sleep-after": "1h"})
	broken := hereIs(data{"limits": "{", "catalog": "!"}, data{"shop": "teams: blue"}, data{})
	for name, row := range map[string]struct {
		c            cluster
		list         string
		plain, taken []string // the writes with --yes alone, and with every --take
	}{
		"not here, another list":  {hereIs(data{}, data{}, data{}), "gone", []string{setTime, setEntry}, []string{setBoth, setTime, setEntry}},
		"not here, the same list": {hereIs(data{}, data{}, data{}), "6f0c-list", []string{setTime}, []string{setBoth, setTime, setEntry}},
		"different, another list": {differs, "gone", nil, []string{setBoth, setTime, setEntry}},
		"different, same list":    {differs, "6f0c-list", nil, []string{setBoth, setTime, setEntry}},
		// The time isn't here, so it goes back by itself.
		"unreadable": {broken, "gone", []string{setTime}, []string{setBoth, setTime, setEntry}},
		"the same":   {hereIs(data{"limits": `{"environments":5}`, "catalog": "example"}, data{"shop": shop}, data{"sleep-after": "240m"}), "6f0c-list", nil, nil},
	} {
		plain := run(t, row.c, small(row.list), true, nil)
		if plain.err != nil || !slices.Equal(plain.writes, row.plain) {
			t.Error(name, plain.err, plain.writes, plain.out)
		}
		taken := run(t, row.c, small(row.list), true, nil, all...)
		if taken.err != nil || !slices.Equal(taken.writes, row.taken) {
			t.Error(name, taken.err, taken.writes, taken.out)
		}
	}
	out := run(t, differs, small("6f0c-list"), true, nil).out
	for _, part := range []string{"only with --take:\n  time/sleep-after; here: 1h; the file: 4h\n",
		"  catalog/shop; here: https://git.example/old, no teams; the file: https://git.example/shop, credential git-shop, teams blue\n",
		"  limits/blue; here: environments: 1; the file: environments: 5\n", "  repositories/blue; here: other; the file: example\n",
		"nothing to write: what the file has more needs --take\n"} {
		if !strings.Contains(out, part) {
			t.Error(part, out)
		}
	}
	out = run(t, broken, small("6f0c-list"), false, nil).out
	for _, part := range []string{"catalog/shop; here: can't be read; the file:", "limits/blue; here: can't be read;", "repositories/blue; here: can't be read;"} {
		if !strings.Contains(out, part) {
			t.Error(part, out)
		}
	}
	other := hereIs(data{}, data{"shop": shop + "description: x\n"}, data{"sleep-after": "4h"})
	if out = run(t, other, small("gone"), false, nil).out; !strings.Contains(out, "the file: only the description or a comment differs") {
		t.Error(out)
	}
	if out = run(t, hereIs(data{}, data{}, data{}), small("gone"), false, nil).out; !strings.Contains(out, "3 days ago") {
		t.Error(out)
	}
}

// Catches: an entry that prints as the one here does, or nearly, and so passes for a change of a comment alone.
func TestEntriesThatLookAlike(t *testing.T) {
	long := "https://git.example/" + strings.Repeat("x", 400)
	for name, row := range map[string]struct{ here, file, says string }{
		"teams": {`repository: https://git.example/a
teams: ["blue green"]
`, `repository: https://git.example/a\nteams: [blue, green]\n`, `here: https://git.example/a, teams "blue green"; the file: https://git.example/a, teams blue green`},
		"a long address": {"repository: " + long + "1\n", "repository: " + long + `2\n`, "the file: " + long + "2,"},
		"a branch":       {"repository: https://git.example/a\n", `repository: https://git.example/a\nbranch: main\n`, "the file: https://git.example/a, branch main, no teams\n"},
		"a key":          {"repository: https://git.example/a\n", `repository: https://git.example/a\ncredential: git-a\n`, "the file: https://git.example/a, credential git-a, no teams\n"},
		"insecure":       {"repository: https://git.example/a\n", `repository: https://git.example/a\ninsecure: true\n`, "the file: https://git.example/a, insecure, no teams\n"},
	} {
		c := cluster{catalog: data{"a": row.here}}
		text := "backup: {list: gone, version: 1}\ncatalog: {a: \"" + row.file + "\"}\n" + foot
		if r := run(t, c, text, false, nil); !strings.Contains(r.out, row.says) || strings.Contains(r.out, "only the description") {
			t.Error(name, r.err, r.out)
		}
	}
}

// Catches: --give and --take that don't go together in the words of what is left.
func TestWhatIsNeeded(t *testing.T) {
	text := strings.Replace(small("6f0c-list"), foot, "people: [{name: alice, number: \"1\", provider: https://github.com, state: approved}]\n"+foot, 1)
	r := run(t, hereIs(data{}, data{"shop": shop}, data{"sleep-after": "4h"}), text, true, nil)
	if r.err != nil || !strings.HasSuffix(r.out, "nothing to write: what the file has more needs --give or --take\n") {
		t.Error(r.err, r.out)
	}
}

// Catches: a time of the values that is written at each run, or a --take of it that is passed over.
func TestATimeOfTheValues(t *testing.T) {
	c := hereIs(data{"limits": `{"environments":5}`, "catalog": "example"}, data{"shop": shop}, data{})
	c.defaults = data{"sleep-after": "1h"}
	r := run(t, c, small("6f0c-list"), true, nil)
	if r.err != nil || len(r.writes) != 0 || !strings.Contains(r.out, "\n  time/sleep-after; here: 1h; the file: 4h; given by the values of the chart\n") || !strings.HasSuffix(r.out, "but for what is named above\n") {
		t.Error(r.err, r.writes, r.out)
	}
	r = run(t, c, small("6f0c-list"), true, nil, "time/sleep-after")
	if r.err == nil || len(r.writes) != 0 || !strings.Contains(r.out, "refused:\n  --take time/sleep-after: given by the values of the chart") {
		t.Error(r.err, r.out)
	}
	c.defaults = data{"sleep-after": "240m"}
	if r = run(t, c, small("6f0c-list"), true, nil, "time/sleep-after"); r.err != nil || len(r.writes) != 0 || !strings.HasSuffix(r.out, "everything of the file is here\n") {
		t.Error(r.err, r.out)
	}
}

// Catches: a restore that makes a policy readable, which starts to delete; a value that is printed.
func TestAPolicyThatCantBeRead(t *testing.T) {
	for name, row := range map[string]struct {
		policy, defaults data
		repair           string
	}{
		"an unknown key":      {data{"keep-after": "MARK"}, nil, "ploceus policy set repairs it, with --sleep-after\n"},
		"a wrong value":       {data{"warning": "MARK"}, nil, "ploceus policy set repairs it, with --warning\n"},
		"a value of the time": {data{"sleep-after": "MARK"}, nil, "ploceus policy set repairs it, with --sleep-after\n"},
		"two wrong values":    {data{"delete-after": "MARK", "warning": "MARK"}, nil, "ploceus policy set repairs it, with --delete-after and --warning\n"},
		"one of the chart":    {data{}, data{"warning": "MARK"}, "correct policy.warning in the values of the chart"},
	} {
		c := hereIs(data{"limits": `{"environments":5}`, "catalog": "example"}, data{"shop": shop}, row.policy)
		c.defaults = row.defaults
		r := run(t, c, small("gone"), true, nil)
		if r.err != nil || len(r.writes) != 0 || !strings.Contains(r.out, row.repair) || strings.Contains(r.out, "MARK") {
			t.Error(name, r.err, r.writes, r.out)
		}
		r = run(t, c, small("gone"), true, nil, "time/sleep-after")
		if r.err == nil || len(r.writes) != 0 || !strings.Contains(r.out, "refused:\n  --take time/sleep-after") {
			t.Error(name, r.err, r.out)
		}
	}
}

// Catches: a policy that is made where there is none without its time, or with more.
func TestNoPolicy(t *testing.T) {
	c := hereIs(data{"limits": `{"environments":5}`, "catalog": "example"}, data{"shop": shop}, nil)
	r := run(t, c, small("gone"), true, nil)
	if r.err != nil || !slices.Equal(r.writes, []string{"create"}) || !strings.Contains(r.created, `"data":{"sleep-after":"4h"},`) {
		t.Error(r.err, r.writes, r.created, r.out)
	}
}

// Catches: times that delete soon and nothing says so.
func TestWhatNewTimesDelete(t *testing.T) {
	c := hereIs(data{}, data{"shop": shop}, data{"sleep-after": "8h", "delete-after": "1d", "warning": "1h"})
	for name, last := range map[string]string{"idle": "2026-12-28T05:00:00Z", "gone-anyway": "2026-12-01T00:00:00Z"} {
		c.environments = append(c.environments, map[string]any{"metadata": map[string]any{"name": name, "labels": data{"ploceus.dev/env": "true"}}})
		c.activity = append(c.activity, map[string]any{"metadata": map[string]any{"name": "ploceus-activity", "namespace": name}, "data": data{"last": last}})
	}
	text := strings.Replace(small("gone"), "sleep-after: 4h", "delete-after: 1h", 1)
	r := run(t, c, text, false, nil, "time/delete-after")
	if !strings.Contains(r.out, "will be deleted within 72 hours by these times:\n  idle at 2026-12-29T") {
		t.Error(r.err, r.out)
	}
	if strings.Contains(r.out, "gone-anyway") {
		t.Error("told, though the present times delete it too:", r.out)
	}
	// Nothing is written, so nothing is told.
	if r = run(t, c, text, false, nil); strings.Contains(r.out, "will be deleted") {
		t.Error(r.out)
	}
}

// Catches: a password, a value or the text of an entry that isn't taken, printed.
func TestNothingSecretIsPrinted(t *testing.T) {
	text := strings.Replace(small("gone"), "teams:\n  blue:", "  bad: \"repository: https://u:PWMARK1@git.example/x\\n\"\n  other: \"TEXTMARK: 1\\n\"\n  \"no key\": \"repository: https://git.example/NAMEMARK\\n\"\nteams:\n  blue:", 1)
	text = strings.Replace(text, "sleep-after: 4h", "sleep-after: TIMEMARK", 1)
	c := hereIs(data{"limits": "LIMITMARK", "catalog": "CHOICEMARK !"}, data{"shop": "repository: https://u:PWMARK2@git.example/shop\n", "bad": "x: PWMARK3"}, data{"sleep-after": "POLICYMARK"})
	r := run(t, c, text, false, nil)
	all := r.out + fmt.Sprint(r.err)
	for _, mark := range []string{"PWMARK", "TEXTMARK", "NAMEMARK", "TIMEMARK", "LIMITMARK", "CHOICEMARK", "POLICYMARK"} {
		if strings.Contains(all, mark) {
			t.Error(mark, all)
		}
	}
	for _, part := range []string{"catalog/bad: the entry of the file isn't taken", "catalog/other: the entry of the file isn't taken", `catalog/"no key"`, "time/sleep-after: the time of the file can't be used"} {
		if !strings.Contains(r.out, part) {
			t.Error(part, r.out)
		}
	}
	r = run(t, c, text, true, nil, "catalog/bad")
	if r.err == nil || len(r.writes) != 0 || !strings.Contains(r.out, "refused:\n  --take catalog/bad") || strings.Contains(r.out, "PWMARK") {
		t.Error(r.err, r.out)
	}
}

// Catches: a Secret that is read, a missing one that isn't named, and a restore that goes on when they can't be listed.
func TestSecretsAreListedNeverRead(t *testing.T) {
	text := strings.Replace(small("gone"), "teams:\n  blue:", "  twin: \"repository: https://git.example/twin\\ncredential: git-shop\\n\"\nteams:\n  blue:", 1)
	text = strings.Replace(text, "backup:", "secrets: [ploceus-builds/listed-only]\nbackup:", 1)
	c := hereIs(data{}, data{}, data{})
	c.secrets = []string{"git-other"}
	r := run(t, c, text, false, nil)
	var asked []string
	for _, call := range strings.Split(r.calls, "\n") {
		if strings.Contains(call, "secret") {
			asked = append(asked, call)
		}
	}
	if !slices.Equal(asked, []string{"-n ploceus-builds get secrets --no-headers"}) || !strings.Contains(r.out, "Secrets that are missing:\n  ploceus-builds/git-shop, for shop, twin\n") || strings.Contains(r.out, "listed-only") {
		t.Error(asked, r.out)
	}
	bare := "backup: {list: gone, version: 1}\ncatalog: {a: \"repository: https://git.example/a\\n\"}\n" + foot
	if r = run(t, c, bare, false, nil); strings.Contains(r.calls, "secret") {
		t.Error(r.calls)
	}
	calls := fake(t, c, "get secrets")
	var said strings.Builder
	err := Restore(&said, kube.Cluster{}, []byte(text), nil, nil, true)
	if err == nil || !strings.Contains(err.Error(), "the Secrets can't be listed, so nothing is written") || strings.Contains(calls(), "patch configmap") {
		t.Error(err, calls())
	}
}

// Catches: a missing ConfigMap of the catalog that is made, or that holds nothing up.
func TestNoCatalog(t *testing.T) {
	r := run(t, hereIs(data{}, nil, data{}), small("gone"), true, nil)
	if r.err == nil || len(r.writes) != 0 || !strings.Contains(r.out, "helm upgrade makes it") {
		t.Error(r.err, r.writes, r.out)
	}
}

// Catches: a conflict that is written over, or tried again with a text that nobody agreed to.
func TestAConflictWritesNothingOfTheObject(t *testing.T) {
	for object, written := range map[string]int{"ploceus-policy": 1, "ploceus-catalog": 2} {
		c := hereIs(data{}, data{}, data{})
		c.conflict = object
		r := run(t, c, small("gone"), true, nil)
		want := object + " changed meanwhile, so nothing of it is written; what came before it is. Run it again without --yes to see what holds"
		if r.err == nil || r.err.Error() != want || len(r.writes) != written || !strings.HasPrefix(r.writes[written-1], object+" ") || strings.Contains(r.out, "put back") {
			t.Error(object, r.err, r.writes)
		}
	}
}

// Catches: a --take that the file doesn't have, or of another kind, after which something is written.
func TestARefusedTakeWritesNothing(t *testing.T) {
	text := changed(t, "  list: 6f0c-list\n", "  list: gone\n")
	for take, says := range map[string]string{
		"catalog/nope": "the file doesn't have it", "time/warning": "the file doesn't have it", "limits/green": "the file doesn't have it",
		"repositories/nope": "the file doesn't have it", "people/alice": "it takes time/<name>", "shop": "it takes time/<name>",
	} {
		r := run(t, cluster{catalog: data{}}, text, true, nil, take)
		if r.err == nil || !strings.Contains(r.err.Error(), says) || len(r.writes) != 0 {
			t.Error(take, r.err, r.writes)
		}
	}
}

// Catches: a run that was stopped after an object and that the same command doesn't finish.
func TestStoppedAfterEachObject(t *testing.T) {
	text := changed(t, "  list: 6f0c-list\n", "  list: gone\n")
	take := []string{"catalog/shop", "limits/blue", "time/sleep-after"}
	after := everything()
	after.defaults = nil
	for name, row := range map[string]struct {
		catalog, policy data
		writes          []string
	}{
		"the people":  {data{}, nil, []string{"create", "ploceus-catalog"}},
		"the policy":  {data{}, after.policy, []string{"ploceus-catalog"}},
		"the catalog": {after.catalog, after.policy, nil},
	} {
		c := after
		c.catalog, c.policy = row.catalog, row.policy
		r := run(t, c, text, true, nil, take...)
		var objects []string
		for _, write := range r.writes {
			object, _, _ := strings.Cut(write, " ")
			objects = append(objects, object)
		}
		if r.err != nil || !slices.Equal(objects, row.writes) {
			t.Error(name, r.err, objects, r.out)
		}
	}
}

// Catches: a blocked one of a file with an unknown field who isn't blocked, or who keeps the right of a global admin;
// an object in the way that is written over.
func TestBlocksAndWhatIsInTheWay(t *testing.T) {
	c := everything()
	c.people[1] = person("1002", "bob", "waiting", nil)
	r := run(t, c, changed(t, "- name: bob\n", "- name: bob\n  until: x\n"), true, nil)
	if r.err != nil || !strings.Contains(r.out, "blocked again:\n  bob") || !slices.ContainsFunc(r.writes, func(w string) bool {
		return strings.HasPrefix(w, "admins ") && strings.Contains(w, `"`+key("1002")+`":null`)
	}) {
		t.Error(r.err, r.writes, r.out)
	}
	c = everything()
	c.people = []any{object("team-blue", "person", nil)}
	r = run(t, c, changed(t, "  list: 6f0c-list\n", "  list: gone\n"), true, nil)
	if r.err == nil || len(r.writes) != 0 || !strings.Contains(r.out, "is in the way") {
		t.Error(r.err, r.out)
	}
}

// Catches: a flag that the chart gives, named as the one that repairs; a time that stays without its values.
func TestWhatATimeThatStaysSays(t *testing.T) {
	here := data{"limits": `{"environments":5}`, "catalog": "example"}
	for name, row := range map[string]struct {
		policy, defaults data
		time, says       string
	}{
		"the chart gives the first": {data{"keep-after": "x", "delete-after": "2d"}, data{"sleep-after": "1h"}, "delete-after: 4h",
			"time/delete-after; here: 2d; the file: 4h; no time is written while the policy can't be read: ploceus policy set repairs it, with --delete-after\n"},
		"nothing to read here": {data{"sleep-after": "MARK"}, nil, "sleep-after: 4h",
			"time/sleep-after; the file: 4h; no time is written while the policy can't be read: ploceus policy set repairs it, with --sleep-after\n"},
		"nothing to read in the file": {data{"sleep-after": "2h"}, nil, "sleep-after: MARK",
			"time/sleep-after; here: 2h; the time of the file can't be used, or isn't known to this version\n"},
		"neither": {data{}, nil, "sleep-after: MARK", "time/sleep-after: the time of the file can't be used, or isn't known to this version\n"},
	} {
		c := hereIs(here, data{"shop": shop}, row.policy)
		c.defaults = row.defaults
		r := run(t, c, strings.Replace(small("gone"), "sleep-after: 4h", row.time, 1), false, nil)
		if !strings.Contains(r.out, "\n  "+row.says) || strings.Contains(r.out, "MARK") {
			t.Error(name, r.err, r.out)
		}
	}
}

// Catches: a side that has none and is silent about why it stays.
func TestWhyLimitsAndRepositoriesStay(t *testing.T) {
	c := hereIs(data{"limits": `{"environments":1}`, "catalog": "other"}, data{}, data{})
	r := run(t, c, "backup: {list: gone, version: 1}\nteams: {blue: {}}\n"+foot, false, nil)
	want := "\nstays as it is here:\n  limits/blue; here: environments: 1; the file: none of its own; the file has none\n" +
		"  repositories/blue; here: other; the file: none of its own; the file has none\n"
	if !strings.Contains(r.out, want) {
		t.Error(r.err, r.out)
	}
	r = run(t, c, "backup: {list: gone, version: 1}\nteams: {blue: {only: x, limits: {environments: 5}, repositories: example}}\n"+foot, false, nil)
	for _, line := range []string{"  limits/blue; here: environments: 1; the file: environments: 5; something of team blue isn't known to this version\n",
		"  repositories/blue; here: other; the file: example; something of team blue isn't known to this version\n"} {
		if !strings.Contains(r.out, line) || strings.Contains(r.out, "only with --take") {
			t.Error(r.err, r.out)
		}
	}
	r = run(t, c, "backup: {list: gone, version: 1}\nteams: {blue: {only: x, limits: {environments: 5}, repositories: example}}\n"+foot, true, nil, "limits/blue", "repositories/blue")
	want = "\nrefused:\n  --take limits/blue: something of team blue isn't known to this version\n" +
		"  --take repositories/blue: something of team blue isn't known to this version\n"
	if r.err == nil || len(r.writes) != 0 || !strings.Contains(r.out, want) {
		t.Error(r.err, r.writes, r.out)
	}
}

// Catches: a name that Kubernetes refuses, with which the whole catalog is refused after the people are written.
func TestANameThatKubernetesRefuses(t *testing.T) {
	text := "backup: {list: gone, version: 1}\ncatalog:\n"
	for _, name := range []string{".", "..", "..x", ".x"} {
		text += fmt.Sprintf("  %q: \"repository: https://git.example/a\\n\"\n", name)
	}
	r := run(t, cluster{catalog: data{}}, text+foot, true, nil)
	want := []string{`ploceus-catalog {"data":{".x":"repository: https://git.example/a\n"},"metadata":{"resourceVersion":"41"}}`}
	if r.err != nil || !slices.Equal(r.writes, want) {
		t.Error(r.err, r.writes, r.out)
	}
	for _, name := range []string{".", "..", "..x"} {
		if !strings.Contains(r.out, fmt.Sprintf("  catalog/%q: the entry of the file has a name that can't be a key of a ConfigMap\n", name)) {
			t.Error(name, r.out)
		}
	}
}

// Catches: a patch in an argument, of which Linux takes 128 KiB at most.
func TestNoPatchIsAnArgument(t *testing.T) {
	text := "backup: {list: gone, version: 1}\ntimes: {sleep-after: 4h}\nteams: {blue: {repositories: example}}\ncatalog:\n"
	long := strings.Repeat("x", 70<<10)
	for _, name := range []string{"a", "b", "c"} {
		text += "  " + name + `: "repository: https://git.example/a\ndescription: ` + long + `\n"` + "\n"
	}
	r := run(t, hereIs(data{}, data{}, data{}), text+foot, true, nil, "repositories/blue")
	if r.err != nil || strings.Count(r.calls, long) != 3 {
		t.Fatal(r.err, len(r.calls))
	}
	var patches []string
	for _, call := range strings.Split(r.argv, "\n") {
		if strings.Contains(call, "patch configmap") {
			patches = append(patches, call)
		}
	}
	want := []string{"-n ploceus-people patch configmap team-blue --type=merge --patch-file=/dev/stdin",
		"-n ploceus-system patch configmap ploceus-policy --type=merge --patch-file=/dev/stdin",
		"-n ploceus-system patch configmap ploceus-catalog --type=merge --patch-file=/dev/stdin"}
	if !slices.Equal(patches, want) {
		t.Errorf("%.300q", patches)
	}
}

// Catches: the line of what can't be told under "will be deleted", or none.
func TestWhatCantBeTold(t *testing.T) {
	c := hereIs(data{}, data{"shop": shop}, data{"sleep-after": "8h", "delete-after": "1d", "warning": "1h"})
	c.environments = []any{map[string]any{"metadata": map[string]any{"name": "unused", "labels": data{"ploceus.dev/env": "true"}}}}
	r := run(t, c, strings.Replace(small("gone"), "sleep-after: 4h", "delete-after: 1h", 1), false, nil, "time/delete-after")
	if !strings.Contains(r.out, "\n\nenvironments of which it can't be told whether these times delete them: 1\n") || strings.Contains(r.out, "will be deleted") {
		t.Error(r.err, r.out)
	}
}

// Catches: a missing Secret after which all of the file is said to be here.
func TestAMissingSecretIsNamedAbove(t *testing.T) {
	c := hereIs(data{"limits": `{"environments":5}`, "catalog": "example"}, data{"shop": shop}, data{"sleep-after": "4h"})
	c.secrets = nil
	r := run(t, c, small("gone"), true, nil)
	want := "\nSecrets that are missing:\n  ploceus-builds/git-shop, for shop\neverything of the file is here, but for what is named above\n"
	if r.err != nil || !strings.HasSuffix(r.out, want) {
		t.Error(r.err, r.out)
	}
}

// Catches: a catalog that goes away before the write, told as a failure of kubectl.
func TestNoCatalogAtTheWrite(t *testing.T) {
	c := hereIs(data{}, data{}, data{})
	c.gone = "ploceus-catalog"
	r := run(t, c, small("gone"), true, nil)
	want := "ploceus-catalog changed meanwhile, so nothing of it is written; what came before it is. Run it again without --yes to see what holds"
	if r.err == nil || r.err.Error() != want || strings.Contains(r.out, "put back") {
		t.Error(r.err, r.out)
	}
}
