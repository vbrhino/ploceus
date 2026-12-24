package server

import (
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"sigs.k8s.io/yaml"
)

type subject struct{ Kind, Name, Namespace string }

type object struct {
	Kind     string
	Metadata struct{ Name, Namespace string }
	Rules    []struct{ APIGroups, Resources, ResourceNames, Verbs []string }
	RoleRef  struct{ Name string }
	Subjects []subject
	Spec     map[string]any
	Data     map[string]string
}

// objects gives those of a file in platform/.
func objects(t *testing.T, file string) (all []object) {
	raw, err := os.ReadFile("../../platform/" + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var o object
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatal(err)
		}
		all = append(all, o)
	}
	return all
}

// platform gives the objects of a file in platform/, by kind and name.
func platform(t *testing.T, file string) map[string]object {
	all := map[string]object{}
	for _, o := range objects(t, file) {
		all[o.Kind+" "+o.Metadata.Name] = o
	}
	return all
}

// binding is one way the account of the server gets rights.
type binding struct{ kind, namespace, role string }

// everything gives all objects of all files in platform/.
func everything(t *testing.T) (all []object) {
	files, err := filepath.Glob("../../platform/*.yaml")
	if err != nil || len(files) < 3 {
		t.Fatalf("%v %v", err, files)
	}
	for _, file := range files {
		all = append(all, objects(t, filepath.Base(file))...)
	}
	return all
}

// Catches: a binding in any file that gives the server more, directly or through a group that every account is in, or a
// rule that slips into one of its roles, Secrets among them. Without the binding to the policy the list of environments fails.
func TestTheServerHasNoOtherRights(t *testing.T) {
	isServer := func(o object) bool {
		return slices.ContainsFunc(o.Subjects, func(s subject) bool {
			return s.Kind == "ServiceAccount" && s.Name == "server" ||
				s.Kind == "User" && s.Name == "system:serviceaccount:ploceus-system:server" ||
				s.Kind == "Group" && slices.Contains([]string{"system:authenticated", "system:serviceaccounts", "system:serviceaccounts:ploceus-system"}, s.Name)
		})
	}
	all := everything(t)
	var bound []binding
	roles := []string{"ploceus-server-environment", "open-server"} // bound in each environment, and to the people
	for _, o := range all {
		for _, s := range o.Subjects {
			if s.Name == "server" && s.Namespace != "ploceus-system" {
				t.Errorf("%s binds the account server of %q", o.Metadata.Name, s.Namespace)
			}
		}
		if strings.HasSuffix(o.Kind, "RoleBinding") && isServer(o) {
			bound = append(bound, binding{o.Kind, o.Metadata.Namespace, o.RoleRef.Name})
			roles = append(roles, o.RoleRef.Name)
		}
	}
	slices.SortFunc(bound, func(a, b binding) int { return strings.Compare(a.role, b.role) })
	if want := []binding{{"ClusterRoleBinding", "", "ploceus-server"}, {"RoleBinding", "ploceus-system", "policy"}, {"RoleBinding", "ploceus-shared", "shared-state"}}; !slices.Equal(bound, want) {
		t.Errorf("bindings %v", bound)
	}
	var rules []string
	for _, o := range all {
		if strings.HasSuffix(o.Kind, "Role") && slices.Contains(roles, o.Metadata.Name) {
			for _, r := range o.Rules {
				rules = append(rules, o.Metadata.Name+": "+strings.Join(r.APIGroups, ",")+"|"+strings.Join(r.Resources, ",")+"|"+strings.Join(r.ResourceNames, ",")+"|"+strings.Join(r.Verbs, ","))
			}
		}
	}
	slices.Sort(rules)
	want := []string{
		"open-server: |pods/portforward|server-0|get,create",
		"open-server: |pods|server-0|get",
		"ploceus-server-environment: apps|deployments,statefulsets||get,list,patch",
		"ploceus-server-environment: batch|jobs||get,list",
		"ploceus-server-environment: networking.k8s.io|ingresses||get,list",
		"ploceus-server-environment: |configmaps|ploceus-activity,ploceus-infra,ploceus-repos,ploceus-deploys,ploceus-times|get",
		"ploceus-server-environment: |configmaps|ploceus-activity|patch",
		"ploceus-server-environment: |pods,events,persistentvolumeclaims||get,list",
		"ploceus-server-environment: |pods/log||get",
		"ploceus-server: |configmaps|ploceus-activity|get,list",
		"ploceus-server: |namespaces||get,list",
		"policy: |configmaps|ploceus-policy|get",
		// The shared infra is open to every account in the cluster.
		"shared-state: |configmaps|ploceus-shared,ploceus-relay|get",
		"shared-state: |pods/portforward||get,create",
		"shared-state: |services,pods||get,list",
	}
	slices.Sort(want)
	if !slices.Equal(rules, want) {
		t.Errorf("rules:\n%s", strings.Join(rules, "\n"))
	}
}

