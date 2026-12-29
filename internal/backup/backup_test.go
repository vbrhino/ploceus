package backup

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
	"sigs.k8s.io/yaml"
)

func TestMain(m *testing.M) { os.Exit(kubetest.Run(m)) }

var update = flag.Bool("update", false, "write testdata/v1-environments.yaml")

type data = map[string]string

// cluster is what the fake kubectl answers.
type cluster struct {
	people                    []any // the ConfigMaps of ploceus-people
	catalog, policy, defaults data  // nil: there is no such ConfigMap
	shared                    data  // the record of the shared infra, in ploceus-shared
	noUID                     bool
	environments              []any // the namespaces of the environments
	repos                     []any // the ConfigMap ploceus-repos of every namespace
	activity                  []any
	secrets                   []string
	conflict                  string // a patch of this ConfigMap meets another version
	gone                      string // the object that a patch finds gone
}

func object(name, kind string, d data) any {
	return map[string]any{"metadata": map[string]any{"name": name, "resourceVersion": "7", "labels": data{"ploceus.dev/people": kind}}, "data": d}
}

func key(number string) string { return people.Key(people.GitHub, number) }

// person is one with every key that this version writes; more replaces and adds.
func person(number, login, state string, more data) any {
	d := data{"issuer": people.GitHub, "subject": number, "login": login, "state": state,
		"asked": "2026-01-01T00:00:00Z", "decided": "2026-01-02T00:00:00Z", "by": "BYMARK", "team": "blue",
		"sessions": `[{"hash":"HASHMARK","until":"2099-01-01T00:00:00Z"}]`}
	for k, v := range more {
		d[k] = v
	}
	return object("person-"+key(number), "person", d)
}

func role(name string) string {
	return `{"role":"` + name + `","by":"BYMARK","at":"2026-01-02T00:00:00Z"}`
}

// env is an environment as the cluster has it, with these labels and notes of its own.
func env(name string, labels, notes data) any {
	m := map[string]any{"name": name, "resourceVersion": "7", "labels": labels}
	if notes != nil {
		m["annotations"] = notes
	}
	return map[string]any{"metadata": m}
}

// record is the ConfigMap ploceus-repos of one environment, with these records of repositories.
func record(ns string, of map[string]string) any {
	return map[string]any{"metadata": map[string]any{"name": kube.ReposState, "namespace": ns}, "data": of}
}

const (
	shopCommit = "4f1c2d3e4f1c2d3e4f1c2d3e4f1c2d3e4f1c2d3e"
	webCommit  = "00112233445566778899aabbccddeeff00112233"
	fullRecord = `{"commit":"` + shopCommit + `","ref":"main","at":"2026-12-01T00:00:00Z","created":"2026-01-01T00:00:00Z",` +
		`"manifest":"MANIFESTMARK","resources":["deployment.apps/web"],"builds":{"a":{"source":"SOURCEMARK","digest":"DIGESTMARK"}}}`
	copyRecord = `{"commit":"` + webCommit + `","ref":"","at":"2026-12-01T00:00:00Z","created":"2026-01-01T00:00:00Z",` +
		`"manifest":"MANIFESTMARK","resources":["service/web"]}`
)

const webRecordOfMain = `{"commit":"` + webCommit + `","ref":"main"}`

const grant = `{"by":"BYMARK","at":"2026-01-02T00:00:00Z"}`

// demoEnv is the environment of the whole file, with these times of its own.
func demoEnv(notes data) any {
	return env("demo", data{kube.EnvLabel: "true", kube.TeamLabel: "blue", kube.OwnerLabel: "alice",
		kube.PersonLabel: key("1001"), kube.KeepLabel: "true", kube.ClosedLabel: "true"}, notes)
}

