package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/vbrhino/ploceus/internal/explain"
	"github.com/vbrhino/ploceus/internal/mcp"
)

// awkward is what a container writes: text that would act on a terminal, or end its own field in JSON.
const awkward = "FATAL: could not open file \"orders\" <b> & \x1b[2J\r gone"

// clean is what reaches a terminal of that line: the escape is gone, and the carriage return is a space.
const clean = `FATAL: could not open file "orders" <b> & [2J  gone`

// healthy is one workload that has nothing wrong with it.
const healthy = `{"kind":"Deployment","metadata":{"name":"web","uid":"web"},"spec":{"replicas":1},"status":{"readyReplicas":1}},`

// crashing is a Deployment of this name with a pod whose container stopped.
func crashing(name string) string {
	return fmt.Sprintf(`{"kind":"Deployment","metadata":{"name":"%[1]s","uid":"%[1]s"},"spec":{"replicas":1},"status":{}},`+
		`{"kind":"Pod","metadata":{"name":"%[1]s-a-1","ownerReferences":[{"uid":"%[1]s"}]},"status":{"containerStatuses":[{"name":"c","state":{"terminated":{"exitCode":1}}}]}},`, name)
}

// explainCluster puts a kubectl on the PATH that answers for the environment "alpha" with these objects, this log and
// these records of deploys, and gives back what it was asked. An empty objects or records is the broken environment.
func explainCluster(t *testing.T, objects, logs, records string) (asked func() string) {
	t.Helper()
	dir := t.TempDir()
	deployment := func(name, annotations string) string {
		return `{"kind":"Deployment","metadata":{"name":"` + name + `","uid":"` + name + `","annotations":{` + annotations + `}},"spec":{"replicas":1},"status":{}},`
	}
	pod := func(name, status string) string {
		return `{"kind":"Pod","metadata":{"name":"` + name + `-a-1","uid":"` + name + `-pod","labels":{"pod-template-hash":"a"},"ownerReferences":[{"kind":"ReplicaSet","name":"` + name + `-a"}]},"status":` + status + `},`
	}
	crashed := `{"containerStatuses":[{"name":"c","restartCount":2,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"exitCode":3}}}]}`
	asleep := `"ploceus.dev/replicas":"1"`
	queued := asleep + `,"ploceus.dev/wake-requested":"x","ploceus.dev/wake-message":"no room yet"`
	infra := `"meta.helm.sh/release-name":"infra"`
	if objects == "" {
		objects = deployment("db", infra) + pod("db", crashed) +
			deployment("shop", "") + pod("shop", crashed) +
			deployment("waits", "") + pod("waits", `{"containerStatuses":[{"name":"c","state":{"running":{}}}]}`) +
			deployment("rest", asleep) + deployment("queue", queued)
	}
	if records == "" {
		records = `{"items":[
 {"kind":"ConfigMap","metadata":{"name":"ploceus-repos"},"data":{"shop":"{\"resources\":[\"deployment.apps/shop\"]}","naps":"{\"resources\":[\"deployment.apps/rest\"]}"}},
 {"kind":"ConfigMap","metadata":{"name":"ploceus-deploys"},"data":{
  "shop":"{\"ended\":\"x\",\"applied\":true,\"reason\":\"shop is not running\"}",
  "naps":"{\"ended\":\"x\",\"applied\":true,\"reason\":\"rest did not come\"}",
  "lacking":"{\"ended\":\"x\",\"infra\":true,\"reason\":\"no component radis\"}",
  "never":"{\"started\":\"2001-01-01T00:00:00Z\"}"}}]}`
	}
	files := map[string]string{
		"all":     `{"items":[` + strings.TrimSuffix(objects, ",") + `]}`,
		"logs":    logs,
		"events":  `{"items":[{"type":"Warning","reason":"Unhealthy","message":"probe failed","involvedObject":{"uid":"waits-pod"},"eventTime":"2026-01-01T00:00:00Z"}]}`,
		"cm":      `{"data":{}}`,
		"records": records,
		"kubectl": `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *ploceus-clock*) printf 2001-01-01T00:00:00Z;;
  *"get -o json configmaps ploceus-"*) cat records;;
  *" configmaps/ploceus-"*) cat records;;
  *"get -o json deployments,statefulsets,jobs"*) cat all;;
  *"get -o json configmap ploceus-repos"*) cat repos 2>/dev/null || cat cm;;
  *"get -o json configmap "*) cat cm;;
  *"get -o json events"*) cat events;;
  *" logs "*) cat logs;;
  *) :;;
esac`,
		"alpha.yaml": "",
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("HOME", dir) // no sign-ins of whoever runs the test
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
}

// Catches: a problem of one kind shown for another, the order of the chain lost, a log left out, advice that names no
// command, and "nothing is wrong" said although something is.
func TestExplainSaysWhatIsWrongAndWhatToDo(t *testing.T) {
	explainCluster(t, "", awkward+"\n", "")
	var out strings.Builder
	if err := dispatch([]string{"explain", "-n", "alpha"}, &out); err != nil {
		t.Fatal(err, out.String())
	}
	want := `1. db: crash
   db-a-1 crashed 2 times: exit code 3
   Do: Find the cause in log, or with ploceus logs, and correct it, then deploy again
   Log:
     ` + clean + `
2. lacking: missing_infra
   no component radis
   Do: Detail says why the infra isn't there. When it names a component or version, correct infra in ploceus.yaml; then deploy again
3. shop: crash
   shop-a-1 crashed 2 times: exit code 3
   Do: Find the cause in log, or with ploceus logs, and correct it, then deploy again
   Log:
     ` + clean + `
4. waits: not_ready
   Unhealthy: probe failed
   Do: Detail says what it waits for. When that is a probe: compare it with the port and path that it listens on
5. naps: deploy_failed
   rest did not come
   Do: When detail names a fault, correct it; then deploy again
6. never: deploy_failed
   it began 2001-01-01T00:00:00Z and never ended
   Do: When detail names a fault, correct it; then deploy again
7. queue: queued
   no room yet
   Do: Wait; follow it with ploceus status
8. rest: asleep
   Do: Wake it
`
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

// Catches: an answer about one workload given as one about the whole environment.
func TestExplainOfOneWorkloadThatRunsBesideOneThatCrashes(t *testing.T) {
	explainCluster(t, healthy+crashing("a"), "", `{"items":[]}`)
	var out strings.Builder
	if err := dispatch([]string{"explain", "web", "-n", "alpha"}, &out); err != nil || out.String() != "nothing is wrong with web in alpha\n" {
		t.Errorf("of one workload: %v %q", err, out.String())
	}
	out.Reset()
	if err := dispatch([]string{"explain", "-n", "alpha"}, &out); err != nil || !strings.Contains(out.String(), "1. a: crash\n") {
		t.Errorf("of all of it: %v %q", err, out.String())
	}
}

// Catches: a log left out without a word, and the tool of MCP reading more logs than it did.
func TestExplainReadsTheLogOfEveryCrash(t *testing.T) {
	explainCluster(t, crashing("a")+crashing("b")+crashing("c")+crashing("d"), "FATAL: gone\n", `{"items":[]}`)
	var out strings.Builder
	if err := dispatch([]string{"explain", "-n", "alpha"}, &out); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "Log:\n     FATAL: gone\n"); n != 4 {
		t.Errorf("%d logs:\n%s", n, out.String())
	}
	var answer struct {
		Result struct {
			StructuredContent struct {
				Problems []struct {
					Log *struct{} // there or not
				}
			}
		}
	}
	tool(t, `{"namespace":"alpha"}`, &answer)
	read := 0
	for _, p := range answer.Result.StructuredContent.Problems {
		if p.Log != nil {
			read++
		}
	}
	if len(answer.Result.StructuredContent.Problems) != 4 || read != 3 {
		t.Errorf("the tool gives %d logs of %d problems", read, len(answer.Result.StructuredContent.Problems))
	}
}

// Catches: nothing wrong said to be wrong, and a name that isn't a workload of this environment.
func TestExplainOfAnEnvironmentThatRuns(t *testing.T) {
	explainCluster(t, healthy, "", `{"items":[]}`)
	var out strings.Builder
	if err := dispatch([]string{"explain", "-n", "alpha"}, &out); err != nil || out.String() != "nothing is wrong in alpha\n" {
		t.Errorf("%v %q", err, out.String())
	}
	out.Reset()
	if err := dispatch([]string{"explain", "web", "-n", "alpha"}, &out); err != nil || out.String() != "nothing is wrong with web in alpha\n" {
		t.Errorf("of one workload: %v %q", err, out.String())
	}
	out.Reset()
	err := dispatch([]string{"explain", "gone", "-n", "alpha"}, &out)
	if err == nil || out.String() != "" || !strings.Contains(err.Error(), `no workload "gone" here; ploceus status lists them`) {
		t.Errorf("%v %q", err, out.String())
	}
}

// Catches: the command and the tool of MCP telling other causes, or in another order: one cluster, asked both ways.
func TestTheCommandAndTheToolSayTheSameInOrder(t *testing.T) {
	explainCluster(t, "", awkward+"\n", "")
	var text strings.Builder
	if err := dispatch([]string{"explain", "-n", "alpha"}, &text); err != nil {
		t.Fatal(err)
	}
	ours := causes(t, text.String())
	theirs, more := toolCauses(t, `{"namespace":"alpha"}`)
	if more != 0 {
		t.Fatalf("the tool left %d problems out, so its order proves nothing", more)
	}
	if strings.Join(ours, " ") != strings.Join(theirs, " ") {
		t.Errorf("the command says %v, the tool %v", ours, theirs)
	}
	// The same for one workload, where the infra that it needs comes along.
	one, _ := toolCauses(t, `{"namespace":"alpha","workload":"shop"}`)
	if strings.Join(one, " ") != "crash db crash shop" {
		t.Errorf("of one workload: %v", one)
	}
}

var numbered = regexp.MustCompile(`(?m)^\d+\. ([^:]+): (\w+)$`)

// causes takes the problems of the printed answer, in its order, as "<cause> <of>".
func causes(t *testing.T, printed string) (got []string) {
	t.Helper()
	for _, m := range numbered.FindAllStringSubmatch(printed, -1) {
		got = append(got, m[2]+" "+m[1])
	}
	if len(got) == 0 {
		t.Fatalf("no problem in:\n%s", printed)
	}
	return got
}

// toolCauses asks the MCP server the same question with the same credentials, and gives its problems the same way.
func toolCauses(t *testing.T, arguments string) (got []string, more int) {
	t.Helper()
	var answer struct {
		Result struct {
			StructuredContent struct {
				Problems []struct{ Cause, Of string }
				More     int
			}
		}
	}
	tool(t, arguments, &answer)
	for _, p := range answer.Result.StructuredContent.Problems {
		got = append(got, p.Cause+" "+p.Of)
	}
	return got, answer.Result.StructuredContent.More
}

// tool calls a tool of the MCP server over stdio, as a client does, and reads its answer into into.
func tool(t *testing.T, arguments string, into any) {
	t.Helper()
	var out bytes.Buffer
	line := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"explain","arguments":%s}}`+"\n", arguments)
	if err := mcp.Serve(strings.NewReader(line), &out, true); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), into); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
}

// Catches: advice that points a person at a tool of the MCP server, or an agent at a command of the terminal.
func TestAdviceNamesWhatTheCallerHas(t *testing.T) {
	for _, r := range explain.Advice {
		got := say.Do(r.Cause)
		if strings.Contains(got, "the tool") || strings.Contains(got, "{{") {
			t.Errorf("%s: %q names a tool of the MCP server", r.Cause, got)
		}
		if strings.Contains(got, "ploceus ") != strings.Contains(r.Do, "{{") {
			t.Errorf("%s: %q names no command where it points at one", r.Cause, got)
		}
	}
}

// Catches: a line that takes over the terminal, and text beside the JSON on stdout.
func TestExplainPrintsWhatOthersWroteWithoutActingOnTheTerminal(t *testing.T) {
	explainCluster(t, "", awkward+"\n", "")
	var out strings.Builder
	if err := dispatch([]string{"explain", "-n", "alpha"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, r := range out.String() {
		if unicode.IsControl(r) && r != '\n' {
			t.Errorf("%q is printed as it is", r)
		}
	}
	if !strings.Contains(out.String(), clean) {
		t.Errorf("the line is not there:\n%s", out.String())
	}
}

// Catches: an escape in --json, a problem left out, another name than that of the tool, and no empty list.
func TestExplainJSON(t *testing.T) {
	explainCluster(t, "", awkward+"\n", "")
	var out strings.Builder
	if err := dispatch([]string{"explain", "-n", "alpha", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Problems []struct {
			Cause, Of, Do, Detail, Log string
		}
	}
	raw := out.String()
	if err := json.Unmarshal([]byte(raw), &answer); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	if len(answer.Problems) != 8 || answer.Problems[0].Cause != "crash" || answer.Problems[0].Of != "db" {
		t.Fatalf("%d problems: %s", len(answer.Problems), raw)
	}
	if answer.Problems[0].Log != clean {
		t.Errorf("log %q", answer.Problems[0].Log)
	}
	if !strings.HasPrefix(raw, `{"problems":[{"cause":"crash","of":"db","do":"Find the cause in log, or with ploceus logs`) {
		t.Errorf("not the names of the tool, or not one document: %s", raw)
	}
	if strings.Contains(raw, `\u003c`) || strings.Contains(raw, `\u0026`) {
		t.Errorf("the text of others escaped as html, not as it is: %s", raw)
	}
	if strings.Count(raw, "\n") != 1 {
		t.Errorf("more than the one document on stdout: %q", raw)
	}
}

// Catches: a problem left out for size, which only the tool of MCP does, and an empty list that isn't a list.
func TestExplainJSONKeepsEveryProblem(t *testing.T) {
	var objects, log strings.Builder
	for i := range 60 {
		name := fmt.Sprintf("w%02d", i)
		objects.WriteString(crashing(name))
		fmt.Fprintf(&log, "Error %d: the container stopped %s\n", i, strings.Repeat("x", 180)) // long enough that the tool has to cut
	}
	explainCluster(t, objects.String(), log.String(), `{"items":[]}`)
	var out strings.Builder
	if err := dispatch([]string{"explain", "-n", "alpha", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Problems []struct {
			Cause, Of, Log string
		}
	}
	if err := json.Unmarshal([]byte(out.String()), &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Problems) != 60 || answer.Problems[59].Of != "w59" {
		t.Errorf("%d problems", len(answer.Problems))
	}
	for _, p := range answer.Problems {
		if p.Log == "" {
			t.Errorf("no log for %s", p.Of)
		}
	}
	if _, more := toolCauses(t, `{"namespace":"alpha"}`); more == 0 {
		t.Error("the tool keeps all of them, so this cluster proves nothing about a long answer")
	}
	out.Reset()
	explainCluster(t, healthy, "", `{"items":[]}`)
	if err := dispatch([]string{"explain", "-n", "alpha", "--json"}, &out); err != nil || out.String() != "{\"problems\":[]}\n" {
		t.Errorf("nothing wrong: %v %q", err, out.String())
	}
}

// Catches: an exit code of 1 for an environment that has problems, and 0 for a look that failed.
func TestExplainEndsWhereItCouldLook(t *testing.T) {
	explainCluster(t, "", awkward+"\n", "")
	for _, c := range []struct {
		args, wrong string
	}{
		{"-n alpha", ""},
		{"-n alpha --json", ""},
		{"shop -n alpha", ""},
		{"gone -n alpha", `no workload "gone" here`},
		{"-n nowhere", `no credentials for "nowhere"`},
		{"", "namespace"},
	} {
		var out strings.Builder
		err := dispatch(append([]string{"explain"}, strings.Fields(c.args)...), &out)
		if (err == nil) != (c.wrong == "") || err != nil && !strings.Contains(err.Error(), c.wrong) {
			t.Errorf("%q: %v %q", c.args, err, out.String())
		}
	}
}

// Catches: a call that changes something, or one that wakes the environment or counts as use.
func TestExplainOnlyReads(t *testing.T) {
	asked := explainCluster(t, "", awkward+"\n", "")
	if err := dispatch([]string{"explain", "-n", "alpha"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	toolCauses(t, `{"namespace":"alpha"}`)
	for _, line := range strings.Split(strings.TrimSpace(asked()), "\n") {
		if !strings.Contains(line, "get ") && !strings.Contains(line, "logs ") && !strings.Contains(line, "config view") &&
			!strings.Contains(line, "--dry-run=server") { // the clock of the cluster, which creates nothing
			t.Errorf("not a read: %s", line)
		}
	}
}