// Catches: the server running as an account with other rights, or a Secret given to the pod, which takes no right at all.
func TestThePodOfTheServerHasItsOwnAccountAndNoSecret(t *testing.T) {
	spec := pod(t)
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if spec["serviceAccountName"] != "server" || strings.Contains(strings.ToLower(string(raw)), "secret") {
		t.Errorf("%s", raw)
	}
}

// pod is the pod that the StatefulSet of the server makes.
func pod(t *testing.T) map[string]any {
	template, _ := platform(t, "server.yaml")["StatefulSet server"].Spec["template"].(map[string]any)
	spec, _ := template["spec"].(map[string]any)
	if spec == nil {
		t.Fatal("no StatefulSet server")
	}
	return spec
}

// Catches: a setting, mount or name that no longer leads to the kubeconfig, or one that points elsewhere or holds a token.
func TestThePodOfTheServerHasAKubeconfig(t *testing.T) {
	raw, err := json.Marshal(pod(t))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Containers []struct {
			Env          []struct{ Name, Value string }
			VolumeMounts []struct{ Name, MountPath string }
		}
		Volumes []struct {
			Name      string
			ConfigMap struct{ Name string }
		}
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var file, text string
	for _, e := range spec.Containers[0].Env {
		if e.Name == kube.PodKubeconfig {
			file = e.Value
		}
	}
	all := platform(t, "server.yaml")
	for _, m := range spec.Containers[0].VolumeMounts {
		for _, v := range spec.Volumes {
			if v.Name == m.Name && m.MountPath == path.Dir(file) {
				text = all["ConfigMap "+v.ConfigMap.Name].Data[path.Base(file)]
			}
		}
	}
	var config struct {
		Clusters []struct{ Cluster map[string]string }
		Users    []struct{ User map[string]string }
	}
	if err := yaml.Unmarshal([]byte(text), &config); err != nil || len(config.Clusters) != 1 || len(config.Users) != 1 {
		t.Fatalf("no kubeconfig at %q: %v %q", file, err, text)
	}
	const account = "/var/run/secrets/kubernetes.io/serviceaccount/"
	if want := map[string]string{"server": "https://kubernetes.default.svc", "certificate-authority": account + "ca.crt"}; !maps.Equal(config.Clusters[0].Cluster, want) {
		t.Errorf("cluster %v", config.Clusters[0].Cluster)
	}
	if want := map[string]string{"tokenFile": account + "token"}; !maps.Equal(config.Users[0].User, want) {
		t.Errorf("user %v", config.Users[0].User)
	}
}

// Catches: a change of a name, so that nobody can open the server, or a wider group that can.
func TestOnlyInvitedPeopleCanOpenTheServer(t *testing.T) {
	all := platform(t, "server.yaml")
	binding := all["RoleBinding open-server"]
	if _, there := all["StatefulSet server"]; !there { // its one pod is server-0
		t.Error("no StatefulSet server")
	}
	if len(binding.Subjects) != 1 || binding.Subjects[0].Kind != "Group" || binding.Subjects[0].Name != "system:serviceaccounts:ploceus-people" {
		t.Errorf("subjects %+v", binding.Subjects)
	}
}

// Catches: a way in that somebody adds "for a moment": a rule in a policy, also in a second one as policies add up, a
// policy that no longer is about what comes in, an Ingress, a NodePort, or a port on the node.
func TestNothingInTheClusterReachesTheServer(t *testing.T) {
	guarded := false
	for _, o := range everything(t) {
		text, err := json.Marshal(o.Spec)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case o.Kind == "Ingress":
			t.Errorf("Ingress %s", o.Metadata.Name)
		case o.Kind == "NetworkPolicy" && o.Metadata.Namespace == "ploceus-system" && selectsServer(o.Spec["podSelector"]):
			types, _ := o.Spec["policyTypes"].([]any)
			if o.Spec["ingress"] != nil {
				t.Errorf("%s lets in: %s", o.Metadata.Name, text)
			}
			guarded = guarded || slices.Contains(types, any("Ingress"))
		case o.Kind == "Service" && strings.Contains(string(text), `"app":"server"`) && o.Spec["type"] != "ClusterIP":
			t.Errorf("Service %s: %s", o.Metadata.Name, text)
		}
	}
	if !guarded {
		t.Error("no policy closes the server")
	}
	raw, err := json.Marshal(pod(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"hostPort"`) || strings.Contains(string(raw), `"hostNetwork"`) {
		t.Errorf("%s", raw)
	}
}

// selectsServer says whether a selector may pick the pod of the server: one with expressions may.
func selectsServer(selector any) bool {
	s, _ := selector.(map[string]any)
	labels, _ := s["matchLabels"].(map[string]any)
	for name, value := range labels {
		if name != "app" || value != "server" {
			return false
		}
	}
	return true
}
