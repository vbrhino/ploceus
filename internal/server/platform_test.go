package server

import (
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/kube"
	"sigs.k8s.io/yaml"
)

type subject struct{ Kind, Name, Namespace string }

type object struct {
	Kind     string
	Metadata struct {
		Name, Namespace string
		Labels          map[string]string
	}
	Rules    []struct{ APIGroups, Resources, ResourceNames, Verbs []string }
	RoleRef  struct{ Name string }
	Subjects []subject
	Spec     map[string]any
	Data     map[string]string
}

// templates is the chart. Its files with rights are plain YAML, so that they are read here as they stand.
const templates = "../../platform/chart/templates/"

var withRights = []string{"builds.yaml", "ploceus.yaml", "server.yaml"}

// objects gives those of a file with rights.
func objects(t *testing.T, file string) (all []object) {
	raw, err := os.ReadFile(templates + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var o object
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		all = append(all, o)
	}
	return all
}

// platform gives the objects of a file with rights, by kind and name.
func platform(t *testing.T, file string) map[string]object {
	all := map[string]object{}
	for _, o := range objects(t, file) {
		all[o.Kind+" "+o.Metadata.Name] = o
	}
	return all
}

// binding is one way the account of the server gets rights.
type binding struct{ kind, namespace, role string }

// rights are words of what gives rights or lets something reach the server.
var rights = regexp.MustCompile(`rbac\.authorization\.k8s\.io|NetworkPolicy|admissionregistration|kind: *(ServiceAccount|Ingress)\b|app: *server\b`)

