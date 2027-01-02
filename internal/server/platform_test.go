package server

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/rights"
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

var withRights = []string{"builds.yaml", "environments.yaml", "ploceus.yaml", "server.yaml"}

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

// grants are words of what gives rights or lets something reach the server.
var grants = regexp.MustCompile(`rbac\.authorization\.k8s\.io|NetworkPolicy|admissionregistration|kind: *(ServiceAccount|Ingress)\b|app: *server\b`)

// standInFile installs the stand-in for GitHub in the local cluster. It has an Ingress, so it is read here too.
const standInFile = "../../local/login.yaml"

// addressFile opens the address of the server on the local cluster. It is compared as a whole.
const addressFile = "../../local/address.yaml"

var theAddress = []string{`
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: address, namespace: ploceus-system}
spec:
  podSelector: {matchLabels: {app: server}}
  policyTypes: [Ingress]
  ingress:
    - from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}, podSelector: {matchLabels: {app.kubernetes.io/name: traefik}}}]
      ports: [{port: 8080}]
`, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: server, namespace: ploceus-system, annotations: {traefik.ingress.kubernetes.io/router.entrypoints: web}}
spec:
  rules: [{host: ui.ploceus.localhost, http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: server, port: {number: 8080}}}}]}}]
`}

// Catches: the address opened wider than the ingress controller, for another host or another Service, or by one object
// more.
func TestTheAddressLetsInTheIngressControllerAlone(t *testing.T) {
	raw, err := os.ReadFile(addressFile)
	if err != nil {
		t.Fatal(err)
	}
	docs := strings.Split(string(raw), "\n---\n")
	if len(docs) != len(theAddress) {
		t.Fatalf("%d objects", len(docs))
	}
	for i, doc := range docs {
		var got, want any
		if err := errors.Join(yaml.UnmarshalStrict([]byte(doc), &got), yaml.Unmarshal([]byte(theAddress[i]), &want)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%v", got)
		}
	}
}

// onlyTheDoors is the spec of the one policy of the stand-in: Traefik, for the browser, and the server, which each
// namespace and label name together.
const onlyTheDoors = `
podSelector: {matchLabels: {app: login}}
policyTypes: [Ingress]
ingress:
  - from:
      - {namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}, podSelector: {matchLabels: {app.kubernetes.io/name: traefik}}}
      - {namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: ploceus-system}}, podSelector: {matchLabels: {app: server}}}
    ports: [{port: 8080}]
