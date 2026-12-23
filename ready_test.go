package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTroubleNamesTheCause(t *testing.T) {
	for name, c := range map[string]struct {
		status, want string
		hopeless     bool
	}{
		"fine":      {`{"containerStatuses":[{"ready":true,"restartCount":9,"lastState":{"terminated":{"exitCode":1}}}]}`, "", false},
		"starting":  {`{"containerStatuses":[{"ready":false,"state":{"running":{}}}]}`, "", false},
		"memory":    {`{"containerStatuses":[{"restartCount":2,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"reason":"OOMKilled","exitCode":137}}}]}`, "out of memory", false},
		"crashing":  {`{"containerStatuses":[{"restartCount":5,"state":{"running":{}},"lastState":{"terminated":{"reason":"Error","exitCode":1}}}]}`, "crashed 5 times: exit code 1", true},
		"no image":  {`{"containerStatuses":[{"state":{"waiting":{"reason":"ImagePullBackOff","message":"not found"}}}]}`, "ImagePullBackOff not found", false},
		"no node":   {`{"conditions":[{"type":"PodScheduled","status":"False","message":"0/1 nodes: Insufficient memory"}]}`, "Insufficient memory", false},
		"init":      {`{"initContainerStatuses":[{"restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"exitCode":3}}}]}`, "exit code 3", false},
		"completed": {`{"phase":"Succeeded","containerStatuses":[{"ready":false,"state":{"terminated":{"exitCode":0}}}]}`, "", false},
	} {
		var p pod
		if err := json.Unmarshal([]byte(`{"metadata":{"name":"app-1"},"status":`+c.status+`}`), &p); err != nil {
			t.Fatal(err)
		}
		if got, lost := p.trouble(); (c.want == "") != (got == "") || !strings.Contains(got, c.want) || lost != c.hopeless {
			t.Errorf("%s: %q, hopeless %v", name, got, lost)
		}
	}
}

func TestOldCrashSaysNothingAboutTheNewVersion(t *testing.T) {
	var pods []pod
	raw := `[{"metadata":{"name":"app-old-1","creationTimestamp":"2030-01-01T00:00:00Z"},"status":{"containerStatuses":[{"restartCount":9,"lastState":{"terminated":{"exitCode":1}}}]}},
	 {"metadata":{"name":"app-new-1","creationTimestamp":"2030-01-01T01:00:00Z"},"status":{"containerStatuses":[{"state":{"running":{}}}]}}]`
	if err := json.Unmarshal([]byte(raw), &pods); err != nil {
		t.Fatal(err)
	}
	if reason, _ := newest(pods, "app").trouble(); reason != "" {
		t.Errorf("judged on the old pod: %s", reason)
	}
}

func TestUndisturbedOnlyWhenNothingRestarts(t *testing.T) {
	const (
		app     = `{"kind":"Deployment","metadata":{"name":"app","uid":"u1","generation":3},"status":{"observedGeneration":3,"replicas":1,"readyReplicas":1,"updatedReplicas":1}}`
		db      = `{"kind":"StatefulSet","metadata":{"name":"db","uid":"u2","generation":1},"status":{"observedGeneration":1,"replicas":1,"readyReplicas":1}}`
		running = `{"ready":true,"state":{"running":{"startedAt":"2030-01-01T11:00:00Z"}}}`
		fresh   = `{"ready":true,"state":{"running":{"startedAt":"2030-01-01T11:59:58Z"}}}`
		appPod  = `{"metadata":{"name":"app-1"},"status":{"containerStatuses":[` + running + `]}}`
		dbPod   = `{"metadata":{"name":"db-0"},"status":{"containerStatuses":[` + running + `]}}`
		twice   = `{"kind":"Deployment","metadata":{"name":"app","uid":"u1","generation":3},"spec":{"replicas":2},"status":{"observedGeneration":3,"replicas":2,"readyReplicas":2,"updatedReplicas":2}}`
		idle    = `{"kind":"StatefulSet","metadata":{"name":"db","uid":"u2","generation":2},"spec":{"replicas":0},"status":{"observedGeneration":2}}`
		applied = app + "," + db
		pods    = appPod + "," + dbPod
	)
	with := func(s, old, new string) string {
		if !strings.Contains(s, old) {
			t.Fatalf("%s is not in %s", old, s)
		}
		return strings.Replace(s, old, new, 1)
	}
	decode := func(raw string, into any) {
		if err := json.Unmarshal([]byte("["+raw+"]"), into); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		before, after, pods string
		want                bool
	}{
		"nothing changed":           {applied, applied, pods, true},
		"finished pod beside it":    {applied, applied, pods + `,{"metadata":{"name":"app-migrate"},"status":{"phase":"Succeeded"}}`, true},
		"finished init container":   {applied, applied, with(pods, `"containerStatuses"`, `"initContainerStatuses":[{"state":{"terminated":{"exitCode":0}}}],"containerStatuses"`), true},
		"just over steadyFor":       {applied, applied, with(pods, "T11:00:00", "T11:59:54"), true},
		"not yet over steadyFor":    {applied, applied, with(pods, "T11:00:00", "T11:59:55"), false},
		"zero replicas beside it":   {app + "," + idle, app + "," + idle, appPod, true},
		"scaled to zero":            {applied, app + "," + idle, appPod, false},
		"second replica has no pod": {twice + "," + db, twice + "," + db, pods, false},
		"crash looper up for 6 s": {applied, applied, with(pods, running,
			`{"ready":true,"restartCount":4,"state":{"running":{"startedAt":"2030-01-01T11:59:54Z"}},"lastState":{"terminated":{"exitCode":1}}}`), false},
		"one of two changed":         {applied, with(applied, `"generation":1},"status":{"observedGeneration":1`, `"generation":2},"status":{"observedGeneration":2`), pods, false},
		"recreated":                  {applied, with(applied, `"u1"`, `"u9"`), pods, false},
		"new workload":               {app, applied, pods, false},
		"workload gone":              {applied, app, pods, false},
		"was not settled":            {with(applied, `"readyReplicas":1`, `"readyReplicas":0`), applied, pods, false},
		"is not settled":             {applied, with(applied, `"readyReplicas":1`, `"readyReplicas":0`), pods, false},
		"crashes without a probe":    {applied, applied, with(pods, running, fresh), false},
		"second container restarted": {applied, applied, with(pods, running, running+","+fresh), false},
		"sidecar restarted":          {applied, applied, with(pods, `"containerStatuses"`, `"initContainerStatuses":[`+fresh+`],"containerStatuses"`), false},
		"waiting to restart":         {applied, applied, with(pods, running, `{"ready":true,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}`), false},
		"not ready":                  {applied, applied, with(pods, `"ready":true`, `"ready":false`), false},
		"clock in the future":        {applied, applied, with(pods, "T11:00", "T13:00"), false},
		"being deleted":              {applied, applied, with(pods, `"name":"app-1"`, `"name":"app-1","deletionTimestamp":"2030-01-01T11:59:59Z"`), false},
		"no containers yet":          {applied, applied, with(pods, running, ""), false},
		"no pod":                     {applied, applied, dbPod, false},
		"nothing that runs": {strings.ReplaceAll(applied, `"status"`, `"spec":{"replicas":0},"status"`),
			strings.ReplaceAll(applied, `"status"`, `"spec":{"replicas":0},"status"`), "", false},
	} {
		var before, after []workload
		var found []pod
		decode(c.before, &before)
		decode(c.after, &after)
		decode(c.pods, &found)
		resources := []string{"service/app", "deployment.apps/app", "statefulset.apps/db"}
		if got := undisturbed(before, after, found, resources, now); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
