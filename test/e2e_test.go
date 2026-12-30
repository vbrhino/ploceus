package release_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func content(t *testing.T, path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type row struct {
	part, group string
	checks      int
	how         string
}

// rows are those of the table in test/e2e.sh, without the one that every part has.
func rows(t *testing.T) (all []row) {
	for _, m := range regexp.MustCompile(`(?m)^(\w+) +(\w+) +(\d+) +(beside|first|turn|alone)$`).FindAllStringSubmatch(content(t, "e2e.sh"), -1) {
		n, _ := strconv.Atoi(m[3])
		all = append(all, row{m[1], m[2], n, m[4]})
	}
	if len(all) == 0 {
		t.Fatal("no table in e2e.sh")
	}
	return all
}

func parts(t *testing.T) []string {
	out, err := exec.Command("bash", "e2e.sh", "--parts").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.Fields(string(out))
}

const (
	atStandIn = "issuer: http://login.ploceus-login.svc:8080\n"
	atGitHub  = "clientID: of-an-admin\n"
)

// clusterWith gives the copy in dir a cluster with this login.yaml and client secret, empty for none, and a kubectl that
// writes down what it is asked. "unreadable" instead of settings: the cluster answers nothing.
func clusterWith(t *testing.T, dir, settings, secret string) {
	t.Helper()
	write(t, dir+"/local/cluster.sh", content(t, "../local/cluster.sh"))
	configMap, object := "", ""
	if settings != "" && settings != "unreadable" {
		configMap = fmt.Sprintf(`{"data":{"login.yaml":%q}}`, settings)
	}
	if secret != "" {
		object = fmt.Sprintf(`{"data":{"client-secret":%q}}`, base64.StdEncoding.EncodeToString([]byte(secret)))
	}
	write(t, dir+"/configmap", configMap)
	write(t, dir+"/secret", object)
	fails := ""
	if settings == "unreadable" {
		fails = "exit 1\n"
	}
	write(t, dir+"/bin/kubectl", "#!/bin/sh\necho \"$*\" >> '"+dir+"/asked'\n"+fails+
		"case \"$*\" in *'get configmap ploceus-login'*) cat '"+dir+"/configmap';; *'get secret ploceus-login'*) cat '"+dir+"/secret';; esac\n")
}

// Catches: a run of the tests on a cluster where somebody signs in, or where nobody can, that writes before it stops,
// or that says to do what local/up.sh would refuse.
func TestOnlyAClusterForTestsIsTested(t *testing.T) {
	const (
		fixable = "no stand-in for these tests to sign in through: PLOCEUS_STAND_IN=1 local/up.sh"
		theirs  = "this is not a cluster for tests: they replace its sign-in. To make it one, run local/sign-in.sh stand-in and then " +
			"PLOCEUS_STAND_IN=1 local/up.sh; coming back needs the client secret of the app again"
	)
	old := strings.Repeat("0f", 24)
	for name, c := range map[string]struct{ settings, secret, said string }{
		"sign-in off":                        {"{}\n", "", fixable},
		"no settings":                        {"", "", fixable},
		"the stand-in without a secret":      {atStandIn, "", fixable},
		"the stand-in with an old secret":    {atStandIn, old, fixable},
		"off with the stand-in's secret":     {"{}\n", "stand-in-0a", fixable},
		"another provider":                   {atGitHub, "", theirs},
		"another with the stand-in's secret": {atGitHub, "stand-in-0a", theirs},
		"the stand-in with a real secret":    {atStandIn, "SECRET-of-an-admin", theirs},
		"off with a real secret":             {"{}\n", "SECRET-of-an-admin", theirs},
		"off with an old secret":             {"", old, theirs},
		"a cluster that can't be read":       {"unreadable", "", "can't read the sign-in settings of the cluster"},
	} {
		t.Run(name, func(t *testing.T) {
			// Cut before the first group: a guard that lets this pass must not run the tests from here.
			before, _, ok := strings.Cut(content(t, "e2e.sh"), "\nedit() {")
			if !ok {
				t.Fatal("no end of the start")
			}
			dir := t.TempDir()
			write(t, dir+"/test/e2e.sh", before+"\necho went on >&2\n")
			clusterWith(t, dir, c.settings, c.secret)
			cmd := exec.Command("bash", dir+"/test/e2e.sh")
			cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), c.said) {
				t.Errorf("%v: %s", err, out)
			}
			asked := content(t, dir+"/asked")
			for _, line := range strings.Split(strings.TrimSpace(asked), "\n") {
				if !strings.Contains(line, " get ") {
					t.Errorf("not a read: %s", line)
				}
			}
			if _, err := os.Stat(dir + "/.state"); !os.IsNotExist(err) {
				t.Errorf(".state: %v", err)
			}
		})
	}
}

