package address

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/machine"
)

const (
	domain    = "dev.example"
	there     = "http://ui.dev.example"
	readPods  = "get -o json pods --all-namespaces"
	readKinds = "api-resources -o name"
	readRole  = "get -o json clusterrole admin"
	readProxy = "-n kube-system get -o json deployments,daemonsets -l app.kubernetes.io/name=traefik"
	readOwn   = "get -o json networkpolicies --all-namespaces --field-selector metadata.name=ploceus-environment"
)

var policies = []string{"ploceus-services", "ploceus-pods", "ploceus-ingresses"}

const readShared = "get namespace ploceus-shared --ignore-not-found -o name"

func items(objects ...string) string { return `{"items":[` + strings.Join(objects, ",") + `]}` }

func object(kind, ns, name, spec string) string {
	return `{"kind":"` + kind + `","metadata":{"namespace":"` + ns + `","name":"` + name + `"},"spec":` + spec + `}`
}

func server(port string) string {
	return `{"spec":{"template":{"spec":{"containers":[{"name":"server","env":[{"name":"PLOCEUS_DOMAIN","value":"` + domain + `"},{"name":"PLOCEUS_HTTP_PORT"` + port + `}]}]}}}}`
}

const podLabels = `{"app.kubernetes.io/name":"traefik","app.kubernetes.io/instance":"traefik-kube-system"}`

func traefik(args ...string) string {
	return items(`{"kind":"Deployment","metadata":{"namespace":"kube-system","name":"traefik"},"spec":{"template":{"metadata":{"labels":` + podLabels + `},"spec":{"containers":[` +
		`{"name":"traefik","args":["--entryPoints.web.address=:8000/tcp","--entryPoints.websecure.address=:8443/tcp"` + quote(args) + `]}]}}}}`)
}

func quote(args []string) (s string) {
	for _, a := range args {
		s += `,"` + a + `"`
	}
	return s
}

func rule(verbs ...string) string {
	return `{"rules":[{"apiGroups":[""],"resources":["endpoints","pods"],"verbs":["` + strings.Join(verbs, `","`) + `"]}]}`
}

// ofTheMachines is the list of the policies of these namespaces on a cluster without network.machine and network.dns.
func ofTheMachines(namespaces ...string) string {
	var all []string
	for _, ns := range namespaces {
		raw, err := machine.Object(ns, machine.Settings{})
		if err != nil {
			panic(err)
		}
		all = append(all, string(raw))
	}
	return items(all...)
}

// clean is a cluster with one environment, demo, and nothing in the way: what each read answers, by its arguments.
func clean() map[string]string {
	binding := func(p string) string {
		return `{"metadata":{"name":"` + p + `"},"spec":{"policyName":"` + p + `","validationActions":["Deny"]}}`
	}
	return map[string]string{
		"-n ploceus-system get -o json configmap server-deploys":                                      `{"data":{}}`,
		"get -o json networkpolicies --all-namespaces --field-selector metadata.name=ploceus-machine": ofTheMachines("ploceus-shared", "demo", "gateway", "apart", "empty", "new", "none", "old", "wider"),
		"-n ploceus-system get -o json statefulset server":                                            server(`,"value":":18088"`),
		"-n ploceus-system get -o json configmap ploceus-login":                                       `{"data":{"login.yaml":"address: http://127.0.0.1:18091"}}`,
		readShared: "namespace/ploceus-shared\n",
		"get -o json validatingadmissionpolicies.admissionregistration.k8s.io": items(`{"metadata":{"name":"ploceus-services"}}`, `{"metadata":{"name":"ploceus-pods"}}`,
			`{"metadata":{"name":"ploceus-ingresses"}}`),
		"get -o json validatingadmissionpolicybindings.admissionregistration.k8s.io": items(binding("ploceus-services"), binding("ploceus-pods"), binding("ploceus-ingresses"),
			strings.Replace(binding("ploceus-pods"), `"name":"ploceus-pods"`, `"name":"ploceus-pods-shared"`, 1),
			strings.Replace(binding("ploceus-ingresses"), `"name":"ploceus-ingresses"`, `"name":"ploceus-ingresses-shared"`, 1)),
		"get -o json namespaces -l ploceus.dev/env":                         items(`{"metadata":{"name":"demo"}}`),
		"get -o json ingresses.networking.k8s.io --all-namespaces":          items(),
		"get -o json services --all-namespaces":                             items(),
		readPods:                                                            items(),
		readKinds:                                                           "pods\nservices\ningressroutes.traefik.io\ningressroutetcps.traefik.io\ngateways.gateway.networking.k8s.io\nhttproutes.gateway.networking.k8s.io\n",
		"get -o json ingressroutes.traefik.io --all-namespaces":             items(),
		"get -o json ingressroutetcps.traefik.io --all-namespaces":          items(),
		"get -o json gateways.gateway.networking.k8s.io --all-namespaces":   items(),
		"get -o json httproutes.gateway.networking.k8s.io --all-namespaces": items(),
		"get -o json networkpolicies --all-namespaces":                      items(),
		readOwn:   items(),
		readRole:  rule("get", "list", "watch"),
		readProxy: traefik(),
	}
}

func file(args string) string { return regexp.MustCompile(`[^A-Za-z0-9.]`).ReplaceAllString(args, "_") }