`

// beyondStandIn says what a text of that file holds that reaches further than the stand-in: another namespace, rights
// or an account, an Ingress to something else, or a policy that lets in more.
func beyondStandIn(text string) (found []string) {
	for _, doc := range strings.Split(text, "\n---\n") {
		var o struct {
			Kind     string
			Metadata struct{ Name, Namespace string }
			Spec     struct {
				DefaultBackend any
				TLS            []any
				Rules          []struct {
					Host string
					HTTP struct {
						Paths []struct {
							Backend struct{ Service struct{ Name string } }
						}
					}
				}
				Selector map[string]any
				Type     string
			}
		}
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			return []string{err.Error()}
		}
		what := o.Kind + " " + o.Metadata.Namespace + "/" + o.Metadata.Name
		var whole struct{ Spec any }
		var doors any
		if err := errors.Join(yaml.Unmarshal([]byte(doc), &whole), yaml.Unmarshal([]byte(onlyTheDoors), &doors)); err != nil {
			return []string{err.Error()}
		}
		switch {
		case o.Kind == "Namespace" && o.Metadata.Name == "ploceus-login":
			continue
		case o.Metadata.Namespace != "ploceus-login" || !slices.Contains([]string{"Deployment", "Service", "Ingress", "NetworkPolicy"}, o.Kind):
			found = append(found, what)
		case o.Kind == "Service" && (o.Spec.Type != "" || o.Spec.Selector["app"] != "login"):
			found = append(found, what+" reaches another pod, or from outside")
		case o.Kind == "NetworkPolicy" && !reflect.DeepEqual(whole.Spec, doors):
			found = append(found, what+" lets in others than Traefik and the server")
		case o.Kind == "Ingress":
			if o.Spec.DefaultBackend != nil || o.Spec.TLS != nil {
				found = append(found, what+" takes more than its host")
			}
			for _, rule := range o.Spec.Rules {
				for _, p := range rule.HTTP.Paths {
					if rule.Host != "login.ploceus.localhost" || p.Backend.Service.Name != "login" {
						found = append(found, what+" lets in to "+p.Backend.Service.Name+" at "+rule.Host)
					}
				}
			}
		}
	}
	return found
}

// Catches: a way into the server, or rights, that come with the stand-in, and a stand-in that any pod reaches.
func TestTheStandInReachesOnlyItself(t *testing.T) {
	raw, err := os.ReadFile(standInFile)
	if err != nil {
		t.Fatal(err)
	}
	if found := beyondStandIn(string(raw)); found != nil {
		t.Error(found)
	}
	for name, added := range map[string]string{
		"an Ingress to the server":  "kind: Ingress\nmetadata: {name: in, namespace: ploceus-system}\nspec: {rules: [{host: login.ploceus.localhost, http: {paths: [{backend: {service: {name: server}}}]}}]}",
		"a Service of the server":   "kind: Service\nmetadata: {name: server, namespace: ploceus-login}\nspec: {selector: {app: server}}",
		"an Ingress to another":     "kind: Ingress\nmetadata: {name: in, namespace: ploceus-login}\nspec: {rules: [{host: login.ploceus.localhost, http: {paths: [{backend: {service: {name: server}}}]}}]}",
		"everything else":           "kind: Ingress\nmetadata: {name: in, namespace: ploceus-login}\nspec: {defaultBackend: {service: {name: login}}}",
		"a role":                    "kind: RoleBinding\nmetadata: {name: r, namespace: ploceus-login}",
		"an account":                "kind: ServiceAccount\nmetadata: {name: a, namespace: ploceus-login}",
		"a policy that lets all in": "kind: NetworkPolicy\nmetadata: {name: a, namespace: ploceus-login}\nspec: {podSelector: {}, ingress: [{}]}",
	} {
		if beyondStandIn(string(raw)+"\n---\n"+added) == nil {
			t.Errorf("%s passes", name)
		}
	}
	// Two entries of "from" are either of them: every pod of kube-system, and Traefik's labels in any namespace.
	apart := strings.Replace(string(raw), "\n          podSelector: {matchLabels: {app.kubernetes.io/name: traefik}}", "\n        - podSelector: {matchLabels: {app.kubernetes.io/name: traefik}}", 1)
	if apart == string(raw) || beyondStandIn(apart) == nil {
		t.Error("a selector of pods apart from its namespace passes")
	}
	if !strings.Contains(string(raw), "\nkind: NetworkPolicy\n") {
		t.Error("the stand-in has no policy")
	}
}

// Catches: a local cluster whose settings, stand-in and first admin don't go together, so that nobody can sign in.
func TestTheLocalClusterSignsInThroughTheStandIn(t *testing.T) {
	raw, err := os.ReadFile("../../local/stand-in.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct{ Login map[string]any }
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	settings, err := yaml.Marshal(values.Login)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string][]byte{"login.yaml": settings, "client-secret": []byte("stand-in-x")} {
		if err := os.WriteFile(filepath.Join(dir, name), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := login.Read(filepath.Join(dir, "login.yaml"), filepath.Join(dir, "client-secret"))
	if err != nil {
		t.Fatal(err)
	}
	stand, err := os.ReadFile(standInFile)
	if err != nil {
		t.Fatal(err)
	}
	up, err := os.ReadFile("../../local/up.sh")
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		string(stand): `{name: BACK, value: "` + s.Address + `/ http://ui.ploceus.localhost:18088/"}`,
		string(up):    "--issuer " + s.Issuer + " --admin",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s", want)
		}
	}
	if !strings.Contains(string(stand), "{name: CLIENT_ID, value: "+s.ClientID+"}") || !strings.Contains(string(stand), "host: login.ploceus.localhost") ||
		!strings.HasPrefix(s.Authorize, "http://login.ploceus.localhost:18088/") || !strings.HasPrefix(s.Token, "http://login.ploceus-login.svc:8080/") {
		t.Errorf("%+v", s)
	}
	// Without the word the stand-in doesn't start.
	if !strings.Contains(string(stand), "{name: WORD, valueFrom: {secretKeyRef: {name: stand-in-word, key: word}}}") {
		t.Error("the stand-in doesn't take its word from the Secret")
	}
}

// pageFile opens the address of the page with page.open. doorFile opens the page of a service that sleeps with
// wake.onVisit. Both hold a way in, never rights; the tests of the chart compare what they render as a whole.
const (
	pageFile = templates + "page.yaml"
	doorFile = templates + "door.yaml"
)

var rightsWords = regexp.MustCompile(`rbac\.authorization\.k8s\.io|admissionregistration|kind: *ServiceAccount\b`)

// doorWords are what the door's file may never hold: rights, or an Ingress of its own. Its NetworkPolicy is read by
// the chart tests as a whole.
var doorWords = regexp.MustCompile(`rbac\.authorization\.k8s\.io|admissionregistration|kind: *(ServiceAccount|Ingress)\b`)

// unread gives the word of rights, or of a way in, in a file that no test reads as objects; nothing for a file that one
// reads, or compares as a whole. For the file of the page it gives the words of rights alone; for the door, rights or an
// Ingress.
func unread(file string, raw []byte) []byte {
	file = filepath.Clean(file)
	if file == filepath.Clean(pageFile) {
		return rightsWords.Find(raw)
	}
	if file == filepath.Clean(doorFile) {
		return doorWords.Find(raw)
	}
	for _, read := range []string{standInFile, addressFile} {
		if file == filepath.Clean(read) {
			return nil
		}
	}
	if filepath.Dir(file) == filepath.Clean(templates) {
		if slices.Contains(withRights, filepath.Base(file)) {
			return nil
		}
		raw = withoutEgress(raw, filepath.Base(file))
	}
	return grants.Find(raw)
}

// Catches: a way into the server from another file than the one of the page, and rights from that one.
func TestAnotherFileOfTheChartCannotOpenTheServer(t *testing.T) {
	const way = "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: server, namespace: ploceus-system}"
	for _, file := range []string{templates + "machine.yaml", templates + "new.yaml", templates + "tests/page.yaml", "../../local/page.yaml"} {
		if unread(file, []byte(way)) == nil {
			t.Errorf("%s passes", file)
		}
	}
	if found := unread(pageFile, []byte(way)); found != nil {
		t.Errorf("the file of the page: %q", found)
	}
	if found := unread(doorFile, []byte(way)); found == nil {
		t.Error("the file of the door takes an Ingress")
	}
	for _, rights := range []string{
		"apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding",
		"apiVersion: v1\nkind: ServiceAccount",
		"apiVersion: admissionregistration.k8s.io/v1\nkind: ValidatingWebhookConfiguration",
	} {
		for _, file := range []string{pageFile, doorFile} {
			if unread(file, []byte(rights)) == nil {
				t.Errorf("%s passes with %q", file, rights)
			}
		}
	}
}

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
		if info.IsDir() {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if found := unread(file, raw); found != nil {
			t.Errorf("%s holds %q: it belongs in one of %v, which these tests read", file, found, withRights)
		}
	}
	for _, file := range withRights {
		all = append(all, objects(t, file)...)
	}
	return all
}

// egressOnly are the templates beside those with rights that hold a NetworkPolicy, with those that each may hold: they
// are of egress alone and give no rights.
var egressOnly = map[string][]string{"builder.yaml": {"ploceus-system/buildkit-machine"}, "machine.yaml": {"ploceus-builds/builds-machine", "ploceus-shared/ploceus-machine"}, "dns.yaml": {"ploceus-builds/builds-dns"}}

// withoutEgress takes that policy out of a template, when it is one of Egress only.
func withoutEgress(raw []byte, file string) []byte {
	want, is := egressOnly[file]
	if !is {
		return raw
	}
	docs := strings.Split(string(raw), "\n---\n")
	for i, doc := range docs {
		var o struct {
			Kind     string
			Metadata struct{ Name, Namespace string }
			Spec     map[string]any
		}
		var yml []string
		for _, line := range strings.Split(doc, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "{{") {
				yml = append(yml, line)
			}
		}
		// The addresses come from Helm: what stands inside them is no part of the shape.
		plain := regexp.MustCompile(`\{\{[^{}]*\}\}`).ReplaceAllString(strings.Join(yml, "\n"), "x")
		if yaml.Unmarshal([]byte(plain), &o) != nil || o.Kind != "NetworkPolicy" || !slices.Contains(want, o.Metadata.Namespace+"/"+o.Metadata.Name) {
			continue
		}
		if types, _ := o.Spec["policyTypes"].([]any); len(types) == 1 && types[0] == "Egress" && o.Spec["ingress"] == nil {
			docs[i] = ""
		}
	}
	return []byte(strings.Join(docs, "\n---\n"))
}

// Catches: a way in, or a right, that hides behind the policies of egress which everything() leaves out.
func TestOnlyEgressIsLeftOut(t *testing.T) {
	const policy = "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: buildkit-machine, namespace: ploceus-system}\nspec: {podSelector: {}, policyTypes: [Egress]}"
	if found := grants.Find(withoutEgress([]byte(policy), "builder.yaml")); found != nil {
		t.Errorf("the policy itself: %q", found)
	}
	for name, text := range map[string]string{
		"one that lets in":   strings.Replace(policy, "[Egress]}", "[Ingress], ingress: [{}]}", 1),
		"one with both":      strings.Replace(policy, "[Egress]}", "[Egress], ingress: [{}]}", 1),
		"another name":       strings.Replace(policy, "buildkit-machine", "other", 1),
		"a binding after it": policy + "\n---\nkind: RoleBinding\napiVersion: rbac.authorization.k8s.io/v1",
	} {
		if grants.Find(withoutEgress([]byte(text), "builder.yaml")) == nil {
			t.Errorf("%s passes", name)
		}
	}
	if grants.Find(withoutEgress([]byte(policy), "storage.yaml")) == nil {
		t.Error("another file holds it unseen")
	}
}

// Catches: a file of the local cluster that brings more than the setting of Traefik, inside a text that no check reads.
func TestTheSettingsOfTraefikAreOnlyThat(t *testing.T) {
	raw, err := os.ReadFile("../../local/traefik.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var o map[string]any
	if err := yaml.UnmarshalStrict(raw, &o); err != nil || strings.Contains(string(raw), "\n---") {
		t.Fatal(err)
	}
	got, err := json.Marshal(o)
	const want = `{"apiVersion":"helm.cattle.io/v1","kind":"HelmChartConfig","metadata":{"name":"traefik","namespace":"kube-system"},"spec":{"valuesContent":"service: {spec: {externalTrafficPolicy: Local}}"}}`
	if err != nil || string(got) != want {
		t.Errorf("%v %s", err, got)
	}
}

// Catches: a binding in any file that gives the server more, directly or through a group that every account is in, or a
// rule that slips into one of its roles, Secrets among them. Without the binding to the policy the list of environments fails.
func TestTheServerHasNoOtherRights(t *testing.T) {
	// The last two are bound in each environment, and to the people.
	bound, rules := rightsOf(t, "server", "ploceus-server-environment")
	if want := []binding{{"RoleBinding", "ploceus-system", "audit"}, {"RoleBinding", "ploceus-system", "catalog"}, {"RoleBinding", "ploceus-people", "people"}, {"ClusterRoleBinding", "", "ploceus-server"}, {"RoleBinding", "ploceus-system", "policy-server"}, {"RoleBinding", "ploceus-probe", "probe"}, {"RoleBinding", "ploceus-probe-closed", "probe-closed"}, {"RoleBinding", "ploceus-probe-pods", "probe-pods"}, {"RoleBinding", "ploceus-builds", "server-jobs"}, {"RoleBinding", "ploceus-shared", "shared-state"}}; !slices.Equal(bound, want) {
		t.Errorf("bindings %v", bound)
	}
	var ring []string
	for i := range audit.Ring {
		ring = append(ring, audit.Name(i))
	}
	want := []string{
		"audit: |configmaps|" + strings.Join(ring, ",") + "|get,patch",
		"catalog: |configmaps|ploceus-catalog|get",
		"people: |configmaps||get,list,create,patch,delete",
		// Kept to the accounts of people, and keys of an hour, by a policy of the API server.
		"people: |serviceaccounts||list,create,delete",
		"people: |serviceaccounts/token||create",
		"ploceus-server-environment: apps|deployments,statefulsets||get,list,patch",
		"ploceus-server-environment: batch|jobs||get,list",
		"ploceus-server-environment: networking.k8s.io|ingresses||get,list",
		"ploceus-server-environment: |configmaps|ploceus-activity,ploceus-infra,ploceus-repos,ploceus-deploys,ploceus-times|get",
		"ploceus-server-environment: |configmaps|ploceus-activity,ploceus-deploys|patch",
		"ploceus-server-environment: |pods,events,persistentvolumeclaims||get,list",
		"ploceus-server-environment: |pods/log||get",
		"ploceus-server: |configmaps|ploceus-activity|get,list",
		"ploceus-server: |nodes||list",
		"ploceus-server: metrics.k8s.io|nodes,pods||list",
		"ploceus-server: |namespaces||get,list,create,patch,delete",
		"ploceus-server: |resourcequotas|ceiling|list",
		"ploceus-server: networking.k8s.io|networkpolicies|ploceus-machine|list",
		// Both kept to environments by a policy of the API server.
		"ploceus-server: rbac.authorization.k8s.io|rolebindings||get,create,patch",
		"ploceus-server: rbac.authorization.k8s.io|rolebindings|ploceus-people,developer|list",
		"ploceus-server: rbac.authorization.k8s.io|clusterroles|admin,ploceus-server-environment|bind",
		"ploceus-server-environment: |configmaps||create",
		"ploceus-server-environment: |serviceaccounts,limitranges,resourcequotas||get,create,patch",
		"ploceus-server-environment: external-secrets.io|externalsecrets||get,list,watch,create,patch",
		"ploceus-server-environment: networking.k8s.io|networkpolicies||get,create,patch",
		// To clean an environment up.
		"ploceus-server-environment: apps|deployments,statefulsets||delete",
		"ploceus-server-environment: batch|jobs||delete",
		"ploceus-server-environment: |pods||delete",
		"ploceus-server-environment: external-secrets.io|externalsecrets||delete",
		"ploceus-server-environment: apps|daemonsets,replicasets||list,delete",
		"ploceus-server-environment: batch|cronjobs||list,delete",
		"ploceus-server-environment: |replicationcontrollers,serviceaccounts||list,delete",
		"ploceus-server-environment: rbac.authorization.k8s.io|rolebindings||list,delete",
		"ploceus-server-environment: external-secrets.io|pushsecrets||list,delete",
		"ploceus-server-environment: |configmaps|ploceus-activity,ploceus-repos,ploceus-deploys,ploceus-infra,ploceus-leftovers,ploceus-times,ploceus-infra-lock|delete",
		"policy-server: |configmaps|ploceus-copies|get",
		"policy-server: |configmaps|ploceus-defaults|get",
		"policy-server: |configmaps|ploceus-policy|get,patch",
		// In a namespace that runs nothing: what the server asks before it answers.
		"probe: external-secrets.io|externalsecrets||create",
		"probe: rbac.authorization.k8s.io|rolebindings|ploceus-server|delete",
		"probe: |serviceaccounts/token|default|create",
		"probe: |services||create",
		"probe: networking.k8s.io|ingresses||create",
		"probe: networking.k8s.io|networkpolicies|ploceus-machine|delete",
		"probe-closed: |configmaps||create",
		"probe-pods: |pods||create",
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

// Catches: a right that the waker or the janitor, which share an account, get without being noticed, such as to make
// deployments or to change nodes.
func TestTheJanitorHasNoOtherRights(t *testing.T) {
	bound, rules := rightsOf(t, "janitor")
	if want := []binding{{"RoleBinding", "ploceus-system", "door"}, {"ClusterRoleBinding", "", "ploceus-janitor"}, {"RoleBinding", "ploceus-system", "policy"}, {"RoleBinding", "ploceus-shared", "shared-state"}}; !slices.Equal(bound, want) {
		t.Errorf("bindings %v", bound)
	}
	want := []string{
		"door: networking.k8s.io|ingresses|door|get,update,patch,delete",
		"door: networking.k8s.io|ingresses||create",
		"door: |configmaps|ploceus-door-hosts,ploceus-door-asks|get,patch",
		"ploceus-janitor: apps|deployments,statefulsets||get,list,patch",
		"ploceus-janitor: batch|jobs||list,patch",
		"ploceus-janitor: metrics.k8s.io|pods||list",
		"ploceus-janitor: networking.k8s.io|ingresses||list",
		"ploceus-janitor: storage.k8s.io|storageclasses,csinodes,volumeattachments||list",
		"ploceus-janitor: |configmaps|ploceus-activity|get,patch",
		"ploceus-janitor: |namespaces||get,list,delete",
		"ploceus-janitor: |services||list",
		"ploceus-janitor: ,metrics.k8s.io|nodes||get,list",
		"policy: |configmaps|ploceus-policy,ploceus-defaults|get",
		"shared-state: |configmaps|ploceus-shared,ploceus-relay|get",
		"shared-state: |pods/portforward||get,create",
		"shared-state: |services,pods||get,list",
	}
	slices.Sort(want)
	if !slices.Equal(rules, want) {
		t.Errorf("rules:\n%s", strings.Join(rules, "\n"))
	}
}

// Catches: a right that the pod of the copies gets without being noticed, such as to read a Secret or to write
// anything but its note.
func TestTheCopiesHaveNoOtherRights(t *testing.T) {
	bound, rules := rightsOf(t, "copies")
	if want := []binding{
		{"RoleBinding", "ploceus-system", "copies"}, {"RoleBinding", "ploceus-people", "copies-people"},
		{"ClusterRoleBinding", "", "ploceus-copies"}, {"RoleBinding", "ploceus-shared", "shared-state"},
	}; !slices.Equal(bound, want) {
		t.Errorf("bindings %v", bound)
	}
	want := []string{
		"copies-people: |configmaps||list",
		"copies: |configmaps|ploceus-catalog,ploceus-defaults,ploceus-policy|get",
		"copies: |configmaps|ploceus-copies|get,patch",
		"ploceus-copies: |configmaps|ploceus-repos|list",
		"ploceus-copies: |namespaces|ploceus-people|get",
		"ploceus-copies: |namespaces||list",
		// What every account in the cluster has.
		"shared-state: |configmaps|ploceus-shared,ploceus-relay|get",
		"shared-state: |pods/portforward||get,create",
		"shared-state: |services,pods||get,list",
	}
	slices.Sort(want)
	if !slices.Equal(rules, want) {
		t.Errorf("rules:\n%s", strings.Join(rules, "\n"))
	}
}

// rightsOf gives every binding of an account of ploceus-system, its groups included, and the rules of their roles and of
// the roles that are bound elsewhere.
func rightsOf(t *testing.T, account string, roles ...string) (bound []binding, rules []string) {
	t.Helper()
	holds := func(s subject) bool {
		return s.Kind == "ServiceAccount" && s.Name == account ||
			s.Kind == "User" && s.Name == "system:serviceaccount:ploceus-system:"+account ||
			s.Kind == "Group" && slices.Contains([]string{"system:authenticated", "system:serviceaccounts", "system:serviceaccounts:ploceus-system"}, s.Name)
	}
	all := everything(t)
	for _, o := range all {
		for _, s := range o.Subjects {
			if s.Name == account && s.Namespace != "ploceus-system" {
				t.Errorf("%s binds the account %s of %q", o.Metadata.Name, account, s.Namespace)
			}
		}
		if strings.HasSuffix(o.Kind, "RoleBinding") && slices.ContainsFunc(o.Subjects, holds) {
			bound = append(bound, binding{o.Kind, o.Metadata.Namespace, o.RoleRef.Name})
			roles = append(roles, o.RoleRef.Name)
		}
	}
	slices.SortFunc(bound, func(a, b binding) int { return strings.Compare(a.role, b.role) })
	for _, o := range all {
		if strings.HasSuffix(o.Kind, "Role") && slices.Contains(roles, o.Metadata.Name) {
			for _, r := range o.Rules {
				rules = append(rules, o.Metadata.Name+": "+strings.Join(r.APIGroups, ",")+"|"+strings.Join(r.Resources, ",")+"|"+strings.Join(r.ResourceNames, ",")+"|"+strings.Join(r.Verbs, ","))
			}
		}
	}
	slices.Sort(rules)
	return bound, rules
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

// Catches: the server running as an account with other rights, or a Secret or a token given to the pod, which takes no
// right at all. It has one Secret: that of the sign-in, as a file that it can't change.
func TestThePodOfTheServerHasItsOwnAccountAndNoOtherSecret(t *testing.T) {
	spec := pod(t)
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	rest := string(raw)
	for _, allowed := range []string{
		`{"name":"login-secret","secret":{"optional":true,"secretName":"ploceus-login"}}`,
		`{"mountPath":"` + path.Dir(login.SecretFile) + `","name":"login-secret","readOnly":true}`,
	} {
		if strings.Count(rest, allowed) != 1 {
			t.Errorf("not once %s in %s", allowed, raw)
		}
		rest = strings.Replace(rest, allowed, "", 1)
	}
	rest = strings.ToLower(rest)
	if spec["serviceAccountName"] != "server" || strings.Contains(rest, "secret") || strings.Contains(rest, "serviceaccounttoken") {
		t.Errorf("%s", raw)
	}
}

// Catches: a server that looks for its sign-in where the pod hasn't mounted it, and so stays closed.
func TestThePodOfTheServerHasItsSignIn(t *testing.T) {
	raw, err := json.Marshal(pod(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`{"mountPath":"` + path.Dir(login.SettingsFile) + `","name":"login","readOnly":true}`, `{"configMap":{"name":"ploceus-login","optional":true},"name":"login"}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
	if path.Base(login.SettingsFile) != "login.yaml" || path.Base(login.SecretFile) != "client-secret" {
		t.Error(login.SettingsFile, login.SecretFile)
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

// Catches: a fence that is open: another account or namespace, fewer operations or resources, a failure that lets
// through, a binding that only warns, or a policy that the server doesn't wait for.
func TestThePolicyFencesTheServer(t *testing.T) {
	bound := platform(t, "server.yaml")["ClusterRoleBinding ploceus-server"].Subjects[0]
	account := "system:serviceaccount:" + bound.Namespace + ":" + bound.Name
	server := []string{`request.userInfo.username == "` + account + `"`}
	const person = `{"matchExpressions":[{"key":"ploceus.dev/person","operator":"Exists"}]}`
	type fenced struct {
		file, rules, selector string
		conditions            []string
		// The specs of its bindings, by name; without them, one of its name that holds wherever the policy matches.
		bindings map[string]string
	}
	covered := map[string]fenced{
		"ploceus-server-namespaces":   {"server.yaml", `[{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE","UPDATE","DELETE"],"resources":["namespaces"]}]`, "null", server, nil},
		"ploceus-server-rolebindings": {"server.yaml", `[{"apiGroups":["rbac.authorization.k8s.io"],"apiVersions":["v1"],"operations":["CREATE","UPDATE"],"resources":["rolebindings"]}]`, "null", server, nil},
		"ploceus-server-accounts": {"server.yaml", `[{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE","DELETE"],"resources":["serviceaccounts"]},` +
			`{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE"],"resources":["serviceaccounts/token"]}]`,
			`{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-people"}}`, server, nil},
		"ploceus-person-keys": {"environments.yaml", `[{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE"],"resources":["serviceaccounts/token","secrets"]}]`, person, nil, nil},
		"ploceus-person-rolebindings": {"environments.yaml", `[{"apiGroups":["rbac.authorization.k8s.io"],"apiVersions":["v1"],"operations":["CREATE","UPDATE","DELETE"],"resources":["rolebindings"]}]`, person, []string{
			`!authorizer.group("rbac.authorization.k8s.io").resource("rolebindings").check("delete").allowed()`,
			`request.userInfo.username != "` + account + `" || request.operation == "DELETE"`,
		}, nil},
		"ploceus-person-sources": {"environments.yaml", `[{"apiGroups":["external-secrets.io"],"apiVersions":["*"],"operations":["CREATE","UPDATE"],"resources":["externalsecrets","secretstores","pushsecrets"]}]`, person, nil, nil},
		"ploceus-closed": {"environments.yaml", `[{"apiGroups":["*"],"apiVersions":["*"],"operations":["CREATE","UPDATE"],"resources":["*/*"],"scope":"Namespaced"}]`,
			`{"matchExpressions":[{"key":"ploceus.dev/closed","operator":"Exists"}]}`, nil, nil},
		"ploceus-services": {"environments.yaml", `[{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE","UPDATE"],"resources":["services"]}]`, "null", nil, map[string]string{
			// Every environment, also one without a person, and the probe.
			"ploceus-services": `{"matchResources":{"namespaceSelector":{"matchExpressions":[{"key":"ploceus.dev/env","operator":"Exists"}]}},` +
				`"policyName":"ploceus-services","validationActions":["Deny"]}`,
			"ploceus-services-probe": `{"matchResources":{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-probe"}}},` +
				`"policyName":"ploceus-services","validationActions":["Deny"]}`,
		}},
		"ploceus-ingresses": {"environments.yaml", `[{"apiGroups":["networking.k8s.io"],"apiVersions":["v1"],"operations":["CREATE","UPDATE"],"resources":["ingresses"]}]`, "null", nil, map[string]string{
			"ploceus-ingresses": `{"matchResources":{"namespaceSelector":{"matchExpressions":[{"key":"ploceus.dev/env","operator":"Exists"}]}},` +
				`"policyName":"ploceus-ingresses","validationActions":["Deny"]}`,
			"ploceus-ingresses-shared": `{"matchResources":{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-shared"}}},` +
				`"policyName":"ploceus-ingresses","validationActions":["Deny"]}`,
			"ploceus-ingresses-probe": `{"matchResources":{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-probe"}}},` +
				`"policyName":"ploceus-ingresses","validationActions":["Deny"]}`,
		}},
		"ploceus-pods": {"environments.yaml", `[{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE"],"resources":["pods"]},` +
			`{"apiGroups":[""],"apiVersions":["v1"],"operations":["UPDATE"],"resources":["pods/ephemeralcontainers"]}]`, "null", nil, map[string]string{
			"ploceus-pods": `{"matchResources":{"namespaceSelector":{"matchExpressions":[{"key":"ploceus.dev/env","operator":"Exists"}]}},` +
				`"policyName":"ploceus-pods","validationActions":["Deny"]}`,
			"ploceus-pods-shared": `{"matchResources":{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-shared"}}},` +
				`"policyName":"ploceus-pods","validationActions":["Deny"]}`,
			"ploceus-pods-probe": `{"matchResources":{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-probe-pods"}}},` +
				`"policyName":"ploceus-pods","validationActions":["Deny"]}`,
		}},
		"ploceus-machine": {"environments.yaml", `[{"apiGroups":["networking.k8s.io"],"apiVersions":["v1"],"operations":["UPDATE","DELETE"],"resources":["networkpolicies"]}]`, "null",
			[]string{`oldObject.metadata.name == "ploceus-machine"`}, map[string]string{
				"ploceus-machine": `{"matchResources":{"namespaceSelector":{"matchExpressions":[{"key":"ploceus.dev/env","operator":"Exists"}]}},` +
					`"policyName":"ploceus-machine","validationActions":["Deny"]}`,
				"ploceus-machine-shared": `{"matchResources":{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-shared"}}},` +
					`"policyName":"ploceus-machine","validationActions":["Deny"]}`,
				"ploceus-machine-probe": `{"matchResources":{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-probe"}}},` +
					`"policyName":"ploceus-machine","validationActions":["Deny"]}`,
			}},
	}
	var awaited, installed, named []string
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
	for name, want := range covered {
		all := platform(t, want.file)
		policy, there := all["ValidatingAdmissionPolicy "+name]
		if !there {
			t.Errorf("no policy %s", name)
			continue
		}
		var spec struct {
			FailurePolicy    string
			MatchConstraints map[string]json.RawMessage
			MatchConditions  []struct{ Expression string }
		}
		raw, _ := json.Marshal(policy.Spec)
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		selector := "null"
		if s := spec.MatchConstraints["namespaceSelector"]; s != nil {
			selector = string(s)
		}
		var conditions []string
		for _, c := range spec.MatchConditions {
			conditions = append(conditions, c.Expression)
		}
		// Nothing else narrows what it matches.
		narrowed := len(spec.MatchConstraints) - 1 - map[bool]int{true: 1}[want.selector != "null"]
		if spec.FailurePolicy != "Fail" || string(spec.MatchConstraints["resourceRules"]) != want.rules || selector != want.selector || narrowed != 0 || !slices.Equal(conditions, want.conditions) {
			t.Errorf("%s: %s", name, raw)
		}
		bindings := want.bindings
		if bindings == nil {
			bindings = map[string]string{name: `{"policyName":"` + name + `","validationActions":["Deny"]}`}
		}
		for bound, wantSpec := range bindings {
			if raw, _ := json.Marshal(all["ValidatingAdmissionPolicyBinding "+bound].Spec); string(raw) != wantSpec {
				t.Errorf("binding %s: %s", bound, raw)
			}
			named = append(named, bound)
		}
	}
	var there []string
	for _, o := range everything(t) {
		if o.Kind == "ValidatingAdmissionPolicyBinding" {
			there = append(there, o.Metadata.Name)
		}
	}
	slices.Sort(there)
	slices.Sort(named)
	if !slices.Equal(there, named) {
		t.Errorf("bindings %v, want %v", there, named)
	}
}

// Catches: a fence that lets another subject, kind, namespace or role in under the name of the binding of who may
// change an environment, an account that only contains that of a person, or a person under another name.
func TestTheRulesOfTheBindingsOfTheServer(t *testing.T) {
	var spec struct {
		Validations []struct{ Expression, Message string }
	}
	raw, _ := json.Marshal(platform(t, "server.yaml")["ValidatingAdmissionPolicy ploceus-server-rolebindings"].Spec)
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range spec.Validations {
		got = append(got, v.Expression+" | "+v.Message)
	}
	const account = `s.kind == "ServiceAccount" && `
	want := []string{
		`namespaceObject.metadata.?labels[?"ploceus.dev/env"].orValue("") == "true" | the server only binds roles in environments`,
		`object.roleRef.kind == "ClusterRole" && object.roleRef.name in ["admin", "ploceus-server-environment"] | the server binds no other role`,
		`object.metadata.?name.orValue("") == "` + rights.Binding + `" ` +
			`? object.roleRef.name == "admin" && object.?subjects.orValue([]).all(s, ` + account +
			`s.?namespace.orValue("") == "ploceus-people" && s.name.matches("^person-[0-9a-f]{20}$")) ` +
			`: object.?subjects.orValue([]).all(s, ` + account + `( object.roleRef.name == "ploceus-server-environment" ` +
			`? s.name == "server" && s.?namespace.orValue("") == "ploceus-system" ` +
			`: s.name == "developer" && s.?namespace.orValue("") == request.namespace ` +
			`|| s.name == "env-" + request.namespace + "-" + dyn(namespaceObject).metadata.uid.substring(0, 8) ` +
			`&& s.?namespace.orValue("") == "ploceus-builds")) | the server gives a role only to the account it is for`,
		`!namespaceObject.metadata.?labels[?"ploceus.dev/person"].hasValue() || object.metadata.?name.orValue("") != "developer" ` +
			`&& object.?subjects.orValue([]).all(s, s.name != "developer") | an environment with a person has no account developer`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
}

// Catches: a Service policy that lets an address or a type through, on making one or widening one that is there, or that
// refuses the update with which a controller takes its finalizer off an older one.
func TestTheRulesOfServices(t *testing.T) {
	var spec struct {
		Validations []struct{ Expression, Message string }
	}
	raw, _ := json.Marshal(platform(t, "environments.yaml")["ValidatingAdmissionPolicy ploceus-services"].Spec)
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range spec.Validations {
		got = append(got, v.Expression+" | "+v.Message)
	}
	const instead = `; use an Ingress to reach it from outside, or ploceus connect from a laptop`
	want := []string{
		`object.spec.?externalIPs.orValue([]).all(ip, request.operation == "UPDATE" && ip in oldObject.spec.?externalIPs.orValue([])) | a Service in an environment has no externalIPs` + instead,
		`object.spec.type in ["ClusterIP", "ExternalName"] || request.operation == "UPDATE" && object.spec.type == oldObject.spec.type | a Service in an environment is of type ClusterIP or ExternalName` + instead,
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
}

// Catches: an Ingress policy that lets a foreign host, a route without one or a wider one through, on making one or
// changing one that is there, or that refuses the update with which a controller takes its finalizer off an older one.
func TestTheRulesOfIngresses(t *testing.T) {
	var spec struct {
		Variables, Validations []struct{ Name, Expression, Message string }
	}
	raw, _ := json.Marshal(platform(t, "environments.yaml")["ValidatingAdmissionPolicy ploceus-ingresses"].Spec)
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range spec.Variables {
		got = append(got, v.Name+" = "+v.Expression)
	}
	for _, v := range spec.Validations {
		got = append(got, v.Expression+" | "+v.Message)
	}
	const (
		traefik = `traefik.ingress.kubernetes.io/`
		now     = `object.metadata.?annotations.orValue({})`
		before  = `oldObject.metadata.?annotations.orValue({})`
		hosts   = `is <name>-<namespace>.<domain>, with a name of a-z, 0-9 and -; the annotation ploceus.dev/generate-host: "true" fills it in`
		host    = `r.?host.orValue("")`
	)
	want := []string{
		`same = request.operation == "UPDATE" && object.spec == oldObject.spec && ` +
			now + `.all(k, !k.startsWith("` + traefik + `") || k in ` + before + ` && oldObject.metadata.annotations[k] == object.metadata.annotations[k]) && ` +
			before + `.all(k, !k.startsWith("` + traefik + `") || k in ` + now + `)`,
		`ending = "-" + request.namespace + "." + {{ .Values.domain | toJson }}`,
		`variables.same || !has(object.spec.defaultBackend) | an Ingress in an environment or in shared infra has no defaultBackend, which answers for every host; give it a rule whose host is <name>-<namespace>.<domain>`,
		`variables.same || object.spec.?rules.orValue([]).all(r, ` + host + `.endsWith(variables.ending) && ` + host + `.substring(0, ` + host +
			`.size() - variables.ending.size()).matches("^[a-z0-9-]+$")) | every rule of an Ingress in an environment or in shared infra has a host of its own: it ` + hosts,
		`variables.same || object.spec.?tls.orValue([]).all(t, t.?hosts.orValue([]).size() > 0 && t.?hosts.orValue([]).all(h, ` + `h.endsWith(variables.ending) && h.substring(0, h.size() - variables.ending.size()).matches("^[a-z0-9-]+$")` +
			`)) | every entry of tls names hosts of its own namespace, written out: each is <name>-<namespace>.<domain>, with a name of a-z, 0-9 and -`,
		`variables.same || ` + now + `.all(k, !k.startsWith("` + traefik + `") || k == "` + traefik +
			`router.entrypoints" && object.metadata.annotations[k] in ["web", "websecure", "web,websecure", "websecure,web"] || k == "` + traefik +
			`router.tls" && object.metadata.annotations[k] in ["true", "false"]) | of the annotations of Traefik an Ingress in an environment or in shared infra has only router.entrypoints, with web, websecure or web,websecure, and router.tls, with true or false; leave out the others`,
		`variables.same || object.spec.?rules.orValue([]).all(r, r.?http.?paths.orValue([]).all(p, p.?path.orValue("/").matches("^/[A-Za-z0-9._~/-]*$"))) | a path of an Ingress in an environment or in shared infra starts with / and holds only letters, digits and . _ ~ / -`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
}

// Catches: a server that gives an open environment to somebody else, or takes its person away so that no policy
// of an environment with a person holds there any more.
func TestTheServerKeepsThePerson(t *testing.T) {
	var spec struct {
		Validations []struct{ Expression string }
	}
	raw, _ := json.Marshal(platform(t, "server.yaml")["ValidatingAdmissionPolicy ploceus-server-namespaces"].Spec)
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	const before, after = `oldObject.metadata.?labels[?"ploceus.dev/person"]`, `object.metadata.?labels[?"ploceus.dev/person"]`
	want := `request.operation != "UPDATE" || oldObject.metadata.?labels[?"ploceus.dev/closed"].hasValue() || ` +
		after + `.hasValue() == ` + before + `.hasValue() && ` + after + `.orValue("") == ` + before + `.orValue("")`
	if len(spec.Validations) != 3 || spec.Validations[2].Expression != want {
		t.Errorf("%s", raw)
	}
}

// Catches: a server that makes or removes the account of an invited person, or a key that lasts longer than an hour.
func TestTheRulesOfTheAccountsOfPeople(t *testing.T) {
	var spec struct {
		Validations []struct{ Expression, Message string }
	}
	raw, _ := json.Marshal(platform(t, "server.yaml")["ValidatingAdmissionPolicy ploceus-server-accounts"].Spec)
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range spec.Validations {
		got = append(got, v.Expression+" | "+v.Message)
	}
	want := []string{
		`(request.operation == "DELETE" ? oldObject.metadata.name : request.name).matches("^person-[0-9a-f]{20}$") | the server only makes and removes accounts of people`,
		`request.kind.kind != "TokenRequest" || object.spec.expirationSeconds <= 3600 | a key of a person lasts an hour`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
}

// Catches: a rule of an environment with a person that lets more through or refuses what has to go on, such as the name
// of a request, which is empty when bindings are deleted all at once, or an update of finalizers.
func TestTheRulesOfAnEnvironmentWithAPerson(t *testing.T) {
	const settled = "variables.same || !variables.external || "
	for name, want := range map[string][]string{
		"ploceus-person-keys": {
			`request.resource.resource != "serviceaccounts" || ("system:nodes" in request.userInfo.groups && object.spec.?boundObjectRef.?kind.orValue("") == "Pod")`,
			`request.resource.resource != "secrets" || object.?type.orValue("") != "kubernetes.io/service-account-token"`,
		},
		"ploceus-person-rolebindings": {
			`name = request.operation == "DELETE" ? oldObject.metadata.name : object.metadata.?name.orValue("")`,
			`variables.name != "developer" && !variables.name.startsWith("ploceus-") || request.operation == "DELETE" && request.userInfo.username == "system:serviceaccount:ploceus-system:server" && variables.name != "ploceus-server"`,
			`request.operation == "DELETE" || object.?subjects.orValue([]).all(s, s.kind == "ServiceAccount" && s.?namespace.orValue(request.namespace) == request.namespace)`,
		},
		"ploceus-person-sources": {
			`same = request.operation == "UPDATE" && object.spec == oldObject.spec`,
			`external = request.resource.resource == "externalsecrets"`,
			"keys = {{ (.Values.environments | default dict).variables | default dict | values | uniq | sortAlpha | toJson }}",
			"variables.same || variables.external",
			settled + `(object.spec.?secretStoreRef.?kind.orValue("") == "ClusterSecretStore" && object.spec.?secretStoreRef.?name.orValue("") == {{ (.Values.environments | default dict).secretStore | default "" | toJson }})`,
			settled + `object.spec.?data.orValue([]).all(d, !has(d.sourceRef) && d.remoteRef.key in variables.keys)`,
			settled + `object.spec.?dataFrom.orValue([]).all(d, !has(d.sourceRef) && !has(d.find) && has(d.extract) && d.extract.key in variables.keys)`,
		},
	} {
		var spec struct {
			Variables   []struct{ Name, Expression string }
			Validations []struct{ Expression, Message, Reason string }
		}
		raw, _ := json.Marshal(platform(t, "environments.yaml")["ValidatingAdmissionPolicy "+name].Spec)
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, v := range spec.Variables {
			got = append(got, v.Name+" = "+v.Expression)
		}
		for _, v := range spec.Validations {
			got = append(got, v.Expression)
			// With a reason, such as Forbidden, the server would repeat a refusal as if rights were on their way.
			if v.Message == "" || v.Reason != "" {
				t.Errorf("%s: %+v", name, v)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n%s", name, strings.Join(got, "\n"))
		}
	}
	// The probe has the label of a person, so that the policies match it, and isn't an environment.
	probe := platform(t, "environments.yaml")["Namespace ploceus-probe"]
	if want := map[string]string{"ploceus.dev/person": "none", "pod-security.kubernetes.io/enforce": "restricted"}; !maps.Equal(probe.Metadata.Labels, want) {
		t.Errorf("labels of the probe %v", probe.Metadata.Labels)
	}
}

// Catches: a closed environment in which the server can do more than record activity, so that its rights on bindings
// let it through, or in which who has rights only from inside it goes on.
func TestTheRulesOfAClosedEnvironment(t *testing.T) {
	var spec struct {
		Variables   []struct{ Name, Expression string }
		Validations []struct{ Expression, Message, Reason string }
	}
	raw, _ := json.Marshal(platform(t, "environments.yaml")["ValidatingAdmissionPolicy ploceus-closed"].Spec)
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range spec.Variables {
		got = append(got, v.Name+" = "+v.Expression)
	}
	for _, v := range spec.Validations {
		got = append(got, v.Expression)
		if v.Message != "the environment is closed; its owner or an admin of the team has to open it" || v.Reason != "" {
			t.Errorf("%+v", v)
		}
	}
	const server = `"system:serviceaccount:ploceus-system:server"`
	const asked = `authorizer.group(request.resource.group).resource(request.resource.resource).subresource(request.?subResource.orValue("")).name(request.?name.orValue("")).check(`
	want := []string{
		`may = ` + asked + `request.operation == "CREATE" ? "create" : "update").allowed()`,
		`patches = request.operation == "UPDATE" && ` + asked + `"patch").allowed()`,
		`request.userInfo.username != ` + server + ` || (request.?subResource.orValue("") == "" && request.resource.group + "/" + request.resource.resource + "/" + request.?name.orValue("") in [ "/configmaps/ploceus-activity", "/configmaps/ploceus-infra", "/configmaps/ploceus-repos", "/serviceaccounts/developer", "/limitranges/defaults", "/resourcequotas/ceiling", "rbac.authorization.k8s.io/rolebindings/ploceus-server", "rbac.authorization.k8s.io/rolebindings/developer", "rbac.authorization.k8s.io/rolebindings/ploceus-people", "networking.k8s.io/networkpolicies/ploceus-environment", "networking.k8s.io/networkpolicies/ploceus-machine", "external-secrets.io/externalsecrets/ploceus-variables"])`,
		`request.userInfo.username == ` + server + ` || "system:nodes" in request.userInfo.groups || variables.may || variables.patches`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
	probe := platform(t, "environments.yaml")["Namespace ploceus-probe-closed"]
	if want := map[string]string{"ploceus.dev/closed": "true", "pod-security.kubernetes.io/enforce": "restricted"}; !maps.Equal(probe.Metadata.Labels, want) {
		t.Errorf("labels of the probe %v", probe.Metadata.Labels)
	}
}

// Catches: a ploceus-machine that the admin of an environment can change or delete, one that the server can delete or
// can't put back, a deletion of all policies at once that passes by, or a right in one namespace that counts as one in the
// whole cluster.
func TestTheRulesOfThePolicyThatStays(t *testing.T) {
	var spec struct {
		Variables   []struct{ Name, Expression string }
		Validations []struct{ Expression, Reason string }
	}
	raw, _ := json.Marshal(platform(t, "environments.yaml")["ValidatingAdmissionPolicy ploceus-machine"].Spec)
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range spec.Variables {
		got = append(got, v.Name+" = "+v.Expression)
	}
	for _, v := range spec.Validations {
		got = append(got, v.Expression)
		if v.Reason != "" {
			t.Errorf("%+v", v)
		}
	}
	// By the object, and with no namespace: that asks for the right in the whole cluster.
	const asked = `authorizer.group("networking.k8s.io").resource("networkpolicies").name(oldObject.metadata.name).check(`
	want := []string{
		`may = ` + asked + `request.operation == "DELETE" ? "delete" : "update").allowed()`,
		`patches = request.operation == "UPDATE" && ` + asked + `"patch").allowed()`,
		`request.operation == "UPDATE" && request.userInfo.username == "system:serviceaccount:ploceus-system:server" || variables.may || variables.patches`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s", strings.Join(got, "\n"))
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

// Catches: a pod policy that lets a container keep or add NET_RAW, in any of the three lists or spelled otherwise, or
// that judges a debug container from before, which blocks every new one.
func TestTheRulesOfPods(t *testing.T) {
	var spec struct {
		Variables, Validations []struct{ Name, Expression, Message string }
	}
	all := platform(t, "environments.yaml")
	raw, _ := json.Marshal(all["ValidatingAdmissionPolicy ploceus-pods"].Spec)
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range spec.Variables {
		got = append(got, v.Name+" = "+v.Expression)
	}
	for _, v := range spec.Validations {
		got = append(got, v.Expression+" | "+v.Message)
	}
	const (
		drops = `c.?securityContext.?capabilities.?drop.orValue([])`
		keeps = `("NET_RAW" in ` + drops + ` || "ALL" in ` + drops + `) && c.?securityContext.?capabilities.?add.orValue([]).all(a, !(a.upperAscii() in ["NET_RAW", "CAP_NET_RAW", "ALL"]))`
		says  = ` | a container in an environment or in shared infra has no NET_RAW: set securityContext.capabilities.drop: [NET_RAW] on every container, and add neither NET_RAW nor ALL`
	)
	want := []string{
		`there = request.operation == "UPDATE" ? oldObject.spec.?ephemeralContainers.orValue([]).map(c, c.name) : []`,
		`request.operation != "CREATE" || object.spec.containers.all(c, ` + keeps + `)` + says,
		`request.operation != "CREATE" || object.spec.?initContainers.orValue([]).all(c, ` + keeps + `)` + says,
		`object.spec.?ephemeralContainers.orValue([]).all(c, request.operation == "UPDATE" && c.name in variables.there || ` + keeps + `)` + says,
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
	// The probe: Pod Security lets it keep NET_RAW, it is no environment, and no pod can be made there.
	probe := all["Namespace ploceus-probe-pods"]
	if want := map[string]string{"pod-security.kubernetes.io/enforce": "baseline"}; !maps.Equal(probe.Metadata.Labels, want) {
		t.Errorf("labels of the probe %v", probe.Metadata.Labels)
	}
	// The quota stands before the right: applied in this order, the server never may make a pod that stays.
	var order []string
	for _, o := range objects(t, "environments.yaml") {
		if o.Metadata.Namespace == "ploceus-probe-pods" {
			order = append(order, o.Kind)
		}
	}
	if quota, _ := json.Marshal(all["ResourceQuota none"].Spec); string(quota) != `{"hard":{"pods":"0"}}` || !slices.Equal(order, []string{"ResourceQuota", "Role", "RoleBinding"}) {
		t.Errorf("quota %s, in order %v", quota, order)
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
		`{"ports":[{"port":1234,"protocol":"TCP"}],"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-system"}},"podSelector":{"matchLabels":{"app":"buildkit"}}}]},{"to":[{"ipBlock":{"cidr":"0.0.0.0/0","except":["{{ .Values.network.pods }}{{ include ` + "`ploceus.machine.except`" + ` . }}{{ include ` + "`ploceus.closed4.after`" + ` . }}"]}}]}],` +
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

// Catches: a server that nobody can sign in to, because it wasn't given its sign-in, or asks the cluster for the time
// by a create that it has no right to.
func TestTheServerIsGivenItsSignIn(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "test")
	t.Setenv(kube.PodKubeconfig, "")
	s, err := service(nil)
	if err != nil || s.Laptop != nil || s.People == nil || s.Login == nil || s.Cluster == nil || !s.People.K.OwnClock || !s.People.K.Steady {
		t.Errorf("%v %+v", err, s)
	}
}

// Catches: a command line that gets a session without a cluster, or with what is no certificate as its authority, and a
// refusal that doesn't say what to set.
func TestWhatACommandLineIsToldOfTheCluster(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ca.crt")
	const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
	says := func(address, want string) {
		t.Helper()
		// The file is for the output of the server, not for who asks.
		if server, authority, _, _, err := cluster(address, file); server != "" || authority != "" || err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), file) {
			t.Error(server, authority, err)
		}
	}
	says("", "cluster.address in the values of the chart")
	says("https://127.0.0.1:16443", "can't read the authority")
	if err := os.WriteFile(file, []byte("MARK"), 0o600); err != nil {
		t.Fatal(err)
	}
	says("https://127.0.0.1:16443", "can't read the authority")
	if err := os.WriteFile(file, []byte(pem), 0o600); err != nil {
		t.Fatal(err)
	}
	// Catches: the scheme and the port of the settings not told beside the address, or an ill scheme told.
	if server, authority, scheme, port, err := cluster("https://127.0.0.1:16443", file); server != "https://127.0.0.1:16443" || authority != pem || err != nil ||
		scheme != config.Scheme || port != config.HTTPPort {
		t.Error(server, authority, scheme, port, err)
	}
	was := config.Scheme
	config.Scheme = "ftp"
	t.Cleanup(func() { config.Scheme = was })
	if _, _, scheme, _, _ := cluster("https://127.0.0.1:16443", file); scheme != "" {
		t.Error(scheme)
	}
}

// Catches: an account in the namespace of the people, such as that of a person's keys, that can read who is approved and
// the hashes of their sessions. The pod of the copies reads them for the backup.
func TestAnAccountOfThePeopleCantReadThem(t *testing.T) {
	for _, o := range everything(t) {
		for _, s := range o.Subjects {
			server := s == subject{"ServiceAccount", "server", "ploceus-system"}
			copies := s == subject{"ServiceAccount", "copies", "ploceus-system"} && o.Metadata.Name == "copies-people"
			one := s.Namespace == "ploceus-people" || strings.HasSuffix(s.Name, ":ploceus-people") || s.Name == "system:authenticated" || s.Name == "system:serviceaccounts"
			if o.Kind == "RoleBinding" && o.Metadata.Namespace == "ploceus-people" && !server && !copies || o.Kind == "ClusterRoleBinding" && one {
				t.Errorf("%s %s gives %+v rights there", o.Kind, o.Metadata.Name, s)
			}
		}
	}
}

// Catches: a right for the account of a person: a binding of their group or of a wider one, such as one that would let
// them make a port-forward to the server, where they could say themselves who asks.
func TestTheAccountsOfPeopleHaveNoRightsOfTheirOwn(t *testing.T) {
	var bound []string
	for _, o := range everything(t) {
		for _, s := range o.Subjects {
			if s.Namespace == "ploceus-people" || slices.Contains([]string{"system:serviceaccounts:ploceus-people", "system:serviceaccounts", "system:authenticated"}, s.Name) {
				bound = append(bound, o.Kind+" "+o.Metadata.Namespace+"/"+o.Metadata.Name+" "+o.RoleRef.Name)
			}
		}
	}
	// Every account may connect to the shared infra.
	if want := []string{"RoleBinding ploceus-shared/shared-state shared-state"}; !slices.Equal(bound, want) {
		t.Errorf("bindings %q", bound)
	}
}

// Catches: an object that opening an environment makes and the server may not write there while it is closed, so that no
// environment with it can be opened.
func TestAClosedEnvironmentTakesWhatOpensIt(t *testing.T) {
	raw, err := os.ReadFile("../lifetime/env.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := json.Marshal(platform(t, "environments.yaml")["ValidatingAdmissionPolicy ploceus-closed"].Spec)
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]string{"RoleBinding": "rbac.authorization.k8s.io/rolebindings", "NetworkPolicy": "networking.k8s.io/networkpolicies",
		"ServiceAccount": "/serviceaccounts", "LimitRange": "/limitranges", "ResourceQuota": "/resourcequotas", "ConfigMap": "/configmaps",
		"ExternalSecret": "external-secrets.io/externalsecrets"}
	made := 0
	for _, m := range regexp.MustCompile(`(?m)^kind: (\w+)\nmetadata:(?: \{name: |\n  name: )([\w-]+)`).FindAllStringSubmatch(string(raw), -1) {
		if m[1] == "Namespace" {
			continue
		}
		made++
		if want := groups[m[1]] + "/" + m[2]; groups[m[1]] == "" || !strings.Contains(string(policy), `\"`+want+`\"`) {
			t.Errorf("%s %s isn't let through", m[1], m[2])
		}
	}
	if made != 10 {
		t.Errorf("%d objects read from the template", made)
	}
}

// Catches: the account of the shared infra bound beside ploceus-shared or in the whole cluster, another one bound there
// with it, one that tend removes as that of an environment that is gone, a namespace that takes privileged pods, and one
// whose pods and Ingresses the webhook doesn't see, or whose volumes it changes.
func TestTheSharedInfraHasAnAccountOfItsOwn(t *testing.T) {
	var bound []string
	for _, o := range everything(t) {
		if slices.ContainsFunc(o.Subjects, func(s subject) bool { return s.Name == "shared-infra" }) {
			bound = append(bound, o.Kind+" "+o.Metadata.Namespace+"/"+o.RoleRef.Name+" "+o.Subjects[0].Namespace)
			if len(o.Subjects) != 1 {
				t.Errorf("subjects %+v", o.Subjects)
			}
		}
	}
	if !slices.Equal(bound, []string{"RoleBinding ploceus-shared/admin ploceus-builds"}) {
		t.Errorf("bound %v", bound)
	}
	all := platform(t, "ploceus.yaml")
	account, there := all["ServiceAccount shared-infra"]
	if !there || account.Metadata.Namespace != "ploceus-builds" || len(account.Metadata.Labels) != 0 {
		t.Errorf("account %+v", account.Metadata)
	}
	if labels := all["Namespace ploceus-shared"].Metadata.Labels; !maps.Equal(labels, map[string]string{"pod-security.kubernetes.io/enforce": "baseline"}) {
		t.Errorf("labels %v", labels)
	}
	raw, err := os.ReadFile(templates + "ploceus.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var hooks []map[string]any
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var o struct {
			Kind     string
			Webhooks []map[string]any
		}
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatal(err)
		}
		if o.Kind == "MutatingWebhookConfiguration" {
			hooks = o.Webhooks
		}
	}
	if len(hooks) != 2 {
		t.Fatalf("%d webhooks", len(hooks))
	}
	got, err := json.Marshal(hooks[1])
	if err != nil {
		t.Fatal(err)
	}
	first, err := json.Marshal([]any{hooks[0]["clientConfig"], hooks[0]["failurePolicy"]})
	if err != nil {
		t.Fatal(err)
	}
	same, err := json.Marshal([]any{hooks[1]["clientConfig"], hooks[1]["failurePolicy"]})
	if err != nil || string(first) != string(same) {
		t.Errorf("%s, not %s", same, first)
	}
	want := `{"admissionReviewVersions":["v1"],"clientConfig":{"caBundle":"{{ .Values.certificates.webhook.ca | b64enc }}","service":{"name":"webhook","namespace":"ploceus-system","path":"/mutate"}},` +
		`"failurePolicy":"Fail","name":"mutate-shared.ploceus.dev","namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ploceus-shared"}},"reinvocationPolicy":"IfNeeded",` +
		`"rules":[{"apiGroups":["networking.k8s.io"],"apiVersions":["v1"],"operations":["CREATE","UPDATE"],"resources":["ingresses"]},` +
		`{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE"],"resources":["pods"]},` +
		`{"apiGroups":[""],"apiVersions":["v1"],"operations":["UPDATE"],"resources":["pods/ephemeralcontainers"]}],` +
		`"sideEffects":"None","timeoutSeconds":5}`
	if string(got) != want {
		t.Errorf("%s", got)
	}
}