// restartServer runs restart_server of local/cluster.sh with a fake kubectl that answers <how>, from the root of a
// copy of the checkout. It gives what the cluster was asked, what was said and how the function ended.
func restartServer(t *testing.T, how string) (asked, said string, err error) {
	t.Helper()
	dir := t.TempDir()
	write(t, dir+"/local/cluster.sh", content(t, "../local/cluster.sh"))
	write(t, dir+"/bin/kubectl", "#!/bin/sh\necho \"$*\" >> '"+dir+"/asked'\n"+how+"\n")
	cmd := exec.Command("bash", "-c", "S=$PWD/.state; . local/cluster.sh; restart_server")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	raw, _ := os.ReadFile(dir + "/asked")
	return string(raw), string(out), err
}

// Catches: a delete of the pod of the server that waits without a limit, which stands a start of the cluster still for
// ever; one that no longer waits for the pod to go, so that the rollout after it sees the old one as ready; and one
// that fails and is passed over.
func TestRestartingTheServerEndsAndSaysWhere(t *testing.T) {
	asked, said, err := restartServer(t, "exit 0")
	if err != nil {
		t.Fatalf("%v: %s\n%s", err, said, asked)
	}
	deleted := ""
	for _, line := range strings.Split(strings.TrimSpace(asked), "\n") {
		if strings.Contains(line, "delete pod server-0") {
			deleted = line
		}
	}
	if deleted == "" {
		t.Fatalf("the server is never replaced:\n%s", asked)
	}
	if !strings.Contains(deleted, "--timeout=60s") {
		t.Errorf("the delete waits without a limit: %s", deleted)
	}
	if strings.Contains(deleted, "--wait=false") {
		t.Errorf("nothing waits for the pod to go, so the rollout after it can take the old one for ready: %s", deleted)
	}
	if !strings.Contains(asked, "rollout status statefulset/server") {
		t.Errorf("the new server is never waited for:\n%s", asked)
	}
	// A pod of a StatefulSet can stay for a volume that won't let go, or for a node that is gone.
	asked, said, err = restartServer(t, "case \"$*\" in *'delete pod server-0'*) echo 'error: timed out' >&2; exit 1;; esac")
	if err == nil {
		t.Errorf("a delete that failed is passed over:\n%s\n%s", asked, said)
	}
	for _, want := range []string{"the pod server-0 didn't go within 60 seconds", "describe pod server-0", "timed out"} {
		if !strings.Contains(said, want) {
			t.Errorf("%q is not said:\n%s", want, said)
		}
	}
	if strings.Contains(asked, "rollout status") {
		t.Errorf("goes on to the rollout of a pod that never went:\n%s", asked)
	}
}

// Catches: end-to-end jobs without the stand-in that they sign in through, and a job that no longer shows that a run
// without it brings none and opens nothing.
func TestOnlyTheEndToEndJobsAskForTheStandIn(t *testing.T) {
	var w struct {
		Jobs map[string]struct {
			Env   map[string]any
			Steps []struct{ Run string }
		}
	}
	if err := yaml.Unmarshal([]byte(content(t, "../.github/workflows/test.yaml")), &w); err != nil {
		t.Fatal(err)
	}
	for name, job := range w.Jobs {
		if got := fmt.Sprint(job.Env["PLOCEUS_STAND_IN"]); (got == "1") != (name == "e2e") {
			t.Errorf("%s: PLOCEUS_STAND_IN %v", name, got)
		}
	}
	var step string
	for _, s := range w.Jobs["speed"].Steps {
		if strings.Contains(s.Run, "ploceus-login") {
			step = s.Run
		}
	}
	for name, c := range map[string]struct {
		kubectl string
		passes  bool
	}{
		"neither":              {"", true},
		"a stand-in":           {"case \"$*\" in *'get namespace'*) echo namespace/ploceus-login;; esac", false},
		"an open address":      {"case \"$*\" in *'get ingress'*) echo ingress/server;; esac", false},
		"a cluster that fails": {"exit 1", false},
	} {
		dir := t.TempDir()
		write(t, dir+"/bin/kubectl", "#!/bin/sh\n"+c.kubectl+"\n")
		cmd := exec.Command("bash", "-eo", "pipefail", "-c", step)
		cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); step == "" || (err == nil) != c.passes {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}
}