// everything is a cluster with every key that this version writes, one of each state, and values of the chart.
func everything() cluster {
	return cluster{
		secrets: []string{"git-other"},
		people: []any{
			person("1001", "alice", "approved", nil), person("1002", "bob", "blocked", nil),
			person("1003", "carol", "waiting", nil), person("1004", "dan", "refused", nil),
			person("1005", "alice", "approved", nil),
			// Who isn't approved is no global admin, whatever was left behind.
			object("admins", "admins", data{key("1001"): grant, key("1002"): grant, key("1003"): grant, "ffffffffffffffffffff": grant}),
			object("team-blue", "team", data{
				"limits":   `{"by":"BYMARK","at":"2026-01-02T00:00:00Z","environments":5,"sleepAfter":"2h","deleteAfter":"3d"}`,
				"no-limit": "memoryGi", "catalog": "example, other/shop",
				key("1001"): role("admin"), key("1002"): role("member"), key("1003"): role("member"), "ffffffffffffffffffff": role("member"),
			}),
			object("team-green", "team", data{}),
		},
		catalog: data{
			"shop":  "repository: https://git.example/shop\nteams: [blue]\n",
			"other": "repository: https://git.example/other\ncredential: git-other\nteams: [all]\n",
			"twin":  "repository: https://git.example/twin\ncredential: git-other\n",
		},
		policy:   data{"sleep-after": "4h", "delete-after": "14d"},
		defaults: data{"sleep-after": "1h", "warning": "1d", "team-environments": "9", "team-memory-gi": "7", "team-sleep-after": "90m"},
		shared:   data{"version": "1.4.0", "components": `{"redis":["redis"]}`},
		environments: []any{
			demoEnv(data{kube.SleepAnnotation: "2h", kube.DeleteAnnotation: "3d"}),
			// One of nobody that the list knows, with a deploy of a working copy.
			env("solo", data{kube.EnvLabel: "true", kube.OwnerLabel: "carol"}, nil),
		},
		repos: []any{record("demo", data{"shop": fullRecord}), record("solo", data{"web": copyRecord})},
	}
}

