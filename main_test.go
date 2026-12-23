package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// fakeKubectl puts a kubectl on the PATH that logs its arguments and answers "get namespace" as told.
func fakeKubectl(t *testing.T, namespaceReply string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
echo "$*" >> "` + dir + `/calls"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json namespace"*) ` + namespaceReply + `;;
  *"get -o json deployments,statefulsets"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"redis","resourceVersion":"7","annotations":{"ploceus.dev/replicas":"1"}},"spec":{"replicas":0}}]}';;
  *"patch Deployment"*) if [ ! -e "` + dir + `/tried" ]; then touch "` + dir + `/tried"; echo "Error from server (Conflict): the object has been modified" >&2; exit 1; fi;;
  *) cat >/dev/null; echo '{"clusters":[{"cluster":{}}]}';;
esac`
	for name, text := range map[string]string{"kubectl": script, "admin.yaml": "", "alpha.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	config.Current = config.Config{}
	return func() string { b, _ := os.ReadFile(dir + "/calls"); return string(b) }
}

func environment(owner string) string {
	return `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"` + owner + `"}}}'`
}

func TestEnvCreateNeverTakesOver(t *testing.T) {
	for name, c := range map[string]struct{ reply, want string }{
		"api timeout":       {`echo "Unable to connect to the server: timeout" >&2; exit 1`, "timeout"},
		"foreign namespace": {`echo '{"metadata":{"name":"alpha"}}'`, "not a Ploceus environment"},
		"other owner":       {environment("bob"), "belongs to bob"},
		"absent":            {`echo 'Error from server (NotFound): namespaces "alpha" not found' >&2; exit 1`, ""},
		"own environment":   {environment("alice"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			calls := fakeKubectl(t, c.reply)
			err := envCreate(io.Discard, "alpha", "alice", nil)
			applied := strings.Contains(calls(), "apply -f -")
			if c.want == "" && (err != nil || !applied) {
				t.Fatalf("should create: err %v, applied %t", err, applied)
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || applied) {
				t.Fatalf("should refuse with %q: err %v, applied %t", c.want, err, applied)
			}
		})
	}
}

func TestEnvCreateRefusesDurationsThatDeleteAtOnce(t *testing.T) {
	calls := fakeKubectl(t, environment("alice"))
	for _, d := range []map[string]string{{"delete-after": "0s"}, {"sleep-after": "0"}, {"delete-after": "5m"}, {"sleep-after": "-1h"}, {"delete-after": "-3d"}, {"delete-after": "soon"}, {"warning": "3d"}} {
		if err := envCreate(io.Discard, "alpha", "alice", d); err == nil {
			t.Errorf("accepted %v", d)
		}
	}
	if calls() != "" {
		t.Errorf("reached the cluster: %s", calls())
	}
}

func TestUnpersistRestartsIdleTimeFirst(t *testing.T) {
	calls := fakeKubectl(t, environment("alice"))
	if err := envPersist(io.Discard, "alpha", false); err != nil {
		t.Fatal(err)
	}
	touched, unlabelled := strings.Index(calls(), "patch configmap ploceus-activity"), strings.Index(calls(), "label namespace alpha")
	if touched < 0 || unlabelled < touched {
		t.Fatalf("activity must be renewed before the label goes:\n%s", calls())
	}
}

func TestManifest(t *testing.T) {
	read := func(text string) *manifest {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "ploceus.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := read("name: a"); m.infra != nil || len(m.issues) > 0 {
		t.Errorf("no infra section must stay unknown, got %+v %v", m.infra, m.issues)
	}
	if m := read("infra: {needs: []}"); m.infra == nil || len(m.infra.Needs) != 0 || len(m.issues) > 0 {
		t.Errorf("empty needs must be an explicit choice, got %+v %v", m.infra, m.issues)
	}
	for text, want := range map[string]string{
		"infra: {version: 1.0.0}":             "infra has no needs",
		"infra: {needs: [a], extra: 1}":       "extra",
		"infra: {needs: [a], version: 'x;y'}": "invalid infra version",
		"external: {}":                        `"external" is not supported`,
	} {
		if m := read(text); !strings.Contains(strings.Join(m.issues, " "), want) {
			t.Errorf("%s: want %q, got %v", text, want, m.issues)
		}
	}
	if _, err := load(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no ploceus.yaml") {
		t.Errorf("missing manifest: %v", err)
	}
}

func TestWebhookFillsHostAndStorageClass(t *testing.T) {
	ingress := map[string]any{"kind": "Ingress", "metadata": map[string]any{"name": "shop", "annotations": map[string]any{generateHost: "true"}},
		"spec": map[string]any{"rules": []any{map[string]any{}}}}
	if ops := mutate("alpha", ingress, "ploceus"); len(ops) != 1 || ops[0].Value != "shop-alpha."+config.Domain {
		t.Errorf("ingress: %+v", ops)
	}
	claim := map[string]any{"kind": "PersistentVolumeClaim", "spec": map[string]any{"storageClassName": "other"}}
	if ops := mutate("alpha", claim, "ploceus"); len(ops) != 1 || ops[0].Value != "ploceus" {
		t.Errorf("claim: %+v", ops)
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

func TestWakeRetriesWhenAWorkloadChangedMeanwhile(t *testing.T) {
	calls := fakeKubectl(t, environment("alice"))
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := requestWake(k, ""); n != 1 || err != nil {
		t.Errorf("queued %d, err %v", n, err)
	}
	if got := strings.Count(calls(), "patch Deployment redis"); got != 2 {
		t.Errorf("a conflict must be tried again, saw %d patches", got)
	}
}
