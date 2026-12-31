package platform

import (
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/vbrhino/ploceus/internal/machine"
)

type netPolicy struct {
	Kind     string
	Metadata struct{ Name, Namespace string }
	Spec     struct {
		PodSelector struct{ MatchLabels map[string]string }
		PolicyTypes []string
		Egress      []struct {
			To []struct {
				IPBlock *struct {
					CIDR   string
					Except []string
				}
			}
			Ports []struct {
				Protocol string
				Port     int
				EndPort  int
			}
		}
	}
}

// egress are the policies of the chart that say what the pods of a namespace with this label of app may send.
func egress(t *testing.T, namespace, app string, flags ...string) (all []netPolicy) {
	t.Helper()
	for key, o := range render(t, flags...) {
		if !strings.HasPrefix(key, "NetworkPolicy "+namespace+"/") {
			continue
		}
		var p netPolicy
		if err := yaml.Unmarshal([]byte(text(t, o)), &p); err != nil {
			t.Fatal(err)
		}
		labels := p.Spec.PodSelector.MatchLabels
		if slices.Contains(p.Spec.PolicyTypes, "Egress") && (len(labels) == 0 || len(labels) == 1 && labels["app"] == app) {
			all = append(all, p)
		}
	}
	return all
}

// lets says what Kubernetes does with a connection to an address outside the cluster: without a policy of egress
// everything goes out, else what one rule of one of them lets through.
func lets(t *testing.T, policies []netPolicy, ip, protocol string, port int) bool {
	t.Helper()
	to := netip.MustParseAddr(ip)
	for _, p := range policies {
		for _, rule := range p.Spec.Egress {
			there := len(rule.To) == 0
			for _, peer := range rule.To {
				b := peer.IPBlock
				there = there || b != nil && netip.MustParsePrefix(b.CIDR).Contains(to) &&
					!slices.ContainsFunc(b.Except, func(e string) bool { return netip.MustParsePrefix(e).Contains(to) })
			}
			open := len(rule.Ports) == 0
			for _, r := range rule.Ports {
				if r.EndPort != 0 && (r.EndPort < r.Port || r.Port < 1 || r.EndPort > 65535) {
					t.Fatalf("%s: the API server refuses the range %d-%d", p.Metadata.Name, r.Port, r.EndPort)
				}
				open = open || r.Protocol == protocol && port >= r.Port && port <= max(r.Port, r.EndPort)
			}
			if there && open {
				return true
			}
		}
	}
	return len(policies) == 0
}

const machineAt = "192.168.65.254"