// fake puts a kubectl on the PATH that answers from c, and fails the call whose arguments hold failing.
func fake(t *testing.T, c cluster, failing string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("people", map[string]any{"items": c.people})
	write("namespaces", map[string]any{"items": append([]any{}, c.environments...)})
	write("repos", map[string]any{"items": append([]any{}, c.repos...)})
	meta := data{"name": people.Namespace, "uid": "6f0c-list"}
	if c.noUID {
		delete(meta, "uid")
	}
	write("namespace", map[string]any{"metadata": meta})
	for name, d := range map[string]data{"ploceus-catalog": c.catalog, "ploceus-policy": c.policy, "ploceus-defaults": c.defaults, "ploceus-shared": c.shared} {
		if d != nil {
			write(name, map[string]any{"metadata": data{"resourceVersion": "41"}, "data": d})
		}
	}
	write("activity", map[string]any{"items": append([]any{}, c.activity...)})
	table := ""
	for _, name := range c.secrets {
		table += name + "   Opaque   2   5d\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets"), []byte(table), 0o600); err != nil {
		t.Fatal(err)
	}
	fail := ""
	if c.conflict != "" {
		fail = `case "$*" in *"patch configmap ` + c.conflict + ` "*) echo "Error from server (Conflict)" >&2; exit 1;; esac` + "\n"
	}
	if c.gone != "" {
		fail += `case "$*" in *"patch configmap ` + c.gone + ` "*) echo "Error from server (NotFound)" >&2; exit 1;; esac` + "\n"
	}
	if failing != "" {
		fail += `case "$*" in *"` + failing + `"*) echo "Error from server (Forbidden)" >&2; exit 1;; esac` + "\n"
	}
	// argv has the arguments alone; calls has a patch on stdin as if it were one.
	log := `printf '%s\n' "$*" >> argv
case "$*" in
  *--patch-file=/dev/stdin*) said="$*"; printf '%s\n' "${said%%--patch-file=*}-p $(cat)" >> calls;;
  *) printf '%s\n' "$*" >> calls;;
esac
`
	script := "#!/bin/sh\ncd '" + dir + "'\n" + log + fail + `case "$*" in
  *ploceus-clock*) printf 2026-12-29T10:00:00Z;;
  *"json namespace ploceus-people"*) cat namespace;;
  *"json namespaces "*) cat namespaces;;
  *"create -f -"*) cat >created;;
  *" patch configmap "*) ;;
  *" delete --raw "*) echo "Error from server (NotFound)" >&2; exit 1;;
  *metadata.name=ploceus-repos*) cat repos;;
  *metadata.name=ploceus-activity*) cat activity;;
  *" get secrets "*) cat secrets;;
  *"json configmaps "*) cat people;;
  *"json configmap "*) for last; do :; done; cat "$last" 2>/dev/null || { echo "Error from server (NotFound)" >&2; exit 1; };;
  *) echo "not faked: $*" >&2; exit 1;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() string { raw, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(raw) }
}

func made(t *testing.T, c cluster) (string, []string) {
	t.Helper()
	fake(t, c, "")
	text, missing, err := Make(kube.Cluster{}, "v0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	return string(text), missing
}

func read(t *testing.T, text string) file {
	t.Helper()
	var f file
	if err := yaml.UnmarshalStrict([]byte(text), &f); err != nil {
		t.Fatal(err, text)
	}
	return f
}

// Catches: a file that another version can't read any more; a limit or time of the values written as a decision of
// somebody, noLimit lost; somebody blocked left out, who waits or was refused in it, a left-behind entry of admins that
// makes one; a role of who counts for nothing; and a complete file that says it misses something.
func TestTheWholeFile(t *testing.T) {
	text, missing := made(t, everything())
	if len(missing) > 0 {
		t.Error(missing)
	}
	if *update {
		if err := os.WriteFile("testdata/v1-environments.yaml", []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/v1-environments.yaml")
	if err != nil || text != string(want) {
		t.Error(err, text)
	}
	if !strings.HasSuffix(text, "\n"+foot) {
		t.Error("no last line:", text)
	}
}

// Catches: a file of the first version that no longer can be read.
func TestTheFileOfVersion1IsRead(t *testing.T) {
	raw, err := os.ReadFile("testdata/v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := read(t, string(raw))
	if f.Backup.Version != 1 || f.Backup.List != "6f0c-list" || len(f.People) != 3 || *f.Teams["blue"].Limits.Environments != 5 {
		t.Errorf("%+v", f)
	}
}

// Catches: a session, its hash, who decided, or what can't be read and so may hold anything, in the file or on stderr;
// and an address with a password, in the address or elsewhere in the entry.
func TestNothingSecretIsInIt(t *testing.T) {
	c := everything()
	c.people = append(c.people,
		person("1006", "eve", "approved", data{"issuer": "ISSUERMARK\n"}),
		object("team-red", "team", data{"catalog": "CHOICEMARK !", "limits": `{"LIMITMARK":1}`, "no-limit": "NOLIMITMARK",
			key("1001"): `ROLEMARK`, key("1005"): role("ROLEVALUEMARK")}),
		person("1007", "fay", "STATEMARK", data{"newkey": "KEYVALUEMARK"}))
	c.policy["sleep-after"] = "PERIODMARK"
	c.policy["newtime"] = "TIMEMARK"
	c.catalog["a"] = "repository: https://user:PWMARK1@git.example/a\nteams: [blue]\n"
	c.catalog["b"] = "repository: http://user:PWMARK2@git.example/b\n"
	c.catalog["c"] = "repository: user:PWMARK3@git.example/c\n"
	c.catalog["d"] = "repository: https://git.example/d\n# was https://token-PWMARK4@git.example/d\n"
	c.catalog["e"] = "repository: https://git.example/e\nUNKNOWNMARK: PWMARK5\n"
	c.catalog["f"] = "repository: \"https://u:PWMARK6 x@git.example/f\"\n"
	c.catalog["g"] = "repository: //user:PWMARK7@git.example/g\n"
	c.catalog["h"] = "repository: https://git.example/h\ncredential: ghp_TOKENMARK1\n"
	c.catalog["i"] = "repository: https://git.example/i?access_token=TOKENMARK2\n"
	c.catalog["j"] = "repository: http://git.example/j#TOKENMARK3\n"
	// An escape as it is written: only the decoded name holds the character that the file can't keep.
	c.catalog["k"] = "repository: https://git.example/k\ncredential: \"git-\\x7f\"\n"
	c.catalog["l"] = "repository: https://git.example/l\n# https://u:PWMARK8/PWMARK9@git.example/l\n"
	c.catalog["m"] = "repository: https://git.example/m\ndescription: was https://u:PWMARK10/x@git.example/m\n"
	// An @ in a path is no user.
	c.catalog["n"] = "repository: https://git.example/@team/n\n"
	text, missing := made(t, c)
	all := text + strings.Join(missing, "\n")
	for _, mark := range []string{"HASHMARK", "BYMARK", "ISSUERMARK", "CHOICEMARK", "NOLIMITMARK", "ROLEMARK", "ROLEVALUEMARK", "STATEMARK", "KEYVALUEMARK", "PERIODMARK", "TIMEMARK", "PWMARK", "TOKENMARK", "x7f", "sessions:"} {
		if strings.Contains(all, mark) {
			t.Error(mark, all)
		}
	}
	f := read(t, text)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m"} {
		if _, is := f.Catalog[name]; is || !slices.ContainsFunc(missing, func(line string) bool {
			return strings.HasPrefix(line, `entry "`+name+`" of configmap ploceus-catalog`)
		}) {
			t.Error(name, missing)
		}
	}
	if len(f.Catalog) != 4 || f.Catalog["n"] == "" {
		t.Error(f.Catalog)
	}
}

// Catches: a command that reads a Secret, or writes.
func TestOnlyReads(t *testing.T) {
	calls := fake(t, everything(), "")
	if _, _, err := Make(kube.Cluster{}, "v0.4.0"); err != nil {
		t.Fatal(err)
	}
	for _, call := range strings.Split(strings.TrimSpace(calls()), "\n") {
		if strings.Contains(call, "secret") || !strings.Contains(call, "get -o json ") && !strings.Contains(call, "--dry-run=server") {
			t.Error(call)
		}
	}
}

// Catches: an order by chance, and two people with one name who fall together.
func TestTheOrderStays(t *testing.T) {
	c := everything()
	first, _ := made(t, c)
	slices.Reverse(c.people)
	second, _ := made(t, c)
	if first != second {
		t.Error(first, second)
	}
	var who []string
	for _, p := range read(t, first).People {
		who = append(who, p.Name+" "+p.Number)
	}
	if !slices.Equal(who, []string{"alice 1001", "alice 1005", "bob 1002"}) {
		t.Error(who)
	}
}

// Catches: doubt that is passed over in silence: each is named in the file, with the object and the key.
func TestDoubtIsNamed(t *testing.T) {
	blue := func(entries data) func(*cluster) {
		return func(c *cluster) { c.people = append(c.people, object("team-red", "team", entries)) }
	}
	someone := func(more data, state string) func(*cluster) {
		return func(c *cluster) { c.people = append(c.people, person("1006", "eve", state, more)) }
	}
	eve := "person-" + key("1006")
	for name, row := range map[string]struct {
		change func(*cluster)
		names  []string
	}{
		"an object that is passed over": {blue(nil), nil},
		"a team that can't be":          {func(c *cluster) { c.people = append(c.people, object("team-NO", "team", nil)) }, []string{"team-NO", "passed over"}},
		"a person under another name":   {func(c *cluster) { c.people = append(c.people, object("person-x", "person", nil)) }, []string{"person-x", "passed over"}},
		"a team's limits":               {blue(data{"limits": "{"}), []string{"team-red", "limits can't be read"}},
		"a name of no-limit":            {blue(data{"no-limit": "environments, cpu"}), []string{"team-red", "no-limit names a limit"}},
		"a team's choice":               {blue(data{"catalog": " "}), []string{"team-red", "catalog can't be read"}},
		"an entry of a role":            {blue(data{key("1001"): "x"}), []string{"team-red", key("1001"), "can't be read"}},
		"a role that means nothing":     {blue(data{key("1001"): role("owner")}), []string{"team-red", key("1001"), "means nothing"}},
		"a field of a role":             {blue(data{key("1001"): `{"role":"member","until":"x"}`}), []string{"team-red", key("1001"), `"until"`}},
		"a key of a team":               {blue(data{"quota": "1"}), []string{"team-red", `"quota"`}},
		"a key of a person":             {someone(data{"email": "x"}, "approved"), []string{eve, `"email"`}},
		"a key of one who waits":        {someone(data{"email": "x"}, "waiting"), []string{eve, `"email"`}},
		"a mistyped block":              {someone(nil, "bloked"), []string{eve, "state means nothing"}},
		"a field of an entry of admins": {func(c *cluster) {
			c.people = append(c.people, object("admins", "admins", data{key("1001"): `{"until":"x"}`}))
		}, []string{"admins", key("1001"), `"until"`}},
		"an entry of the catalog": {func(c *cluster) { c.catalog["bad"] = "teams: blue" }, []string{`"bad"`, "ploceus-catalog", "left out"}},
		"a time":                  {func(c *cluster) { c.policy["warning"] = "1m" }, []string{"ploceus-policy", "warning can't be read"}},
		"a key of the policy":     {func(c *cluster) { c.policy["keep-after"] = "1d" }, []string{"ploceus-policy", `"keep-after"`}},
	} {
		t.Run(name, func(t *testing.T) {
			c := everything()
			row.change(&c)
			text, missing := made(t, c)
			if row.names == nil { // the control: nothing is wrong with a team without entries
				if len(missing) != 0 {
					t.Error(missing)
				}
				return
			}
			if len(missing) != 1 {
				t.Fatal(missing)
			}
			for _, part := range row.names {
				if !strings.Contains(missing[0], part) {
					t.Error(part, missing)
				}
			}
			if f := read(t, text); !slices.Equal(f.Backup.Missing, missing) {
				t.Error(f.Backup.Missing)
			}
		})
	}
}

// Catches: limits that can't be read taking away what else was decided about the team.
func TestWhatCanBeReadStays(t *testing.T) {
	c := everything()
	c.people = append(c.people, object("team-red", "team", data{"limits": "{", "no-limit": "environments", "catalog": "example"}))
	text, _ := made(t, c)
	red := read(t, text).Teams["red"]
	if red.Limits == nil || !slices.Equal(red.Limits.NoLimit, []string{"environments"}) || red.Repositories != "example" {
		t.Errorf("%+v", red)
	}
}

// Catches: a name or an entry that breaks the file, or comes back as something else.
func TestTextsComeBackAsTheyWere(t *testing.T) {
	texts := []string{"yes", "no", "null", "~", "1001", "1e3", "2026-01-01", "", " lead", "trail ", `a "quote" 'and' \`,
		"two\nlines\n", "a\n# end of the backup\n", "# end of the backup", "\ttab\n\tmore", "\n\nfirst empty", "dos\r\nline",
		"ctl\x1b[31m", "sep\u2028line", "long " + strings.Repeat("word ", 100), "- item", "{a: 1}", "*ref", "&anchor", "%", "@", "`", "é ☃ 🚀", "trail  \nspaces  \n"}
	c := everything()
	c.people, c.catalog = nil, data{}
	for i, text := range texts {
		number := string(rune('A' + i))
		c.people = append(c.people, person(number, text, "approved", nil))
		entry, err := yaml.Marshal(data{"repository": "https://git.example/x", "description": text})
		if err != nil {
			t.Fatal(err)
		}
		c.catalog["e"+number] = string(entry)
		// In a comment YAML takes no control character, and ends the line at U+2028.
		if !strings.ContainsAny(text, "\x1b\u2028") {
			c.catalog["e"+number] += "# " + strings.ReplaceAll(text, "\n", "\n# ") + "\n"
		}
	}
	file, _ := made(t, c)
	f := read(t, file)
	got := map[string]string{}
	for _, p := range f.People {
		got[p.Number] = p.Name
	}
	for i, text := range texts {
		if number := string(rune('A' + i)); got[number] != text {
			t.Errorf("%q came back as %q", text, got[number])
		}
	}
	for name, entry := range c.catalog {
		if f.Catalog[name] != entry {
			t.Errorf("%s: %q came back as %q", name, entry, f.Catalog[name])
		}
	}
}

