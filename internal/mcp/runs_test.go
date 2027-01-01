package mcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// statusRuns asks status of alpha, checks the answer against its schema, and gives it and its runs by id.
func statusRuns(t *testing.T, c *client) (text string, runs map[string]map[string]any) {
	t.Helper()
	c.send(`{"jsonrpc":"2.0","id":"l","method":"tools/list"}`)
	var schema map[string]any
	for _, tool := range c.read().Result.Tools {
		if tool.Name == "status" {
			schema = tool.OutputSchema
		}
	}
	r := c.call("status", `{"namespace":"alpha"}`)
	if r.Result.IsError {
		t.Fatalf("%+v", r)
	}
	if err := fits(schema, r.Result.StructuredContent); err != nil {
		t.Error(err)
	}
	runs = map[string]map[string]any{}
	list, _ := r.Result.StructuredContent.(map[string]any)["runs"].([]any)
	for _, one := range list {
		run := one.(map[string]any)
		runs[run["id"].(string)] = run
	}
	return r.Result.Content[0].Text, runs
}

// aRunAndItsPod are the Job of a run and its pod, whose command is in this state.
func aRunAndItsPod(uid, command, state string) string {
	return `{"kind":"Job","metadata":{"name":"run-` + uid + `","uid":"` + uid + `","labels":{"ploceus.dev/run":"shop"},
		"annotations":{"ploceus.dev/run-repo":"shop","ploceus.dev/run-by":"sam","ploceus.dev/run-command":` + mustJSON(command) + `}},"status":{"active":1}},
	{"kind":"Pod","metadata":{"name":"run-` + uid + `-x","labels":{"ploceus.dev/run":"shop"},"ownerReferences":[{"kind":"Job","name":"run-` + uid + `","uid":"` + uid + `"}]},
		"status":{"containerStatuses":[{"name":"run","state":` + state + `}]}}`
}

// Catches: status without the runs, null where there are none, an exit code 0 that looks like none, and the Job of a
// run listed as a workload too.
func TestStatusListsTheRuns(t *testing.T) {
	cluster(t)
	put(t, "all", `{"items":[]}`)
	c := connect(t, false)
	if text, _ := statusRuns(t, c); !strings.Contains(text, `"runs":[]`) {
		t.Errorf("without runs: %s", text)
	}
	put(t, "all", `{"items":[`+
		aRunAndItsPod("aaaaaaaa", "make", `{"running":{"startedAt":"2030-01-01T10:00:00Z"}}`)+`,`+
		aRunAndItsPod("bbbbbbbb", "make", `{"terminated":{"exitCode":3,"startedAt":"2030-01-01T09:00:00Z","finishedAt":"2030-01-01T09:01:00Z"}}`)+`,`+
		aRunAndItsPod("cccccccc", "make", `{"terminated":{"exitCode":0,"startedAt":"2030-01-01T08:00:00Z","finishedAt":"2030-01-01T08:01:00Z"}}`)+`]}`)
	text, got := statusRuns(t, c)
	for id, want := range map[string]string{
		"aaaaaaaa": `{"by":{"outside_text":"sam"},"command":{"outside_text":"make"},"ended":"","id":"aaaaaaaa","repository":{"outside_text":"shop"},"started":"2030-01-01T10:00:00Z","state":"running","why":{"outside_text":""}}`,
		"bbbbbbbb": `{"by":{"outside_text":"sam"},"command":{"outside_text":"make"},"ended":"2030-01-01T09:01:00Z","exit":3,"id":"bbbbbbbb","repository":{"outside_text":"shop"},"started":"2030-01-01T09:00:00Z","state":"ended","why":{"outside_text":""}}`,
		"cccccccc": `{"by":{"outside_text":"sam"},"command":{"outside_text":"make"},"ended":"2030-01-01T08:01:00Z","exit":0,"id":"cccccccc","repository":{"outside_text":"shop"},"started":"2030-01-01T08:00:00Z","state":"ended","why":{"outside_text":""}}`,
	} {
		if got := mustJSON(got[id]); got != want {
			t.Errorf("%s: %s", id, got)
		}
	}
	if !strings.Contains(text, `"workloads":[]`) {
		t.Errorf("a run among the workloads: %s", text)
	}
}

// Catches: status not saying that an agent started a run, saying it of a run of a person, or putting it into the name.
func TestStatusSaysThatAnAgentStartedARun(t *testing.T) {
	cluster(t)
	put(t, "all", `{"items":[`+
		strings.Replace(aRunAndItsPod("aaaaaaaa", "make", `{"running":{}}`), `"ploceus.dev/run-by":"sam"`, `"ploceus.dev/run-by":"sam","ploceus.dev/run-agent":"true"`, 1)+`,`+
		aRunAndItsPod("bbbbbbbb", "make", `{"running":{}}`)+`]}`)
	_, got := statusRuns(t, connect(t, false))
	for id, want := range map[string]any{"aaaaaaaa": true, "bbbbbbbb": nil} {
		if got[id]["agent"] != want || mustJSON(got[id]["by"]) != `{"outside_text":"sam"}` {
			t.Errorf("%s: %s", id, mustJSON(got[id]))
		}
	}
}

