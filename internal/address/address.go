// Package address finds what keeps the address of the server from coming on. It only reads.
package address

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/ingresscontroller"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/machine"
)

const (
	system = "ploceus-system" // where the server is
	// ownPolicy is the policy of an environment that lets in its pods and the ingress controller.
	ownPolicy = "ploceus-environment"
)

// look is one check: what the address is, and what was found so far.
type look struct {
	k            kube.Cluster
	host, domain string
	environments map[string]bool
	going        map[string]bool               // environments that are being deleted
	shared       bool                          // the namespace of the shared infra is there
	controller   *ingresscontroller.Controller // nil when the setting couldn't be read
	way          *machine.Settings             // network.machine and network.dns; nil when they couldn't be read
	web          map[int]bool                  // the ports of Traefik's web and websecure; nil when they aren't known
	ingressPods  []map[string]string           // the labels of the pod templates of the ingress controller
	found        []string
	unread       []string
}

type meta struct {
	Name, Namespace string
	Labels          map[string]string
	Annotations     map[string]string
	OwnerReferences []struct {
		Kind, Name string
		Controller bool
	}
}

// Check writes what is in the way of the address, one line each, and fails when there is anything, or when something
// couldn't be read. Without an address it takes that of the settings in the cluster.
func Check(out io.Writer, address string, policies []string) error {
	k, err := kube.Admin()
	if err != nil {
		return fmt.Errorf("server check is for cluster admins: %w", err)
	}
	l := &look{k: k}
	address, err = l.address(address)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "address:", kube.OneLine(cmp.Or(address, "not known"), 300))
	l.readShared()
	l.fences(policies)
	l.readEnvironments()
	l.serverSettings()
	l.ingressNamespace()
	if l.traefik() { // before the routes, which go by its ports
		l.missed(l.traefikSettings(), errNoTraefik)
	}
	l.ingresses()
	l.services()
	l.pods()
	l.routes()
	l.admin()
	l.machine()
	l.letsOut()
	l.letsIn()
	for _, line := range append(slices.Clone(l.found), l.unread...) {
		fmt.Fprintln(out, line)
	}
	switch {
	case len(l.found) > 0:
		return fmt.Errorf("the address can't come on: %d in the way", len(l.found))
	case len(l.unread) > 0:
		return errors.New("the address can't come on: not all of the cluster could be read")
	}
	fmt.Fprintln(out, "nothing is in the way of the address")
	return nil
}

// Controller says of this ingress controller what Check says of the one in the settings, for a cluster that needs no
// installation of Ploceus yet: what is in the way, and what couldn't be read.
func Controller(k kube.Cluster, c ingresscontroller.Controller) (found, unread []string) {
	l := &look{k: k, controller: &c}
	l.readEnvironments()
	l.ingressNamespace()
	// Unlike Check, an empty list is in the way: it was read, so it isn't there.
	if l.traefik() {
		l.found = append(l.found, kube.OneLine(fmt.Sprintf("ingress: there is no Traefik in namespace %s whose Deployment or DaemonSet has the labels %s; install Traefik there, or set ingress of the chart to where it is", c.Namespace, c.Selector()), 1000))
	}
	for _, s := range list[service](l, l.k.In(c.Namespace), "the Services in "+c.Namespace, "services") {
		l.passesOn(s)
	}
	return l.found, l.unread
}

// name adds a line for one object that is in the way, when there is a reason.
func (l *look) name(kind string, m meta, why []string, todo string) {
	if len(why) == 0 {
		return
	}
	name := m.Name
	if m.Namespace != "" {
		name = m.Namespace + "/" + name
	}
	l.found = append(l.found, kube.OneLine(fmt.Sprintf("%s %s: %s; %s", kind, name, strings.Join(why, ", and "), todo), 1000))
}

func (l *look) missed(what string, err error) {
	l.unread = append(l.unread, kube.OneLine(fmt.Sprintf("couldn't read %s: %v", what, err), 1000))
}

// list reads a list of the cluster. An answer without one is no empty list.
func list[T any](l *look, k kube.Cluster, what string, args ...string) []T {
	var got struct{ Items *[]T }
	err := k.Get(&got, args...)
	if err == nil && got.Items == nil {
		err = errors.New("the answer has no list")
	}
	if err != nil {
		l.missed(what, err)
		return nil
	}
	return *got.Items
}