// Catches: a file that can't be read, or that holds another text than the cluster, without a word of it.
func TestACharacterThatTheFileCantKeep(t *testing.T) {
	for _, odd := range []string{"\u0085", "\u0080", "\u007f", "\uffff"} {
		c := everything()
		c.people = append(c.people, person("1006", "e"+odd+"ve", "approved", nil))
		c.catalog["odd"] = "repository: https://git.example/odd\n# " + odd + "\n"
		text, missing := made(t, c)
		f := read(t, text)
		if _, is := f.Catalog["odd"]; is || len(f.Catalog) != 3 || len(f.People) != 4 || len(missing) != 2 ||
			!strings.Contains(missing[0], "person-"+key("1006")+" in ploceus-people: its login") || !strings.Contains(missing[1], `entry "odd"`) {
			t.Errorf("%q %v %v", odd, missing, f.People)
		}
	}
	// Elsewhere there is nothing to leave out, so there is no file.
	c := everything()
	c.people = append(c.people, person("10\uffff", "eve", "approved", nil))
	fake(t, c, "")
	if text, _, err := Make(kube.Cluster{}, "v0.4.0"); err == nil || text != nil || !strings.Contains(err.Error(), "there is no backup") {
		t.Error(err, string(text))
	}
}

// Catches: a text that would come back as another one, written without a word; and a file that can't say which list of
// people it is of.
func TestNoFileThatIsNotTrue(t *testing.T) {
	fake(t, everything(), "")
	if text, _, err := Make(kube.Cluster{}, "v\u0085"); err == nil || text != nil || !strings.Contains(err.Error(), "there is no backup") {
		t.Error(err, string(text))
	}
	c := everything()
	c.noUID = true
	fake(t, c, "")
	if text, _, err := Make(kube.Cluster{}, "v0.4.0"); err == nil || text != nil || !strings.Contains(err.Error(), "no UID") {
		t.Error(err, string(text))
	}
}

