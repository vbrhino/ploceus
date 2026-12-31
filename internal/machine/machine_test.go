package machine

import (
	"encoding/json"
	"net/netip"
	"slices"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

type rules struct {
	Egress []struct {
		To []struct {
			NamespaceSelector *struct{}
			IPBlock           *struct {
				CIDR   string
				Except []string
			}
		}
		Ports []struct {
			Protocol      string
			Port, EndPort int
		}
	}
}

// lets says whether any rule lets a connection out. A pod is taken for one that only a selector matches, as some network
// engines have it; an address outside only by a range.
func lets(r rules, ip string, pod bool, protocol string, port int) bool {
	for _, rule := range r.Egress {
		there := len(rule.To) == 0
		for _, peer := range rule.To {
			if pod {
				there = there || peer.NamespaceSelector != nil
				continue
			}
			b := peer.IPBlock
			there = there || b != nil && netip.MustParsePrefix(b.CIDR).Contains(netip.MustParseAddr(ip)) &&
				!slices.ContainsFunc(b.Except, func(e string) bool { return netip.MustParsePrefix(e).Contains(netip.MustParseAddr(ip)) })
		}
		open := len(rule.Ports) == 0
		for _, p := range rule.Ports {
			open = open || p.Protocol == protocol && port >= p.Port && port <= max(p.Port, p.EndPort)
		}
		if there && open {
			return true
		}
	}
	return false
}

// Catches: an address of a cloud that a rule lets out, whatever the settings; and a rule that closes more than those.
func TestTheAddressesOfACloudAreClosed(t *testing.T) {
	closed := []string{
		// The first and the last of each range.
		"169.254.0.0", "169.254.255.255", "168.63.129.16",
		"fe80::", "febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"fd00:ec2::254", "fd00:ec2::23", "fd00:c1::a9fe:a9fe", "fd20:ce::254",
		"169.254.0.2", "169.254.169.254", "169.254.170.23",
	}
	const dns = "169.254.10.11"
	for _, at := range []string{"", "192.168.65.254:18088"} {
		for _, server := range []string{"", dns} {
			s, err := Parse(at, server)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(spec(s))
			if err != nil {
				t.Fatal(err)
			}
			var r rules
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			for _, ip := range closed {
				for _, port := range []int{80, 443} {
					for _, protocol := range []string{"TCP", "UDP"} {
						if lets(r, ip, false, protocol, port) {
							t.Errorf("%q %q: %s %s %d is let out", at, server, ip, protocol, port)
						}
					}
				}
			}
			for _, c := range []struct {
				ip   string
				pod  bool
				port int
				want bool
			}{
				{ip: "8.8.8.8", port: 443, want: true},
				{ip: "168.63.129.17", port: 443, want: true},
				{ip: "169.253.255.255", port: 443, want: true},
				{ip: "10.42.1.2", pod: true, port: 443, want: true},
				{ip: "2001:4860:4860::8888", port: 443, want: at == ""},
				{ip: "fd00:ec2::1", port: 443, want: at == ""},
				{ip: dns, port: 53, want: server != ""},
				{ip: dns, port: 80, want: false},
				{ip: "192.168.65.254", port: 18088, want: at == ""},
				{ip: "192.168.65.254", port: 80, want: true},
			} {
				for _, protocol := range []string{"TCP", "UDP"} {
					want := c.want || c.ip == "192.168.65.254" && protocol == "UDP"
					if got := lets(r, c.ip, c.pod, protocol, c.port); got != want {
						t.Errorf("%q %q: %s %s %d is let out: %v", at, server, c.ip, protocol, c.port, got)
					}
				}
			}
		}
	}
}

// Catches: a policy of a version before, or of other settings, that is taken for the right one and stays.
func TestAnotherPolicyDiffers(t *testing.T) {
	var old Policy
	if err := json.Unmarshal([]byte(`{"spec":{"podSelector":{},"policyTypes":["Egress"],"egress":[
		{"to":[{"ipBlock":{"cidr":"0.0.0.0/0","except":["192.168.65.254/32"]}}]},
		{"to":[{"ipBlock":{"cidr":"192.168.65.254/32"}}],"ports":[{"protocol":"TCP","port":1,"endPort":18087},
			{"protocol":"TCP","port":18089,"endPort":65535},{"protocol":"UDP","port":1,"endPort":65535}]}]}}`), &old); err != nil {
		t.Fatal(err)
	}
	s, err := Parse("192.168.65.254:18088", "")
	if err != nil {
		t.Fatal(err)
	}
	if !old.Differs(s) {
		t.Error("the policy of before passes")
	}
	raw, err := Object("demo", s)
	if err != nil {
		t.Fatal(err)
	}
	var now Policy
	if err := json.Unmarshal(raw, &now); err != nil {
		t.Fatal(err)
	}
	other, err := Parse("192.168.65.254:18088", "169.254.10.11")
	if err != nil {
		t.Fatal(err)
	}
	if now.Differs(s) || !now.Differs(other) || !now.Differs(Settings{}) {
		t.Error("its own, or that of other settings")
	}
}

// Catches: at the first or the last port, a port range whose end is before its start or beyond 65535, which the
// cluster would refuse; and at the first port, that port of the machine let out.
func TestAtTheEdgePortsTheRangesAreWhole(t *testing.T) {
	for _, at := range []string{"192.168.65.254:1", "192.168.65.254:65535"} {
		s, err := Parse(at, "")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(spec(s))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Egress []struct {
				Ports []struct {
					Protocol string
					Port     int
					EndPort  *int
				} `json:"ports"`
			} `json:"egress"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		for _, rule := range doc.Egress {
			for _, p := range rule.Ports {
				if p.Port < 1 || p.Port > 65535 || p.EndPort != nil && (*p.EndPort < p.Port || *p.EndPort > 65535) {
					t.Errorf("%s: %s from %d is no whole range: %s", at, p.Protocol, p.Port, raw)
				}
			}
		}
		if at == "192.168.65.254:1" {
			var r rules
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			if lets(r, "192.168.65.254", false, "TCP", 1) {
				t.Errorf("%s: TCP 1 of the machine is let out", at)
			}
		}
	}
}

// Catches: environments of a cluster without any setting that the loop leaves without the policy.
func TestWithoutSettingsEveryEnvironmentNeedsThePolicy(t *testing.T) {
	cluster(t, environments("one"), `{"items":[]}`)
	k, err := kube.Admin()
	if err != nil {
		t.Fatal(err)
	}
	envs, err := k.Environments()
	if err != nil {
		t.Fatal(err)
	}
	if got := plan(envs, nil, Settings{}); len(got) != 1 || !got[0].create {
		t.Errorf("%v", got)
	}
}
