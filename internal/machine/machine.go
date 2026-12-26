// Package machine closes the way from a pod to the page by way of the machine that the cluster runs on: the server
// writes a NetworkPolicy of its own into every environment.
package machine

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"reflect"
)

const (
	// Name is that of the policy in an environment, beside ploceus-environment, which stays as it is.
	Name = "ploceus-machine"
	// Setting is where the server has network.machine of the chart.
	Setting = "PLOCEUS_MACHINE"
)

// Address is where pods reach the page around the ingress controller; the zero value: there is no such way.
func Address() (netip.AddrPort, error) { return Parse(os.Getenv(Setting)) }

// Parse reads network.machine of the chart. An empty one is the zero value.
func Parse(given string) (netip.AddrPort, error) {
	if given == "" {
		return netip.AddrPort{}, nil
	}
	at, err := netip.ParseAddrPort(given)
	if err != nil || !at.Addr().Is4() || at.Port() == 0 {
		return netip.AddrPort{}, fmt.Errorf("%s, the setting network.machine of the chart, is %q and no IPv4 address with a port such as 192.168.65.254:18088", Setting, given)
	}
	return at, nil
}

// spec lets everything go out but that port of the machine. Policies only add up, so no rule may hold it.
func spec(at netip.AddrPort) map[string]any {
	machine := at.Addr().String() + "/32"
	var ports []any
	between := func(protocol string, from, to int) {
		if from <= to {
			ports = append(ports, map[string]any{"protocol": protocol, "port": from, "endPort": to})
		}
	}
	between("TCP", 1, int(at.Port())-1)
	between("TCP", int(at.Port())+1, 65535)
	between("UDP", 1, 65535)
	block := func(b map[string]any) []any { return []any{map[string]any{"ipBlock": b}} }
	return map[string]any{
		"podSelector": map[string]any{},
		"policyTypes": []any{"Egress"},
		"egress": []any{
			map[string]any{"to": block(map[string]any{"cidr": "0.0.0.0/0", "except": []any{machine}})},
			map[string]any{"to": block(map[string]any{"cidr": machine}), "ports": ports},
		},
	}
}

// Object is the policy of one environment, as JSON.
func Object(ns string, at netip.AddrPort) ([]byte, error) {
	return json.Marshal(map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
		"metadata": map[string]any{"name": Name, "namespace": ns},
		"spec":     spec(at),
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
func (p Policy) Differs(at netip.AddrPort) bool {
	var wanted any
	raw, err := json.Marshal(spec(at))
	if err == nil {
		err = json.Unmarshal(raw, &wanted) // numbers as those of an answer of the cluster
	}
	return err != nil || !reflect.DeepEqual(p.Spec, wanted)
}