// Catches: a file that names no global admin of an entry that can't be read, or an error that doesn't say which one.
func TestABrokenAdminsEntryGivesNoFile(t *testing.T) {
	c := everything()
	c.people = append(c.people, object("admins", "admins", data{key("1001"): "x"}))
	fake(t, c, "")
	text, _, err := Make(kube.Cluster{}, "v0.4.0")
	if err == nil || text != nil || !strings.Contains(err.Error(), `entry "`+key("1001")+`" of configmap admins in ploceus-people`) {
		t.Error(err, string(text))
	}
}

// Catches: an empty installation whose file has no sections, or says that it misses something.
func TestNothingDecided(t *testing.T) {
	text, missing := made(t, cluster{})
	f := read(t, text)
	if len(missing) != 0 || len(f.People)+len(f.Teams)+len(f.Catalog)+len(f.Times) != 0 || !strings.Contains(text, "\npeople: []\n") {
		t.Error(missing, text)
	}
}

// Catches: an environment that is going away in the file, which asks for one that nobody wants; and the record of a
// namespace that is no environment of Ploceus.
func TestAnEnvironmentThatIsGoingIsNotInIt(t *testing.T) {
	c := everything()
	c.environments = append(c.environments, map[string]any{"metadata": map[string]any{"name": "going",
		"labels": data{kube.EnvLabel: "true", kube.OwnerLabel: "eve"}, "deletionTimestamp": "2026-12-28T10:00:00Z"}})
	c.repos = append(c.repos, record("going", data{"shop": fullRecord}), record("elsewhere", data{"shop": fullRecord}))
	text, missing := made(t, c)
	f := read(t, text)
	if len(missing) != 0 || len(f.Environments) != 2 {
		t.Error(missing, f.Environments)
	}
	if _, is := f.Environments["going"]; is {
		t.Error(f.Environments)
	}
}

