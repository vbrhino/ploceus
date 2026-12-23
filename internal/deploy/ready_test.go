package deploy

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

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
		var before, after []kube.Workload
		var found []kube.Pod
		decode(c.before, &before)
		decode(c.after, &after)
		decode(c.pods, &found)
		resources := []string{"service/app", "deployment.apps/app", "statefulset.apps/db"}
		if got := undisturbed(before, after, found, resources, now); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Catches: a second container missed, a note that does not say what to add, or a line about a sidecar, infra, a workload at zero replicas or a neighbour.
func TestOnlyWhatHasNoReadinessProbeIsNamed(t *testing.T) {
	workload := func(name, more, spec string) string {
		return `{"kind":"Deployment","metadata":{"name":"` + name + `"` + more + `},"spec":{` + spec + `}}`
	}
	const probed, bare = `{"name":"app","readinessProbe":{"tcpSocket":{"port":80}}}`, `{"name":"helper"}`
	template := func(containers string) string { return `"template":{"spec":{"containers":[` + containers + `]}}` }
	var all []kube.Workload
	if err := json.Unmarshal([]byte("["+strings.Join([]string{
		workload("good", "", `"template":{"spec":{"initContainers":[{"name":"proxy","restartPolicy":"Always"}],"containers":[`+probed+`]}}`),
		workload("half", "", template(probed+","+bare)),
		workload("zero", "", `"replicas":0,`+template(bare)),
		workload("redis", `,"annotations":{"meta.helm.sh/release-name":"infra"}`, template(bare)),
		workload("neighbour", "", template(bare)),
	}, ",")+"]"), &all); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	warnUnprobed(&out, all, []string{"deployment.apps/good", "deployment.apps/half", "deployment.apps/zero", "deployment.apps/redis"})
	if got := out.String(); got != "note: half: no readiness probe on container helper; a container without one counts as ready as soon as it starts, so add a readinessProbe\n" {
		t.Errorf("%q", got)
	}
}

// Catches: a deploy that gives up without the cause or the advice, or an advice that stays on record after a recovery.
func TestADeployThatGivesUpSaysThatKubernetesGoesOn(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *"json deployments"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"shop","uid":"d"}}]}';;
  *"json pods"*) echo '{"items":[{"metadata":{"name":"shop-a-1","labels":{"pod-template-hash":"a"},"ownerReferences":[{"kind":"ReplicaSet","name":"shop-a"}]},"status":{"containerStatuses":[{"restartCount":5,"lastState":{"terminated":{"exitCode":3}}}]}}]}';;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	err := awaitReady(kube.Cluster{NS: "alpha"}, io.Discard, []string{"deployment.apps/shop"})
	var q kube.Quoted
	if !errors.As(err, &q) || !strings.Contains(q.Text, "exit code 3\nKubernetes keeps trying") || !strings.Contains(q.Text, "status -n alpha") {
		t.Fatalf("%v", err)
	}
	if strings.Contains(q.Summary, "Kubernetes") || !strings.HasSuffix(q.Summary, "exit code 3") {
		t.Errorf("kept: %s", q.Summary)
	}
}
