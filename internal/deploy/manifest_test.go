package deploy

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// manifestOf reads a ploceus.yaml of a test.
func manifestOf(t *testing.T, text string) *manifest {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, text)
	m, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// put writes a ploceus.yaml in a folder of its own.
func put(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "ploceus.yaml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestManifest(t *testing.T) {
	if m := manifestOf(t, "name: a"); m.infra != nil || len(m.issues) > 0 {
		t.Errorf("no infra section must stay unknown, got %+v %v", m.infra, m.issues)
	}
	if m := manifestOf(t, "infra: {needs: []}"); m.infra == nil || len(m.infra.Needs) != 0 || len(m.issues) > 0 {
		t.Errorf("empty needs must be an explicit choice, got %+v %v", m.infra, m.issues)
	}
	for _, text := range []string{"infra: {needs: [a], version: 1.4.0-rc1}", "infra: {needs: [a], version: '>=1.2 <2 || 3.x'}"} {
		if m := manifestOf(t, text); len(m.issues) > 0 {
			t.Errorf("a version with a dash inside must stand, got %v", m.issues)
		}
	}
	for text, want := range map[string]string{
		"infra: {version: 1.0.0}":             "infra has no needs",
		"infra: {needs: [a], extra: 1}":       "extra",
		"infra: {needs: [a], version: 'x;y'}": "invalid infra version",
		// Catches: a version that starts with a dash, which fails later with an unclear error.
		"infra: {needs: [a], version: '-h'}":           "invalid infra version",
		"infra: {needs: [a], version: '--wait=false'}": "invalid infra version",
		"external: {}": `"external" is not supported`,
		// Catches: a repository that tells the builder which frontend to run or which cache folders to open.
		"build: {a: {args: [BUILDKIT_SYNTAX=x]}}": "BUILDKIT_SYNTAX can't be set",
		// Catches: an argument without a value, which buildx fills from its own environment: the login of the registry.
		"build: {a: {args: [DOCKER_AUTH_CONFIG]}}": "DOCKER_AUTH_CONFIG can't be set",
		// Catches: such a name that only shows after the variables are filled in.
		"build: {a: {args: {'BUILDKIT${NOPE}_CACHE_MOUNT_NS': other}}}": "can't be set",
	} {
		if m := manifestOf(t, text); !strings.Contains(strings.Join(m.issues, " "), want) {
			t.Errorf("%s: want %q, got %v", text, want, m.issues)
		}
	}
	if _, err := load(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no ploceus.yaml") {
		t.Errorf("missing manifest: %v", err)
	}
}