// Catches: a manifest, resources, an image, a time or an odd ref of a record in the file or on stderr.
func TestNothingOfARecordIsInIt(t *testing.T) {
	c := everything()
	c.environments = append(c.environments, env("odd", data{kube.EnvLabel: "true", kube.OwnerLabel: "fay"}, nil))
	c.repos = append(c.repos, record("odd", data{
		"in": `{"commit":"` + shopCommit + `","ref":"main","at":"ATMARK","created":"CREATEDMARK","manifest":"MANIFESTMARK",` +
			`"resources":["RESOURCEMARK"],"builds":{"a":{"source":"SOURCEMARK","digest":"DIGESTMARK"}}}`,
		// What a person of the environment wrote there: none of it is trusted.
		"ref": `{"commit":"` + shopCommit + `","ref":"REFMARK \u001b[31m"}`,
		"key": `{"commit":"COMMITMARK","ref":""}`,
	}))
	text, missing := made(t, c)
	all := text + "\n" + strings.Join(missing, "\n")
	for _, mark := range []string{"ATMARK", "CREATEDMARK", "MANIFESTMARK", "RESOURCEMARK", "SOURCEMARK", "DIGESTMARK", "REFMARK", "COMMITMARK"} {
		if strings.Contains(all, mark) {
			t.Error(mark, all)
		}
	}
	if strings.Contains(all, "\x1b") {
		t.Error(all)
	}
	odd := read(t, text).Environments["odd"].Repositories
	if len(odd) != 1 || odd["in"] != (deployed{Commit: shopCommit, Ref: "main"}) {
		t.Error(odd)
	}
	if len(missing) != 2 || !strings.Contains(missing[0], `environment odd: the record of repository "key" can't be read`) ||
		!strings.Contains(missing[1], `environment odd: the record of repository "ref" can't be read`) {
		t.Error(missing)
	}
}

