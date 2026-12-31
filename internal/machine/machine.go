// Package machine closes the addresses where a cloud answers its machines, and the way from a pod to the page by way of
// the machine that the cluster runs on: the server writes a NetworkPolicy of its own into every environment.
package machine

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"reflect"
	"strings"
)

const (
	// Name is that of the policy in an environment, beside ploceus-environment, which stays as it is.
	Name = "ploceus-machine"
	// Setting is where the server has network.machine of the chart.
	Setting = "PLOCEUS_MACHINE"
	// DNSSetting is where it has network.dns, joined by commas.
	DNSSetting = "PLOCEUS_DNS"
)

// The addresses where a cloud answers its machines; templates/_machine.tpl of the chart has the same.
var (
	closedIPv4 = []any{"169.254.0.0/16", "168.63.129.16/32"}
	closedIPv6 = []any{"fe80::/10", "fd00:ec2::254/128", "fd00:ec2::23/128", "fd00:c1::a9fe:a9fe/128", "fd20:ce::254/128"}
)

// Settings are those of the chart that the policy depends on.
type Settings struct {
	// At is where pods reach the page around the ingress controller; the zero value: there is no such way.
	At netip.AddrPort
	// DNS are the addresses of a DNS server on the node, which pods may ask although they are closed otherwise.
	DNS []netip.Addr
}

// Here reads the settings that the server was started with.
func Here() (Settings, error) { return Parse(os.Getenv(Setting), os.Getenv(DNSSetting)) }

// Parse reads network.machine and network.dns of the chart. Both may be empty.
func Parse(at, dns string) (Settings, error) {
	var s Settings
	if at != "" {
		a, err := netip.ParseAddrPort(at)
		if err != nil || !a.Addr().Is4() || a.Port() == 0 {
			return Settings{}, fmt.Errorf("%s, the setting network.machine of the chart, is %q and no IPv4 address with a port such as 192.168.65.254:18088", Setting, at)
		}
		// Its rule would let out to every other port of an address that is closed.
		for _, closed := range closedIPv4 {
			if netip.MustParsePrefix(closed.(string)).Contains(a.Addr()) {
				return Settings{}, fmt.Errorf("%s, the setting network.machine of the chart, is %q, in %s, which is closed on every port", Setting, at, closed)
			}
		}
		s.At = a
	}
	if dns != "" {
		for _, item := range strings.Split(dns, ",") {
			a, err := netip.ParseAddr(item)
			if err != nil || !a.Is4() {
				return Settings{}, fmt.Errorf("%s, the setting network.dns of the chart, has %q, which is no IPv4 address such as 169.254.10.11", DNSSetting, item)
			}
			s.DNS = append(s.DNS, a)
		}
	}
	return s, nil
}

// spec lets everything go out but the addresses above and that port of the machine. Policies only add up, so no rule may
// hold those.
func spec(s Settings) map[string]any {
	block := func(b map[string]any) []any { return []any{map[string]any{"ipBlock": b}} }
	// Some network engines don't count pods as addresses: without this rule the next ones would close them.
	egress := []any{map[string]any{"to": []any{map[string]any{"namespaceSelector": map[string]any{}}}}}
	except := closedIPv4
	machine := ""
	if s.At.IsValid() {
		machine = s.At.Addr().String() + "/32"
		except = append(append([]any{}, closedIPv4...), machine)
	}
	egress = append(egress, map[string]any{"to": block(map[string]any{"cidr": "0.0.0.0/0", "except": except})})
	if s.At.IsValid() {
		var ports []any
		between := func(protocol string, from, to int) {
			if from <= to {
				ports = append(ports, map[string]any{"protocol": protocol, "port": from, "endPort": to})
			}
		}
		between("TCP", 1, int(s.At.Port())-1)
		between("TCP", int(s.At.Port())+1, 65535)
		between("UDP", 1, 65535)
		egress = append(egress, map[string]any{"to": block(map[string]any{"cidr": machine}), "ports": ports})
	} else {
		// With network.machine nothing goes out over IPv6.
		egress = append(egress, map[string]any{"to": block(map[string]any{"cidr": "::/0", "except": closedIPv6})})
	}
	if len(s.DNS) > 0 {
		var to []any
		for _, a := range s.DNS {
			to = append(to, map[string]any{"ipBlock": map[string]any{"cidr": a.String() + "/32"}})
		}
		egress = append(egress, map[string]any{"to": to, "ports": []any{
			map[string]any{"protocol": "UDP", "port": 53}, map[string]any{"protocol": "TCP", "port": 53}}})
	}
	return map[string]any{
		"podSelector": map[string]any{},
		"policyTypes": []any{"Egress"},
		"egress":      egress,
	}
}

// Object is the policy of one environment, as JSON.
func Object(ns string, s Settings) ([]byte, error) {
	return json.Marshal(map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
		"metadata": map[string]any{"name": Name, "namespace": ns},
		"spec":     spec(s),
	})
}

// Policy is one as the cluster has it.
type Policy struct {
	Metadata struct{ Namespace, ResourceVersion string }
	Spec     any
}

// ListArgs are those of "kubectl get" for the policies of all environments at once: the server may list them by this
// name only.
func ListArgs() []string {
	return []string{"networkpolicies", "--all-namespaces", "--field-selector", "metadata.name=" + Name}
}

// Differs says whether a policy isn't the one that the server writes.
func (p Policy) Differs(s Settings) bool {
	var wanted any
	raw, err := json.Marshal(spec(s))
	if err == nil {
		err = json.Unmarshal(raw, &wanted) // numbers as those of an answer of the cluster
	}
	return err != nil || !reflect.DeepEqual(p.Spec, wanted)
}
