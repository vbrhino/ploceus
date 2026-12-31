package ui

// The server at a named address, where strangers reach it. Only what is here reads who sent a request.

import (
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/vbrhino/ploceus/internal/api"
)

// requestsOfPlace are the requests of one place that are in progress at once, so that it can't hold every connection.
const requestsOfPlace = 64

// behindProxy tells apart who reaches the server through the ingress controller.
type behindProxy struct {
	pods   netip.Prefix
	inside []netip.Prefix // where pods also show from
	mu     sync.Mutex
	busy   map[string]int
}

// admit lets a request in that names the address of the page and comes from outside the cluster, and marks it with its
// place. done gives that place back.
func (b *behindProxy) admit(r *http.Request, address string) (marked *http.Request, done func(), err error) {
	if !strings.EqualFold(r.Host, address) {
		return nil, nil, api.Problem{Status: http.StatusForbidden, Text: "unknown host"}
	}
	place, err := b.place(r.Header)
	if err != nil {
		return nil, nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.busy[place] >= requestsOfPlace {
		return nil, nil, api.Problem{Status: http.StatusTooManyRequests, Text: "too many requests from this place at once; try again"}
	}
	b.busy[place]++
	return api.AtPlace(r, place), func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.busy[place]--; b.busy[place] == 0 {
			delete(b.busy, place)
		}
	}, nil
}

// place is where a request comes from: the address that the proxy wrote last, for IPv6 its /64, which one machine has
// all of. Who can't be told, or counts as a pod, has none. A refusal repeats nothing that was sent.
func (b *behindProxy) place(header http.Header) (string, error) {
	refused := func(why string) (string, error) { return "", api.Problem{Status: http.StatusForbidden, Text: why} }
	const unsaid = "the ingress controller doesn't say where the request comes from; an admin looks at its settings"
	sent := header.Values("X-Forwarded-For")
	if len(sent) == 0 {
		return refused(unsaid)
	}
	parts := strings.Split(sent[len(sent)-1], ",")
	from, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1]))
	if err != nil || from.Zone() != "" { // an address with a zone is in no range
		return refused(unsaid)
	}
	from = from.Unmap()
	if !b.pods.IsValid() || from.Is4() != b.pods.Addr().Is4() {
		return refused("the server can't tell this address from a pod; an admin looks at network.pods")
	}
	if b.pods.Contains(from) || slices.ContainsFunc(b.inside, func(p netip.Prefix) bool { return p.Contains(from) }) {
		return refused("pods can't use this address")
	}
	if from.Is4() {
		return from.String(), nil
	}
	network, err := from.Prefix(64)
	if err != nil {
		return refused(unsaid)
	}
	return network.String(), nil
}
