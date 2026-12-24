package mcp

import (
	"encoding/json"
	"fmt"
	"github.com/vbrhino/ploceus/internal/api"
	"reflect"
	"strings"
	"testing"
)

// Catches: an answer of any size, also of text that grows when it is encoded, and the first cause cut away.
func TestExplanationHasAFixedSizeAndKeepsTheFirstCause(t *testing.T) {
	cluster(t)
	var objects []string
	for i := range 40 {
		name := fmt.Sprintf("w%02d", i)
		objects = append(objects, `{"kind":"Deployment","metadata":{"name":"`+name+`","uid":"`+name+`"},"spec":{"replicas":1},"status":{}}`,
			`{"kind":"Pod","metadata":{"name":"`+name+`-a-1","ownerReferences":[{"uid":"`+name+`"}]},"status":{"containerStatuses":[{"name":"c","state":{"terminated":{"exitCode":1}}}]}}`)
	}
	put(t, "all", `{"items":[`+strings.Join(objects, ",")+`]}`)
	put(t, "logs", strings.Repeat("Error: "+strings.Repeat("\"\\", 100)+"\nother\n", 100))
	got, err := explain(inExplain{Namespace: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(encode(got)); n > maxExplained {
		t.Errorf("%d bytes", n)
	}
	if got.More == 0 || len(got.Problems)+got.More != 40 || got.Problems[0].Of != "w00" || got.Problems[0].Detail == "" {
		t.Errorf("%d kept, %d more", len(got.Problems), got.More)
	}
}

// Catches: a service told before the database that it lacks.
func TestTheCauseComesBeforeWhatItCauses(t *testing.T) {
	all := []problem{{Cause: "asleep", Of: "a"}, {Cause: "crash", Of: "shop"}, {Cause: "image", Of: "web"}, {Cause: "crash", Of: "postgres", forInfra: true}, {Cause: "missing_infra", Of: "shop"}}
	rank(all)
	got := ""
	for _, p := range all {
		got += p.Of + ":" + p.Cause + " "
	}
	if got != "postgres:crash shop:missing_infra web:image shop:crash a:asleep " {
		t.Error(got)
	}
}

// Catches: an early "Caused by" lost in a long log, and one line or many failures that fill the answer.
func TestTellingLines(t *testing.T) {
	log := "start\nerror 0 " + strings.Repeat("x", 500) + "\nCaused by: no such host db\n"
	for i := range 20 {
		log += fmt.Sprintf("error %d\n", i+1)
	}
	got := strings.Split(tellingLines(log+strings.Repeat("a\nb\n", 200)+"bye "+strings.Repeat("y", 500)), "\n")
	if len(got) != 24 || got[0] != "error 9" || got[11] != "error 20" || len(got[23]) != 243 {
		t.Errorf("%d lines, %q", len(got), got)
	}
	if got := tellingLines("Caused by: no such host db\n" + strings.Repeat("a\nb\n", 200)); !strings.HasPrefix(got, "Caused by: no such host db\n") {
		t.Errorf("%q", got)
	}
}

// Catches: a cause under the wrong name, the same failure twice, no log of the container that crashed or has not
// restarted yet, a fourth log, no detail or advice, advice that can't help, such as a deploy that leaves a failed job as
// it is, a failed job told as nothing, a failed deploy hidden by what sleeps or by a failed job, and a neighbour's
// problem or missing infra in the answer for one workload.
func TestExplainNamesTheCauses(t *testing.T) {
	calls := cluster(t)
	service := func(name, annotations string) string {
		return `{"kind":"Deployment","metadata":{"name":"` + name + `","uid":"` + name + `","annotations":{` + annotations + `}},"spec":{"replicas":1},"status":{}},`
	}
	pod := func(name, status string) string {
		return `{"kind":"Pod","metadata":{"name":"` + name + `-a-1","labels":{"pod-template-hash":"a"},"ownerReferences":[{"kind":"ReplicaSet","name":"` + name + `-a"}]},"status":` + status + `},`
	}
	crashed := `{"containerStatuses":[{"name":"c","restartCount":2,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"exitCode":3}}}]}`
	asleep := `"ploceus.dev/replicas":"1"`
	queued := asleep + `,"ploceus.dev/wake-requested":"x","ploceus.dev/wake-message":"no room yet"`
	refused := `{"kind":"Deployment","metadata":{"name":"quota","uid":"quota"},"spec":{"replicas":1},"status":{"conditions":[{"type":"ReplicaFailure","status":"True","message":"exceeded quota"}]}},`
	put(t, "events", `{"items":[{"type":"Warning","reason":"Unhealthy","message":"probe failed","involvedObject":{"uid":"waits-pod"},"eventTime":"2026-01-01T00:00:00Z"}]}`)
	volume := pod("volume", `{"conditions":[{"type":"PodScheduled","status":"False","message":"pod has unbound immediate PersistentVolumeClaims"}]}`)
	job := `{"kind":"Job","metadata":{"name":"migrate","uid":"migrate"},"status":{"conditions":[{"type":"Failed","status":"True"}]}},` +
		`{"kind":"Job","metadata":{"name":"seed","uid":"seed"},"status":{"conditions":[{"type":"Failed","status":"True"}]}},` +
		`{"kind":"Pod","metadata":{"name":"seed-1","ownerReferences":[{"kind":"Job","name":"seed","uid":"seed"}]},"status":{"containerStatuses":[{"name":"c","state":{"terminated":{"exitCode":4}}}]}},`
	put(t, "all", `{"items":[`+job+service("volume", "")+volume+service("zz", "")+pod("zz", crashed)+refused+service("config", "")+service("waits", "")+service("queue", queued)+
		`{"kind":"Pod","metadata":{"name":"waits-a-1","uid":"waits-pod","labels":{"pod-template-hash":"a"},"ownerReferences":[{"kind":"ReplicaSet","name":"waits-a"}]},"status":{"containerStatuses":[{"name":"c","state":{"running":{}}}]}},`+
		pod("config", `{"containerStatuses":[{"name":"c","state":{"waiting":{"reason":"CreateContainerConfigError","message":"no secret"}}}]}`)+
		service("crash", "")+service("once", "")+service("image", "")+service("full", "")+service("packed", "")+service("fine", "")+
		service("db", `"meta.helm.sh/release-name":"infra"`)+service("rest", asleep)+service("slow", asleep)+
		pod("crash", crashed)+pod("db", crashed)+
		pod("once", `{"containerStatuses":[{"name":"c","state":{"terminated":{"exitCode":1}}}]}`)+
		pod("image", `{"containerStatuses":[{"name":"c","state":{"waiting":{"reason":"ErrImagePull","message":"not found"}}}]}`)+
		pod("full", `{"conditions":[{"type":"PodScheduled","status":"False","message":"0/1 nodes: Insufficient memory"}]}`)+
		pod("packed", `{"conditions":[{"type":"PodScheduled","status":"False","message":"0/1 nodes: Too many pods"}]}`)+
		pod("fine", `{"containerStatuses":[{"name":"c","ready":true}]}`)+`
 {"kind":"ConfigMap","metadata":{"name":"ploceus-repos"},"data":{"shop":"{\"resources\":[\"deployment.apps/crash\"]}","naps":"{\"resources\":[\"deployment.apps/rest\"]}","tables":"{\"resources\":[\"job.batch/migrate\"]}"}},
 {"kind":"ConfigMap","metadata":{"name":"ploceus-deploys"},"data":{
  "shop":"{\"ended\":\"x\",\"applied\":true,\"reason\":\"crash is not running\"}",
  "naps":"{\"ended\":\"x\",\"applied\":true,\"reason\":\"rest did not come\"}",
  "tables":"{\"ended\":\"x\",\"applied\":true,\"reason\":\"migrate failed\"}",
  "never":"{\"started\":\"2001-01-01T00:00:00Z\"}",
  "lacking":"{\"ended\":\"x\",\"infra\":true,\"reason\":\"no component radis\"}"}}]}`)
	put(t, "logs", "fatal: no table orders\n")
	causes := func(a explainAnswer) string {
		var all []string
		for _, p := range a.Problems {
			all = append(all, p.Cause+" "+p.Of)
		}
		return strings.Join(all, ", ")
	}
	got, err := explain(inExplain{Namespace: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if s := causes(got); s != "crash db, missing_infra lacking, no_room full, no_room packed, no_node volume, refused quota, image image, config config, job_failed migrate, crash crash, crash once, crash seed, crash zz, not_ready waits, deploy_failed naps, deploy_failed never, deploy_failed tables, queued queue, asleep rest, slow" {
		t.Fatal(s)
	}
	details := map[string]string{"db": "exit code 3", "lacking": "radis", "full": "Insufficient memory", "volume": "unbound", "quota": "exceeded quota",
		"image": "ErrImagePull", "config": "no secret", "migrate": "job failed", "crash": "exit code 3", "once": "exit code 1", "zz": "exit code 3",
		"waits": "probe failed", "naps": "rest did not come", "never": "never ended", "tables": "migrate failed", "packed": "Too many pods", "seed": "exit code 4", "queue": "no room yet", "rest, slow": ""}
	for _, p := range got.Problems {
		if !strings.Contains(string(p.Detail), details[p.Of]) || p.Do == "" {
			t.Errorf("%s: detail %q, do %q", p.Of, p.Detail, p.Do)
		}
		if strings.Contains(p.Do, "sleep") != (p.Cause == "no_room") {
			t.Errorf("%s: %q", p.Of, p.Do)
		}
		if strings.Contains(p.Do, "delete the job") != (p.Of == "migrate" || p.Of == "seed") {
			t.Errorf("%s: %q", p.Of, p.Do)
		}
		logged := p.Of == "db" || p.Of == "crash" || p.Of == "once" // three, of the five that crashed
		if want := map[bool]outside{true: "fatal: no table orders"}[logged]; p.Log != want {
			t.Errorf("%s: log %q\n%s", p.Of, p.Log, calls())
		}
	}
	var sent any
	if err := json.Unmarshal(encode(got), &sent); err != nil {
		t.Fatal(err)
	}
	if err := fits(published(t, api.SchemaOf(reflect.TypeFor[explainAnswer]())), sent); err != nil {
		t.Error(err)
	}
	if !strings.Contains(calls(), "logs crash-a-1 -c c --tail=500 --previous") {
		t.Errorf("not the log from before the crash:\n%s", calls())
	}
	one, err := explain(inExplain{"alpha", "fine"})
	if s := causes(one); err != nil || s != "crash db" {
		t.Errorf("for one workload: %v %s", err, s)
	}
}

// Catches: the infra of a neighbour given for one workload whose needs are known, and a failed infra job left out.
func TestExplainOfOneWorkloadLeavesOutInfraItDoesNotNeed(t *testing.T) {
	cluster(t)
	object := func(kind, name, annotations string) string {
		return `{"kind":"` + kind + `","metadata":{"name":"` + name + `","uid":"` + name + `","annotations":{` + annotations + `}},"spec":{"replicas":1},"status":{}},`
	}
	crashed := func(name string) string {
		return `{"kind":"Pod","metadata":{"name":"` + name + `-1","ownerReferences":[{"uid":"` + name + `"}]},"status":{"containerStatuses":[{"name":"c","state":{"terminated":{"exitCode":1}}}]}},`
	}
	infra := `"meta.helm.sh/release-name":"infra"`
	put(t, "all", `{"items":[`+object("Deployment", "hello", "")+object("Deployment", "redis", infra)+object("Deployment", "kafka", infra)+
		object("PersistentVolumeClaim", "data", infra)+crashed("redis")+crashed("kafka")+
		`{"kind":"Job","metadata":{"name":"setup","annotations":{`+infra+`}},"status":{"conditions":[{"type":"Failed","status":"True"}]}},{"kind":"ConfigMap","metadata":{"name":"none"}}]}`)
	put(t, "repos", `{"data":{"shop":`+mustJSON(`{"manifest":"infra: {needs: [cache]}","resources":["deployment.apps/hello"]}`)+`}}`)
	put(t, "infra", `{"data":{"shop":`+mustJSON(`{"needs":["cache"]}`)+`,"_applied":`+
		mustJSON(`{"workloads":{"cache":["deployment.apps/redis"],"queue":["deployment.apps/kafka"]}}`)+`}}`)
	got, err := explain(inExplain{"alpha", "hello"})
	if err != nil || len(got.Problems) != 2 || got.Problems[0].Of != "setup" || got.Problems[1].Of != "redis" {
		t.Errorf("%v %+v", err, got.Problems)
	}
}

// Catches: the sentence of kubectl about a removed container shown as the log, also when neither log can be read.
func TestExplainGivesTheLinesRightAfterACrash(t *testing.T) {
	cluster(t)
	var objects []string
	for _, name := range []string{"ended", "lost"} {
		objects = append(objects, `{"kind":"Deployment","metadata":{"name":"`+name+`","uid":"`+name+`"},"spec":{"replicas":1},"status":{}}`,
			`{"kind":"Pod","metadata":{"name":"`+name+`-a-1","ownerReferences":[{"uid":"`+name+`"}]},"status":{"containerStatuses":[{"name":"c","restartCount":1,"state":{"terminated":{"exitCode":1}}}]}}`)
	}
	put(t, "all", `{"items":[`+strings.Join(objects, ",")+`]}`)
	put(t, "logs", "fatal: no table orders\n")
	got, err := explain(inExplain{Namespace: "alpha"})
	if err != nil || len(got.Problems) != 2 || got.Problems[0].Log != "fatal: no table orders" || got.Problems[1].Log != "" {
		t.Errorf("%v %+v", err, got.Problems)
	}
}

// published is a schema as a client reads it.
func published(t *testing.T, schema map[string]any) (read map[string]any) {
	t.Helper()
	if err := json.Unmarshal(encode(schema), &read); err != nil {
		t.Fatal(err)
	}
	return read
}
