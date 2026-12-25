package deploy

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/wake"
)

// fakeInfra stands in for kubectl and docker. The first reads of the workloads show busy, later ones nothing.
func fakeInfra(t *testing.T, busy string, reads int, upgrade string) (k kube.Cluster, said *bytes.Buffer, calls func() string) {
	t.Helper()
	dir := t.TempDir()
	log := `#!/bin/sh
printf '%s\n' "$0 $*" >> "` + dir + `/calls"
case "$*" in
`
	kubectl := log + `  *"configmap ploceus-shared"*) echo NotFound >&2; exit 1;;
  *"get -o json configmap ploceus-infra"*) echo '{"data":{"_applied":"{\"chart\":\"demo\",\"version\":\"1.0.0\",\"components\":[\"redis\"],\"workloads\":{\"redis\":[\"deployment.apps/redis\"]}}"}}';;
  *"get -o json deployments,statefulsets"*) echo x >> "` + dir + `/reads"
    if [ "$(wc -l < "` + dir + `/reads")" -le ` + strconv.Itoa(reads) + ` ]; then echo '{"items":[` + busy + `]}'; else echo '{}'; fi;;
  *"get -o json"*) echo '{}';;
  *) cat >/dev/null;;
esac`
	docker := log + `  *"show chart"*) printf 'version: 1.0.0\ndependencies:\n- {name: redis, condition: redis.enabled}\n- {name: db, condition: db.enabled}\n';;
  *" upgrade "*) ` + upgrade + `;;
esac`
	for name, text := range map[string]string{"kubectl": kubectl, "docker": docker} {
		if err := os.WriteFile(dir+"/"+name, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	said = &bytes.Buffer{}
	oldCfg, oldOutput := config.Current, output
	config.Current, output = config.Config{InfraChart: "demo"}, said
	t.Cleanup(func() { config.Current, output = oldCfg, oldOutput })
	return kube.Cluster{NS: "alpha"}, said, func() string { b, _ := os.ReadFile(dir + "/calls"); return string(b) }
}

const startingRedis = `{"kind":"Deployment","metadata":{"name":"redis","annotations":{"ploceus.dev/waking":"x","meta.helm.sh/release-name":"infra"}},"spec":{"replicas":1}}`

// Catches: Helm asked about the release of before a clean-up, which can refuse every deploy or take volumes along; a
// mark lost by a deploy that stops in between, or kept for ever; and a history that stays without anybody hearing of it.
func TestADeployAfterACleanUpDropsTheHelmHistory(t *testing.T) {
	const forget = "delete secrets -l owner=helm,name=" + kube.InfraRelease
	for name, c := range map[string]struct {
		upgrade, deleting string
		fails             bool
	}{
		"it goes through":          {"true", "true", false},
		"the rollout fails":        {"exit 1", "true", true},
		"the history can't be had": {"true", "exit 1", true},
	} {
		k, _, calls := fakeInfra(t, "", 0, c.upgrade)
		kubectl, err := exec.LookPath("kubectl")
		if err != nil {
			t.Fatal(err)
		}
		script, err := os.ReadFile(kubectl)
		if err != nil {
			t.Fatal(err)
		}
		marked := strings.Replace(string(script), `{\"chart\"`, `{\"cleaned\":true,\"chart\"`, 1)
		marked = strings.Replace(marked, `case "$*" in`, `case "$*" in
  *"delete secrets "*) `+c.deleting+`;;`, 1)
		if marked == string(script) {
			t.Fatal("the fake changed")
		}
		if err := os.WriteFile(kubectl, []byte(marked), 0o700); err != nil {
			t.Fatal(err)
		}
		err = applyInfra(k, "shop", &kube.Needs{Needs: []string{"db"}}, nil, unnoted)
		made := calls()
		at, helm := strings.Index(made, forget), strings.Index(made, "/docker ")
		if (err != nil) != c.fails || at < 0 || helm >= 0 && helm < at {
			t.Errorf("%s: %v\n%s", name, err, made)
		}
		var records []string
		for _, line := range strings.Split(made, "\n") {
			if strings.Contains(line, "patch configmap ploceus-infra ") {
				records = append(records, line)
			}
		}
		switch name {
		case "it goes through":
			if len(records) != 2 || !strings.Contains(records[0], "cleaned") || strings.Contains(records[1], "cleaned") {
				t.Errorf("%s: %q", name, records)
			}
		case "the rollout fails":
			if len(records) != 1 || !strings.Contains(records[0], "cleaned") {
				t.Errorf("%s: %q", name, records)
			}
		default:
			if helm >= 0 || len(records) != 0 {
				t.Errorf("%s: went on\n%s", name, made)
			}
		}
	}
}

// Helm may set replicas, so a rollout while infra is queued would start it past the wake queue.
func TestRolloutWaitsForQueuedInfra(t *testing.T) {
	queued := `{"kind":"Deployment","metadata":{"name":"redis","annotations":{"ploceus.dev/wake-requested":"x","ploceus.dev/replicas":"1","meta.helm.sh/release-name":"infra"}},"spec":{"replicas":0}}`
	k, _, calls := fakeInfra(t, queued, 1, "true")
	if err := applyInfra(k, "shop", &kube.Needs{Needs: []string{"redis", "db"}}, nil, unnoted); err != nil {
		t.Fatal(err)
	}
	before, _, found := strings.Cut(calls(), " upgrade ")
	if !found || strings.Count(before, "get -o json deployments,statefulsets") != 2 {
		t.Errorf("Helm must come after the read that shows nothing queued:\n%s", calls())
	}
}

// A rollout that fails or is killed leaves new workloads, so the old list may miss what a component now requires.
func TestAnUnfinishedRolloutLeavesNoList(t *testing.T) {
	k, _, calls := fakeInfra(t, "", 0, "exit 1")
	if err := applyInfra(k, "shop", &kube.Needs{Needs: []string{"redis", "db"}}, nil, unnoted); err == nil {
		t.Fatal("the rollout failed")
	}
	before, after, _ := strings.Cut(calls(), " upgrade ")
	_, stored, found := strings.Cut(before, "patch configmap ploceus-infra ")
	stored, _, _ = strings.Cut(stored, "\n")
	if !found || !strings.Contains(stored, `\"components\":[\"redis\"],\"workloads\":{}}`) || strings.Contains(stored, "shop") {
		t.Errorf("before Helm, the old record without its list: %q", stored)
	}
	if !strings.Contains(after, "delete configmap "+kube.InfraLock) {
		t.Errorf("the lock stays:\n%s", after)
	}
	if strings.Contains(after, "patch configmap ploceus-infra ") {
		t.Errorf("nothing to record after a failure:\n%s", after)
	}
}

// A deploy that queued nothing: it must still wait for its own infra, and never for that of others without a section.
func TestADeployThatQueuedNothing(t *testing.T) {
	for name, c := range map[string]struct {
		infra *kube.Needs
		waits bool
	}{
		"somebody else woke what it needs": {&kube.Needs{Needs: []string{"redis"}}, true},
		"no infra section":                 {nil, false},
	} {
		k, said, _ := fakeInfra(t, startingRedis, 1, "true")
		err := (&manifest{name: "shop", infra: c.infra}).awaitNeeds(k, 0)
		if err != nil || strings.Contains(said.String(), "starting redis") != c.waits {
			t.Errorf("%s: %v, said %q", name, err, said)
		}
	}
}

// One reason for all would point the user at infra that a service doesn't wait for.
func TestEveryQueuedServiceGetsItsOwnReason(t *testing.T) {
	queued := func(name, reason string) string {
		return `{"kind":"Deployment","metadata":{"name":"` + name + `","annotations":{"ploceus.dev/wake-requested":"x","ploceus.dev/replicas":"1","ploceus.dev/wake-message":"` + reason + `"}},"spec":{"replicas":0}}`
	}
	k, said, _ := fakeInfra(t, queued("api", "waits for postgres")+","+queued("web", "waits for opensearch")+","+queued("job", "waits for postgres"), 1, "true")
	if err := wake.Await(k, said, wake.Everything); err != nil || !strings.HasPrefix(said.String(), "queued api, job (waits for postgres), web (waits for opensearch)\nwaited ") { // then how long each of them took
		t.Errorf("%v %q", err, said)
	}
}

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

func TestSplitSharesUnlessARepoWantsItsOwn(t *testing.T) {
	running := map[string][]string{"jaeger": {"jaeger"}, "flags": {"flags"}}
	consumers := map[string]kube.Needs{"a": {Needs: []string{"redis", "jaeger", "flags"}}, "b": {Needs: []string{"flags"}, Own: []string{"flags"}}}
	own, shared := split([]string{"flags", "jaeger", "redis"}, consumers, running)
	if strings.Join(own, ",") != "flags,redis" || strings.Join(shared, ",") != "jaeger" {
		t.Errorf("own %v, shared %v", own, shared)
	}
	if own, _ := split(nil, consumers, running); own == nil {
		t.Error("no components must be stored as an empty list, not null")
	}
	if own, shared = split([]string{"jaeger"}, consumers, nil); len(own) != 1 || shared != nil {
		t.Errorf("without a central install everything is own: %v %v", own, shared)
	}
}
