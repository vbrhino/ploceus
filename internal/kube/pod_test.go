package kube

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Catches: the crash of a run told as that of an application, which makes a deploy report a trouble that is nobody's
// deploy, and a real one missed beside it.
func TestTheTroublesOfAnEnvironmentLeaveRunsOut(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *"get -o json pods"*) cat ` + dir + `/pods.json;;
  *) echo unexpected >&2; exit 1;;
esac`
	const pods = `{"items":[
		{"metadata":{"name":"web-1"},"status":{"containerStatuses":[{"ready":true,"state":{"running":{}}}]}},
		{"metadata":{"name":"api-1"},"status":{"containerStatuses":[{"restartCount":2,"lastState":{"terminated":{"exitCode":7}}}]}},
		{"metadata":{"name":"run-1-x9","labels":{"` + RunLabel + `":"shop"}},"status":{"containerStatuses":[{"name":"run","restartCount":1,"lastState":{"terminated":{"exitCode":1}}}]}}]}`
	for file, text := range map[string]string{"kubectl": script, "pods.json": pods} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	all, err := Cluster{NS: "alpha"}.Troubles()
	if err != nil || len(all) != 1 || !strings.Contains(all[0], "api-1") {
		t.Errorf("%v %v", all, err)
	}
}

func TestTroubleNamesTheCause(t *testing.T) {
	for name, c := range map[string]struct {
		status, want string
		hopeless     bool
	}{
		"fine":                                 {`{"containerStatuses":[{"ready":true,"restartCount":9,"lastState":{"terminated":{"exitCode":1}}}]}`, "", false},
		"starting":                             {`{"containerStatuses":[{"ready":false,"state":{"running":{}}}]}`, "", false},
		"memory":                               {`{"containerStatuses":[{"restartCount":2,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"reason":"OOMKilled","exitCode":137}}}]}`, "out of memory", false},
		"crashing":                             {`{"containerStatuses":[{"restartCount":5,"state":{"running":{}},"lastState":{"terminated":{"reason":"Error","exitCode":1}}}]}`, "crashed 5 times: exit code 1", true},
		"no image":                             {`{"containerStatuses":[{"state":{"waiting":{"reason":"ImagePullBackOff","message":"not found"}}}]}`, "ImagePullBackOff not found", false},
		"no node":                              {`{"conditions":[{"type":"PodScheduled","status":"False","message":"0/1 nodes: Insufficient memory"}]}`, "Insufficient memory", false},
		"no disks":                             {`{"conditions":[{"type":"PodScheduled","status":"False","message":"0/2 nodes are available: 2 node(s) exceed max volume count."}]}`, "exceed max volume count", false},
		"no selector fit":                      {`{"conditions":[{"type":"PodScheduled","status":"False","message":"0/1 nodes are available: 1 node(s) didn't match Pod's node affinity/selector."}]}`, "didn't match Pod's node affinity/selector", false},
		"init":                                 {`{"initContainerStatuses":[{"restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"exitCode":3}}}]}`, "exit code 3", false},
		"completed":                            {`{"phase":"Succeeded","containerStatuses":[{"ready":false,"state":{"terminated":{"exitCode":0}}}]}`, "", false},
		"crashed once, not restarted yet":      {`{"containerStatuses":[{"state":{"terminated":{"exitCode":2}}}]}`, "crashed 1 times: exit code 2", false},
		"an init container with no such image": {`{"initContainerStatuses":[{"state":{"waiting":{"reason":"InvalidImageName","message":"not a name"}}}],"containerStatuses":[{"restartCount":1,"lastState":{"terminated":{"exitCode":7}}}]}`, "InvalidImageName", false},
		"an init container that can't start":   {`{"initContainerStatuses":[{"state":{"waiting":{"reason":"CreateContainerError","message":"no such file"}}}]}`, "CreateContainerError", false},
	} {
		var p Pod
		if err := json.Unmarshal([]byte(`{"metadata":{"name":"app-1"},"status":`+c.status+`}`), &p); err != nil {
			t.Fatal(err)
		}
		// The full nodes say Shortage; a node that doesn't fit the pod, or a selector it misses, says nothing.
		shortage := name == "no node" || name == "no disks"
		if got := p.Trouble(); (c.want == "") != (got.State == "") || !strings.Contains(got.Reason, c.want) || got.Hopeless != c.hopeless || shortage != (got.Why == Shortage) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Catches: a pod that is going away told as that of a workload that still runs, and the crash of a container that
// stopped before it ever restarted.
func TestATroubleOfAPodThatIsGoingAway(t *testing.T) {
	var p Pod
	const gone = `{"metadata":{"name":"web-1","deletionTimestamp":"2030-01-01T09:00:30Z"},"status":{"containerStatuses":[{"restartCount":2,"lastState":{"terminated":{"exitCode":7}}}]}}`
	if err := json.Unmarshal([]byte(gone), &p); err != nil {
		t.Fatal(err)
	}
	if got := p.Trouble(); got.State != "" {
		t.Errorf("%+v", got)
	}
}

// Catches: the trouble of a neighbour, an old version or a pod that is gone shown as that of a workload, or a real one missed.
func TestTroubleIsThatOfTheNewestPodsOfThisWorkload(t *testing.T) {
	const (
		shop    = `{"kind":"Deployment","metadata":{"name":"shop","uid":"d1"}}`
		db      = `{"kind":"StatefulSet","metadata":{"name":"db","uid":"s1"}}`
		refused = `{"kind":"Deployment","metadata":{"name":"shop","uid":"d1"},"status":{"conditions":[{"type":"ReplicaFailure","status":"True","message":"exceeded quota: ceiling"}]}}`
		crash   = `{"containerStatuses":[{"restartCount":2,"lastState":{"terminated":{"exitCode":7}}}]}`
		slow    = `{"containerStatuses":[{"ready":false,"state":{"running":{"startedAt":"2030-01-01T09:00:00Z"}}}]}`
		fine    = `{"containerStatuses":[{"ready":true,"state":{"running":{"startedAt":"2030-01-01T09:00:00Z"}}}]}`
	)
	const (
		job     = `{"kind":"Job","metadata":{"name":"seed","uid":"j1"}}`
		owner   = `{"kind":"Job","name":"seed","uid":"j1"}`
		evicted = `{"phase":"Failed","reason":"Evicted"}`
		failed  = `{"phase":"Failed","containerStatuses":[{"state":{"terminated":{"exitCode":7}}}]}`
	)
	pod := func(uid, owner, hash, made, status string) string {
		return `{"metadata":{"name":"` + uid + `","uid":"` + uid + `","creationTimestamp":"2030-01-01T` + made + `Z","labels":{"pod-template-hash":"` + hash + `"},
			"ownerReferences":[` + owner + `]},"status":` + status + `}`
	}
	set := func(name string) string { return `{"kind":"ReplicaSet","name":"` + name + `","uid":"r"}` }
	event := func(uid, at, message string) string {
		return `{"reason":"R","message":"` + message + `","lastTimestamp":"2030-01-01T` + at + `Z","involvedObject":{"uid":"` + uid + `"}}`
	}
	const (
		rolling  = `{"kind":"Deployment","metadata":{"name":"shop","uid":"d1"},"status":{"replicas":2,"updatedReplicas":1}}`
		pair     = `{"kind":"StatefulSet","metadata":{"name":"db","uid":"s1"},"spec":{"replicas":2}}`
		initing  = `{"initContainerStatuses":[{"state":{"running":{"startedAt":"2030-01-01T09:00:00Z"}}}]}`
		pulling  = `{"conditions":[{"type":"PodScheduled","status":"True","lastTransitionTime":"2030-01-01T09:00:00Z"}],"containerStatuses":[{"state":{"waiting":{"reason":"ContainerCreating"}}}]}`
		initDone = `{"initContainerStatuses":[{"state":{"terminated":{"startedAt":"2030-01-01T09:00:00Z"}}}]}`
	)
	revision := func(uid, hash, made, status string) string {
		return strings.Replace(pod(uid, `{"kind":"StatefulSet","name":"db","uid":"s1"}`, hash, made, status), "pod-template-hash", "controller-revision-hash", 1)
	}
	const (
		attachLost = `{"reason":"FailedAttachVolume","message":"Multi-Attach error for volume pvc-1","lastTimestamp":"2030-01-01T09:01:00Z","involvedObject":{"uid":"p"}}`
		mountLost  = `{"reason":"FailedMount","message":"Unable to attach or mount volumes: timed out waiting for the condition","lastTimestamp":"2030-01-01T09:03:00Z","involvedObject":{"uid":"p"}}`
	)
	for name, c := range map[string]struct{ workload, pods, events, want string }{
		"crash of the new version beside the old one":   {shop, pod("old", set("shop-a"), "a", "08:00:00", fine) + "," + pod("new", set("shop-b"), "b", "09:00:00", crash), "", "exit code 7"},
		"crash of the old version":                      {shop, pod("old", set("shop-a"), "a", "08:00:00", crash) + "," + pod("new", set("shop-b"), "b", "09:00:00", fine), "", ""},
		"second replica":                                {shop, pod("one", set("shop-b"), "b", "09:00:00", crash) + "," + pod("two", set("shop-b"), "b", "09:00:01", fine), "", "exit code 7"},
		"neighbour whose name starts the same":          {shop, pod("api", set("shop-api-b"), "b", "09:00:00", crash), "", ""},
		"pod of a statefulset":                          {db, pod("db-0", `{"kind":"StatefulSet","name":"db","uid":"s1"}`, "", "09:00:00", crash), "", "exit code 7"},
		"evicted, and replaced":                         {shop, pod("gone", set("shop-b"), "b", "09:00:00", evicted) + "," + pod("new", set("shop-b"), "b", "09:00:01", fine), event("gone", "09:00:00", "low on memory"), ""},
		"killed with its node, and replaced":            {shop, pod("gone", set("shop-b"), "b", "09:00:00", failed) + "," + pod("new", set("shop-b"), "b", "09:00:01", fine), "", ""},
		"job that runs again":                           {job, pod("one", owner, "", "09:00:00", failed) + "," + pod("two", owner, "", "09:00:01", slow), "", ""},
		"job that failed":                               {job, pod("one", owner, "", "09:00:00", failed), "", "exit code 7"},
		"no pod allowed":                                {refused, "", "", "exceeded quota"},
		"no pod allowed for a statefulset":              {db, "", event("s1", "09:00:00", "forbidden"), "R: forbidden"},
		"probe fails":                                   {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), event("p", "09:01:00", "first") + "," + event("p", "09:02:00", "probe") + "," + event("p", "09:01:30", "between"), "R: probe"},
		"a warning at the second its container started": {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), event("p", "09:00:00", "probe"), "R: probe"},
		"volume came late":                              {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), event("p", "08:59:59", "no volume"), ""},
		"probe failed, healthy again":                   {shop, pod("p", set("shop-b"), "b", "09:00:00", fine), event("p", "09:01:00", "probe"), ""},
		"event of a pod that is gone":                   {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), event("gone", "09:01:00", "probe"), ""},
		"old pod made again beside a crash":             {rolling, pod("old", set("shop-a"), "a", "09:00:01", fine) + "," + pod("new", set("shop-b"), "b", "09:00:00", strings.Replace(crash, ":2,", ":9,", 1)), "", "exit code 7"},
		"the fix of a crash starts":                     {rolling, pod("old", set("shop-a"), "a", "08:00:00", crash) + "," + pod("new", set("shop-b"), "b", "09:00:00", slow), "", ""},
		"old revision of a statefulset":                 {db, revision("db-0", "a", "08:00:00", crash) + "," + revision("db-1", "b", "09:00:00", fine), "", ""},
		"warning before the init container ran":         {shop, pod("p", set("shop-b"), "b", "07:00:00", initing), event("p", "08:00:00", "no node"), ""},
		"warning before the init container done":        {shop, pod("p", set("shop-b"), "b", "07:00:00", initDone), event("p", "08:00:00", "no volume"), ""},
		"no node at first, now pulling":                 {shop, pod("p", set("shop-b"), "b", "07:00:00", pulling), event("p", "08:00:00", "no node"), ""},
		"has a node, no volume":                         {shop, pod("p", set("shop-b"), "b", "07:00:00", pulling), event("p", "08:00:00", "no node") + "," + event("p", "09:01:00", "no volume"), "R: no volume"},
		"no containers yet":                             {shop, pod("p", set("shop-b"), "b", "09:00:00", `{"phase":"Pending"}`), event("p", "09:01:00", "sandbox"), "R: sandbox"},
		"pod that is going away":                        {shop, strings.Replace(pod("p", set("shop-b"), "b", "09:00:00", slow), `"uid":"p",`, `"uid":"p","deletionTimestamp":"2030-01-01T09:00:30Z",`, 1), event("p", "09:01:00", "probe"), ""},
		"warning with an event time only":               {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), strings.Replace(event("p", "09:01:00", "probe"), "lastTimestamp", "eventTime", 1), "R: probe"},
		"refusal from before the last pod":              {pair, pod("db-0", `{"kind":"StatefulSet","name":"db","uid":"s1"}`, "", "09:00:00", fine), event("s1", "08:00:00", "forbidden"), ""},
		"disk still at another node":                    {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), `{"reason":"FailedAttachVolume","message":"Multi-Attach error for volume pvc-1: already used by pod(s) web-old","lastTimestamp":"2030-01-01T09:01:00Z","involvedObject":{"uid":"p"}}`, "Multi-Attach"},
		"mount fails, no disk waits":                    {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), `{"reason":"FailedMount","message":"Unable to attach or mount volumes","lastTimestamp":"2030-01-01T09:01:00Z","involvedObject":{"uid":"p"}}`, "FailedMount"},
		"probe unhealthy, no disk waits":                {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), `{"reason":"Unhealthy","message":"Readiness probe failed","lastTimestamp":"2030-01-01T09:01:00Z","involvedObject":{"uid":"p"}}`, "Unhealthy"},
		"mount gives up on a disk that waits":           {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), mountLost + "," + attachLost, "Multi-Attach"},
		"mount fails, the disk wait is over":            {shop, pod("p", set("shop-b"), "b", "09:00:00", strings.Replace(pulling, "09:00:00", "09:02:00", 1)), attachLost + "," + mountLost, "FailedMount"},
		"mount fails, the disk of another pod waits":    {shop, pod("p", set("shop-b"), "b", "09:00:00", slow) + "," + pod("q", set("shop-b"), "b", "09:00:00", slow), strings.Replace(attachLost, `"uid":"p"`, `"uid":"q"`, 1) + "," + mountLost, "FailedMount"},
		"another mount fails after a disk wait":         {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), attachLost + "," + strings.Replace(mountLost, "Unable to attach or mount volumes", "MountVolume.SetUp failed: configmap not found", 1), "configmap not found"},
		"mount gives up after another mount failed":     {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), attachLost + "," + strings.NewReplacer("Unable to attach or mount volumes", "MountVolume.SetUp failed: configmap not found", "09:03", "09:02").Replace(mountLost) + "," + mountLost, "FailedMount: Unable"},
		"probe fails after a disk wait":                 {shop, pod("p", set("shop-b"), "b", "09:00:00", slow), attachLost + "," + strings.Replace(mountLost, "FailedMount", "Unhealthy", 1), "Unhealthy"},
	} {
		var w Workload
		var pods []Pod
		var events []Event
		for raw, into := range map[string]any{c.workload: &w, "[" + c.pods + "]": &pods, "[" + c.events + " ]": &events} {
			if err := json.Unmarshal([]byte(raw), into); err != nil {
				t.Fatalf("%s: %v in %s", name, err, raw)
			}
		}
		if got := w.Trouble(pods, events); got.Hopeless && name == "old pod made again beside a crash" {
			t.Errorf("%s: a deploy would give up: %+v", name, got)
		}
		if got := w.Trouble(pods, events); (c.want == "") != (got.State == "") || !strings.Contains(got.Reason, c.want) {
			t.Errorf("%s: %+v", name, got)
		}
		why := "" // only the event of a disk that waits names itself in Why
		if name == "disk still at another node" || name == "mount gives up on a disk that waits" {
			why = "FailedAttachVolume"
		}
		if got := w.Trouble(pods, events); got.Why != why {
			t.Errorf("%s: Why %q, want %q", name, got.Why, why)
		}
	}
}