// address takes the given one, else that of the sign-in when it has a name, else ui.<domain> of the server. It also
// reads the domain, which the rules of environments go by.
func (l *look) address(given string) (string, error) {
	port, err := l.settings()
	if err != nil {
		l.missed("the domain and port of the server, on StatefulSet "+system+"/server", err)
	}
	if given == "" {
		given = l.signIn()
	}
	if given == "" {
		if l.domain == "" {
			return "", nil
		}
		given = "http://ui." + l.domain + port
	}
	full := given
	if !strings.Contains(full, "://") {
		full = "http://" + full
	}
	u, err := url.Parse(full)
	if err != nil || host(u.Hostname()) == "" {
		return "", fmt.Errorf("%q is not an address such as http://ui.example.com", given)
	}
	l.host = host(u.Hostname())
	return given, nil
}

// host is a name of a host in one form.
func host(name string) string { return strings.ToLower(strings.TrimSuffix(name, ".")) }

func (l *look) settings() (port string, err error) {
	var server struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name string
						Env  []struct{ Name, Value string }
					}
				}
			}
		}
	}
	if err := l.k.In(system).Get(&server, "statefulset", "server"); err != nil {
		return "", err
	}
	for _, c := range server.Spec.Template.Spec.Containers {
		if c.Name != "server" {
			continue
		}
		for _, e := range c.Env {
			switch e.Name {
			case "PLOCEUS_DOMAIN":
				l.domain = e.Value
			case "PLOCEUS_HTTP_PORT":
				port = e.Value // empty is port 80
			}
		}
	}
	if l.domain == "" {
		return "", errors.New("its container server has no PLOCEUS_DOMAIN")
	}
	return port, nil
}

// signIn is the address of the settings of sign-in, when that has a name for a host.
func (l *look) signIn() string {
	address, err := login.ClusterAddress(l.k)
	if err != nil {
		l.missed("the settings of sign-in, in ConfigMap "+system+"/ploceus-login", err)
	}
	return address
}

// fences names the admission policies that aren't there, and those whose binding of the same name doesn't deny.
func (l *look) fences(policies []string) {
	type object struct {
		Metadata meta
		Spec     struct {
			PolicyName        string
			ValidationActions []string
		}
	}
	const todo = "install the platform again, with the same helm upgrade"
	there := list[object](l, l.k, "the admission policies", "validatingadmissionpolicies.admissionregistration.k8s.io")
	bindings := list[object](l, l.k, "the bindings of the admission policies", "validatingadmissionpolicybindings.admissionregistration.k8s.io")
	bound := func(binding, policy string) {
		switch i := slices.IndexFunc(bindings, func(o object) bool { return o.Metadata.Name == binding && o.Spec.PolicyName == policy }); {
		case bindings == nil:
		case i < 0:
			l.name("ValidatingAdmissionPolicyBinding", meta{Name: binding}, []string{"isn't there"}, todo)
		case !slices.Contains(bindings[i].Spec.ValidationActions, "Deny"):
			l.name("ValidatingAdmissionPolicyBinding", meta{Name: binding}, []string{"doesn't deny"}, todo)
		}
	}
	for _, p := range policies {
		// A list that couldn't be read is nil, and says nothing about what is in it.
		if there != nil && !slices.ContainsFunc(there, func(o object) bool { return o.Metadata.Name == p }) {
			l.name("ValidatingAdmissionPolicy", meta{Name: p}, []string{"isn't there"}, todo)
		}
		bound(p, p)
		if l.shared && slices.Contains(alsoShared, p) {
			bound(p+"-shared", p)
		}
	}
}

// alsoShared are the policies of environments that hold in the shared infra too, by a binding of their own.
var alsoShared = []string{"ploceus-ingresses", "ploceus-pods", "ploceus-machine"}

// readShared looks whether there is shared infra, which follows the rules of environments without being one.
func (l *look) readShared() {
	name, err := l.k.Run(nil, "get", "namespace", kube.SharedNS, "--ignore-not-found", "-o", "name")
	if err != nil {
		l.missed("the namespace "+kube.SharedNS, err)
	}
	l.shared = err == nil && strings.TrimSpace(name) != ""
}

// guarded says whether the rules on pods and Ingresses hold in this namespace.
func (l *look) guarded(ns string) bool { return l.environments[ns] || l.shared && ns == kube.SharedNS }

// readEnvironments takes every namespace with the label, whatever its value: so do the policies.
func (l *look) readEnvironments() {
	l.environments, l.going = map[string]bool{}, map[string]bool{}
	for _, n := range list[kube.Namespace](l, l.k, "the environments", "namespaces", "-l", kube.EnvLabel) {
		l.environments[n.Metadata.Name] = true
		l.going[n.Metadata.Name] = n.Metadata.DeletionTimestamp != nil
	}
}

