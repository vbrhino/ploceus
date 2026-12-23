package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// As "helm get manifest" prints it: aliased dependencies go by their alias, whatever chart they come from.
const release = `---
# Source: demo/charts/postgres/templates/all.yaml
apiVersion: v1
kind: Service
metadata: {name: db}
---
# Source: demo/charts/postgres/templates/all.yaml
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db}
---
# Source: demo/charts/redis/templates/all.yaml
apiVersion: apps/v1
kind: Deployment
metadata: {name: redis-main}
---
# Source: demo/charts/redis/charts/exporter/templates/all.yaml
apiVersion: apps/v1
kind: Deployment
metadata: {name: redis-exporter}
---
# Source: demo/charts/db-seed/templates/all.yaml
apiVersion: batch/v1
kind: Job
metadata: {name: db-seed-1}
---
# Source: demo/templates/proxy.yaml
apiVersion: apps/v1
kind: Deployment
metadata: {name: proxy}
`

// Names of components and workloads differ; "requires" goes more than one step; nested charts and jobs; [] is not null.
func TestComponentsMapToWorkloads(t *testing.T) {
	var c chart
	c.Annotations = map[string]string{requiresKey: "report=db-seed db-seed=postgres"}
	for _, name := range []string{"postgres", "redis", "db-seed", "report", "jaeger"} {
		c.Dependencies = append(c.Dependencies, struct{ Name, Alias, Condition string }{"standin", name, name + ".enabled"})
	}
	got, err := c.workloads(release, []string{"db-seed", "jaeger", "postgres", "redis", "report"})
	want := "map[db-seed:[statefulset.apps/db] jaeger:[] postgres:[statefulset.apps/db] redis:[deployment.apps/redis-main deployment.apps/redis-exporter] report:[statefulset.apps/db]]"
	if err != nil || fmt.Sprint(got) != want || got["jaeger"] == nil {
		t.Errorf("%v %v", got, err)
	}
}

func named(kind, name string, annotations map[string]string) (w kube.Workload) {
	w.Kind, w.Metadata.Name, w.Metadata.Namespace, w.Metadata.Annotations = kind, name, "alpha", annotations
	w.Spec.Replicas = new(int)
	return w
}

// A service must not start early when its needs or the infra of the environment are not clear.
func TestWhatAServiceWaitsFor(t *testing.T) {
	record := func(infra string, resources ...string) kube.Repo {
		return kube.Repo{Manifest: infra, Resources: resources}
	}
	use := infraUse{
		repos: map[string]kube.Repo{
			"api":     record("infra: {needs: [seed]}", "deployment.apps/api", "deployment.apps/both"),
			"web":     record("infra: {needs: [cache, auth]}", "deployment.apps/web", "deployment.apps/both"),
			"none":    record("infra: {needs: []}", "deployment.apps/none"),
			"silent":  record("name: silent", "deployment.apps/silent"),
			"dropped": record("name: dropped", "deployment.apps/dropped"),
			"halfway": record("infra: {needs: [cache]}", "deployment.apps/halfway"),
			"unknown": record("infra: {needs: [cache, gone]}", "deployment.apps/unknown"),
		},
		consumers: map[string]kube.Needs{"api": {Needs: []string{"seed"}}, "web": {Needs: []string{"cache", "auth"}}, "none": {Needs: []string{}},
			"dropped": {Needs: []string{"cache"}}, "halfway": {Needs: []string{"cache", "seed"}}, "unknown": {Needs: []string{"cache", "gone"}}},
		workloads: map[string][]string{"seed": {"statefulset.apps/db"}, "cache": {"deployment.apps/redis"}, "auth": {}},
	}
	live := []string{"deployment.apps/redis", "statefulset.apps/db"}
	const all = "all"
	say := func(needed []string) string {
		if needed == nil {
			return all
		}
		return strings.Join(needed, " ")
	}
	for name, want := range map[string]string{
		"api": "statefulset.apps/db", "web": "deployment.apps/redis", "none": "",
		"silent": all, "dropped": all, "halfway": all, "unknown": all, "both": all, "nobody's": all,
	} {
		if got := say(use.ofService(named("Deployment", name, nil), live)); got != want {
			t.Errorf("%s waits for %q, want %q", name, got, want)
		}
	}
	dev := named("Deployment", "dev-web", nil)
	dev.Metadata.Labels = map[string]string{kube.DevLabel: "web"}
	if got := say(use.ofService(dev, live)); got != "deployment.apps/redis" {
		t.Errorf("a stand-in waits for %q", got)
	}
	if got := say(use.ofService(named("Deployment", "web", nil), append(live, "deployment.apps/proxy"))); got != all {
		t.Errorf("infra of no component: waits for %q", got)
	}
	use.workloads = nil // rolled out by an older command line
	if got := say(use.ofService(named("Deployment", "web", nil), live)); got != all {
		t.Errorf("nothing stored: waits for %q", got)
	}
}