// Catches: an extra policy that opens what another closes; a rule that closes the whole machine; an address or a port
// that was reachable and no longer is, or the other way round.
func TestOnlyThePageOnTheMachineIsClosed(t *testing.T) {
	ips := []string{machineAt, "192.168.65.253", "192.168.65.255", "172.30.77.1", "8.8.8.8", "10.42.1.2", "169.254.169.254"}
	for _, port := range []int{18088, 1, 65535} {
		value := []string{"--set-string", "network.machine=" + machineAt + ":" + strconv.Itoa(port)}
		ofAnEnvironment := func(at string) netPolicy {
			t.Helper()
			s, err := machine.Parse(at, "")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := machine.Object("demo", s)
			if err != nil {
				t.Fatal(err)
			}
			var p netPolicy
			if err := yaml.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
		for name, c := range map[string]struct{ before, with []netPolicy }{
			// The policy ploceus-environment is of ingress only.
			"an environment": {[]netPolicy{ofAnEnvironment("")}, []netPolicy{ofAnEnvironment(machineAt + ":" + strconv.Itoa(port))}},
			"ploceus-builds": {egress(t, "ploceus-builds", ""), egress(t, "ploceus-builds", "", value...)},
			"the builder":    {egress(t, "ploceus-system", "buildkit"), egress(t, "ploceus-system", "buildkit", value...)},
		} {
			for _, ip := range ips {
				for _, protocol := range []string{"TCP", "UDP"} {
					for _, p := range []int{1, 53, 443, 1234, port - 1, port, port + 1, 65535} {
						if p < 1 || p > 65535 {
							continue
						}
						want := lets(t, c.before, ip, protocol, p) && (ip != machineAt || protocol != "TCP" || p != port)
						if got := lets(t, c.with, ip, protocol, p); got != want {
							t.Errorf("%s, port %d of the page: %s %s %d is let through: %v", name, port, ip, protocol, p, got)
						}
					}
				}
			}
		}
		// Only Egress: what comes in stays as it is.
		for _, p := range egress(t, "ploceus-system", "buildkit", value...) {
			if !slices.Equal(p.Spec.PolicyTypes, []string{"Egress"}) {
				t.Errorf("%s: %v", p.Metadata.Name, p.Spec.PolicyTypes)
			}
		}
	}
}

// Catches: a rule of network.machine for a cluster that has no such way; a server that isn't told of the settings; a
// value that isn't an address taken by the chart.
func TestTheChartWithoutAWayByTheMachine(t *testing.T) {
	plain, err := helm(t)
	if err != nil {
		t.Fatal(plain)
	}
	if empty, err := helm(t, "--set-string", "network.machine="); err != nil || empty != plain {
		t.Errorf("an empty value changes the chart: %v", err)
	}
	for _, added := range []string{"builds-machine", machine.Setting, machine.DNSSetting} {
		if strings.Contains(plain, added) {
			t.Errorf("%s without the value", added)
		}
	}
	for _, good := range []string{"255.255.255.255:65535", "0.0.0.0:1"} {
		if out, err := helm(t, "--set-string", "network.machine="+good); err != nil {
			t.Errorf("%s is refused: %s", good, out)
		}
	}
	all := render(t, "--set-string", "network.machine="+machineAt+":18088", "--set", "network.dns={169.254.10.11,169.254.10.12}")
	if got := at(all["ConfigMap ploceus-system/server-deploys"], "data", machine.DNSSetting); got != "169.254.10.11,169.254.10.12" {
		t.Errorf("the server is told %v", got)
	}
	if got := at(all["ConfigMap ploceus-system/server-deploys"], "data", machine.Setting); got != machineAt+":18088" {
		t.Errorf("the server is told %v", got)
	}
	for _, bad := range []string{"host.docker.internal:18088", machineAt, machineAt + "/32:18088", machineAt + ":0", machineAt + ":65536", machineAt + ":99999",
		"256.168.65.254:18088", "192.168.65.999:18088"} {
		if out, err := helm(t, "--set-string", "network.machine="+bad); err == nil {
			t.Errorf("%s passes: %d lines", bad, strings.Count(out, "\n"))
		}
	}
}

// Catches: a later upgrade, of local/chart.sh alone, that opens the way again; one that ignores what local/up.sh says;
// and a cluster that can't be read being taken to have no way.
func TestChartScriptKeepsTheWayClosed(t *testing.T) {
	dir, calls := checkout(t, map[string]string{"docker": "", "openssl": openssl, "kubectl": `d=${0%/*}/..
case "$*" in
*'get configmap server-deploys'*) [ ! -f $d/unreadable ] || exit 1; echo '{"data":{"PLOCEUS_MACHINE":"192.168.65.254:18088"}}';;
esac`})
	folders(t, dir, ".state/builder")
	for _, file := range []string{"tls.crt", "builder/daemon.pem", "registry-ca.pem", "admin.toolbox.yaml"} {
		write(t, filepath.Join(dir, ".state", file), "x")
	}
	write(t, filepath.Join(dir, ".state/image.json"), `{"containerimage.digest":"`+digest+`"}`)
	const set = "--set-string network.machine="
	last := func() string {
		t.Helper()
		if out, err := run(dir, "local/chart.sh", "upgrade"); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		lines := strings.Split(strings.TrimSpace(calls()), "\n")
		return lines[len(lines)-1]
	}
	if got := last(); !strings.Contains(got, set+"192.168.65.254:18088") {
		t.Errorf("drops it: %s", got)
	}
	t.Setenv("PLOCEUS_MACHINE", "192.168.65.1:18088")
	if got := last(); !strings.Contains(got, set+"192.168.65.1:18088") {
		t.Errorf("another is given: %s", got)
	}
	t.Setenv("PLOCEUS_MACHINE", "")
	if got := last(); strings.Contains(got, set) {
		t.Errorf("none is given: %s", got)
	}
	write(t, filepath.Join(dir, "unreadable"), "")
	t.Run("unreadable", func(t *testing.T) {
		if err := osUnsetenv(t, "PLOCEUS_MACHINE"); err != nil {
			t.Fatal(err)
		}
		was := len(calls())
		if out, err := run(dir, "local/chart.sh", "upgrade"); err == nil || !strings.Contains(out, "server-deploys") || strings.Contains(calls()[was:], "upgrade --install") {
			t.Errorf("goes on: %v %s\n%s", err, out, calls()[was:])
		}
	})
}

// osUnsetenv takes a variable away until the test ends.
func osUnsetenv(t *testing.T, name string) error {
	t.Helper()
	t.Setenv(name, "") // restores it afterwards
	return os.Unsetenv(name)
}

// Lookups as the node answers them.
const (
	named   = "Server:\t\t192.168.65.7\nAddress:\t192.168.65.7:53\n\nNon-authoritative answer:\nName:\thost.docker.internal\nAddress: 192.168.65.254\n\nstatus 0\n"
	both    = "Server:\t\t192.168.65.7\nAddress:\t192.168.65.7:53\n\nName:\thost.docker.internal\nAddress: fdc4:f303:9324::254\nName:\thost.docker.internal\nAddress: 192.168.65.254\n\nstatus 0\n"
	nothing = "Server:\t\t127.0.0.11\nAddress:\t127.0.0.11:53\n\n*** Can't find host.docker.internal: No answer\n\nstatus 0\n"
)

// Catches: an address of the DNS server or an IPv6 one taken for that of the machine; a way round that isn't closed or
// not said; and CI that never comes up.
func TestUpFindsTheWayByTheMachine(t *testing.T) {
	for name, c := range map[string]struct {
		looked, system, gatewayed, value, said string
	}{
		"an address": {looked: named, system: "Docker Desktop", value: machineAt + ":18088"},
		"an older nslookup": {looked: "Server:    192.168.65.7\nAddress 1: 192.168.65.7\n\nName:      host.docker.internal\nAddress 1: 192.168.65.254\nstatus 0\n",
			system: "Docker Desktop", value: machineAt + ":18088"},
		"an IPv6 address beside it":      {looked: both, system: "Docker Desktop", value: machineAt + ":18088"},
		"no address, a refusing gateway": {looked: nothing},
		"a gateway that answers": {looked: nothing, gatewayed: "gateway 172.30.77.1\nwget: server returned error: HTTP/1.1 404 Not Found\nstatus 1\n",
			said: "pods of this cluster may reach port 18088 of this machine at 172.30.77.1, and nothing keeps them from it"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			write(t, filepath.Join(dir, "looked"), c.looked)
			if c.system != "" {
				write(t, filepath.Join(dir, "system"), c.system)
			}
			if c.gatewayed != "" {
				write(t, filepath.Join(dir, "gatewayed"), c.gatewayed)
			}
			out := up(t, dir)
			for _, verb := range []string{" template ploceus ", " upgrade --install ploceus "} {
				i := slices.IndexFunc(strings.Split(calls(), "\n"), func(line string) bool { return strings.Contains(line, verb) })
				if i < 0 {
					t.Fatalf("no%s:\n%s", verb, calls())
				}
				line := strings.Split(calls(), "\n")[i]
				if _, got, set := strings.Cut(line, "network.machine="); set != (c.value != "") || set && strings.Fields(got)[0] != c.value {
					t.Errorf("want %q: %s", c.value, line)
				}
			}
			if strings.Contains(out, "may reach port 18088") != (c.said != "") || !strings.Contains(out, c.said) {
				t.Errorf("said:\n%s", out)
			}
		})
	}
}