// everything gives all objects with rights. It fails on any other file that is installed and may hold one: that file
// would not be read here.
func everything(t *testing.T) (all []object) {
	var others []string
	for _, pattern := range []string{templates + "*", templates + "*/*", "../../local/*.yaml"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %v %v", pattern, err, files)
		}
		others = append(others, files...)
	}
	for _, file := range others {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if info.IsDir() || filepath.Dir(file) == filepath.Clean(templates) && slices.Contains(withRights, filepath.Base(file)) {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if found := rights.Find(raw); found != nil {
			t.Errorf("%s holds %q: it belongs in one of %v, which these tests read", file, found, withRights)
		}
	}
	for _, file := range withRights {
		all = append(all, objects(t, file)...)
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
	if want := []binding{{"RoleBinding", "ploceus-system", "audit"}, {"RoleBinding", "ploceus-system", "catalog"}, {"ClusterRoleBinding", "", "ploceus-server"}, {"RoleBinding", "ploceus-system", "policy"}, {"RoleBinding", "ploceus-builds", "server-jobs"}, {"RoleBinding", "ploceus-shared", "shared-state"}}; !slices.Equal(bound, want) {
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
	var ring []string
	for i := range audit.Ring {
		ring = append(ring, audit.Name(i))
	}
	want := []string{
		"audit: |configmaps|" + strings.Join(ring, ",") + "|get,patch",
		"catalog: |configmaps|ploceus-catalog|get",
		"open-server: |pods/portforward|server-0|get,create",
		"open-server: |pods|server-0|get",
		"ploceus-server-environment: apps|deployments,statefulsets||get,list,patch",
		"ploceus-server-environment: batch|jobs||get,list",
		"ploceus-server-environment: networking.k8s.io|ingresses||get,list",
		"ploceus-server-environment: |configmaps|ploceus-activity,ploceus-infra,ploceus-repos,ploceus-deploys,ploceus-times|get",
		"ploceus-server-environment: |configmaps|ploceus-activity,ploceus-deploys|patch",
		"ploceus-server-environment: |pods,events,persistentvolumeclaims||get,list",
		"ploceus-server-environment: |pods/log||get",
		"ploceus-server: |configmaps|ploceus-activity|get,list",
		"ploceus-server: |namespaces||get,list,create,patch,delete",
		// Both kept to environments by a policy of the API server.
		"ploceus-server: rbac.authorization.k8s.io|rolebindings||get,create,patch",
		"ploceus-server: rbac.authorization.k8s.io|clusterroles|admin,ploceus-server-environment|bind",
		"ploceus-server-environment: |configmaps||create",
		"ploceus-server-environment: |serviceaccounts,limitranges,resourcequotas||get,create,patch",
		"ploceus-server-environment: external-secrets.io|externalsecrets||get,list,watch,create,patch",
		"ploceus-server-environment: networking.k8s.io|networkpolicies||get,create,patch",
		"policy: |configmaps|ploceus-policy|get",
		"server-jobs: batch|jobs||get,list,create,patch,delete",
		"server-jobs: |pods||get,list",
		"server-jobs: |pods/exec||get,create",
		"server-jobs: |pods/log||get",
		"server-jobs: |serviceaccounts||get,list,create,delete",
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

// Catches: a ClusterRole that runs commands in pods, which a binding can then give in every namespace.
func TestNoClusterRoleRunsCommandsInPods(t *testing.T) {
	for _, o := range everything(t) {
		for _, r := range o.Rules {
			if o.Kind == "ClusterRole" && slices.ContainsFunc(r.Resources, func(name string) bool { return name == "pods/exec" || name == "pods/*" || name == "*" }) {
				t.Errorf("%s: %v", o.Metadata.Name, r.Resources)
			}
		}
	}
}

// Catches: a ConfigMap of the ring that is not installed, so that every change is refused when its turn comes; or one
// that is installed with data, so that installing again empties it.
func TestTheRingOfTheAuditLogIsInstalled(t *testing.T) {
	all := platform(t, "server.yaml")
	for i := range audit.Ring {
		o, there := all["ConfigMap "+audit.Name(i)]
		if !there || o.Metadata.Namespace != "ploceus-system" || o.Data != nil {
			t.Errorf("%s: %+v", audit.Name(i), o)
		}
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
		Clusters []struct {
			Name    string
			Cluster map[string]string
		}
		Users []struct {
			Name string
			User map[string]string
		}
		Contexts []struct {
			Name    string
			Context struct{ Cluster, User string }
		}
		CurrentContext string `json:"current-context"`
	}
	if err := yaml.Unmarshal([]byte(text), &config); err != nil || len(config.Clusters) != 1 || len(config.Users) != 1 {
		t.Fatalf("no kubeconfig at %q: %v %q", file, err, text)
	}
	if len(config.Contexts) != 1 || config.CurrentContext != config.Contexts[0].Name || config.Contexts[0].Context.Cluster != config.Clusters[0].Name || config.Contexts[0].Context.User != config.Users[0].Name {
		t.Errorf("current-context %q leads elsewhere: %+v", config.CurrentContext, config.Contexts)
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

// Catches: a fence that is open: another account, fewer operations, a failure that lets through, a binding that only
// warns, or a policy that the server doesn't wait for.
func TestThePolicyFencesTheServer(t *testing.T) {
	all := objects(t, "server.yaml")
	index := func(kind, name string) int {
		return slices.IndexFunc(all, func(o object) bool { return o.Kind == kind && o.Metadata.Name == name })
	}
	bound := platform(t, "server.yaml")["ClusterRoleBinding ploceus-server"].Subjects[0]
	account := `request.userInfo.username == "system:serviceaccount:` + bound.Namespace + ":" + bound.Name + `"`
	covered := map[string]string{
		"ploceus-server-namespaces":   `[{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE","UPDATE","DELETE"],"resources":["namespaces"]}]`,
		"ploceus-server-rolebindings": `[{"apiGroups":["rbac.authorization.k8s.io"],"apiVersions":["v1"],"operations":["CREATE","UPDATE"],"resources":["rolebindings"]}]`,
	}
	var awaited, installed []string
	for _, f := range fences {
		awaited = append(awaited, f.policy)
	}
	for _, o := range everything(t) {
		if o.Kind == "ValidatingAdmissionPolicy" {
			installed = append(installed, o.Metadata.Name)
		}
	}
	slices.Sort(awaited)
	slices.Sort(installed)
	if want := slices.Sorted(maps.Keys(covered)); !slices.Equal(installed, want) || !slices.Equal(awaited, want) {
		t.Errorf("installed %v, awaited %v", installed, awaited)
	}
	for name, covers := range covered {
		policy, binding := index("ValidatingAdmissionPolicy", name), index("ValidatingAdmissionPolicyBinding", name)
		if policy < 0 || binding < 0 {
			t.Errorf("%s: policy %d, binding %d", name, policy, binding)
			continue
		}
		var spec struct {
			FailurePolicy    string
			MatchConstraints struct{ ResourceRules []map[string]any }
			MatchConditions  []struct{ Expression string }
		}
		raw, _ := json.Marshal(all[policy].Spec)
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		rules, _ := json.Marshal(spec.MatchConstraints.ResourceRules)
		if spec.FailurePolicy != "Fail" || string(rules) != covers || len(spec.MatchConditions) != 1 || spec.MatchConditions[0].Expression != account {
			t.Errorf("%s: %s", name, raw)
		}
		if raw, _ := json.Marshal(all[binding].Spec); string(raw) != `{"policyName":"`+name+`","validationActions":["Deny"]}` {
			t.Errorf("binding %s: %s", name, raw)
		}
	}
}

// Catches: a server without its settings, so that its environments get no variables: no mount, or another path.
func TestThePodOfTheServerHasItsSettings(t *testing.T) {
	raw, err := json.Marshal(pod(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`{"name":"PLOCEUS_CONFIG","value":"/etc/ploceus-config/config.yaml"}`, `"mountPath":"/etc/ploceus-config","name":"config"`, `{"configMap":{"name":"ploceus-config"},"name":"config"}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
}

// Catches: a ConfigMap of the catalog that isn't installed, or one that is installed with data, so that installing again
// removes the repositories of an admin.
func TestTheCatalogIsInstalledEmpty(t *testing.T) {
	o, there := platform(t, "server.yaml")["ConfigMap "+catalog.Name]
	if !there || o.Metadata.Namespace != "ploceus-system" || o.Data != nil {
		t.Errorf("%+v", o)
	}
}

// Catches: the pods that fetch reaching the services of environments or the keys of a cloud, something reaching them, a
// pod with rights on its node.
func TestThePodsThatBuildAreFencedIn(t *testing.T) {
	all := platform(t, "builds.yaml")
	if labels := all["Namespace ploceus-builds"].Metadata.Labels; labels["pod-security.kubernetes.io/enforce"] != "restricted" {
		t.Errorf("Pod Security %v", labels)
	}
	raw, err := json.Marshal(all["NetworkPolicy builds"].Spec)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"egress":[{"ports":[{"port":53,"protocol":"UDP"},{"port":53,"protocol":"TCP"}],"to":[{"namespaceSelector":{},"podSelector":{"matchLabels":{"k8s-app":"kube-dns"}}}]},` +
		`{"to":[{"namespaceSelector":{"matchLabels":{"ploceus.dev/git":"true"}}}]},` +
		`{"ports":[{"port":1234,"protocol":"TCP"}],"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-system"}},"podSelector":{"matchLabels":{"app":"buildkit"}}}]},{"to":[{"ipBlock":{"cidr":"0.0.0.0/0","except":["{{ .Values.network.pods }}","169.254.0.0/16"]}}]}],` +
		`"podSelector":{},"policyTypes":["Ingress","Egress"]}`
	if string(raw) != want || all["NetworkPolicy builds"].Metadata.Namespace != "ploceus-builds" {
		t.Errorf("%s", raw)
	}
}

// Catches: a key or the repository of git mounted in a container that runs after the fetch, or a pod that takes the
// rights of its account or shares its processes. The pod is the one that the e2e check runs.
func TestFetchLeavesNothingToTheNextContainer(t *testing.T) {
	raw, err := os.ReadFile("../../test/fetch-pod.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type container struct {
		Name         string
		VolumeMounts []struct{ Name string }
	}
	var pod struct {
		Spec struct {
			AutomountServiceAccountToken *bool
			ShareProcessNamespace        *bool
			InitContainers, Containers   []container
		}
	}
	if err := yaml.Unmarshal(raw, &pod); err != nil {
		t.Fatal(err)
	}
	spec := pod.Spec
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken || spec.ShareProcessNamespace != nil {
		t.Errorf("the token of the account is mounted, or the processes are shared: %s", raw)
	}
	mounts := map[string][]string{}
	for _, c := range append(spec.InitContainers, spec.Containers...) {
		for _, m := range c.VolumeMounts {
			mounts[m.Name] = append(mounts[m.Name], c.Name)
		}
	}
	for volume, want := range map[string][]string{"credential": {"fetch"}, "git": {"fetch"}, "source": {"fetch", "next"}} {
		if !slices.Equal(mounts[volume], want) {
			t.Errorf("%s: %v", volume, mounts[volume])
		}
	}
}

// Catches: a right to create Jobs outside the namespace of the builds, such as in a ClusterRole: a Job in kube-system
// can run as an account that is admin of the cluster.
func TestTheServerCreatesJobsInOneNamespace(t *testing.T) {
	bound := map[string]bool{}
	for _, o := range everything(t) {
		if strings.HasSuffix(o.Kind, "RoleBinding") && slices.ContainsFunc(o.Subjects, func(s subject) bool { return s.Name == "server" }) {
			bound[o.RoleRef.Name] = true
		}
	}
	bound["ploceus-server-environment"] = true // by each environment
	for _, o := range everything(t) {
		if !bound[o.Metadata.Name] || !strings.HasSuffix(o.Kind, "Role") {
			continue
		}
		for _, r := range o.Rules {
			if slices.Contains(r.Resources, "jobs") && slices.Contains(r.Verbs, "create") && (o.Kind != "Role" || o.Metadata.Namespace != "ploceus-builds") {
				t.Errorf("%s %s creates Jobs in %q", o.Kind, o.Metadata.Name, o.Metadata.Namespace)
			}
		}
	}
}

// Catches: a fence that lets the server bind an account of an earlier environment of the same name, or any account that
// starts with "env-": the name must be that of the account the server makes, to the character.
func TestTheAccountOfJobsIsBoundByTheWholeName(t *testing.T) {
	raw, err := json.Marshal(platform(t, "server.yaml")["ValidatingAdmissionPolicy ploceus-server-rolebindings"].Spec)
	if err != nil {
		t.Fatal(err)
	}
	want := `s.name == \"env-\" + request.namespace + \"-\" + dyn(namespaceObject).metadata.uid.substring(0, 8)`
	if !strings.Contains(string(raw), want) || strings.Count(string(raw), `env-`) != 1 || strings.Contains(string(raw), "startsWith") {
		t.Errorf("%s", raw)
	}
}

// Catches: a server whose deploys have no settings, so that it starts none, or containers of another image than its own.
func TestTheDeploysOfTheServerHaveTheirSettings(t *testing.T) {
	raw, err := json.Marshal(pod(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"image":"{{ .Values.image }}"`, `{"name":"PLOCEUS_JOB_IMAGE","value":"{{ .Values.image }}"}`, `"envFrom":[{"configMapRef":{"name":"server-deploys","optional":true}}]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
}
