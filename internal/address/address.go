// Package address finds what keeps the address of the server from coming on. It only reads.
package address

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/machine"
)

const (
	system = "ploceus-system" // where the server is
	proxy  = "kube-system"    // where Traefik is: the NetworkPolicy of an environment lets it in from there only
)

// look is one check: what the address is, and what was found so far.
type look struct {
	k            kube.Cluster
	host, domain string
	environments map[string]bool
	going        map[string]bool // environments that are being deleted
	web          map[int]bool    // the ports of Traefik's web and websecure; nil when they aren't known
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
	l.fences(policies)
	l.readEnvironments()
	l.traefik() // before the routes, which go by its ports
	l.ingresses()
	l.services()
	l.pods()
	l.routes()
	l.admin()
	l.machine()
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

// signIn is the address of the settings of sign-in, when that has a name for a host. The secret isn't read.
func (l *look) signIn() string {
	var settings struct{ Data map[string]string }
	var s login.Settings
	err := l.k.In(system).Get(&settings, "configmap", "ploceus-login")
	if err == nil {
		err = yaml.Unmarshal([]byte(settings.Data["login.yaml"]), &s)
	}
	if err != nil {
		l.missed("the settings of sign-in, in ConfigMap "+system+"/ploceus-login", err)
		return ""
	}
	if s.Address == "" || !s.Named() {
		return ""
	}
	return s.Address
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
	for _, p := range policies {
		// A list that couldn't be read is nil, and says nothing about what is in it.
		if there != nil && !slices.ContainsFunc(there, func(o object) bool { return o.Metadata.Name == p }) {
			l.name("ValidatingAdmissionPolicy", meta{Name: p}, []string{"isn't there"}, todo)
		}
		switch i := slices.IndexFunc(bindings, func(o object) bool { return o.Metadata.Name == p && o.Spec.PolicyName == p }); {
		case bindings == nil:
		case i < 0:
			l.name("ValidatingAdmissionPolicyBinding", meta{Name: p}, []string{"isn't there"}, todo)
		case !slices.Contains(bindings[i].Spec.ValidationActions, "Deny"):
			l.name("ValidatingAdmissionPolicyBinding", meta{Name: p}, []string{"doesn't deny"}, todo)
		}
	}
}

// readEnvironments takes every namespace with the label, whatever its value: so do the policies.
func (l *look) readEnvironments() {
	l.environments, l.going = map[string]bool{}, map[string]bool{}
	for _, n := range list[kube.Namespace](l, l.k, "the environments", "namespaces", "-l", kube.EnvLabel) {
		l.environments[n.Metadata.Name] = true
		l.going[n.Metadata.Name] = n.Metadata.DeletionTimestamp != nil
	}
}

// machine names the environments that reach the page by way of the machine of the cluster, when the settings of the
// server say that there is such a way.
func (l *look) machine() {
	const what = "network.machine of the chart, in ConfigMap " + system + "/server-deploys"
	var settings struct{ Data map[string]string }
	err := l.k.In(system).Get(&settings, "configmap", "server-deploys")
	at, bad := machine.Parse(settings.Data[machine.Setting])
	if err = cmp.Or(err, bad); err != nil {
		l.missed(what, err)
		return
	}
	if !at.IsValid() {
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
	for _, ns := range slices.Sorted(maps.Keys(l.environments)) {
		if p, has := by[ns]; !l.going[ns] && (!has || p.Differs(at)) {
			why := "has no NetworkPolicy " + machine.Name
			if has {
				why = "has a NetworkPolicy " + machine.Name + " that isn't the one of the server"
			}
			l.name("Namespace", meta{Name: ns}, []string{why + ", so its pods may reach the page at " + at.String()},
				"the server writes it within a minute; if it doesn't, its log says why")
		}
	}
}