// Catches: an address that goes on with half its guards, or a cluster that is changed before the run stops.
func TestUpStopsWhenItCantLookForTheWay(t *testing.T) {
	for name, c := range map[string]struct{ looked, system, gatewayed, docker string }{
		"the node can't be asked":       {docker: "*'nslookup '*) exit 1;;"},
		"no DNS server answers":         {looked: ";; connection timed out; no servers could be reached\n\nstatus 1\n"},
		"no nslookup":                   {looked: "sh: nslookup: not found\nstatus 127\n"},
		"a DNS server that fails":       {looked: "** server can't find host.docker.internal: SERVFAIL\nstatus 1\n"},
		"a DNS server that refuses":     {looked: "** server can't find host.docker.internal: REFUSED\nstatus 1\n"},
		"Docker Desktop without it":     {looked: nothing, system: "Docker Desktop"},
		"docker info that fails":        {looked: nothing, docker: "'info '*) exit 1;;"},
		"a gateway that can't be asked": {looked: nothing, docker: "*'ip route'*) exit 1;;"},
		"a node without wget":           {looked: nothing, gatewayed: "gateway 172.30.77.1\nsh: wget: not found\nstatus 127\n"},
		"a node without a way out":      {looked: nothing, gatewayed: "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			for file, text := range map[string]string{"looked": c.looked, "system": c.system, "gatewayed": c.gatewayed} {
				if text != "" {
					write(t, filepath.Join(dir, file), text)
				}
			}
			if c.docker != "" { // ahead of the answers of the fake
				file := filepath.Join(dir, "bin/docker")
				write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n", "case \"$*\" in\n"+c.docker+"\nesac\nf=${0%/*}/..\n", 1))
			}
			out, err := run(dir, "local/up.sh")
			if err == nil || !strings.Contains(out, "can't tell whether pods reach this machine; nothing is changed; run local/up.sh again") {
				t.Errorf("%v: %s", err, out)
			}
			for _, change := range []string{"apply", "create ", "patch", "delete ", "upgrade", "docker cp", "docker restart", "--metadata-file"} {
				if strings.Contains(calls(), change) {
					t.Errorf("%q in:\n%s", change, calls())
				}
			}
		})
	}
}