// serverSettings reads what the chart told the server: where the ingress controller is, and network.machine and dns.
func (l *look) serverSettings() {
	const where = " of the chart, in ConfigMap " + system + "/" + ingresscontroller.SettingsMap
	var settings struct{ Data map[string]string }
	if err := l.k.In(system).Get(&settings, "configmap", ingresscontroller.SettingsMap); err != nil {
		l.missed("ingress, network.machine and network.dns"+where, err)
		return
	}
	if c, err := ingresscontroller.Parse(settings.Data[ingresscontroller.Setting]); err != nil {
		l.missed("ingress"+where, err)
	} else {
		l.controller = &c
	}
	way, err := machine.Parse(settings.Data[machine.Setting], settings.Data[machine.DNSSetting])
	if err != nil {
		l.missed("network.machine or network.dns"+where, err)
		return
	}
	l.way = &way
}

// ingressNamespace names the namespace of the ingress controller when it is an environment: its people could make a pod
// that every environment lets in.
func (l *look) ingressNamespace() {
	if l.controller == nil || !l.environments[l.controller.Namespace] {
		return
	}
	l.name("Namespace", meta{Name: l.controller.Namespace}, []string{"is an environment and the namespace of the ingress controller of the settings, so who has it reaches every environment"},
		"set ingress.namespace of the chart to a namespace that is no environment, with the ingress controller in it")
}

// letsOut names the NetworkPolicies of environments and of the shared infra that the webhook would refuse now.
// It passes over ploceus-machine: machine names that one, with the advice that fits who writes it.
func (l *look) letsOut() {
	if l.way == nil {
		return
	}
	for _, raw := range list[json.RawMessage](l, l.k, "the NetworkPolicies", "networkpolicies", "--all-namespaces") {
		var p struct{ Metadata meta }
		if err := json.Unmarshal(raw, &p); err != nil {
			l.missed("a NetworkPolicy", err)
			continue
		}
		if p.Metadata.Name == machine.Name {
			continue
		}
		if ns := p.Metadata.Namespace; !l.guarded(ns) || l.going[ns] {
			continue
		}
		if err := machine.Refuse(*l.way, raw); err != nil {
			l.name("NetworkPolicy", p.Metadata, []string{err.Error()}, "change it, or delete it")
		}
	}
}

// letsIn names the environments of which the policy has no entry for the ingress controller of the settings. One
// without the policy is left as it is.
func (l *look) letsIn() {
	if l.controller == nil {
		return
	}
	type policy struct {
		Metadata meta
		Spec     struct{ Ingress []struct{ From []any } }
	}
	entry := l.controller.Entry()
	for _, p := range list[policy](l, l.k, "the NetworkPolicies "+ownPolicy, "networkpolicies", "--all-namespaces", "--field-selector", "metadata.name="+ownPolicy) {
		ns := p.Metadata.Namespace
		if !l.environments[ns] || l.going[ns] {
			continue
		}
		lets := false
		for _, rule := range p.Spec.Ingress {
			lets = lets || slices.ContainsFunc(rule.From, func(from any) bool { return reflect.DeepEqual(from, any(entry)) })
		}
		if !lets {
			l.name("Namespace", meta{Name: ns}, []string{"has a NetworkPolicy " + ownPolicy + " that doesn't let in the ingress controller of the settings"},
				"make it again on the page, or one without a person with ploceus env create")
		}
	}
}

// machine names the environments and the shared infra without the server's NetworkPolicy ploceus-machine.
func (l *look) machine() {
	if l.way == nil {
		return
	}
	policies := list[machine.Policy](l, l.k, "the NetworkPolicies "+machine.Name, machine.ListArgs()...)
	if policies == nil {
		return
	}
	by := map[string]machine.Policy{}
	for _, p := range policies {
		by[p.Metadata.Namespace] = p
	}
	check := func(ns, of, todo string) {
		p, has := by[ns]
		if has && !p.Differs(*l.way) {
			return
		}
		why := "has no NetworkPolicy " + machine.Name
		if has {
			why = "has a NetworkPolicy " + machine.Name + " that isn't the one of " + of
		}
		why += ", so its pods may reach addresses of the machine that they shouldn't"
		if l.way.At.IsValid() {
			why += ", and the page at " + l.way.At.String()
		}
		l.name("Namespace", meta{Name: ns}, []string{why}, todo)
	}
	for _, ns := range slices.Sorted(maps.Keys(l.environments)) {
		if !l.going[ns] {
			check(ns, "the server", "the server writes it within a minute; if it doesn't, its log says why")
		}
	}
	if l.shared {
		check(kube.SharedNS, "the chart", "install the platform again, with the same helm upgrade")
	}
}