// Catches: one record or one time that can't be read taking the whole file away, or going by without a word.
func TestABadRecordCostsOnlyItself(t *testing.T) {
	const good = `{"commit":"` + webCommit + `","ref":"feature/x"}`
	for name, row := range map[string]struct {
		repos, notes data
		says, mark   string
		left         int
	}{
		"no JSON": {repos: data{"shop": "{", "web": good}, says: `the record of repository "shop" can't be read`, left: 1},
		"a name that isn't one": {
			repos: data{"Shop!": `{"commit":"` + shopCommit + `"}`, "web": good},
			says:  `the record of repository "Shop!" can't be read`, left: 1},
		"a commit that isn't one": {
			repos: data{"shop": `{"commit":"DEADBEEFMARK"}`, "web": good},
			says:  `the record of repository "shop" can't be read`, mark: "DEADBEEFMARK", left: 1},
		"a ref with a newline": {
			repos: data{"shop": `{"commit":"` + shopCommit + `","ref":"main\nREFMARK"}`, "web": good},
			says:  `the record of repository "shop" can't be read`, mark: "REFMARK", left: 1},
		"an address with a password as ref": {
			repos: data{"shop": `{"commit":"` + shopCommit + `","ref":"https://user:TOKENMARK@git.example.com/x"}`, "web": good},
			says:  `the record of repository "shop" can't be read`, mark: "TOKENMARK", left: 1},
		"a ref that is too long": {
			repos: data{"shop": `{"commit":"` + shopCommit + `","ref":"LONGMARK` + strings.Repeat("a", 193) + `"}`, "web": good},
			says:  `the record of repository "shop" can't be read`, mark: "LONGMARK", left: 1},
		"a ref that the file can't keep": {
			repos: data{"shop": `{"commit":"` + shopCommit + `","ref":"KEPTMARK\ufffe"}`, "web": good},
			says:  `the record of repository "shop" can't be read`, mark: "KEPTMARK", left: 1},
		"a time of its own": {
			repos: data{"shop": fullRecord, "web": good},
			notes: data{kube.SleepAnnotation: "3 hours", kube.DeleteAnnotation: "3d"},
			says:  "environment demo: its own sleep-after can't be read", mark: "3 hours", left: 2},
	} {
		t.Run(name, func(t *testing.T) {
			c := everything()
			c.repos = []any{record("demo", row.repos), record("solo", data{"web": copyRecord})}
			if row.notes != nil {
				c.environments = []any{demoEnv(row.notes), env("solo", data{kube.EnvLabel: "true", kube.OwnerLabel: "carol"}, nil)}
			}
			text, missing := made(t, c)
			if len(missing) != 1 || !strings.Contains(missing[0], row.says) || !strings.HasPrefix(missing[0], "environment demo: ") {
				t.Fatal(missing)
			}
			if row.mark != "" && strings.Contains(text+missing[0], row.mark) {
				t.Error(row.mark, text, missing)
			}
			demo := read(t, text).Environments["demo"]
			if len(demo.Repositories) != row.left || demo.Repositories["web"].Ref != "feature/x" {
				t.Error(demo.Repositories)
			}
			if row.notes != nil && (demo.SleepAfter != "" || demo.DeleteAfter != "3d") {
				t.Error(demo)
			}
		})
	}
}

// Catches: a ref as it was typed to deploy taken for one that means nothing, and its commit lost with it.
func TestARefAsItWasTyped(t *testing.T) {
	c := everything()
	c.repos = []any{record("demo", data{
		"shop": `{"commit":"` + shopCommit + `","ref":"HEAD~1"}`,
		"web":  `{"commit":"` + webCommit + `","ref":"main^"}`,
	})}
	text, missing := made(t, c)
	got := read(t, text).Environments["demo"].Repositories
	if len(missing) != 0 || got["shop"] != (deployed{Commit: shopCommit, Ref: "HEAD~1"}) ||
		got["web"] != (deployed{Commit: webCommit, Ref: "main^"}) {
		t.Error(missing, got)
	}
}