// Catches: the name of a repository read from the folder although ploceus.yaml names it, or a broken section
// keeping the name out of it.
func TestTheNameOfARepository(t *testing.T) {
	for name, c := range map[string]struct {
		text, want string
	}{
		"name in the file": {text: "name: file-name\ndeploy: [echo]\n", want: "file-name"},
		"a broken section": {text: "name: kept\nbuild: hello\n", want: "kept"},
		"no name":          {text: "deploy: [echo]\n", want: "folder-name"},
		"no file":          {text: "", want: "folder-name"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "folder-name")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if c.text != "" {
				put(t, dir, c.text)
			}
			if got := Name(dir); got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}

// Catches: a name from a repository that gives the builder another output, such as a folder of the pod or the registry
// path of another environment.
func TestANameThatSaysMoreThanANameIsRefused(t *testing.T) {
	for text, refused := range map[string]bool{
		"name: shop\nbuild: {\"x,type=local,dest=/tmp,z=1\": .}\ndeploy: [echo]\n": true,
		"name: \"shop,type=local\"\nbuild: {web: .}\ndeploy: [echo]\n":             true,
		"name: My.shop_1\nbuild: {web-2.a_b: .}\ndeploy: [echo]\n":                 false,
	} {
		dir := t.TempDir()
		put(t, dir, text)
		issues, err := Issues(dir)
		if err != nil || (len(issues) > 0) != refused {
			t.Errorf("%q: %v %v", text, issues, err)
		}
	}
}

// Catches: what stands at a place of the file being of another type and read as though nothing stood there: build:
// hello and deploy: 5 say nothing today. Every place, with a text, a number, a list or a map that doesn't belong.
func TestAnotherTypeIsAnIssue(t *testing.T) {
	for text, want := range map[string][]string{
		"name: [shop]":                             {"name takes the name of the repository"},
		"name: {first: shop}":                      {"name takes the name of the repository"},
		"infra: 5":                                 {"infra takes a map with needs"},
		"infra: [a]":                               {"infra takes a map with needs"},
		"infra: {needs: a}":                        {"infra.needs takes a list of names"},
		"infra: {needs: {a: b}}":                   {"infra.needs takes a list of names"},
		"infra: {needs: [[a]]}":                    {"infra.needs takes a list of names"},
		"infra: {needs: [a], own: [a, [b]]}":       {"infra.own takes a list of names"},
		"infra: {needs: [a], version: [1]}":        {"infra.version takes text"},
		"infra: {needs: [a], extra: 1, more: 2}":   {"infra.extra is not supported", "infra.more is not supported"},
		"build: hello":                             {"build takes a map of images"},
		"build: [web]":                             {"build takes a map of images"},
		"build: 5":                                 {"build takes a map of images"},
		"build: {web: [a, b]}":                     {"build.web takes a folder or a map"},
		"build: {web: {context: [.]}}":             {"build.web.context takes text"},
		"build: {web: {context: {here: .}}}":       {"build.web.context takes text"},
		"build: {web: {dockerfile: [Dockerfile]}}": {"build.web.dockerfile takes text"},
		"build: {web: {target: {stage: run}}}":     {"build.web.target takes text"},
		"build: {web: {args: FROM_ENV}}":           {"build.web.args takes a list or a map"},
		"build: {web: {args: 2}}":                  {"build.web.args takes a list or a map"},
		"build: {web: {args: {V: [a, b]}}}":        {"build.web.args.V takes text"},
		"build: {web: {args: {W: {x: 1}}}}":        {"build.web.args.W takes text"},
		"build: {web: {args: [[a], x, {b: c}]}}": {
			"build.web.args entry 1 takes text", "build.web.args entry 3 takes text"},
		"deploy: [{command: echo, name: [a, b]}]": {"deploy command 1 name takes text"},
		"deploy: [{command: echo, name: {a: b}}]": {"deploy command 1 name takes text"},
		"deploy: 5":                               {"deploy takes a list of commands"},
		"deploy: hello":                           {"deploy takes a list of commands"},
		"deploy: {web: .}":                        {"deploy.web is not supported"},
		"deploy: {commands: hello}":               {"deploy.commands takes a list of commands"},
		"deploy: {commands: {a: b}}":              {"deploy.commands takes a list of commands"},
		"deploy: [[echo]]":                        {"deploy command 1 takes text or a map with command"},
		"deploy: [{}]":                            {"deploy command 1 takes text or a map with command"},
		"deploy: [yes]":                           {"deploy command 1 takes text or a map with command"},
		"deploy: [5]":                             {"deploy command 1 takes text or a map with command"},
		"deploy: [echo, 5]":                       {"deploy command 2 takes text or a map with command"},
		"deploy: [{command: yes}]":                {"deploy command 1 takes text or a map with command"},
		"deploy: [{name: Apply}]":                 {"deploy command 1 takes text or a map with command"},
		"deploy: [{command: [kubectl, apply]}]":   {"deploy command 1 takes text or a map with command"},
		"deploy: [{command: echo, nmae: a}]":      {"deploy command 1: nmae is not supported"}, //nolint:misspell // a key of the file that is wrong on purpose
		"deploy: [echo, {command: helm, nam: e}]": {"deploy command 2: nam is not supported"},
		"dev: hello":                              {"dev takes a map of names"},
		"dev: [web]":                              {"dev takes a map of names"},
		"dev: {web: 5}":                           {"dev.web takes a map"},
		"dev: {web: [a]}":                         {"dev.web takes a map"},
		"exec: hello":                             {"exec takes a map"},
		"exec: [a]":                               {"exec takes a map"},
		"exec: 5":                                 {"exec takes a map"},
		"exec: {image: [a]}":                      {"exec.image takes text"},
		"exec: {memory: {a: b}}":                  {"exec.memory takes text"},
		"exec: {cpu: [2]}":                        {"exec.cpu takes text"},
		"exec: {imagee: x}":                       {"exec.imagee is not supported"},
		"exec: {caches: x}":                       {"exec.caches is not supported"},
		"exec: {cache: /a}":                       {"exec.cache takes a list of folders"},
		"exec: {cache: [[/a]]}":                   {"exec.cache takes text"},
		"exec: {cache: [/root, /root/.m2]}":       {`exec.cache: "/root" and "/root/.m2": one is the other or lies in it`},
		"exec: {reports: x}":                      {"exec.reports takes a list of patterns"},
		"exec: {reports: [[a]]}":                  {"exec.reports takes text"},
		"exec: {reports: [../x]}":                 {`exec.reports: "../x": a pattern with a .. part`},
		"exec: {timeout: [1h]}":                   {"exec.timeout takes a time such as 30m or 1h"},
		"exec: {timeout: {a: b}}":                 {"exec.timeout takes a time such as 30m or 1h"},
		"exec: {timeout: \"90\"}":                 {"exec.timeout takes a time such as 30m or 1h"},
	} {
		if got := manifestOf(t, text).issues; !slices.Equal(got, want) {
			t.Errorf("%s: want %v, got %v", text, want, got)
		}
	}
}

// Catches: what YAML makes of an ordinary value being refused where text goes, so that a file that is fine today is
// held for broken: a build argument of 1.2, a target of 1, the name 3 of a command.
func TestAValueOfAnOrdinaryTypeStaysWhereTextGoes(t *testing.T) {
	m := manifestOf(t, "name: 2024\ninfra: {needs: [redis, 2], version: 1.4}\nbuild: {web: {context: 1, dockerfile: 2, target: 1.2, args: {FROM: 1.2, TO: yes}}}\n"+
		"deploy: [echo, {name: 3, command: '4'}]\n")
	if len(m.issues) > 0 {
		t.Fatalf("%v", m.issues)
	}
	if m.infra == nil || m.infra.Version != "1.4" || !slices.Equal(m.infra.Needs, []string{"redis", "2"}) {
		t.Errorf("the infra: %+v", m.infra)
	}
	if m.name != "2024" {
		t.Errorf("name %q", m.name)
	}
	if b := m.build["web"]; b.context != "1" || b.dockerfile != "2" || b.target != "1.2" ||
		!slices.Equal(b.args, []string{"FROM=1.2", "TO=true"}) {
		t.Errorf("the build: %+v", b)
	}
	if !slices.Equal(m.deploy, []string{"echo", "4"}) || !slices.Equal(m.deployNames, []string{"echo", "3"}) {
		t.Errorf("the commands: %v %v", m.deploy, m.deployNames)
	}
}

// Catches: a broken infra section being read as no section at all, which the catalog tells as needs nobody knows of,
// and a deploy as nothing to prepare.
func TestABrokenInfraSectionIsStillASection(t *testing.T) {
	for _, text := range []string{"infra:", "infra: 5", "infra: [a]", "infra: {needs: a}", "infra: {needs: [a], extra: 1}"} {
		m := manifestOf(t, text)
		if m.infra == nil || len(m.issues) == 0 {
			t.Errorf("%s: infra %+v, issues %v", text, m.infra, m.issues)
		}
	}
}

// Catches: a name that YAML reads as a number or a yes naming another repository than the one that is written, so
// that a pod refuses it, and quoted text being changed although the guide says quotes keep it.
func TestANameAndQuotedTextStayAsWritten(t *testing.T) {
	for _, name := range []string{"1.10", "20261229", "007", "yes"} {
		dir := t.TempDir()
		put(t, dir, "name: "+name+"\ndeploy: [echo]\n")
		m, err := loadInside(dir, name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if m.name != name || len(m.issues) > 0 {
			t.Errorf("%s: name %q, %v", name, m.name, m.issues)
		}
		_ = m.src.root.Close()
	}
	m := manifestOf(t, `build: {web: {target: "1.20", args: {TO: "yes"}}}`)
	if b := m.build["web"]; b.target != "1.20" || !slices.Equal(b.args, []string{"TO=yes"}) {
		t.Errorf("the build: %+v", b)
	}
}

// Catches: an empty place of the file being held for a problem, and one with nothing behind it losing what is so by
// default.
func TestEmptyIsLeftOut(t *testing.T) {
	for _, text := range []string{
		"name:\n", "build:\n", "build: {}\n", "build:\n  web:\n", "build:\n  web:\n    context:\n",
		"deploy:\n", "deploy: []\n", "deploy: {}\n", "deploy:\n  commands:\n", "deploy:\n  commands: []\n",
		"dev:\n", "dev: {}\n", "dev:\n  web:\n",
	} {
		if got := manifestOf(t, text).issues; len(got) > 0 {
			t.Errorf("%s: %v", text, got)
		}
	}
	m := manifestOf(t, "build:\n  web:\n    context:\ndeploy: [echo]\n")
	if b := m.build["web"]; b.context != "." || b.dockerfile != "Dockerfile" || b.target != "" {
		t.Errorf("the defaults of the build are gone: %+v", b)
	}
	// Catches: an argument with nothing behind it reaching the builder as <nil>, and an empty text being lost.
	for text, want := range map[string][]string{
		"build: {web: {args: {EMPTY: , V: \"\"}}}": {"V="},
		"build: {web: {args: [~, A=1]}}":           {"A=1"},
	} {
		m := manifestOf(t, text)
		if got := m.build["web"].args; !slices.Equal(got, want) || len(m.issues) > 0 {
			t.Errorf("%s: want %q, got %q %v", text, want, got, m.issues)
		}
	}
}

// Catches: ploceus check, the catalog and MCP each having their own rule for what can be deployed, so that a folder
// is good in one answer and broken in the next.
func TestWhatCantBeDeployedIsOneRule(t *testing.T) {
	root := t.TempDir()
	dirs := map[string]string{
		"good":       "name: good\ndeploy: [echo]\n",
		"empty":      "name: empty\ndeploy: []\n",
		"type":       "name: type\nbuild: hello\ndeploy: [echo]\n",
		"section":    "name: section\nother: 1\ndeploy: [echo]\n",
		"unreadable": "", // the folder is there, its ploceus.yaml isn't
	}
	var order []string
	for name, text := range dirs {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if text != "" {
			put(t, dir, text)
		}
		order = append(order, dir)
	}
	slices.Sort(order)

	said := &strings.Builder{}
	err := Check(said, order)
	lines := strings.Split(strings.TrimSuffix(said.String(), "\n"), "\n")
	if len(lines) != len(order)+1 {
		t.Fatalf("%q", said.String())
	}
	bad := 0
	for n, dir := range order {
		issues, readErr := Issues(dir)
		problem := Describe(dir).Problem
		can := len(issues) == 0 && readErr == nil
		if can != (problem == "") {
			t.Errorf("%s: check says %v, the catalog %q", dir, issues, problem)
		}
		verdict := "OK   "
		if !can {
			verdict = "FIX  "
			if readErr != nil {
				verdict = "ERROR"
			}
		}
		if !strings.HasPrefix(lines[n], verdict) {
			t.Errorf("%s: %q, want %s", dir, lines[n], verdict)
		}
		if !can {
			bad++
			if len(issues) > 0 { // the first reason is the same line in both answers
				want := issues[0]
				if want != noDeploy {
					want = "ploceus.yaml: " + want
				}
				if problem != want {
					t.Errorf("%s: the catalog says %q, want %q", dir, problem, want)
				}
				if !strings.Contains(lines[n], strings.Join(issues, "; ")) {
					t.Errorf("%s: check hides the reasons: %q", dir, lines[n])
				}
			}
		}
	}
	if bad == 0 || bad == len(order) {
		t.Fatalf("the folders of the test: %d of %d can't be deployed", bad, len(order))
	}
	if err == nil || err.Error() != fmt.Sprintf("%d of %d can't be deployed", bad, len(order)) {
		t.Errorf("%v, want %d of %d can't be deployed", err, bad, len(order))
	}
	if last, want := lines[len(order)], fmt.Sprintf("%d of %d can be deployed", len(order)-bad, len(order)); last != want {
		t.Errorf("%q, want %q", last, want)
	}
}

// Catches: a pipeline that names no folder and goes green on "0 of 0 can be deployed".
func TestCheckWithoutAFolderSaysSo(t *testing.T) {
	said := &strings.Builder{}
	err := Check(said, nil)
	if err == nil || err.Error() != "name a folder, such as: ploceus check ." {
		t.Errorf("%v", err)
	}
	if said.String() != "" {
		t.Errorf("it printed %q", said.String())
	}
}

// Catches: the reasons of one file coming in another order every run, so that the first fifty an answer shows say
// something different each time.
func TestTheReasonsComeInTheSameOrder(t *testing.T) {
	text := "build: hello\ndeploy: 5\ndev: 3\nname: [x]\nsecond: 1\nthird: 2\nfourth: 3\n"
	first := manifestOf(t, text).issues
	if len(first) < 6 {
		t.Fatalf("%v", first)
	}
	for range 20 {
		if got := manifestOf(t, text).issues; !slices.Equal(got, first) {
			t.Fatalf("%v, want %v", got, first)
		}
	}
}

// Catches: a rule that refuses what the guide, the demo and the fixtures of the end-to-end tests say to write.
func TestWhatTheGuideAndTheDemoSayToWriteStaysDeployable(t *testing.T) {
	folders := []string{"../../test/fixture"}
	err := filepath.WalkDir("../../local/demo", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == "ploceus.yaml" {
			folders = append(folders, filepath.Dir(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(folders) < 3 {
		t.Fatalf("found no ploceus.yaml of the demo: %v", folders)
	}
	for _, dir := range folders {
		issues, err := Issues(dir)
		if err != nil || len(issues) > 0 {
			t.Errorf("%s: %v %v", dir, issues, err)
		}
	}
	raw, err := os.ReadFile("../../docs/guide.md")
	if err != nil {
		t.Fatal(err)
	}
	examples := guideExamples(string(raw))
	if len(examples) == 0 {
		t.Fatal("no example of a ploceus.yaml in the guide")
	}
	for n, example := range examples {
		dir := t.TempDir()
		put(t, dir, example)
		if issues, err := Issues(dir); err != nil || len(issues) > 0 {
			t.Errorf("example %d of the guide: %v %v", n+1, issues, err)
		}
	}
}

// guideExamples gives every fenced block of the guide that is a ploceus.yaml: only that file has a build or a deploy
// section.
func guideExamples(md string) []string {
	var out []string
	for _, rest := range strings.Split(md, "```yaml\n") {
		block, _, ok := strings.Cut(rest, "\n```")
		if ok && (strings.Contains(block, "\nbuild:") || strings.Contains(block, "\ndeploy:")) {
			out = append(out, block)
		}
	}
	return out
}

// Catches: an exec section that is refused by a typo or an old key, and a written value that can't work.
func TestTheExecSection(t *testing.T) {
	for text, want := range map[string][]string{
		"exec:":      nil,
		"exec: {}\n": nil,
		"exec: {image: maven:3-eclipse-temurin-21}\n": nil,
		"exec: {image: }\n":                           {"exec.image takes the name of an image"},
		"exec: {image: \"\"}\n":                       {"exec.image takes the name of an image"},
		"exec: {image: \"a b\"}\n":                    {"exec.image takes the name of an image"},
		"exec:\n  image: \"a\\tb\"\n":                 {"exec.image takes the name of an image"},
		"exec: {timeout: 7h}\n":                       {"exec: timeout 7h0m0s: give more than 0 and at most 6h0m0s"},
		"exec: {memory: 1Mi}\n":                       {`exec: memory "1Mi": give at least 128Mi, such as 2Gi`},
		"exec: {cpu: \"-1\"}\n":                       {`exec: cpu "-1": give a number of processors, such as 2 or 500m`},
		"exec: {timeout: 0s}\n":                       {"exec: timeout 0s: give more than 0 and at most 6h0m0s"},
		"exec: {memory: 1Mi, cpu: \"-1\", timeout: 7h}\n": {
			`exec: cpu "-1": give a number of processors, such as 2 or 500m`,
			`exec: memory "1Mi": give at least 128Mi, such as 2Gi`,
			"exec: timeout 7h0m0s: give more than 0 and at most 6h0m0s",
		},
		"exec: {memory: 1Mi, cpu: \"-1\", timeout: 0s}\n": {
			`exec: cpu "-1": give a number of processors, such as 2 or 500m`,
			`exec: memory "1Mi": give at least 128Mi, such as 2Gi`,
			"exec: timeout 0s: give more than 0 and at most 6h0m0s",
		},
		"exec: {memory: \"\", cpu: \"\", timeout: }\n": nil,
		"exec: {imagee: x}\n":                          {"exec.imagee is not supported"},
		"exec: {caches: x}\n":                          {"exec.caches is not supported"},
		"exec: {reports: x, caches: y}\n":              {"exec.caches is not supported", "exec.reports takes a list of patterns"},
	} {
		if got := manifestOf(t, text).issues; !slices.Equal(got, want) {
			t.Errorf("%s: want %v, got %v", text, want, got)
		}
	}
}

// Catches: a number written for cpu being refused or read back as something else than the text YAML made of it.
func TestExecNumbersAreText(t *testing.T) {
	for text, want := range map[string]Exec{
		"exec: {cpu: 2}\n":               {CPU: "2"},
		"exec: {reports: [a, '**/b']}\n": {Reports: []string{"a", "**/b"}},
		"exec: {cpu: 0.5}\n":             {CPU: "0.5"},
		"exec: {memory: 4Gi}\n":          {Memory: "4Gi"},
	} {
		dir := t.TempDir()
		put(t, dir, text)
		got, err := ExecOf(dir)
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v", text, got, want)
		}
	}
}

// Catches: ExecOf failing on another section, on a missing file, or returning exec issues it didn't find itself.
func TestExecOf(t *testing.T) {
	t.Run("no file", func(t *testing.T) {
		got, err := ExecOf(t.TempDir())
		if err != nil || !reflect.DeepEqual(got, Exec{}) {
			t.Errorf("%+v, %v", got, err)
		}
	})
	t.Run("another section has an issue", func(t *testing.T) {
		dir := t.TempDir()
		put(t, dir, "build: hello\nexec: {image: maven:3, memory: 4Gi, cpu: 2, timeout: 1h}\n")
		got, err := ExecOf(dir)
		want := Exec{Image: "maven:3", Memory: "4Gi", CPU: "2", Timeout: time.Hour}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("exec issues", func(t *testing.T) {
		dir := t.TempDir()
		put(t, dir, "build: hello\nname: [a]\nexec: {imagee: x, caches: y}\n")
		_, err := ExecOf(dir)
		want := "ploceus.yaml: exec.caches is not supported; exec.imagee is not supported"
		if err == nil || err.Error() != want {
			t.Errorf("%v, want %q", err, want)
		}
	})
	t.Run("every wrong limit", func(t *testing.T) {
		dir := t.TempDir()
		put(t, dir, "exec: {memory: 1Mi, cpu: \"-1\", timeout: 0s}\n")
		_, err := ExecOf(dir)
		want := `ploceus.yaml: exec: cpu "-1": give a number of processors, such as 2 or 500m; ` +
			`exec: memory "1Mi": give at least 128Mi, such as 2Gi; ` +
			"exec: timeout 0s: give more than 0 and at most 6h0m0s"
		if err == nil || err.Error() != want {
			t.Errorf("%v, want %q", err, want)
		}
	})
}

// Catches: an exec section making a repository undeployable, changing the deploy commands, or standing in for a
// missing deploy section.
func TestExecDoesNotChangeADeploy(t *testing.T) {
	// A build of a folder below the root: ploceus.yaml itself counts for one whose context is the root.
	planned := func(exec string) string {
		t.Helper()
		dir := t.TempDir()
		put(t, dir, exec+"build: {app: {context: app}}\ndeploy: [echo]\n")
		if err := os.Mkdir(filepath.Join(dir, "app"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app", "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := load(dir)
		if err != nil {
			t.Fatal(err)
		}
		source, err := fingerprint(m.src, m.build["app"], nil)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintln(source, m.deploy, m.deployNames, m.build, m.infra, m.dev, m.cantDeploy(), m.issues)
	}
	if got, want := planned("exec: {cache: [/root/.m2/repository]}\n"), planned(""); got != want {
		t.Errorf("with a cache %s, without %s", got, want)
	}
	without := manifestOf(t, "deploy: [echo]\n")
	with := manifestOf(t, "exec: {image: maven:3, memory: 4Gi, cpu: \"2\", timeout: 1h}\ndeploy: [echo]\n")
	if len(with.issues) > 0 || !reflect.DeepEqual(with.exec, Exec{Image: "maven:3", Memory: "4Gi", CPU: "2", Timeout: time.Hour}) {
		t.Errorf("issues %v, exec %+v", with.issues, with.exec)
	}
	if !slices.Equal(with.deploy, without.deploy) || !slices.Equal(with.deployNames, without.deployNames) {
		t.Errorf("commands %v %v", with.deploy, with.deployNames)
	}
	only := manifestOf(t, "exec: {image: maven:3}\n")
	if got := only.cantDeploy(); !slices.Equal(got, []string{noDeploy}) {
		t.Errorf("cantDeploy %v", got)
	}
}