// check runs the check against a kubectl that answers the reads it is given and fails on every other call.
func check(t *testing.T, address string, answers map[string]string) (lines []string, calls string, err error) {
	t.Helper()
	logged := kubetest.Kubectl(t, "false")
	dir := os.Getenv("PLOCEUS_HOME")
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in *jsonpath=*server*) printf https://127.0.0.1:1; exit;; esac
f=$(printf %s "$*" | tr -c 'A-Za-z0-9.' _)
if [ -f "$f" ]; then cat "$f"; exit; fi
echo "Error from server (NotFound): $*" >&2; exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for args, answer := range answers {
		if err := os.WriteFile(filepath.Join(dir, file(args)), []byte(answer), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	err = Check(&out, address, policies)
	return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"), logged(), err
}

// named are the objects of the lines, without the first one, which says the address.
func named(lines []string) (all []string) {
	for _, line := range lines[1:] {
		object, _, _ := strings.Cut(line, ":")
		all = append(all, object)
	}
	slices.Sort(all)
	return all
}

func expect(t *testing.T, lines []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := named(lines); !slices.Equal(got, want) {
		t.Errorf("want %q\n%s", want, strings.Join(lines, "\n"))
	}
}

// Catches: a filter that never matches or always does; then every other check passes or fails for nothing.
func TestACleanClusterGivesNothing(t *testing.T) {
	lines, _, err := check(t, "", clean())
	want := []string{"address: http://ui.dev.example:18088", "nothing is in the way of the address"}
	if err != nil || !slices.Equal(lines, want) {
		t.Errorf("%v %q", err, lines)
	}
}

// to is the spec of an Ingress with one rule for a host, or without a host.
func to(host string) string { return ingressSpec(host, "/", "web") }

func ingressSpec(host, path, service string) string {
	if host != "" {
		host = `"host":"` + host + `",`
	}
	return `{"rules":[{` + host + `"http":{"paths":[{"path":"` + path + `","backend":{"service":{"name":"` + service + `"}}}]}}]}`
}

// Catches: only environments looked at, so that one in kube-system stays unseen; a wildcard, a name below, a rule
// without a host or a default backend that passes; the Ingress of the server itself named, or one that only looks
// like it.
func TestIngressesThatTakeTheAddress(t *testing.T) {
	c := clean()
	ingress := func(ns, name, spec string) string { return object("Ingress", ns, name, spec) }
	c["get -o json ingresses.networking.k8s.io --all-namespaces"] = items(
		ingress("kube-system", "same", to("ui.dev.example")),
		ingress("tools", "wildcard", to("*.dev.example")),
		ingress("tools", "below", to("a.ui.dev.example")),
		ingress("tools", "nohost", to("")),
		ingress("tools", "default", `{"defaultBackend":{"service":{"name":"web"}}}`),
		ingress("tools", "server", ingressSpec("ui.dev.example", "/", "server")),
		ingress("ploceus-system", "other", ingressSpec("ui.dev.example", "/", "web")),
		ingress("ploceus-system", "both", `{"defaultBackend":{"service":{"name":"web"}},`+ingressSpec("ui.dev.example", "/", "server")[1:]),
		ingress("ploceus-system", "server", ingressSpec("ui.dev.example", "/", "server")),
		// No host of the address: another name, a wildcard of one label that doesn't reach it, a name beside it.
		ingress("tools", "other", to("tools.dev.example")),
		ingress("tools", "narrow", to("*.tools.dev.example")),
		ingress("tools", "wide", to("*.example")),
		ingress("tools", "beside", to("xui.dev.example")),
	)
	lines, _, err := check(t, "HTTP://UI.Dev.Example.:443", c)
	expect(t, lines, "Ingress kube-system/same", "Ingress tools/wildcard", "Ingress tools/below", "Ingress tools/nohost",
		"Ingress tools/default", "Ingress tools/server", "Ingress ploceus-system/other", "Ingress ploceus-system/both")
	if err == nil {
		t.Error("no error")
	}
}

// Catches: the check and the policies drifting apart: what the API server takes or refuses in an environment, as the
// end-to-end checks ask it, is left or named here.
func TestTheRulesOfThePoliciesHold(t *testing.T) {
	const own = "x-demo.dev.example"
	annotated := func(key, value, spec string) string {
		return `{"kind":"Ingress","metadata":{"namespace":"demo","name":"NAME","annotations":{"` + key + `":"` + value + `"}},"spec":` + spec + `}`
	}
	ingress := func(spec string) string { return object("Ingress", "demo", "NAME", spec) }
	tls := func(hosts string) string { return `{"tls":[{"hosts":[` + hosts + `]}],` + to(own)[1:] }
	const router = "traefik.ingress.kubernetes.io/router."
	ingresses := []struct {
		name, object string
		taken        bool
	}{
		{"own", ingress(to(own)), true},
		{"tls", annotated(router+"entrypoints", "web,websecure", tls(`"`+own+`"`)), true},
		{"routertls", annotated(router+"tls", "true", to(own)), true},
		{"elsewhere", annotated("nginx.ingress.kubernetes.io/priority", "1", to(own)), true},
		{"page", ingress(to("ui.dev.example")), false},
		{"signin", ingress(to("login.dev.example")), false},
		{"wildcard", ingress(to("*.dev.example")), false},
		{"other", ingress(to("x-next.dev.example")), false},
		{"nolabel", ingress(to("-demo.dev.example")), false},
		{"deeper", ingress(to("a.x-demo.dev.example")), false},
		{"nohost", ingress(to("")), false},
		{"default", ingress(`{"defaultBackend":{"service":{"name":"plain"}},` + to(own)[1:]), false},
		{"tlsother", ingress(tls(`"ui.dev.example"`)), false},
		{"tlsnone", ingress(tls("")), false},
		{"matcher", annotated(router+"pathmatcher", "PathRegexp", to(own)), false},
		{"priority", annotated(router+"priority", "1000", to(own)), false},
		{"entrypoint", annotated(router+"entrypoints", "traefik", to(own)), false},
		{"backtick", ingress(ingressSpec(own, "/a`b", "web")), false},
		{"relative", ingress(ingressSpec(own, "a", "web")), false},
	}
	services := []struct {
		name, spec string
		taken      bool
	}{
		{"plain", `{"type":"ClusterIP"}`, true},
		{"external", `{"type":"ExternalName"}`, true},
		{"address", `{"type":"ClusterIP","externalIPs":["192.0.2.1"]}`, false},
		{"balancer", `{"type":"LoadBalancer"}`, false},
		{"node", `{"type":"NodePort"}`, false},
	}
	var objects, outward, want []string
	for _, i := range ingresses {
		objects = append(objects, strings.Replace(i.object, "NAME", i.name, 1))
		if !i.taken {
			want = append(want, "Ingress demo/"+i.name)
		}
	}
	for _, s := range services {
		outward = append(outward, object("Service", "demo", s.name, s.spec))
		// Outside environments the policy doesn't hold.
		outward = append(outward, object("Service", "tools", s.name, s.spec))
		if !s.taken {
			want = append(want, "Service demo/"+s.name)
		}
	}
	c := clean()
	c["get -o json ingresses.networking.k8s.io --all-namespaces"] = items(objects...)
	c["get -o json services --all-namespaces"] = items(outward...)
	lines, _, _ := check(t, "http://tool.elsewhere.example", c)
	// Without a host or with a default backend an Ingress is named everywhere, and a wildcard that doesn't reach the
	// address only in an environment.
	expect(t, lines, want...)

	all := strings.Join(lines, "\n")
	for _, say := range []string{"router.priority, which isn't taken", "router.entrypoints with a value that isn't taken"} {
		if !strings.Contains(all, say) {
			t.Error("not said:", say)
		}
	}

	chart, err := os.ReadFile("../../platform/chart/templates/environments.yaml")
	if err != nil {
		t.Fatal(err)
	}
	said := []string{`matches("` + ownName.String() + `")`, `matches("` + plainPath.String() + `")`, `["ClusterIP", "ExternalName"]`}
	for key, values := range annotations {
		said = append(said, strings.TrimPrefix(key, "traefik.ingress.kubernetes.io/")+`" && object.metadata.annotations[k] in ["`+strings.Join(values, `", "`)+`"]`)
	}
	for _, s := range said {
		if !strings.Contains(string(chart), s) {
			t.Error("the policies no longer say", s)
		}
	}
	// A rule more is one that the check doesn't know.
	for policy, rules := range map[string]int{"ploceus-ingresses": 5, "ploceus-services": 2, "ploceus-pods": 3} {
		_, after, _ := strings.Cut(string(chart), "kind: ValidatingAdmissionPolicy\nmetadata: {name: "+policy+"}\n")
		body, _, _ := strings.Cut(after, "\n---\n")
		_, validations, _ := strings.Cut(body, "  validations:\n")
		if got := strings.Count(validations, "- expression:"); got != rules {
			t.Errorf("%s has %d validations, the check knows %d", policy, got, rules)
		}
	}
}

// Catches: a cluster that nobody could read passing as clean; a read that fails and stops the rest; a kind that the
// cluster doesn't have taken for a failure.
func TestWhatCantBeReadIsNotClean(t *testing.T) {
	old := object("Service", "demo", "old", `{"type":"NodePort"}`)
	for name, c := range map[string]struct {
		args, answer, said string
	}{
		"a read that fails":       {readPods, "", "the pods"},
		"an answer without list":  {readPods, `{"kind":"Status"}`, "the pods"},
		"no settings of sign-in":  {"-n ploceus-system get -o json configmap ploceus-login", "", "the settings of sign-in"},
		"no settings of a server": {"-n ploceus-system get -o json statefulset server", "", "the domain and port"},
		"a server without domain": {"-n ploceus-system get -o json statefulset server", `{"spec":{}}`, "the domain and port"},
		"no shared infra":         {readShared, "", "the namespace ploceus-shared"},
		"no environments":         {"get -o json namespaces -l ploceus.dev/env", "", "the environments"},
		"no kinds":                {readKinds, "", "all kinds of objects"},
		"routes":                  {"get -o json ingressroutes.traefik.io --all-namespaces", "", "the ingressroutes.traefik.io"},
		"no role":                 {readRole, "", "the ClusterRole admin"},
		"no Traefik":              {readProxy, items(), "the settings of Traefik"},
		"no policies":             {"get -o json validatingadmissionpolicies.admissionregistration.k8s.io", "", "the admission policies"},
		"no bindings":             {"get -o json validatingadmissionpolicybindings.admissionregistration.k8s.io", "", "the bindings"},
	} {
		cluster := clean()
		cluster["get -o json services --all-namespaces"] = items(old)
		// One that is right: without the domain nothing says that it isn't.
		cluster["get -o json ingresses.networking.k8s.io --all-namespaces"] = items(object("Ingress", "demo", "own", to("x-demo.dev.example")))
		if c.answer == "" {
			delete(cluster, c.args)
		} else {
			cluster[c.args] = c.answer
		}
		// Without an address, so that the settings of sign-in are read too.
		lines, _, err := check(t, "", cluster)
		all := strings.Join(lines, "\n")
		// Without the environments nothing tells whose the Service is.
		if err == nil || !strings.Contains(all, "couldn't read "+c.said) || strings.Contains(all, "nothing is in the way") ||
			name != "no environments" && !strings.Contains(all, "Service demo/old") || strings.Contains(all, "isn't there") || strings.Contains(all, "Ingress ") {
			t.Errorf("%s: %v\n%s", name, err, all)
		}
		// Nothing but the read itself in the way, and still no success.
		cluster["get -o json services --all-namespaces"] = items()
		if lines, _, err := check(t, "", cluster); err == nil || strings.Contains(strings.Join(lines, "\n"), "nothing is in the way") {
			t.Errorf("%s alone: %v\n%s", name, err, strings.Join(lines, "\n"))
		}
	}
}

// Catches: every admin named, or the one that matters missed; a pod with NET_RAW missed in a later container, or one
// named that runs no more or has no environment; a restart that names the wrong thing.
func TestPodsAndAdmin(t *testing.T) {
	const dropped = `{"name":"ok","securityContext":{"capabilities":{"drop":["NET_RAW"]}}}`
	pod := func(ns, name, extra, spec, phase string) string {
		return `{"kind":"Pod","metadata":{"namespace":"` + ns + `","name":"` + name + `"` + extra + `},"spec":` + spec + `,"status":{"phase":"` + phase + `"}}`
	}
	owned := `,"labels":{"pod-template-hash":"5d9"},"ownerReferences":[{"kind":"ReplicaSet","name":"web-5d9","controller":true}]`
	c := clean()
	c[readPods] = items(
		pod("demo", "web-5d9-x", owned, `{"containers":[{"name":"web"}]}`, "Running"),
		pod("demo", "nightly-1-x", `,"ownerReferences":[{"kind":"Job","name":"nightly-1","controller":true}]`, `{"containers":[{"name":"c"}]}`, "Running"),
		pod("demo", "agent-x", `,"ownerReferences":[{"kind":"DaemonSet","name":"agent","controller":true}]`, `{"containers":[{"name":"c"}]}`, "Running"),
		pod("demo", "init", "", `{"containers":[`+dropped+`],"initContainers":[{"name":"first"}]}`, "Pending"),
		pod("demo", "debug", "", `{"containers":[`+dropped+`],"ephemeralContainers":[{"name":"d"}]}`, "Running"),
		pod("demo", "asks", "", `{"containers":[{"name":"c","securityContext":{"capabilities":{"drop":["ALL"],"add":["net_raw"]}}}]}`, "Running"),
		pod("demo", "fine", "", `{"containers":[`+dropped+`,{"name":"all","securityContext":{"capabilities":{"drop":["ALL"]}}}]}`, "Running"),
		pod("demo", "done", "", `{"containers":[{"name":"c"}]}`, "Succeeded"),
		pod("demo", "failed", "", `{"containers":[{"name":"c"}]}`, "Failed"),
		pod("tools", "elsewhere", "", `{"containers":[{"name":"c"}]}`, "Running"),
	)
	c[readRole] = rule("get", "patch")
	lines, _, _ := check(t, there, c)
	expect(t, lines, "Pod demo/web-5d9-x", "Pod demo/init", "Pod demo/debug", "Pod demo/asks", "Pod demo/nightly-1-x", "Pod demo/agent-x", "ClusterRole admin")
	all := strings.Join(lines, "\n")
	for _, say := range []string{
		"kubectl -n demo rollout restart deployment/web",
		"kubectl -n demo rollout restart daemonset/agent",
		"its Job nightly-1 makes a new pod",
		"take NET_RAW and ALL out of capabilities.add",
		"it has no controller: delete it",
		"may write endpoints;",
	} {
		if !strings.Contains(all, say) {
			t.Errorf("not said: %s\n%s", say, all)
		}
	}
	for verbs, rules := range map[string]string{
		"every verb of everything": `{"rules":[{"apiGroups":["*"],"resources":["*"],"verbs":["*"]}]}`,
		"slices":                   `{"rules":[{"apiGroups":["discovery.k8s.io"],"resources":["endpointslices"],"verbs":["create"]}]}`,
		"a route of Gateway":       `{"rules":[{"apiGroups":["gateway.networking.k8s.io"],"resources":["httproutes"],"verbs":["update"]}]}`,
		"a route of Traefik":       `{"rules":[{"apiGroups":["traefik.io"],"resources":["ingressroutes"],"verbs":["patch"]}]}`,
	} {
		c := clean()
		c[readRole] = rules
		lines, _, _ := check(t, there, c)
		if !slices.Equal(named(lines), []string{"ClusterRole admin"}) {
			t.Errorf("%s: %q", verbs, lines)
		}
	}
}

// Catches: the wrong container or argument read, so that a clean cluster reports a hole or a hole stays unseen.
func TestTraefikThatTakesExternalNames(t *testing.T) {
	for arg, named := range map[string]bool{
		"--providers.kubernetesingress.allowExternalNameServices=true":  true,
		"--providers.kubernetescrd.allowexternalnameservices":           true,
		"--providers.kubernetesingress.allowExternalNameServices=false": false,
		"--providers.kubernetesingress.allowEmptyServices=true":         false,
	} {
		c := clean()
		c[readProxy] = traefik(arg)
		lines, _, err := check(t, there, c)
		all := strings.Join(lines, "\n")
		if named != (err != nil) || named != strings.Contains(all, "Deployment kube-system/traefik: has "+arg) {
			t.Errorf("%s: %v\n%s", arg, err, all)
		}
	}
	// A container beside it is not Traefik.
	c := clean()
	c[readProxy] = strings.Replace(traefik(), `"containers":[`, `"containers":[{"name":"beside","args":["--providers.kubernetescrd.allowExternalNameServices"]},`, 1)
	if lines, _, err := check(t, there, c); err != nil {
		t.Errorf("%v %q", err, lines)
	}
}

// Catches: the dashboard of Traefik named, so that a k3s cluster is never clean; a route for the address, or one in
// an environment, that passes because of the entry point, the host or the form of its rule.
func TestRoutes(t *testing.T) {
	match := func(ns, name, entry, rule string) string {
		return object("IngressRoute", ns, name, `{"entryPoints":[`+entry+`],"routes":[{"match":"`+strings.ReplaceAll(rule, `"`, `\"`)+`"}]}`)
	}
	listener := func(name, extra string) string {
		return object("Gateway", "tools", name, `{"listeners":[{`+extra+`}]}`)
	}
	hosts := func(name, list string) string {
		return object("HTTPRoute", "tools", name, `{"hostnames":[`+list+`]}`)
	}
	c := clean()
	c["get -o json ingressroutes.traefik.io --all-namespaces"] = items(
		match("kube-system", "dashboard", `"traefik"`, "PathPrefix(`/dashboard`)"),
		match("tools", "other", `"web"`, "Host(`tools.dev.example`) && PathPrefix(`/a&&b`)"),
		match("tools", "host", `"web"`, "Host(`UI.dev.example`)"),
		match("tools", "below", `"websecure"`, "Host(`tools.dev.example`, `a.ui.dev.example`)"),
		match("tools", "noentry", ``, "PathPrefix(`/`)"),
		match("tools", "or", `"web"`, "Host(`tools.dev.example`) || PathPrefix(`/`)"),
		match("tools", "not", `"web"`, "!Host(`tools.dev.example`)"),
		match("tools", "regexp", `"web"`, "HostRegexp(`.+`)"),
		match("demo", "inside", `"traefik"`, "Host(`x-demo.dev.example`)"),
		match("tools", "template", `"web"`, "Host(`{any}.example`)"),
	)
	tcp := func(name, rule string) string {
		return object("IngressRouteTCP", "tools", name, `{"entryPoints":["websecure"],"routes":[{"match":"`+rule+`"}]}`)
	}
	c["get -o json ingressroutetcps.traefik.io --all-namespaces"] = items(
		tcp("every", "HostSNI(`*`)"), tcp("one", "HostSNI(`tools.dev.example`)"),
	)
	c["get -o json gateways.gateway.networking.k8s.io --all-namespaces"] = items(
		listener("web", `"port":8000`),
		listener("plain", `"port":80`),
		listener("elsewhere", `"port":9000`),
		listener("hosted", `"port":8000,"hostname":"*.tools.dev.example"`),
		listener("covering", `"port":8443,"hostname":"*.example"`),
	)
	c["get -o json httproutes.gateway.networking.k8s.io --all-namespaces"] = items(
		hosts("any", ``), hosts("covering", `"*.example"`), hosts("other", `"tools.dev.example"`),
	)
	lines, _, _ := check(t, there, c)
	expect(t, lines, "IngressRoute tools/host", "IngressRoute tools/below", "IngressRoute tools/noentry", "IngressRoute tools/or",
		"IngressRoute tools/not", "IngressRoute tools/regexp", "IngressRoute demo/inside", "IngressRoute tools/template", "IngressRouteTCP tools/every",
		"Gateway tools/web", "Gateway tools/plain", "Gateway tools/covering", "HTTPRoute tools/any", "HTTPRoute tools/covering")
}

// Catches: a policy that is gone, or that only warns, taken for one that holds; the binding of the probe taken for
// that of the environments.
func TestThePoliciesHaveToDeny(t *testing.T) {
	c := clean()
	c[readShared] = ""
	c["get -o json validatingadmissionpolicies.admissionregistration.k8s.io"] = items(`{"metadata":{"name":"ploceus-pods"}}`, `{"metadata":{"name":"ploceus-ingresses"}}`)
	c["get -o json validatingadmissionpolicybindings.admissionregistration.k8s.io"] = items(
		`{"metadata":{"name":"ploceus-services-probe"},"spec":{"policyName":"ploceus-services","validationActions":["Deny"]}}`,
		`{"metadata":{"name":"ploceus-pods"},"spec":{"policyName":"ploceus-pods","validationActions":["Audit"]}}`,
		`{"metadata":{"name":"ploceus-ingresses"},"spec":{"policyName":"ploceus-ingresses","validationActions":["Deny"]}}`)
	lines, _, _ := check(t, there, c)
	expect(t, lines, "ValidatingAdmissionPolicy ploceus-services", "ValidatingAdmissionPolicyBinding ploceus-services",
		"ValidatingAdmissionPolicyBinding ploceus-pods")
}

// Catches: another address looked at than the server gets: that of a sign-in on this machine, a port that is lost or
// made up, or the domain of the machine that runs the check.
func TestWhichAddress(t *testing.T) {
	const signIn = "-n ploceus-system get -o json configmap ploceus-login"
	for name, c := range map[string]struct{ given, login, port, want string }{
		"given":              {"ploceus.example:8443", "address: https://named.example", `,"value":":18088"`, "ploceus.example:8443"},
		"a named sign-in":    {"", "address: https://named.example", `,"value":":18088"`, "https://named.example"},
		"one of the machine": {"", "address: http://localhost:18091", `,"value":":18088"`, "http://ui.dev.example:18088"},
		"none, on port 80":   {"", "{}", ``, "http://ui.dev.example"},
	} {
		cluster := clean()
		cluster[signIn] = `{"data":{"login.yaml":"` + c.login + `"}}`
		cluster["-n ploceus-system get -o json statefulset server"] = server(c.port)
		lines, _, err := check(t, c.given, cluster)
		if err != nil || lines[0] != "address: "+c.want {
			t.Errorf("%s: %v %q", name, err, lines)
		}
	}
	if _, _, err := check(t, "http://", clean()); err == nil || !strings.Contains(err.Error(), "is not an address") {
		t.Error(err)
	}
}

// Catches: a check that changes what it finds, or that needs rights it hasn't got, such as the try of a create.
func TestItOnlyReads(t *testing.T) {
	c := clean()
	c[readPods] = items(`{"kind":"Pod","metadata":{"namespace":"demo","name":"p"},"spec":{"containers":[{"name":"c"}]}}`)
	c[readRole] = rule("create")
	c[readProxy] = traefik("--providers.kubernetescrd.allowExternalNameServices")
	_, calls, _ := check(t, "", c)
	for _, line := range strings.Split(strings.TrimSpace(calls), "\n") {
		words := strings.Fields(line)
		if slices.ContainsFunc(words, func(w string) bool {
			return slices.Contains([]string{"create", "apply", "patch", "delete", "replace", "label", "annotate"}, w) || strings.HasPrefix(w, "--dry-run")
		}) || !slices.ContainsFunc(words, func(w string) bool { return w == "get" || w == "api-resources" || w == "view" }) {
			t.Error(line)
		}
	}
}

// Catches: what somebody wrote in the cluster printed as it is, so that it makes lines of its own or steers the terminal.
func TestWhatIsPrintedIsOneLine(t *testing.T) {
	c := clean()
	c["get -o json services --all-namespaces"] = items(object("Service", "demo", "s", `{"type":"ClusterIP","externalIPs":["a\nnothing\u001b[2J"]}`))
	lines, _, _ := check(t, there, c)
	if len(lines) != 2 || strings.ContainsRune(lines[1], 0x1b) {
		t.Errorf("%q", lines)
	}
}

// Catches: a check by who has no key of a cluster admin that says nothing of why it can't.
func TestItIsForClusterAdmins(t *testing.T) {
	kubetest.Kubectl(t, "false")
	if err := os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := Check(&strings.Builder{}, there, policies); err == nil || !strings.Contains(err.Error(), "is for cluster admins") {
		t.Error(err)
	}
}

// Catches: an environment that reaches the page by way of the machine and isn't named, a right one that is, and a
// Traefik that doesn't say who asks.
func TestTheWayByTheMachine(t *testing.T) {
	const (
		settings = "-n ploceus-system get -o json configmap server-deploys"
		policies = "get -o json networkpolicies --all-namespaces --field-selector metadata.name=ploceus-machine"
		services = "get -o json services --all-namespaces"
	)
	at, err := machine.Parse("192.168.65.254:18088", "")
	if err != nil {
		t.Fatal(err)
	}
	policy := func(ns string) string {
		raw, err := machine.Object(ns, at)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	traefikService := func(how string) string {
		return items(`{"metadata":{"namespace":"kube-system","name":"traefik","labels":{"app.kubernetes.io/name":"traefik"}},"spec":{"selector":{"app.kubernetes.io/name":"traefik","app.kubernetes.io/instance":"traefik-kube-system"},"type":"LoadBalancer","externalTrafficPolicy":"` + how + `"}}`)
	}
	cluster := clean()
	cluster["get -o json namespaces -l ploceus.dev/env"] = items(`{"metadata":{"name":"right"}}`, `{"metadata":{"name":"without"}}`,
		`{"metadata":{"name":"changed"}}`, `{"metadata":{"name":"going","deletionTimestamp":"2030-01-01T00:00:00Z"}}`)
	cluster[settings] = `{"data":{"PLOCEUS_MACHINE":"192.168.65.254:18088"}}`
	cluster[policies] = items(policy("ploceus-shared"), policy("right"), strings.Replace(policy("changed"), `"podSelector":{}`, `"podSelector":{"matchLabels":{"a":"b"}}`, 1))
	cluster[services] = traefikService("Cluster")
	lines, _, err := check(t, "", cluster)
	if err == nil {
		t.Error("it passes")
	}
	expect(t, lines, "Namespace changed", "Namespace without", "Service kube-system/traefik")
	if !strings.Contains(strings.Join(lines, "\n"), "that they shouldn't, and the page at 192.168.65.254:18088; ") {
		t.Errorf("the page isn't named: %q", lines)
	}

	cluster[services] = traefikService("Local")
	cluster[policies] = items(policy("ploceus-shared"), policy("right"), policy("without"), policy("changed"))
	if lines, _, err := check(t, "", cluster); err != nil {
		t.Errorf("all is right: %v %q", err, lines)
	}
	// A cluster without such a way needs the policy too, and is told of no page.
	cluster[settings], cluster[policies] = `{"data":{}}`, items()
	lines, _, err = check(t, "", cluster)
	all := strings.Join(lines, "\n")
	if err == nil || !strings.Contains(all, "Namespace right: has no NetworkPolicy ploceus-machine, so its pods may reach addresses of the machine that they shouldn't; ") ||
		strings.Contains(all, "the page at") {
		t.Errorf("without the value: %v %q", err, lines)
	}
	// The addresses of network.dns are part of the policy.
	cluster[settings] = `{"data":{"PLOCEUS_DNS":"169.254.10.11"}}`
	withDNS, err := machine.Parse("", "169.254.10.11")
	if err != nil {
		t.Fatal(err)
	}
	var right []string
	for _, ns := range []string{"ploceus-shared", "right", "without", "changed"} {
		raw, err := machine.Object(ns, withDNS)
		if err != nil {
			t.Fatal(err)
		}
		right = append(right, string(raw))
	}
	cluster[policies] = items(right...)
	if lines, _, err := check(t, "", cluster); err != nil {
		t.Errorf("with network.dns: %v %q", err, lines)
	}
	// Settings that can't be read give no word about policies.
	cluster[settings] = "nonsense"
	if lines, calls, err := check(t, "", cluster); err == nil || strings.Contains(calls, "metadata.name=ploceus-machine") {
		t.Errorf("unreadable settings: %v %q", err, lines)
	}
	// What can't be read isn't taken to be right.
	cluster[settings] = `{"data":{"PLOCEUS_MACHINE":"nonsense"}}`
	if _, _, err := check(t, "", cluster); err == nil {
		t.Error("a value that isn't an address passes")
	}
	cluster[settings] = `{"data":{"PLOCEUS_MACHINE":"192.168.65.254:18088"}}`
	delete(cluster, policies)
	if lines, _, err := check(t, "", cluster); err == nil || !strings.Contains(strings.Join(lines, "\n"), "couldn't read the NetworkPolicies ploceus-machine") ||
		strings.Contains(strings.Join(lines, "\n"), "Namespace ") {
		t.Errorf("policies that can't be read: %v %q", err, lines)
	}
}

// Catches: a path that only an environment is told of, although Traefik reads one of any namespace as a rule of its own.
func TestAPathWithOtherCharactersIsInTheWay(t *testing.T) {
	cluster := clean()
	cluster["get -o json ingresses.networking.k8s.io --all-namespaces"] = items(
		object("Ingress", "tools", "odd", ingressSpec("tools.invalid", "/a)||Host(`ui.dev.example`", "web")),
		object("Ingress", "tools", "plain", ingressSpec("tools.invalid", "/a/b.c", "web")))
	lines, _, _ := check(t, "", cluster)
	expect(t, lines, "Ingress tools/odd")
}

// Catches: an address that opens past a pod or an Ingress of the shared infra, or while its bindings or its policy of the
// machine are gone; and a cluster without shared infra that is told of what it can't have.
func TestTheSharedInfraIsLookedAtToo(t *testing.T) {
	const (
		settings = "-n ploceus-system get -o json configmap server-deploys"
		machines = "get -o json networkpolicies --all-namespaces --field-selector metadata.name=ploceus-machine"
		bindings = "get -o json validatingadmissionpolicybindings.admissionregistration.k8s.io"
		ingress  = "get -o json ingresses.networking.k8s.io --all-namespaces"
		own      = "x-ploceus-shared.dev.example"
	)
	at, err := machine.Parse("192.168.65.254:18088", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := machine.Object("ploceus-shared", at)
	if err != nil {
		t.Fatal(err)
	}
	policy := string(raw)
	cluster := clean()
	cluster["get -o json namespaces -l ploceus.dev/env"] = items()
	cluster[settings] = `{"data":{"PLOCEUS_MACHINE":"192.168.65.254:18088"}}`
	cluster[machines] = items(policy)
	cluster[ingress] = items(object("Ingress", "ploceus-shared", "own", to(own)))
	cluster[readPods] = items(`{"metadata":{"namespace":"ploceus-shared","name":"ok"},"spec":{"containers":[{"name":"c","securityContext":{"capabilities":{"drop":["NET_RAW"]}}}]}}`)
	if lines, _, err := check(t, "", cluster); err != nil {
		t.Errorf("a clean one: %v %q", err, lines)
	}

	named := func(what string, want ...string) {
		t.Helper()
		lines, _, err := check(t, "", cluster)
		if err == nil {
			t.Errorf("%s passes", what)
		}
		expect(t, lines, want...)
	}
	cluster[readPods] = items(`{"metadata":{"namespace":"ploceus-shared","name":"old"},"spec":{"containers":[{"name":"c"}]}}`)
	named("a pod with NET_RAW", "Pod ploceus-shared/old")
	cluster[readPods] = items()

	// What ploceus-ingresses would refuse there, with hosts that end on the name of the shared infra.
	cluster[ingress] = items(object("Ingress", "ploceus-shared", "other", to("x-demo.dev.example")),
		object("Ingress", "ploceus-shared", "own", to(own)))
	named("an Ingress that the rules refuse", "Ingress ploceus-shared/other")
	cluster[ingress] = items()

	cluster[machines] = items()
	named("no policy of the machine", "Namespace ploceus-shared")
	cluster[machines] = items(strings.Replace(policy, `"podSelector":{}`, `"podSelector":{"matchLabels":{"a":"b"}}`, 1))
	named("another policy of the machine", "Namespace ploceus-shared")
	cluster[machines] = items(policy)

	all := cluster[bindings]
	cluster[bindings] = strings.NewReplacer("ploceus-pods-shared", "gone", `"name":"ploceus-ingresses-shared"},"spec":{"policyName":"ploceus-ingresses","validationActions":["Deny"]`,
		`"name":"ploceus-ingresses-shared"},"spec":{"policyName":"ploceus-ingresses","validationActions":["Warn"]`).Replace(all)
	named("its bindings", "ValidatingAdmissionPolicyBinding ploceus-pods-shared", "ValidatingAdmissionPolicyBinding ploceus-ingresses-shared")

	// Without the namespace there is nothing to guard.
	cluster[readShared], cluster[machines] = "", items()
	if lines, _, err := check(t, "", cluster); err != nil {
		t.Errorf("without shared infra: %v %q", err, lines)
	}
}

const doorSettings = `{"data":{"PLOCEUS_INGRESS":"{\"namespace\":\"gateway\",\"labels\":{\"tier\":\"edge\",\"app\":\"door\"}}"}}`

// entry is a policy ploceus-environment that lets in its own pods and these.
func entry(ns, from string) string {
	return object("NetworkPolicy", ns, "ploceus-environment", `{"ingress":[{"from":[{"podSelector":{}},`+from+`]}]}`)
}

const (
	oldDoor = `{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"kube-system"}},"podSelector":{"matchLabels":{"app.kubernetes.io/name":"traefik"}}}`
	newDoor = `{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"gateway"}},"podSelector":{"matchLabels":{"app":"door","tier":"edge"}}}`
)

// Catches: a check that looks in kube-system for an ingress controller that is elsewhere: its arguments, its ports and
// its Service; a Service that selects its pods by fewer labels than the setting has, which stays unseen; and one of
// other pods, or of none, that is taken for it.
func TestTheIngressControllerIsWhereTheSettingSays(t *testing.T) {
	const read = "-n gateway get -o json deployments,daemonsets -l app=door,tier=edge"
	service := func(name, selector, how string) string {
		return object("Service", "gateway", name, `{"selector":{`+selector+`},"type":"LoadBalancer","externalTrafficPolicy":"`+how+`"}`)
	}
	c := clean()
	c["-n ploceus-system get -o json configmap server-deploys"] = doorSettings
	delete(c, readProxy)
	c[read] = strings.NewReplacer("kube-system\",", "gateway\",", podLabels, `{"app":"door","tier":"edge","hash":"x"}`).
		Replace(traefik("--providers.kubernetescrd.allowExternalNameServices"))
	c["get -o json services --all-namespaces"] = items(service("door", `"app":"door","tier":"edge"`, "Cluster"),
		service("fewer", `"app":"door"`, "Cluster"), service("others", `"app":"door","other":"y"`, "Cluster"), service("none", ``, "Cluster"), object("Service", "kube-system", "traefik", `{"selector":{"app":"door","tier":"edge"},"type":"LoadBalancer"}`))
	c["get -o json gateways.gateway.networking.k8s.io --all-namespaces"] = items(object("Gateway", "tools", "on-web", `{"listeners":[{"port":8000}]}`))
	lines, calls, _ := check(t, there, c)
	expect(t, lines, "Deployment gateway/traefik", "Service gateway/door", "Service gateway/fewer", "Gateway tools/on-web")
	if strings.Contains(calls, "-n kube-system") {
		t.Error(calls)
	}
}

// Catches: a setting that can't be read or is wrong taken for that of k3s.
func TestASettingThatCantBeReadIsNoDefault(t *testing.T) {
	const settings = "-n ploceus-system get -o json configmap server-deploys"
	for name, answer := range map[string]string{"unreadable": "", "wrong": `{"data":{"PLOCEUS_INGRESS":"{}"}}`} {
		c := clean()
		c[settings] = answer
		if answer == "" {
			delete(c, settings)
		}
		lines, calls, err := check(t, there, c)
		if err == nil || !strings.Contains(strings.Join(lines, "\n"), "couldn't read ingress") {
			t.Errorf("%s: %v %q", name, err, lines)
		}
		if strings.Contains(calls, "-n kube-system") || strings.Contains(calls, "metadata.name=ploceus-environment") {
			t.Errorf("%s: %s", name, calls)
		}
	}
}

// Catches: an environment of before the setting that stays unnamed, one that lets the controller in that is named, one
// without the policy that is named or breaks the check, and two entries taken for one.
func TestEnvironmentsThatDontLetInTheIngressController(t *testing.T) {
	c := clean()
	c["-n ploceus-system get -o json configmap server-deploys"] = doorSettings
	delete(c, readProxy)
	c["-n gateway get -o json deployments,daemonsets -l app=door,tier=edge"] = strings.Replace(traefik(), podLabels, `{"app":"door","tier":"edge"}`, 1)
	c["get -o json namespaces -l ploceus.dev/env"] = items(`{"metadata":{"name":"old"}}`, `{"metadata":{"name":"new"}}`, `{"metadata":{"name":"apart"}}`,
		`{"metadata":{"name":"wider"}}`, `{"metadata":{"name":"none"}}`, `{"metadata":{"name":"empty"}}`, `{"metadata":{"name":"going","deletionTimestamp":"2030-01-01T00:00:00Z"}}`)
	apart := strings.Replace(newDoor, `,"podSelector"`, `},{"podSelector"`, 1)
	wider := strings.Replace(newDoor, `"tier":"edge"}`, `"tier":"edge"},"matchExpressions":[{"key":"x","operator":"Exists"}]`, 1)
	c[readOwn] = items(entry("old", oldDoor), entry("new", newDoor), entry("apart", apart), entry("wider", wider),
		object("NetworkPolicy", "empty", "ploceus-environment", `{}`), entry("going", oldDoor), entry("no-environment", oldDoor))
	lines, _, err := check(t, there, c)
	expect(t, lines, "Namespace old", "Namespace apart", "Namespace wider", "Namespace empty")
	if err == nil || !strings.Contains(strings.Join(lines, "\n"), "Namespace old: has a NetworkPolicy ploceus-environment that doesn't let in the ingress controller of the settings; make it again on the page") {
		t.Error(err, lines)
	}
}

// Catches: an ingress controller in an environment, where its people make pods that every environment lets in.
func TestTheNamespaceOfTheIngressControllerAsAnEnvironment(t *testing.T) {
	c := clean()
	c["-n ploceus-system get -o json configmap server-deploys"] = doorSettings
	delete(c, readProxy)
	c["-n gateway get -o json deployments,daemonsets -l app=door,tier=edge"] = strings.Replace(traefik(), podLabels, `{"app":"door","tier":"edge"}`, 1)
	c["get -o json namespaces -l ploceus.dev/env"] = items(`{"metadata":{"name":"gateway"}}`)
	lines, _, _ := check(t, there, c)
	expect(t, lines, "Namespace gateway")
}

// Catches: a Traefik with the labels of the setting on itself and not on its pods, which no environment then lets in.
func TestPodsWithoutTheLabelsOfTheSettingAreNamed(t *testing.T) {
	c := clean()
	c[readProxy] = strings.Replace(traefik(), podLabels, `{"app.kubernetes.io/instance":"traefik-kube-system"}`, 1)
	lines, _, err := check(t, there, c)
	expect(t, lines, "Deployment kube-system/traefik")
	if err == nil || !strings.Contains(strings.Join(lines, "\n"), "has ingress.labels but its pods don't") {
		t.Error(err, lines)
	}
}

// Catches: a policy of before that lets out, which nobody hears of until it is changed; one of no environment or of one
// that is being deleted that is named; a list that can't be read and is taken to be right; and the policy that keeps
// ploceus-machine, or its binding in the shared infra, that may be gone.
// Catches: policies named by a check that could not read network.machine, which names what the webhook would not
// refuse, or breaks on the nil setting; and an item that is no policy, taken for one of no environment instead of
// said to be unread.
func TestNetworkPoliciesReadWithoutTheSettingsOfTheMachine(t *testing.T) {
	const (
		settings = "-n ploceus-system get -o json configmap server-deploys"
		all      = "get -o json networkpolicies --all-namespaces"
	)
	// A policy the webhook would refuse if the settings were known, and an item that is no policy.
	policies := items(object("NetworkPolicy", "demo", "wide", `{"podSelector":{},"egress":[{}]}`), `5`)
	cluster := clean()
	cluster[settings] = "nonsense"
	cluster[all] = policies
	lines, _, err := check(t, "", cluster)
	said := strings.Join(lines, "\n")
	if err == nil || strings.Contains(said, "NetworkPolicy ") {
		t.Errorf("%v %q", err, lines)
	}
	// With the settings read, the item that is no policy is said to be unread, and the policy named.
	cluster = clean()
	cluster[all] = policies
	lines, _, err = check(t, "", cluster)
	said = strings.Join(lines, "\n")
	if err == nil || !strings.Contains(said, "couldn't read a NetworkPolicy:") || !strings.Contains(said, "NetworkPolicy demo/wide") {
		t.Errorf("%v %q", err, lines)
	}
}

func TestAPolicyThatWouldBeRefusedNowIsNamed(t *testing.T) {
	const all = "get -o json networkpolicies --all-namespaces"
	of := func(ns, name, egress string) string {
		return object("NetworkPolicy", ns, name, `{"podSelector":{},"egress":[`+egress+`]}`)
	}
	cluster := clean()
	cluster["get -o json namespaces -l ploceus.dev/env"] = items(`{"metadata":{"name":"demo"}}`,
		`{"metadata":{"name":"new","deletionTimestamp":"2026-01-02T03:04:05Z"}}`)
	cluster[all] = items(of("demo", "fine", `{"to":[{"podSelector":{}}]}`), of("demo", "wide", `{"to":[{"podSelector":{}}]},{}`),
		of("ploceus-shared", "out", `{"to":[{"ipBlock":{"cidr":"0.0.0.0/0"}}]}`), of("new", "going", `{}`), of("tools", "theirs", `{}`))
	lines, _, err := check(t, "", cluster)
	if err == nil {
		t.Error("it passes")
	}
	expect(t, lines, "NetworkPolicy demo/wide", "NetworkPolicy ploceus-shared/out")
	if said := strings.Join(lines, "\n"); !strings.Contains(said, "NetworkPolicy demo/wide: spec.egress[1] lets out to 169.254.0.0/16") ||
		!strings.Contains(said, "; change it, or delete it") {
		t.Error(said)
	}
	delete(cluster, all)
	if lines, _, err := check(t, "", cluster); err == nil || !strings.Contains(strings.Join(lines, "\n"), "couldn't read the NetworkPolicies:") {
		t.Errorf("%v %q", err, lines)
	}

	cluster = clean()
	const bindings = "get -o json validatingadmissionpolicybindings.admissionregistration.k8s.io"
	cluster["get -o json validatingadmissionpolicies.admissionregistration.k8s.io"] = items(`{"metadata":{"name":"ploceus-machine"}}`)
	cluster[bindings] = items(`{"metadata":{"name":"ploceus-machine"},"spec":{"policyName":"ploceus-machine","validationActions":["Deny"]}}`)
	policiesWas := policies
	policies = []string{"ploceus-machine"}
	t.Cleanup(func() { policies = policiesWas })
	lines, _, _ = check(t, "", cluster)
	expect(t, lines, "ValidatingAdmissionPolicyBinding ploceus-machine-shared")
}

// Catches: ploceus-machine named twice, once as a policy to change or delete and once as the namespace of which it
// is wrong; and a policy of one's own beside it passed over with it.
func TestTheServerOwnsItsPolicy(t *testing.T) {
	const (
		all      = "get -o json networkpolicies --all-namespaces"
		machines = "get -o json networkpolicies --all-namespaces --field-selector metadata.name=ploceus-machine"
	)
	// A ploceus-machine that goes out to everywhere, in an environment and in the shared infra, and one of one's own.
	wide := func(ns, name string) string {
		return object("NetworkPolicy", ns, name, `{"podSelector":{},"egress":[{"to":[{"ipBlock":{"cidr":"0.0.0.0/0"}}]}]}`)
	}
	cluster := clean()
	cluster[all] = items(wide("demo", machine.Name), wide("ploceus-shared", machine.Name), wide("demo", "mine"))
	cluster[machines] = items(wide("demo", machine.Name), wide("ploceus-shared", machine.Name))
	lines, _, err := check(t, "", cluster)
	if err == nil {
		t.Error("it passes")
	}
	expect(t, lines, "Namespace demo", "Namespace ploceus-shared", "NetworkPolicy demo/mine")
	for object, advice := range map[string]string{
		"Namespace demo":           "the server writes it within a minute",
		"Namespace ploceus-shared": "install the platform again",
		"NetworkPolicy demo/mine":  "change it, or delete it",
	} {
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, object+":") && strings.Contains(l, advice) }) {
			t.Errorf("%s: not told: %s\n%s", object, advice, strings.Join(lines, "\n"))
		}
	}
}