// Catches: who can write the records of a few environments making a file that is too large to put back.
func TestManyRecordsDontMakeAFileThatCantBeRead(t *testing.T) {
	c := everything()
	many := data{}
	for i := range 40000 {
		many[fmt.Sprintf("r%d", i)] = ""
	}
	bad := data{"web": webRecordOfMain}
	for i := range 8 {
		bad[fmt.Sprintf("bad%d", i)] = ""
	}
	c.repos = []any{record("demo", bad)}
	for _, name := range []string{"one", "two", "three"} {
		c.environments = append(c.environments, env(name, data{kube.EnvLabel: "true", kube.OwnerLabel: "fay"}, nil))
		c.repos = append(c.repos, record(name, many))
	}
	text, missing := made(t, c)
	if _, err := parse([]byte(text)); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(missing, "\n")
	// Of demo five by name and the rest as a number; of each of the others one line.
	if len(missing) != 9 || !strings.Contains(all, `"bad4"`) || strings.Contains(all, `"bad5"`) ||
		!strings.Contains(all, "environment demo: and 3 more records can't be read") ||
		!strings.Contains(all, "environment two: it has more than 200 records of repositories, and none is in the file") {
		t.Error(len(missing), all[:min(len(all), 2000)])
	}
	if got := read(t, text).Environments; len(got["demo"].Repositories) != 1 || len(got["two"].Repositories) != 0 {
		t.Error(got["demo"], len(got["two"].Repositories))
	}
}

// Catches: a text of a label that the file can't keep, which would refuse the whole file.
func TestALabelThatTheFileCantKeep(t *testing.T) {
	c := everything()
	c.environments = append(c.environments, env("odd", data{kube.EnvLabel: "true", kube.OwnerLabel: "ev\u0085e", kube.TeamLabel: "bl\u007fue"}, nil))
	text, missing := made(t, c)
	f := read(t, text)
	odd := f.Environments["odd"]
	if len(missing) != 2 || !strings.Contains(missing[0], "environment odd: the name of its owner") ||
		!strings.Contains(missing[1], "environment odd: the name of its team") || odd.Owner.Name != "" || odd.Team != "" {
		t.Error(missing, odd)
	}
	if strings.Contains(text, "\u0085") || strings.Contains(text, "\u007f") {
		t.Error(text)
	}
}

// Catches: a file of an installation that isn't there, or half of one when a read fails.
func TestAFailedReadGivesNoFile(t *testing.T) {
	for _, call := range []string{
		"namespace ploceus-people", "configmaps -l", "configmap ploceus-catalog", "configmap ploceus-policy", "configmap ploceus-defaults",
		"namespaces -l", "metadata.name=ploceus-repos", "configmap ploceus-shared",
	} {
		c := everything()
		t.Run(call, func(t *testing.T) {
			fake(t, c, call)
			text, _, err := Make(kube.Cluster{}, "v0.4.0")
			if err == nil || text != nil {
				t.Error(err, string(text))
			}
		})
	}
}

// Catches: a record of the shared infra that can't be read, or a version that means nothing, written as a version.
func TestTheVersionOfTheSharedInfra(t *testing.T) {
	for name, shared := range map[string]data{
		"it can't be read":  {"version": "1.4.0", "components": "hand-made"},
		"it means nothing":  {"version": "not a version!"},
		"nothing installed": nil,
	} {
		c := everything()
		c.shared = shared
		text, missing := made(t, c)
		if f := read(t, text); f.SharedInfra != nil {
			t.Error(name, f.SharedInfra)
		}
		if name == "nothing installed" {
			if len(missing) != 0 {
				t.Error(name, missing)
			}
			continue
		}
		if len(missing) != 1 || missing[0] != "the version of the shared infra can't be read" {
			t.Error(name, missing)
		}
		if strings.Contains(text, "sharedInfra") || strings.Contains(text, "not a version") {
			t.Error(name, text)
		}
	}
}
