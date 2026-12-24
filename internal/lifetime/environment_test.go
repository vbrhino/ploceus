package lifetime

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"sigs.k8s.io/yaml"
)

func TestEnvCreateNeverTakesOver(t *testing.T) {
	for name, c := range map[string]struct{ reply, want string }{
		"api timeout":       {`echo "Unable to connect to the server: timeout" >&2; exit 1`, "timeout"},
		"foreign namespace": {`echo '{"metadata":{"name":"alpha"}}'`, "not a Ploceus environment"},
		"other owner":       {kubetest.Environment("bob"), "belongs to bob"},
		"absent":            {`echo 'Error from server (NotFound): namespaces "alpha" not found' >&2; exit 1`, ""},
		"own environment":   {kubetest.Environment("alice"), ""},
		"being deleted":     {`echo '{"metadata":{"name":"alpha","deletionTimestamp":"2001-01-01T00:00:00Z","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice"}}}'`, "still being deleted"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := kubetest.Kubectl(t, c.reply)
			err := Create(io.Discard, "alpha", "alice", nil)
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
	calls := kubetest.Kubectl(t, kubetest.Environment("alice"))
	for _, d := range []map[string]string{{"delete-after": "0s"}, {"sleep-after": "0"}, {"delete-after": "5m"}, {"sleep-after": "-1h"}, {"delete-after": "-3d"}, {"delete-after": "soon"}, {"warning": "3d"}} {
		if err := Create(io.Discard, "alpha", "alice", d); err == nil {
			t.Errorf("accepted %v", d)
		}
	}
	if calls() != "" {
		t.Errorf("reached the cluster: %s", calls())
	}
}

func TestUnpersistRestartsIdleTimeFirst(t *testing.T) {
	calls := kubetest.Kubectl(t, kubetest.Environment("alice"))
	if err := Persist(io.Discard, "alpha", false); err != nil {
		t.Fatal(err)
	}
	touched, unlabelled := strings.Index(calls(), "patch configmap ploceus-activity"), strings.Index(calls(), "label namespace alpha")
	if touched < 0 || unlabelled < touched {
		t.Fatalf("activity must be renewed before the label goes:\n%s", calls())
	}
}

// Catches: "env create" that fails halfway on an environment with a person, where no token is given, or that forgets the
// times; and no file for environments without one.
func TestAnEnvironmentOfAPersonGetsNoKeyFile(t *testing.T) {
	for name, person := range map[string]string{"with a person": `,"ploceus.dev/person":"k1"`, "without": ""} {
		t.Run(name, func(t *testing.T) {
			calls := kubetest.Kubectl(t, `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice"`+person+`}}}'`)
			var out strings.Builder
			if err := Create(&out, "alpha", "alice", map[string]string{"delete-after": "30d"}); err != nil {
				t.Fatal(err)
			}
			made, keys := calls(), person == ""
			_, err := os.Stat(filepath.Join(os.Getenv("PLOCEUS_HOME"), "alpha.toolbox.yaml"))
			if strings.Contains(made, "create token") != keys || (err == nil) != keys {
				t.Errorf("file %v, calls %s", err, made)
			}
			said := out.String()
			if strings.Contains(said, "no credentials were made: this environment is used through the server\n") == keys || !strings.Contains(said, "30d") ||
				!strings.Contains(made, "apply -f -") || !strings.Contains(made, "patch configmap ploceus-activity") {
				t.Errorf("answer %q, calls %s", said, made)
			}
		})
	}
}

// Catches: a new environment that the server in the cluster may not look into, or one that gives it more.
func TestANewEnvironmentLetsTheServerIn(t *testing.T) {
	var doc strings.Builder
	if err := template.Must(template.New("env").Parse(envTemplate)).Execute(&doc, map[string]any{"NS": "alpha", "Owner": "alice"}); err != nil {
		t.Fatal(err)
	}
	const binding = "metadata: {name: ploceus-server, namespace: alpha}\nroleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: ploceus-server-environment}\nsubjects: [{kind: ServiceAccount, name: server, namespace: ploceus-system}]"
	if !strings.Contains(doc.String(), binding) || strings.Count(doc.String(), "name: server,") != 1 {
		t.Errorf("%s", doc.String())
	}
}

// Catches: an environment that others can reach, one that its own pods or its addresses can't, two selectors split so
// that all of kube-system gets in, and a policy that comes before the right of the server to make it.
func TestANewEnvironmentIsClosedForOthers(t *testing.T) {
	var doc strings.Builder
	if err := template.Must(template.New("env").Parse(envTemplate)).Execute(&doc, map[string]any{"NS": "alpha", "Owner": "alice"}); err != nil {
		t.Fatal(err)
	}
	var policies []string
	binding, policy := -1, -1
	for i, part := range strings.Split(doc.String(), "\n---\n") {
		var o struct {
			Kind     string
			Metadata struct{ Name, Namespace string }
			Spec     map[string]any
		}
		if err := yaml.Unmarshal([]byte(part), &o); err != nil {
			t.Fatal(err)
		}
		if o.Kind == "RoleBinding" && o.Metadata.Name == "ploceus-server" {
			binding = i
		}
		if o.Kind == "NetworkPolicy" {
			raw, err := json.Marshal(o.Spec)
			if err != nil {
				t.Fatal(err)
			}
			policy, policies = i, append(policies, o.Metadata.Namespace+" "+string(raw))
		}
	}
	const want = `alpha {"ingress":[{"from":[{"podSelector":{}},{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"kube-system"}},` +
		`"podSelector":{"matchLabels":{"app.kubernetes.io/name":"traefik"}}}]}],"podSelector":{},"policyTypes":["Ingress"]}`
	if len(policies) != 1 || policies[0] != want || binding < 0 || policy < binding {
		t.Errorf("binding %d, policy %d: %v", binding, policy, policies)
	}
}