// stubbed runs a copy of test/e2e.sh in which every group only says that it ran and passes its checks, after what
// extra has for it. edit changes the script before that. It returns the output and the groups that started and ended.
func stubbed(t *testing.T, edit func(string) string, extra map[string]string, args ...string) (string, []string, error) {
	var stubs strings.Builder
	for _, r := range rows(t) {
		name, pause := r.group, "0.05"
		if name == "jobs" || name == "exec" {
			name += "_"
		}
		switch r.how {
		case "first":
			pause = "0.3"
		case "beside":
			pause = "2" // longer than all that take turns, so that only a wait puts the ones alone after them
		}
		n := r.checks
		if extra[r.group] == "one check short" {
			n--
		}
		body := extra[r.group]
		if body == "" || body == "one check short" {
			body = ":"
		}
		fmt.Fprintf(&stubs, "%s() { G=%s; echo start %s >> \"$LOG\"; sleep %s; %s; for _ in $(seq %d); do ok x; done; echo end %s >> \"$LOG\"; }\n",
			name, r.group, r.group, pause, body, n, r.group)
	}
	script := content(t, "e2e.sh")
	if edit != nil {
		script = edit(script)
	}
	before, after, ok := strings.Cut(script, "\nleft() {")
	if !ok {
		t.Fatal("no place for the stubs")
	}
	dir := t.TempDir()
	write(t, dir+"/test/e2e.sh", before+"\n"+stubs.String()+"left() {"+after)
	clusterWith(t, dir, atStandIn, "stand-in-0a") // and no namespace
	cmd := exec.Command("bash", append([]string{dir + "/test/e2e.sh"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"), "LOG="+dir+"/log")
	out, err := cmd.CombinedOutput()
	log, _ := os.ReadFile(dir + "/log")
	return string(out), strings.Split(strings.TrimSpace(string(log)), "\n"), err
}

// Catches: a group that no run or no part has any more, and one that starts beside what it restarts or changes.
func TestEveryGroupRunsAtItsTime(t *testing.T) {
	out, log, err := stubbed(t, nil, nil)
	total := 2 // cleanup
	for _, r := range rows(t) {
		total += r.checks
	}
	if err != nil || !strings.Contains(out, fmt.Sprintf("\n%d passed, 0 failed", total)) {
		t.Fatalf("%v\n%s", err, out)
	}
	at := func(event string) int {
		i := slices.Index(log, event)
		if i < 0 {
			t.Fatalf("no %q in %v", event, log)
		}
		return i
	}
	for _, r := range rows(t) {
		for _, other := range rows(t) {
			switch {
			case r.how == "turn" && other.how == "first" && at("start "+r.group) < at("end "+other.group):
				t.Errorf("%s started before %s ended", r.group, other.group)
			case r.how == "turn" && other.how == "turn" || r.how == "alone" && other.how == "alone":
				if r != other && at("start "+r.group) < at("end "+other.group) && at("start "+other.group) < at("end "+r.group) {
					t.Errorf("%s ran beside %s", r.group, other.group)
				}
			case r.how == "alone" && at("start "+r.group) < at("end "+other.group):
				t.Errorf("%s started before %s ended", r.group, other.group)
			}
		}
	}
}

// Catches: a part that runs groups of another, or misses one of its own.
func TestAPartRunsItsGroupsAndNoOther(t *testing.T) {
	for _, part := range parts(t) {
		out, log, err := stubbed(t, nil, nil, part)
		var want, got []string
		total := 2
		for _, r := range rows(t) {
			if r.part == part {
				want = append(want, "start "+r.group)
				total += r.checks
			}
		}
		for _, line := range log {
			if strings.HasPrefix(line, "start ") {
				got = append(got, line)
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, want) || !strings.Contains(out, fmt.Sprintf("\n%d passed, 0 failed", total)) {
			t.Errorf("%s ran %v: %v\n%s", part, got, err, out)
		}
	}
}

// Catches: a misspelled part that runs nothing, or everything, and passes.
func TestAnUnknownPartStopsTheRun(t *testing.T) {
	for _, args := range [][]string{{"peple"}, {""}, {"all"}, {"apps", "people"}} {
		out, log, err := stubbed(t, nil, nil, args...)
		if err == nil || !strings.Contains(out, "unknown part") || !slices.Equal(log, []string{""}) {
			t.Errorf("%q: %v, ran %v\n%s", args, err, log, out)
		}
	}
}

// Catches: a group that stops halfway, which prints no FAIL.
func TestAGroupWithFewerChecksFailsTheRun(t *testing.T) {
	out, _, err := stubbed(t, nil, map[string]string{"chart": "one check short"}, "server")
	want := ""
	for _, r := range rows(t) {
		if r.group == "chart" {
			want = fmt.Sprintf("FAIL [chart] ran %d checks, expected %d", r.checks-1, r.checks)
		}
	}
	if err == nil || !strings.Contains(out, want) {
		t.Errorf("%v\n%s", err, out)
	}
}

// Catches: a group that only passes after another, which its part doesn't have or runs later.
func TestEveryGroupHasAShellOfItsOwn(t *testing.T) {
	out, _, err := stubbed(t, nil, map[string]string{
		"people": "export LEFT=behind",
		"teams":  `[ -z "${LEFT-}" ] || echo "FAIL [teams] sees what people left"`,
	}, "people")
	if err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// Catches: a new group that is in no part and so never runs on GitHub, or one that runs twice.
func TestATableWithoutOrTwiceAGroupStopsTheRun(t *testing.T) {
	line := regexp.MustCompile(`(?m)^\w+ +pins +\d+ +beside\n`)
	for want, edit := range map[string]func(string) string{
		"group pins is in no part":           func(s string) string { return line.ReplaceAllString(s, "") },
		"group pins is in the table twice\n": func(s string) string { return line.ReplaceAllString(s, "$0$0") },
	} {
		out, log, err := stubbed(t, edit, nil)
		if err == nil || !strings.Contains(out, want) || !slices.Equal(log, []string{""}) {
			t.Errorf("want %q: %v, ran %v\n%s", want, err, log, out)
		}
	}
}

// Catches: a function inside a group that runs in place of a group with its name.
func TestNoFunctionHasTheNameOfAGroup(t *testing.T) {
	defined := map[string]int{}
	for _, m := range regexp.MustCompile(`(?m)(?:^|;) *(\w+) *\(\) *[({]`).FindAllStringSubmatch(content(t, "e2e.sh"), -1) {
		defined[m[1]]++
	}
	for _, r := range rows(t) {
		name := r.group
		if name == "jobs" || name == "exec" {
			name += "_"
		}
		if defined[name] != 1 {
			t.Errorf("%d functions are called %s", defined[name], name)
		}
	}
}

// lineIn runs one group of its own part with <body> for what it does besides its checks, and gives what it said. The
// body waits for a log of its own with line_in, and says what that gave and how long it took.
func lineIn(t *testing.T, body string) string {
	t.Helper()
	out, _, err := stubbed(t, nil, map[string]string{"leaving": body}, "rights")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return out
}

// waited takes the seconds a body said line_in took, along with the status 1 it gave back.
func waited(t *testing.T, out, word string) int {
	t.Helper()
	m := regexp.MustCompile(word + ` 1 after (\d+)s`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no %s 1 after <n>s in:\n%s", word, out)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Catches: a line_in that stops the moment the command it waits for has ended, and so misses the line that command
// wrote last: the check that follows has nothing to explain itself with.
func TestALineInSeesWhatCameWithTheEnd(t *testing.T) {
	// The command is gone before the looking starts; its log gets the words a moment later.
	out := lineIn(t, `t0=$SECONDS; sleep 0.2 & p=$!; wait $p; { sleep 0.5; echo 'the words' >> "$T/seen-$R.log"; } & `+
		`LINE_IN_SECONDS=30 line_in "$T/seen-$R.log" 'the words' $p; echo "saw $? after $((SECONDS-t0))s"`)
	if !strings.Contains(out, "saw 0 after") {
		t.Errorf("the line that came after the command ended is missed:\n%s", out)
	}
}

// Catches: a line_in that goes on for its whole time, although the command it waits for has long ended.
func TestALineInStopsWithTheCommandItWaitsFor(t *testing.T) {
	out := lineIn(t, `t0=$SECONDS; sleep 0.2 & p=$!; wait $p; `+
		`LINE_IN_SECONDS=30 line_in "$T/gone-$R.log" 'never there' $p; echo "gone $? after $((SECONDS-t0))s"`)
	if n := waited(t, out, "gone"); n > 8 {
		t.Errorf("waited %d of 30 seconds for a command that ended at once:\n%s", n, out)
	}
}

// Catches: a line_in that says nothing when it never got its words, or takes them for there when they are not; one that
// prints the whole log, where the end is what the check that follows needs; and lines that the end of the run cuts off.
func TestALineInWithoutItsWordsSaysSo(t *testing.T) {
	// The end of the run shows what it explains only when a check failed.
	out, _, err := stubbed(t, nil, map[string]string{"leaving": `{ echo one-short-line; echo two-short-lines; } > "$T/short-$R.log"; ` +
		`LINE_IN_SECONDS=1 line_in "$T/short-$R.log" 'not there'; echo "said $?"; ` +
		`LINE_IN_SECONDS=1 line_in "$T/short-$R.log" 'two-short-lines'; echo "found $?"; ` +
		`{ echo first-line-here; for _ in $(seq 38); do echo filler; done; printf last-line-here; } > "$T/long-$R.log"; ` +
		`LINE_IN_SECONDS=1 line_in "$T/long-$R.log" 'not there'; echo "long $?"; bad looked >&2`}, "rights")
	if err == nil {
		t.Fatalf("a failed check passed:\n%s", out)
	}
	if !strings.Contains(out, "said 1") || strings.Contains(out, "said 0") {
		t.Errorf("words that are not there: %s", out)
	}
	if !strings.Contains(out, "found 0") {
		t.Errorf("words that are there: %s", out)
	}
	if !regexp.MustCompile(`short-\d+\.log has no line`).MatchString(out) || !strings.Contains(out, "  | two-short-lines\n") {
		t.Errorf("the log is not named with its lines:\n%s", out)
	}
	if !strings.Contains(out, "  | last-line-here\n") || strings.Contains(out, "first-line-here") {
		t.Errorf("not the end of the long log, down to its last line:\n%s", out)
	}
}

const unproven = "${{ !cancelled() && needs.proven.outputs.run == '' }}"

func testWorkflow(t *testing.T) workflow {
	var w workflow
	if err := yaml.Unmarshal([]byte(content(t, "../.github/workflows/test.yaml")), &w); err != nil {
		t.Fatal(err)
	}
	return w
}

// Catches: a part or a version of Kubernetes that GitHub never runs.
func TestGitHubRunsEveryPartOnEveryVersion(t *testing.T) {
	var w struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct {
					Kubernetes, Part []string
					Include          []struct{ Kubernetes string }
				}
			}
		}
	}
	if err := yaml.Unmarshal([]byte(content(t, "../.github/workflows/test.yaml")), &w); err != nil {
		t.Fatal(err)
	}
	m := w.Jobs["e2e"].Strategy.Matrix
	got, want := slices.Sorted(slices.Values(m.Part)), slices.Sorted(slices.Values(parts(t)))
	if !slices.Equal(got, want) {
		t.Errorf("the workflow runs %v, test/e2e.sh has %v", got, want)
	}
	var included []string
	for _, row := range m.Include {
		included = append(included, row.Kubernetes)
	}
	if !slices.Equal(m.Kubernetes, included) {
		t.Errorf("versions %v, with an image for %v", m.Kubernetes, included)
	}
	// Without its part, every job runs everything.
	if !slices.ContainsFunc(testWorkflow(t).Jobs["e2e"].Steps, func(s step) bool { return s.Run == `./test/e2e.sh "${{ matrix.part }}"` }) {
		t.Error("e2e doesn't run the part of its job")
	}
}

// Catches: a cluster job that runs again on a proven commit, a check without a cluster that is passed over, and a
// failed or cancelled question that passes something over.
func TestOnlyClusterJobsArePassedOverAndOnlyWhenProven(t *testing.T) {
	w := testWorkflow(t)
	cluster := regexp.MustCompile(`local/up\.sh|test/upgrade\.sh`)
	for name, j := range w.Jobs {
		var runs bool
		for _, s := range j.Steps {
			runs = runs || cluster.MatchString(s.Run)
		}
		if runs && (j.Needs != "proven" || j.If != unproven) || !runs && j.If != "" {
			t.Errorf("%s: needs %v, if %q", name, j.Needs, j.If)
		}
	}
	for _, s := range w.Jobs["proven"].Steps {
		if strings.Contains(s.Run, "test/proven.sh") && s.If != "github.event_name == 'push'" {
			t.Errorf("asked if %q: the weekly run has to run everything", s.If)
		}
	}
}

// Catches: an answer that never reaches the cluster jobs, and a run of main that names no run or leaves no badge.
func TestAProvenRunIsNamedAndGivesTheBadge(t *testing.T) {
	var w struct {
		Jobs map[string]struct {
			Outputs map[string]string
			Steps   []struct {
				ID, If, Run string
				With        map[string]any
			}
		}
	}
	if err := yaml.Unmarshal([]byte(content(t, "../.github/workflows/test.yaml")), &w); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir+"/test/proven.sh", "#!/bin/sh\nmkdir -p \"$1\"; echo run=7\n")
	var badge bool
	for _, s := range w.Jobs["proven"].Steps {
		if s.Run != "" {
			cmd := exec.Command("bash", "-eo", "pipefail", "-c", s.Run)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "RUNNER_TEMP="+dir, "GITHUB_OUTPUT="+dir+"/"+s.ID+"output", "GITHUB_STEP_SUMMARY="+dir+"/summary",
				"GITHUB_SERVER_URL=https://host", "GITHUB_REPOSITORY=o/r", "GITHUB_SHA=c0ffee", "RUN=7")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
		badge = badge || s.With["name"] == "coverage" && s.With["path"] == "${{ runner.temp }}/badge/coverage.json"
	}
	given, _ := os.ReadFile(dir + "/askoutput")
	if string(given) != "run=7\n" || w.Jobs["proven"].Outputs["run"] != "${{ steps.ask.outputs.run }}" {
		t.Errorf("the job gives %v from %q", w.Jobs["proven"].Outputs, given)
	}
	if summary, _ := os.ReadFile(dir + "/summary"); !strings.Contains(string(summary), "https://host/o/r/actions/runs/7") {
		t.Errorf("the summary says %q", summary)
	}
	if !badge {
		t.Error("no badge of the proving run is uploaded")
	}
}

// Catches: a right that more than the asking job has.
func TestOnlyTheAskingJobMayReadRuns(t *testing.T) {
	w := testWorkflow(t)
	if m, ok := w.Permissions.(map[string]any); !ok || !maps.Equal(m, map[string]any{"contents": "read"}) {
		t.Errorf("the workflow may %v", w.Permissions)
	}
	for name, j := range w.Jobs {
		m, _ := j.Permissions.(map[string]any)
		if name == "proven" && !maps.Equal(m, map[string]any{"contents": "read", "actions": "read"}) || name != "proven" && j.Permissions != nil {
			t.Errorf("%s may %v", name, j.Permissions)
		}
	}
}

// Catches: the badge of a pull request on the page, as pages.yaml takes the newest "coverage" of any run; a badge that
// main looks for under another name than pull requests give it; and a run into another branch that proves a commit.
func TestOnlyMainMakesTheBadge(t *testing.T) {
	w := testWorkflow(t)
	var given []string
	for name, j := range w.Jobs {
		for _, s := range j.Steps {
			if !strings.HasPrefix(s.Uses, "actions/upload-artifact@") {
				continue
			}
			if s.With["name"] == "coverage" && s.If != "github.ref == 'refs/heads/main'" && !(name == "proven" && s.If == "steps.ask.outputs.run != ''") {
				t.Errorf("%s uploads coverage if %q", name, s.If)
			}
			if s.If == "github.base_ref == 'main'" {
				given = append(given, fmt.Sprint(s.With["name"]))
			}
		}
	}
	if len(given) != 1 || !strings.Contains(content(t, "proven.sh"), "-n "+given[0]+" ") {
		t.Errorf("a pull request into main gives %v", given)
	}
}

// Catches: a failed run that keeps no log of what the commands under test printed; the log of a sign-in in the artifact,
// which holds the code its session comes from; an input that the action doesn't have, so that it does nothing; and an
// exclusion that names no log any more.
func TestAFailedRunKeepsTheLogsAndNoSignIn(t *testing.T) {
	inputs := []string{"name", "path", "if-no-files-found", "retention-days", "compression-level", "overwrite", "include-hidden-files", "archive"}
	var paths []string
	for name, j := range testWorkflow(t).Jobs {
		for _, s := range j.Steps {
			if !strings.HasPrefix(s.Uses, "actions/upload-artifact@") {
				continue
			}
			for given := range s.With {
				if !slices.Contains(inputs, given) {
					t.Errorf("%s: upload-artifact has no input %q", name, given)
				}
			}
			if name == "e2e" && s.If == "failure()" {
				paths = strings.Fields(fmt.Sprint(s.With["path"]))
			}
		}
	}
	for _, want := range []string{".state/test/*.out", ".state/test/*.log", ".state/stuck.txt", ".state/stuck-up.txt"} {
		if !slices.Contains(paths, want) {
			t.Errorf("a failed run keeps %v, wants %s", paths, want)
		}
	}
	// A "!" line takes away only what a line before it brought.
	all := slices.Index(paths, ".state/test/*.log")
	for _, name := range []string{"login", "own-login"} {
		if slices.Index(paths, "!.state/test/"+name+"-*.log") <= all {
			t.Errorf("the log of a sign-in, %s-*, reaches the artifact", name)
		}
	}
	logs := map[string]bool{} // the logs that e2e.sh writes directly in $T, by their name before the run number
	for _, m := range regexp.MustCompile(`\$T/([a-z-]+)-\$R\.log`).FindAllStringSubmatch(content(t, "e2e.sh"), -1) {
		logs[m[1]] = true
	}
	for _, p := range paths {
		if left, ok := strings.CutPrefix(p, "!"); ok && !logs[strings.TrimSuffix(strings.TrimPrefix(left, ".state/test/"), "-*.log")] {
			t.Errorf("%s is left out, but no run writes such a log", left)
		}
	}
}

// Catches: a step of the end-to-end job that can run past its job, which keeps no output at all, so that none of what
// the steps with if: failure() wrote reaches anybody; and a start of the cluster without a limit of its own.
func TestTheLongStepsOfTheEndToEndJobEndBeforeIt(t *testing.T) {
	var w struct {
		Jobs map[string]struct {
			TimeoutMinutes int `json:"timeout-minutes"`
			Steps          []struct {
				Run            string
				TimeoutMinutes int `json:"timeout-minutes"`
			}
		}
	}
	if err := yaml.Unmarshal([]byte(content(t, "../.github/workflows/test.yaml")), &w); err != nil {
		t.Fatal(err)
	}
	e2e := w.Jobs["e2e"]
	if e2e.TimeoutMinutes < 1 {
		t.Fatal("the end-to-end job has no limit")
	}
	var limited int
	for _, s := range e2e.Steps {
		if !regexp.MustCompile(`\./(local/up|test/e2e)\.sh`).MatchString(s.Run) {
			continue
		}
		limited++
		if s.TimeoutMinutes < 1 || s.TimeoutMinutes >= e2e.TimeoutMinutes {
			t.Errorf("the step that starts %q has %v, the job %v", strings.SplitN(s.Run, "\n", 2)[0], s.TimeoutMinutes, e2e.TimeoutMinutes)
		}
	}
	if limited != 2 {
		t.Errorf("%d steps of the job start a script of the checkout", limited)
	}
}

// Catches: a step of up.sh that ends with something else than the code of up.sh, and one that leaves no report of what
// still runs when the start of the cluster stands still.
func TestTheStepThatStartsTheClusterEndsWithUp(t *testing.T) {
	var body string
	for _, s := range testWorkflow(t).Jobs["e2e"].Steps {
		if strings.Contains(s.Run, "./local/up.sh") {
			body = s.Run
		}
	}
	if body == "" {
		t.Fatal("the end-to-end job starts the cluster in no step")
	}
	for _, code := range []int{0, 3} {
		// The fakes end the wait of up.sh itself: what the step leaves must not depend on how fast the machine is.
		dir := t.TempDir()
		write(t, dir+"/local/up.sh", "#!/bin/sh\necho starting the cluster\nfor _ in $(seq 100); do [ -e \"$D/report\" ] && break; /bin/sleep 0.05; done\nexit "+fmt.Sprint(code)+"\n")
		write(t, dir+"/bin/sleep", "#!/bin/sh\necho \"sleep $*\"\n")
		write(t, dir+"/bin/ps", "#!/bin/sh\necho \"ps $*\"\n")
		write(t, dir+"/bin/docker", "#!/bin/sh\necho \"docker $*\"\ncase \"$*\" in\n'ps -q') echo one;;\n'logs --tail 40 one') : > \"$D/report\";;\nesac\n")
		cmd := exec.Command("bash", "-eo", "pipefail", "-c", body)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"), "D="+dir)
		out, err := cmd.CombinedOutput()
		got := 0
		var ended *exec.ExitError
		if errors.As(err, &ended) {
			got = ended.ExitCode()
		} else if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if got != code {
			t.Errorf("up.sh ended with %d, the step with %d: %s", code, got, out)
		}
		if report := content(t, dir+"/.state/stuck-up.txt"); !strings.Contains(report, "ps -eo") ||
			!strings.Contains(report, "docker ps -a") || !strings.Contains(report, "== one") {
			t.Errorf("the report of what stands still:\n%s", report)
		}
	}
}

// Catches: a part whose coverage isn't added up.
func TestTheCoverageJobTakesEveryPart(t *testing.T) {
	w := testWorkflow(t)
	var step string
	for _, s := range w.Jobs["coverage"].Steps {
		if strings.Contains(s.Run, "test/coverage.sh") {
			step = s.Run
		}
	}
	dir := t.TempDir()
	write(t, dir+"/test/e2e.sh", content(t, "e2e.sh"))
	write(t, dir+"/test/coverage.sh", "#!/bin/sh\necho \"$@\"\n")
	cmd := exec.Command("bash", "-eo", "pipefail", "-c", step)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	for _, part := range parts(t) {
		if err != nil || !slices.Contains(strings.Fields(string(out)), ".state/cover/cover-e2e-"+part) {
			t.Errorf("%s is missing: %v: %s", part, err, out)
		}
	}
	var uploaded bool
	for _, s := range w.Jobs["e2e"].Steps {
		uploaded = uploaded || s.With["name"] == "cover-e2e-${{ matrix.part }}"
	}
	if !uploaded {
		t.Error("e2e uploads nothing under the name of its part")
	}
}

// Catches: coverage of one part only, and a percentage that silently drops when a part delivers nothing.
func TestCoverageAddsUpEveryPart(t *testing.T) {
	script, err := filepath.Abs("coverage.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir+"/go.mod", "module m\n\ngo 1.22\n")
	write(t, dir+"/main.go", `package main

import "os"

func main() {
	if os.Args[1] == "a" {
		println(1)
		println(2)
		println(3)
	} else {
		println(4)
		println(5)
		println(6)
	}
}
`)
	write(t, dir+"/unit.cover", "mode: set\n")
	run := func(env string, command ...string) (string, error) {
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOFLAGS=", "GOWORK=off", env)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("", "go", "build", "-cover", "-o", "m", "."); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, way := range []string{"a", "b"} {
		if err := os.Mkdir(dir+"/"+way, 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := run("GOCOVERDIR="+dir+"/"+way, dir+"/m", way); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if out, err := run("", script, "unit.cover", "badge.json", "a", "b"); err != nil || !strings.Contains(out, `"100%"`) {
		t.Errorf("both: %v: %s", err, out)
	}
	if err := os.Mkdir(dir+"/empty", 0o700); err != nil {
		t.Fatal(err)
	}
	for _, missing := range []string{"gone", "empty"} {
		out, err := run("", script, "unit.cover", "badge.json", "a", "b", missing)
		if err == nil || !strings.Contains(out, "no coverage data in "+missing) {
			t.Errorf("%s: %v: %s", missing, err, out)
		}
	}
}

// Catches: a commit of main that nothing proved and that is not checked in a cluster.
func TestOnlyASuccessfulRunOfThisCommitAndRepositoryProvesIt(t *testing.T) {
	script, err := filepath.Abs("proven.sh")
	if err != nil {
		t.Fatal(err)
	}
	answer := func(sha, event, conclusion, repository string) string {
		return fmt.Sprintf(`{"workflow_runs":[{"id":7,"head_sha":%q,"event":%q,"conclusion":%q,"head_repository":{"full_name":%q}}]}`,
			sha, event, conclusion, repository)
	}
	proof := answer("c0ffee", "pull_request", "success", "o/r")
	for name, c := range map[string]struct {
		answer, api, download, want string
	}{
		"proven":             {proof, "0", "0", "run=7\n"},
		"another commit":     {answer("decaf", "pull_request", "success", "o/r"), "0", "0", "run=\n"},
		"a cancelled one":    {answer("c0ffee", "pull_request", "cancelled", "o/r"), "0", "0", "run=\n"},
		"one of a fork":      {answer("c0ffee", "pull_request", "success", "fork/r"), "0", "0", "run=\n"},
		"not a pull request": {answer("c0ffee", "schedule", "success", "o/r"), "0", "0", "run=\n"},
		"no run":             {`{"workflow_runs":[]}`, "0", "0", "run=\n"},
		"no answer":          {proof, "1", "0", "run=\n"},
		"an error page":      {"<html>", "0", "0", "run=\n"},
		"the badge is gone":  {proof, "0", "1", "run=\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir+"/answer", c.answer)
			write(t, dir+"/bin/gh", `#!/bin/sh
[ "$1" = api ] && { cat "`+dir+`/answer"; exit `+c.api+`; }
[ `+c.download+` = 0 ] || exit 1
while [ "$1" != -D ]; do shift; done
mkdir -p "$2" && echo badge > "$2/coverage.json"
`)
			cmd := exec.Command(script, dir+"/badge")
			cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"), "GITHUB_SHA=c0ffee", "GITHUB_REPOSITORY=o/r")
			out, err := cmd.Output()
			if err != nil || string(out) != c.want {
				t.Errorf("%v: %q, want %q", err, out, c.want)
			}
		})
	}
}
