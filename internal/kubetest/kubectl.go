package kubetest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

const Day = 24 * time.Hour

func Stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func Aged(labels map[string]string, annotations map[string]string) kube.Namespace {
	var n kube.Namespace
	n.Metadata.Name, n.Metadata.Labels = "alpha", map[string]string{kube.EnvLabel: "true"}
	n.Metadata.Annotations = map[string]string{kube.SleepAnnotation: "8h", kube.DeleteAnnotation: "424h"} // announced after 15 days, deleted after 18
	for k, v := range labels {
		n.Metadata.Labels[k] = v
	}
	for k, v := range annotations {
		n.Metadata.Annotations[k] = v
	}
	return n
}

// Kubectl puts a kubectl on the PATH that logs its arguments and answers "get namespace" as told.
func Kubectl(t *testing.T, namespaceReply string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
echo "$*" >> "` + dir + `/calls"
case "$*" in
  *ploceus-clock*) printf 2001-01-01T00:00:00Z;;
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

func Environment(owner string) string {
	return `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"` + owner + `"}}}'`
}

// Expiring fakes a cluster with one environment. Later reads of the activity get the last given version.
func Expiring(t *testing.T, now kube.Namespace, patch string, activities ...map[string]string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	item := func(i int) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": kube.Activity, "namespace": "alpha", "resourceVersion": string(rune('1' + i))}, "data": activities[i]}
	}
	for i := range activities {
		if activities[i] != nil { // nil: this read fails
			write("activity"+string(rune('1'+i)), item(i))
		}
	}
	meta := map[string]any{"name": "alpha", "labels": now.Metadata.Labels, "annotations": now.Metadata.Annotations}
	write("namespace", map[string]any{"metadata": meta})
	write("namespaces", map[string]any{"items": []any{map[string]any{"metadata": meta}}})
	write("configmaps", map[string]any{"items": []any{item(0)}})
	script := `#!/bin/sh
trap 'case "$*" in *"patch configmap ploceus-activity "*"-o json"*) echo "{}";; esac' EXIT
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"json configmap ploceus-policy"*) cat policy 2>/dev/null || { echo "Error from server (NotFound)" >&2; exit 1; };;
  *"json configmap ploceus-defaults"*) cat defaults 2>/dev/null || { echo "Error from server (NotFound)" >&2; exit 1; };;
  *"json configmap "*) echo x >> reads; n=$(grep -c x reads); [ $n -gt ` + string(rune('0'+len(activities))) + ` ] && n=` + string(rune('0'+len(activities))) + `; cat activity$n;;
  *"json configmaps "*) cat configmaps;;
  *"json namespace "*) cat namespace;;
  *"json namespaces "*) cat namespaces;;
  *"json deployments"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"web"},"spec":{"replicas":1}}]}';;
  *"json jobs "*) echo '{"items":[]}';;
  *"json persistentvolumeclaims"*) echo '{"items":[{},{}]}';;
  *"patch configmap"*) ` + patch + `;;
esac`
	for name, text := range map[string]string{"kubectl": script, "admin.yaml": "", "alpha.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
}
