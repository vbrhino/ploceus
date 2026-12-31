package lifetime

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/ingresscontroller"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"sigs.k8s.io/yaml"
)

func TestEnvCreateNeverTakesOver(t *testing.T) {
	for name, c := range map[string]struct{ reply, want string }{
		"api timeout":       {`echo "Unable to connect to the server: timeout" >&2; exit 1`, "timeout"},
		"foreign namespace": {`echo '{"metadata":{"name":"alpha"}}'`, "not a Ploceus environment"},
		"other owner":       {kubetest.Environment("bob"), "belongs to bob"},
		"absent":            {`case "$*" in *" namespaces "*) echo '{"items":[]}';; *) echo 'Error from server (NotFound): namespaces "alpha" not found' >&2; exit 1;; esac`, ""},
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
	doc := rendered(t, ingresscontroller.Default())
	const binding = "metadata: {name: ploceus-server, namespace: alpha}\nroleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: ploceus-server-environment}\nsubjects: [{kind: ServiceAccount, name: server, namespace: ploceus-system}]"
	if !strings.Contains(doc, binding) || strings.Count(doc, "name: server,") != 1 {
		t.Errorf("%s", doc)
	}
}

// rendered is a whole new environment.
func rendered(t *testing.T, controller ingresscontroller.Controller) string {
	t.Helper()
	namespace, rest, err := render(values{NS: "alpha", Owner: "alice", Developer: true, Ingress: controller})
	if err != nil {
		t.Fatal(err)
	}
	return string(namespace) + string(rest)
}

// Catches: an environment that others can reach, one that its own pods or its addresses can't, two selectors split so
// that all of kube-system gets in, and a policy that comes before the right of the server to make it.
func TestANewEnvironmentIsClosedForOthers(t *testing.T) {
	doc := rendered(t, ingresscontroller.Default())
	var policies []string
	binding, policy := -1, -1
	for i, part := range strings.Split(doc, "\n---\n") {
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

// Catches: a closed environment that is made again or finished, by a cluster admin whom the API server lets through, or
// by the server; and "closed" told to another person, who has to pick another name.
func TestCreateLeavesAClosedOneAlone(t *testing.T) {
	closed := `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice","ploceus.dev/person":"k1","ploceus.dev/team":"blue","ploceus.dev/closed":""}}}'`
	const said = "environment alpha is closed; its owner or an admin of the team has to open it"
	calls := kubetest.Kubectl(t, closed)
	if err := Create(io.Discard, "alpha", "alice", nil); err == nil || err.Error() != said {
		t.Errorf("create: %v", err)
	}
	for person, want := range map[string]string{"k1": said, "k2": "pick another name"} {
		if _, err := Claim(kube.Cluster{}, "alpha", Holder{Person: person, Team: "blue", Owner: "alice"}, anyRoom); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("claim of %s: %v", person, err)
		}
	}
	if made := calls(); strings.Contains(made, "apply") || strings.Contains(made, "create") || strings.Contains(made, "patch") {
		t.Errorf("calls %s", made)
	}
}

// Catches: a deletion of a closed environment that can't be called off from a laptop, as the developer may not write
// the activity there; and another refusal that is tried again as a cluster admin.
func TestExtendInAClosedEnvironment(t *testing.T) {
	const closed = "The configmaps \"ploceus-activity\" is invalid: : ValidatingAdmissionPolicy 'ploceus-closed' with binding 'ploceus-closed' denied request: the environment is closed"
	for name, c := range map[string]struct {
		refusal, says string
		admin         bool
		calls         int
	}{
		"a cluster admin": {closed, "", true, 2},
		"a developer":     {closed, "ask a cluster admin", false, 1},
		"another refusal": {"Forbidden", "Forbidden", true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			calls := kubetest.Kubectl(t, kubetest.Environment("alice"))
			dir := os.Getenv("PLOCEUS_HOME")
			script := `#!/bin/sh
trap 'case "$*" in *"patch configmap ploceus-activity "*"-o json"*) echo "{}";; esac' EXIT
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"patch configmap ploceus-activity"*) echo "$KUBECONFIG $*" >> "` + dir + `/calls"
    case "$KUBECONFIG" in *alpha.yaml) cat "` + dir + `/refusal" >&2; exit 1;; esac;;
  *"get -o json configmap ploceus-activity"*) echo '{}';;
esac`
			for file, text := range map[string]string{"kubectl": script, "refusal": c.refusal} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if !c.admin {
				if err := os.Remove(filepath.Join(dir, "admin.yaml")); err != nil {
					t.Fatal(err)
				}
			}
			err := Extend(io.Discard, "alpha")
			if c.says == "" && err != nil || c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)) {
				t.Errorf("err %v", err)
			}
			if made := calls(); strings.Count(made, "patch configmap") != c.calls || c.calls == 2 && !strings.Contains(made, "admin.yaml") {
				t.Errorf("calls %s", made)
			}
		})
	}
}