// Waiting for the infra of a neighbour, not waiting for its own, or trusting a list from another request.
func TestAServiceStartsWhenItsOwnInfraIsReady(t *testing.T) {
	at, infra := start.Format(time.RFC3339), "meta.helm.sh/release-name"
	redis := named("Deployment", "redis", map[string]string{kube.WakingKey: at, infra: kube.InfraRelease})
	one := 1
	redis.Spec.Replicas = &one
	queue := named("Deployment", "queue", map[string]string{kube.QueuedKey: at, kube.ReplicasKey: "1", infra: kube.InfraRelease})
	for name, c := range map[string]struct{ needs, want string }{
		"its infra is ready":          {at + " statefulset.apps/db", ""},
		"it needs no infra":           {at, ""},
		"one is starting":             {at + " deployment.apps/redis statefulset.apps/db", "waits for redis"},
		"one is queued":               {at + " deployment.apps/queue", "waits for queue"},
		"nothing written":             {"", "waits for redis, queue"},
		"unreadable":                  {"?", "waits for redis, queue"},
		"left over from before":       {"2029-01-01T00:00:00Z statefulset.apps/db", "waits for redis, queue"},
		"another kind, the same name": {at + " statefulset.apps/redis", ""},
	} {
		w := named("Deployment", "api", map[string]string{kube.QueuedKey: at, kube.ReplicasKey: "1", kube.NeedsKey: c.needs})
		p := planWake([]kube.Workload{w, redis, queue}, []node{{name: "a", memTotal: 100000, cpuTotal: 8}}, 4, start)
		released := slices.ContainsFunc(p.release, func(r kube.Workload) bool { return r.ID() == w.ID() })
		if released != (c.want == "") || p.messages[w.ID()] != c.want {
			t.Errorf("%s: released %t, %q", name, released, p.messages[w.ID()])
		}
	}
}

// Returning before its own services run, ignoring a new need, or hanging on what this command may repair.
func TestWhatACommandWaitsFor(t *testing.T) {
	infra := func(name, state string) kube.Workload {
		return named("Deployment", name, map[string]string{"meta.helm.sh/release-name": kube.InfraRelease, state: "x", kube.ReplicasKey: "1"})
	}
	all := func() []kube.Workload {
		return []kube.Workload{infra("db", kube.WakingKey), infra("redis", kube.QueuedKey), infra("queue", kube.QueuedKey),
			named("Deployment", "api", map[string]string{kube.QueuedKey: "x", kube.ReplicasKey: "1"}), named("Deployment", "crash", map[string]string{kube.WakingKey: "x"}),
			named("Deployment", "web", map[string]string{kube.QueuedKey: "x", kube.ReplicasKey: "1"})}
	}
	use := infraUse{
		repos:     map[string]kube.Repo{"shop": {Manifest: "infra: {needs: [db]}", Resources: []string{"deployment.apps/api", "deployment.apps/crash"}}},
		consumers: map[string]kube.Needs{"shop": {Needs: []string{"db"}}},
		workloads: map[string][]string{"db": {"deployment.apps/db"}, "redis": {"deployment.apps/redis"}, "queue": {"deployment.apps/queue"}},
	}
	for name, c := range map[string]struct {
		pick func([]kube.Workload) []kube.Workload
		want string
	}{
		"wake a repo":                     {use.ofWake("shop"), "db api crash"},
		"deploy with a new need":          {use.ofDeploy("shop", &kube.Needs{Needs: []string{"db", "redis"}}), "db redis api"},
		"first deploy":                    {use.ofDeploy("new", &kube.Needs{Needs: []string{"redis"}}), "redis"},
		"deploy without an infra section": {use.ofDeploy("new", nil), "db redis queue"},
		"before Helm":                     {queuedInfra, "redis queue"},
	} {
		var got []string
		for _, w := range c.pick(all()) {
			got = append(got, w.Metadata.Name)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s waits for %v, want %s", name, got, c.want)
		}
	}
}