// Catches: a Traefik that goes on not saying who asks, after somebody set it back or on a cluster with settings of its
// own; settings of somebody else overwritten.
func TestUpMakesTraefikPassOnWhoAsks(t *testing.T) {
	const (
		apply = "kubectl apply -f local/traefik.yaml\n"
		patch = `kubectl -n kube-system patch service traefik -p {"spec":{"externalTrafficPolicy":"Local"}}`
		other = `{"spec":{"valuesContent":"logs: {access: {enabled: true}}"}}`
		ours  = `{"spec":{"valuesContent":"service: {spec: {externalTrafficPolicy: Local}}"}}`
	)
	for name, c := range map[string]struct {
		has, policy      string
		applies, patches bool
	}{
		"a new one":              {policy: "Local", applies: true},
		"a warning beside none":  {has: "warning", policy: "Local", applies: true},
		"ours is there already":  {has: ours, policy: "Local", applies: true},
		"set back by hand":       {has: ours, policy: "Cluster", applies: true, patches: true},
		"settings of another":    {has: other, policy: "Cluster", patches: true},
		"another one, as it has": {has: other, policy: "Local"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			write(t, filepath.Join(dir, "policy"), c.policy+"\n")
			write(t, filepath.Join(dir, "config"), c.has)
			file := filepath.Join(dir, "bin/kubectl")
			write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n", "f=${0%/*}/..\ncase \"$*\" in *'get helmchartconfigs'*) if [ \"$(cat $f/config)\" = warning ]; then echo 'couldn'\\''t get resource list' >&2; else cat $f/config; fi; exit;; esac\n", 1))
			out := up(t, dir)
			if got := strings.Contains(calls(), apply); got != c.applies {
				t.Errorf("applies: %v\n%s", got, calls())
			}
			if got := strings.Contains(calls(), patch); got != c.patches {
				t.Errorf("patches: %v\n%s", got, calls())
			}
			if strings.Contains(out, "is left as it is") != (c.has == other) {
				t.Errorf("said:\n%s", out)
			}
		})
	}
}

// Catches: a run that goes on although Traefik can't be told to say who asks, or that ends well after somebody set it
// back while it ran.
func TestUpStopsWhenTraefikDoesntPassOnWhoAsks(t *testing.T) {
	for name, c := range map[string]struct{ kubectl, said string }{
		"a patch that changes nothing": {"*'get service traefik'*) echo Cluster; exit;;", "doesn't keep externalTrafficPolicy Local"},
		"settings that can't be read":  {"*'get helmchartconfigs'*) echo Forbidden >&2; exit 1;;", "can't read the HelmChartConfig traefik"},
		"no Service":                   {"*'get service traefik'*) exit;;", "there is no Service traefik in kube-system"},
		"set back while it runs": {"*'get service traefik'*) if [ -e $f/published ]; then echo Cluster; else echo Local; fi; exit;;",
			"doesn't keep externalTrafficPolicy Local"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			write(t, filepath.Join(dir, "local/publish-infra.sh"), "#!/bin/sh\ntouch '"+dir+"/published'\n")
			file := filepath.Join(dir, "bin/kubectl")
			write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n", "f=${0%/*}/..\ncase \"$*\" in "+c.kubectl+" esac\n", 1))
			out, err := run(dir, "local/up.sh")
			if err == nil || !strings.Contains(out, c.said) || strings.Contains(out, "Ploceus is up") {
				t.Errorf("%v: %s\n%s", err, out, calls())
			}
		})
	}
}

// Catches: a new cluster, which learns the kind of the settings and gets Traefik a while after it starts, that stops
// there or has its Traefik left as it comes.
func TestUpWaitsForTraefikOfANewCluster(t *testing.T) {
	dir, calls := cluster(t)
	file := filepath.Join(dir, "bin/kubectl")
	late := `case "$*" in
*'get helmchartconfigs'*) [ -e $f/learned ] || { touch $f/learned; echo "the server doesn't have a resource type" >&2; exit 1; }; exit;;
*'get service traefik'*) [ -e $f/installed ] || { touch $f/installed; exit; }; echo Local; exit;;
esac
`
	write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n", "f=${0%/*}/..\n"+late, 1))
	out := up(t, dir)
	if !strings.Contains(calls(), "kubectl apply -f local/traefik.yaml\n") || strings.Contains(out, "is left as it is") {
		t.Errorf("%s\n%s", out, calls())
	}
}

// Catches: a policy of the chart that drifts from that of an environment, so that one of the two closes less, or "server
// check" never takes that of the shared infra for right.
func TestTheChartHasThePolicyOfAnEnvironment(t *testing.T) {
	for _, at := range []string{"", machineAt + ":1", machineAt + ":18088", machineAt + ":65535"} {
		for _, dns := range []string{"", "169.254.10.11,169.254.10.12"} {
			s, err := machine.Parse(at, dns)
			if err != nil {
				t.Fatal(err)
			}
			flags := []string{"--set-string", "network.machine=" + at}
			if dns != "" {
				flags = append(flags, "--set", "network.dns={"+dns+"}")
			}
			all := render(t, flags...)
			for _, key := range []string{"NetworkPolicy ploceus-shared/ploceus-machine", "NetworkPolicy ploceus-system/buildkit-machine"} {
				o := all[key]
				if o == nil {
					t.Fatal("no " + key)
				}
				// The selector of the builder is its own; the rest is compared.
				o["spec"].(map[string]any)["podSelector"] = map[string]any{}
				var got machine.Policy
				if err := yaml.Unmarshal([]byte(text(t, o)), &got); err != nil {
					t.Fatal(err)
				}
				if got.Differs(s) {
					t.Errorf("%q %q: %s\n%s", at, dns, key, text(t, o))
				}
			}
		}
	}
}

// Catches: a deploy from the server that reaches an address where a cloud answers its machines.
func TestADeployDoesNotReachTheAddressesOfACloud(t *testing.T) {
	for _, flags := range [][]string{nil, {"--set-string", "network.machine=" + machineAt + ":18088", "--set", "network.dns={169.254.10.11}"}} {
		builds := egress(t, "ploceus-builds", "", flags...)
		for _, ip := range []string{"168.63.129.16", "169.254.0.2", "169.254.169.254", "169.254.170.23"} {
			for _, port := range []int{80, 443} {
				if lets(t, builds, ip, "TCP", port) {
					t.Errorf("%v: %s %d is let through", flags, ip, port)
				}
			}
		}
		if !lets(t, builds, "8.8.8.8", "TCP", 443) {
			t.Errorf("%v: the internet is closed", flags)
		}
	}
}

// Catches: a kind of request that the webhook isn't asked about, a namespace that it passes by, one that goes through
// while it is away, or a webhook with another network.dns than the server, which then refuses its policy.
func TestTheWebhookIsAskedAboutNetworkPolicies(t *testing.T) {
	const way, dns = "192.168.65.254:18088", "169.254.10.11"
	all := render(t, "--set-string", "network.machine="+way, "--set", "network.dns={"+dns+",10.0.0.1}")
	configuration := all["ValidatingWebhookConfiguration /ploceus"]
	webhooks, _ := at(configuration, "webhooks").([]any)
	if len(webhooks) != 2 {
		t.Fatalf("%v", configuration)
	}
	for i, selector := range []string{`{"ploceus.dev/env":"true"}`, `{"kubernetes.io/metadata.name":"ploceus-shared"}`} {
		w := webhooks[i]
		client := at(all["MutatingWebhookConfiguration /ploceus"], "webhooks", 0, "clientConfig")
		if got := text(t, at(w, "namespaceSelector", "matchLabels")); got != selector {
			t.Errorf("%d: %s", i, got)
		}
		if got := text(t, at(w, "rules")); got != `[{"apiGroups":["networking.k8s.io"],"apiVersions":["v1"],"operations":["CREATE","UPDATE"],"resources":["networkpolicies"]}]` {
			t.Errorf("%d: %s", i, got)
		}
		if at(w, "failurePolicy") != "Fail" || at(w, "sideEffects") != "None" || at(w, "objectSelector") != nil || at(w, "matchConditions") != nil ||
			at(w, "clientConfig", "caBundle") != at(client, "caBundle") || at(w, "clientConfig", "service", "path") != "/validate" ||
			text(t, at(w, "clientConfig", "service", "name")) != text(t, at(client, "service", "name")) {
			t.Errorf("%d: %v", i, w)
		}
	}
	// The same value from the same place as the server, and new pods when it changes: they read it at their start.
	from := text(t, at(all["Deployment ploceus-system/webhook"], "spec", "template", "spec", "containers", 0, "envFrom"))
	if from != `[{"configMapRef":{"name":"server-deploys","optional":true}}]` {
		t.Errorf("the webhook reads %s", from)
	}
	given, _ := at(all["ConfigMap ploceus-system/server-deploys"], "data", machine.DNSSetting).(string)
	annotations := func(all map[string]object) any {
		return at(all["Deployment ploceus-system/webhook"], "spec", "template", "metadata", "annotations")
	}
	if given != dns+",10.0.0.1" || reflect.DeepEqual(annotations(all), annotations(render(t))) {
		t.Errorf("%q, and the pods of the webhook: %v", given, annotations(all))
	}
	s, err := machine.Parse("", given)
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Refuse(s, []byte(text(t, all["NetworkPolicy ploceus-shared/ploceus-machine"]))); err != nil {
		t.Errorf("the policy of the shared infra: %v", err)
	}
	for _, flags := range [][]string{nil, {"--set-string", "network.machine=" + way}, {"--set", "network.dns={" + dns + "}"}, {"--set", "network.dns=null"}} {
		all := render(t, flags...)
		only := ""
		if strings.Contains(strings.Join(flags, " "), dns) {
			only = dns
		}
		s, err := machine.Parse("", only)
		if err != nil {
			t.Fatal(err)
		}
		if err := machine.Refuse(s, []byte(text(t, all["NetworkPolicy ploceus-shared/ploceus-machine"]))); err != nil {
			t.Errorf("%v: %v", flags, err)
		}
	}
}