// Catches: an "env create" without times that leaves those which the server wrote, as an apply does, or that takes away
// the one which it gives.
func TestEnvCreateTakesOldTimesOff(t *testing.T) {
	calls := kubetest.Kubectl(t, `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice","ploceus.dev/person":"k1"},"annotations":{"`+kube.SleepAnnotation+`":"never","`+kube.DeleteAnnotation+`":"never"}}}'`)
	if err := Create(io.Discard, "alpha", "alice", map[string]string{"delete-after": "30d"}); err != nil {
		t.Fatal(err)
	}
	if made := calls(); !strings.Contains(made, "annotate namespace alpha "+kube.SleepAnnotation+"-\n") {
		t.Errorf("calls %s", made)
	}
}

// Catches: a template that names the memory limit, so that making an environment again takes what the server wrote, or
// leaves a limit that nobody can take off.
func TestTheTemplateLeavesTheMemoryLimitAlone(t *testing.T) {
	if strings.Contains(envTemplate, "limits.memory") {
		t.Error("env.yaml.tmpl names limits.memory")
	}
}

// Catches: a person told that their environment can't be made because the loop of the server wrote the policy of the
// machine first; and another object that is there already taken for that one.
func TestThePolicyThatTheLoopWroteFirstIsNoError(t *testing.T) {
	const there = `Error from server (AlreadyExists): error when creating "STDIN": networkpolicies.networking.k8s.io `
	for name, c := range map[string]struct {
		object string
		fails  bool
		tries  int
	}{
		"that of the machine": {`"ploceus-machine" already exists`, false, 2},
		"another one":         {`"ploceus-environment" already exists`, true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			calls := kubetest.Kubectl(t, "false")
			dir := os.Getenv("PLOCEUS_HOME")
			script := `#!/bin/sh
echo "$*" >> "` + dir + `/calls"; cat >/dev/null
[ -e "` + dir + `/tried" ] && exit 0
touch "` + dir + `/tried"; cat "` + dir + `/said" >&2; exit 1`
			for file, text := range map[string]string{"kubectl": script, "said": there + c.object} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			err := apply(kube.Cluster{}, []byte("{}"))
			if got := strings.Count(calls(), "apply -f -"); (err != nil) != c.fails || got != c.tries {
				t.Errorf("%v after %d tries", err, got)
			}
		})
	}
}

// Catches: a setting that doesn't reach the policy, or arrives as two entries, of which either lets in; and a value that
// YAML reads as something else than the text it is.
func TestThePolicyLetsInTheIngressControllerOfTheSetting(t *testing.T) {
	for name, controller := range map[string]ingresscontroller.Controller{
		"another":  {Namespace: "gateway", Labels: map[string]string{"app": "door", "example.com/Tier": "Edge_1"}},
		"keywords": {Namespace: "true", Labels: map[string]string{"on": "null", "n": "123", "e": "", "y": "1e5"}},
	} {
		var policies []struct {
			Kind string
			Spec struct{ Ingress []struct{ From []any } }
		}
		for _, part := range strings.Split(rendered(t, controller), "\n---\n") {
			var o struct {
				Kind string
				Spec struct{ Ingress []struct{ From []any } }
			}
			if err := yaml.Unmarshal([]byte(part), &o); err != nil {
				if strings.Contains(part, "kind: NetworkPolicy") {
					t.Fatal(name, err, part)
				}
				continue
			}
			if o.Kind == "NetworkPolicy" {
				policies = append(policies, o)
			}
		}
		if len(policies) != 1 || len(policies[0].Spec.Ingress) != 1 {
			t.Fatalf("%s: %v", name, policies)
		}
		from := policies[0].Spec.Ingress[0].From
		if len(from) != 2 || !reflect.DeepEqual(from[1], any(controller.Entry())) {
			t.Errorf("%s: %v", name, from)
		}
	}
}

// Catches: a default that is another one, so that environments of one installation differ by the day they were made.
func TestWithoutASettingThePolicyIsAsItWas(t *testing.T) {
	const want = `apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: ploceus-environment, namespace: alpha}
spec:
  podSelector: {}
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector: {}
        - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}
          podSelector: {matchLabels: {app.kubernetes.io/name: traefik}}
---
`
	controller, err := ingresscontroller.Parse("")
	if err != nil {
		t.Fatal(err)
	}
	if got := rendered(t, controller); !strings.Contains(got, want) {
		t.Errorf("%s", got)
	}
}
