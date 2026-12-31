package machine

// What a NetworkPolicy of somebody else may not let out. Policies only add up, so one rule that lets out to a closed
// address opens it beside the policy of the server.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// judged is what of a NetworkPolicy decides where its pods may send. policyTypes is left out on purpose: the rules are
// judged whether it names Egress or not.
type judged struct {
	Kind string
	Spec *struct {
		Egress []struct {
			To    []*peer
			Ports []struct {
				Port    any
				EndPort *int
			}
		}
	}
}

type peer struct {
	IPBlock *struct {
		CIDR   string
		Except []string
	}
	PodSelector, NamespaceSelector *struct{}
}

// Refuse says why a NetworkPolicy, as JSON, may not be in an environment: the first rule that lets out to a closed
// address, or what can't be read of it. It gives nil for one that may.
func Refuse(s Settings, policy []byte) error {
	var p judged
	if err := json.Unmarshal(policy, &p); err != nil {
		return fmt.Errorf("can't read the NetworkPolicy: %w", err)
	}
	if p.Kind != "NetworkPolicy" || p.Spec == nil {
		return errors.New("can't read the NetworkPolicy: it is none, or has no spec")
	}
	for i, rule := range p.Spec.Egress {
		onlyDNS := len(rule.Ports) > 0
		for _, port := range rule.Ports {
			onlyDNS = onlyDNS && port.Port == float64(53) && (port.EndPort == nil || *port.EndPort == 53)
		}
		to := rule.To
		if len(to) == 0 { // every address
			to = []*peer{block("0.0.0.0/0"), block("::/0")}
		}
		for _, peer := range to {
			if peer == nil || peer.IPBlock == nil && peer.PodSelector == nil && peer.NamespaceSelector == nil {
				return fmt.Errorf("can't read the NetworkPolicy: spec.egress[%d] has a peer without ipBlock or selector", i)
			}
			if peer.IPBlock == nil {
				continue
			}
			cidr, err := prefix(peer.IPBlock.CIDR)
			except := make([]netip.Prefix, len(peer.IPBlock.Except))
			for j := 0; err == nil && j < len(except); j++ {
				except[j], err = prefix(peer.IPBlock.Except[j])
			}
			if err != nil {
				return fmt.Errorf("can't read the NetworkPolicy: spec.egress[%d]: %w", i, err)
			}
			if onlyDNS {
				for _, a := range s.DNS {
					except = append(except, netip.PrefixFrom(a, a.BitLen()))
				}
			}
			for _, family := range [][]any{closedIPv4, closedIPv6} {
				for _, text := range family {
					closed := netip.MustParsePrefix(text.(string))
					if !cidr.Overlaps(closed) {
						continue
					}
					if cidr.Bits() > closed.Bits() {
						closed = cidr
					}
					if !covered(closed, except) {
						return refusal(i, text.(string), cidr, family)
					}
				}
			}
		}
	}
	return nil
}

// refusal says what to write. Kubernetes takes an except only when it is a smaller range inside its cidr, so only those
// are named, and a cidr inside a closed range has none that would do.
func refusal(rule int, address string, cidr netip.Prefix, family []any) error {
	var inside []string
	todo := ""
	for _, a := range family {
		switch closed := netip.MustParsePrefix(a.(string)); {
		case !closed.Overlaps(cidr):
		case closed.Bits() <= cidr.Bits():
			// An empty to would let out to everything.
			todo = "its ipBlock " + cidr.String() + " has nothing else: remove the block, and the whole rule when its to has no other"
		default:
			inside = append(inside, a.(string))
		}
	}
	if todo == "" {
		todo = "leave " + strings.Join(inside, ", ") + " out with except in the ipBlock, or write no such rule at all"
	}
	return fmt.Errorf("spec.egress[%d] lets out to %s, which is closed to every pod here; %s: Ploceus lets out what isn't closed", rule, address, todo)
}

func block(cidr string) *peer {
	p := &peer{}
	p.IPBlock = &struct {
		CIDR   string
		Except []string
	}{CIDR: cidr}
	return p
}

// prefix reads a range. An IPv4 one that is written as IPv6 counts as IPv4, which netip would never match it with.
func prefix(text string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(text)
	if err == nil && p.Addr().Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	return p.Masked(), err
}

// covered says whether the ranges together hold every address of p: one that holds it all, or both halves of it.
func covered(p netip.Prefix, by []netip.Prefix) bool {
	var inside []netip.Prefix
	for _, b := range by {
		if !b.Overlaps(p) {
			continue
		}
		if b.Bits() <= p.Bits() {
			return true
		}
		inside = append(inside, b)
	}
	if len(inside) == 0 {
		return false
	}
	// The upper half starts with the first bit after those of p set.
	raw := p.Addr().AsSlice()
	raw[p.Bits()/8] |= 0x80 >> (p.Bits() % 8)
	upper, _ := netip.AddrFromSlice(raw)
	return covered(netip.PrefixFrom(p.Addr(), p.Bits()+1), inside) && covered(netip.PrefixFrom(upper, p.Bits()+1), inside)
}