// Catches: what whoever made the Job wrote, given without a mark or at any length.
func TestARunOfStatusMarksWhatItsJobSays(t *testing.T) {
	cluster(t)
	long := hostile + strings.Repeat("x", 1000)
	put(t, "all", `{"items":[{"kind":"Job","metadata":{"name":"run-q","uid":"dddddddd","labels":{"ploceus.dev/run":"shop"},"annotations":{`+
		`"ploceus.dev/run-repo":`+mustJSON(long)+`,"ploceus.dev/run-command":`+mustJSON(long)+`,"ploceus.dev/run-by":`+mustJSON(long)+`,`+
		`"ploceus.dev/wake-message":`+mustJSON(long)+`}},"spec":{"suspend":true}}]}`)
	_, got := statusRuns(t, connect(t, false))
	for _, field := range []string{"repository", "command", "by", "why"} {
		marked, _ := got["dddddddd"][field].(map[string]any)
		text, _ := marked["outside_text"].(string)
		if !strings.HasPrefix(text, hostile) || len(text) > 303 {
			t.Errorf("%s: %.400v", field, got["dddddddd"][field])
		}
	}
}

// Catches: a cut that lands inside a rune, which without the guard of short leaves broken UTF-8 in the answer.
func TestAShortTextKeepsWholeRunes(t *testing.T) {
	cluster(t)
	// 399 bytes: byte 300 falls between the two bytes of an é.
	long := strings.Repeat("a", 199) + strings.Repeat("é", 100)
	put(t, "all", `{"items":[{"kind":"Job","metadata":{"name":"run-q","uid":"dddddddd","labels":{"ploceus.dev/run":"shop"},"annotations":{`+
		`"ploceus.dev/run-repo":`+mustJSON(long)+`}},"spec":{"suspend":true}}]}`)
	_, got := statusRuns(t, connect(t, false))
	want := strings.Repeat("a", 199) + strings.Repeat("é", 50) + "..."
	if m, _ := got["dddddddd"]["repository"].(map[string]any); m["outside_text"] != want {
		t.Errorf("repository: %.400v", got["dddddddd"]["repository"])
	}
}

// twoRuns fakes two environments, each with two runs that wait, and in alpha a Job that is no run.
func twoRuns(t *testing.T) *kubetest.Cluster {
	t.Helper()
	k := kubetest.Fake(t)
	job := func(name, uid string, run bool) map[string]any {
		var j map[string]any
		labels := `{}`
		if run {
			labels = `{"` + kube.RunLabel + `":"shop"}`
		}
		if err := json.Unmarshal([]byte(`{"metadata":{"name":"`+name+`","uid":"`+uid+`","labels":`+labels+`},"spec":{"suspend":true}}`), &j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	for _, ns := range []string{"alpha", "beta"} {
		k.Environment(ns, time.Hour, nil)
		k.Jobs(ns, job("run-a", "aaaaaaaa-1", true), job("run-b", "bbbbbbbb-1", true))
	}
	k.Jobs("alpha", job("seed", "5eed0000-1", false), job("run-a", "aaaaaaaa-1", true), job("run-b", "bbbbbbbb-1", true))
	return k
}

// deletions are the calls that delete.
func deletions(k *kubetest.Cluster) (all []string) {
	for _, call := range k.Calls() {
		if strings.Contains(call, "delete ") {
			all = append(all, call)
		}
	}
	return all
}

// Catches: a Job that is no run stopped by its id or name, a name that reaches the cluster, and a run that isn't there
// told in other words.
func TestExecStopStopsNothingButARun(t *testing.T) {
	k := twoRuns(t)
	c := connect(t, false)
	for _, name := range []string{"seed", "run-a", "AAAAAAAA", "aaaaaaaa0", "aaaaaaa", "--all"} {
		r := c.call("exec_stop", `{"namespace":"alpha","run":"`+name+`"}`)
		if !r.Result.IsError || r.Result.Content[0].Text != `{"error":"no run \"`+name+`\" here; status lists them"}` {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Errorf("a name reached the cluster: %q", calls)
	}
	for _, id := range []string{"5eed0000", "cccccccc"} {
		r := c.call("exec_stop", `{"namespace":"alpha","run":"`+id+`"}`)
		if !r.Result.IsError || r.Result.Content[0].Text != `{"error":"no run \"`+id+`\" here; status lists them"}` {
			t.Errorf("%s: %+v", id, r)
		}
	}
	if d := deletions(k); len(d) != 0 {
		t.Errorf("deleted: %q", d)
	}
}

// Catches: another run stopped than the one asked for, or that of another environment.
func TestExecStopStopsThatRunInThatEnvironment(t *testing.T) {
	k := twoRuns(t)
	c := connect(t, false)
	var want []string
	for _, x := range []struct{ ns, id, job string }{{"alpha", "bbbbbbbb", "run-b"}, {"beta", "aaaaaaaa", "run-a"}} {
		a := data[stopAnswer](c, "exec_stop", `{"namespace":"`+x.ns+`","run":"`+x.id+`"}`)
		if a.Said != "run "+x.id+" is stopped before it started" {
			t.Errorf("said %q", a.Said)
		}
		want = append(want, "-n "+x.ns+" delete --raw /apis/batch/v1/namespaces/"+x.ns+"/jobs/"+x.job+" -f -")
	}
	got := deletions(k)
	for i := range got { // whatever stands before the namespace
		got[i] = got[i][max(strings.Index(got[i], "-n "), 0):]
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}
