package ui

import (
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/api"
)

// Catches: the page or the API served without the guard, or the two not fitting in one mux.
func TestOnlyThisPageIsServed(t *testing.T) {
	pages, err := handler("127.0.0.1:1", &api.Service{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, path, host, header string
		status                     int
	}{
		{"GET", "/", "127.0.0.1:1", "", 200},
		{"GET", "/api/jobs", "localhost:1", "", 503}, // past the guard: this server has no sign-in
		{"GET", "/api/jobs", "evil.example", "", 403},
		{"GET", "/", "evil.example", "", 403},
		{"POST", "/api/environments/alpha", "127.0.0.1:1", "", 403},
		{"POST", "/api/environments/alpha", "127.0.0.1:1", "1", 503}, // past the guard
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader("{}"))
		req.Host = c.host
		req.Header.Set("X-Ploceus", c.header)
		res := httptest.NewRecorder()
		pages.ServeHTTP(res, req)
		if res.Code != c.status {
			t.Errorf("%s %s of %s: %d %s", c.method, c.path, c.host, res.Code, res.Body)
		}
		// A sign-in comes back with its code in the address: no other site may learn it.
		// Nor may a window that another site opened reach it.
		if res.Code != 403 && (res.Header().Get("Referrer-Policy") != "no-referrer" || res.Header().Get("Cross-Origin-Opener-Policy") != "same-origin") {
			t.Errorf("%s %s: %v", c.method, c.path, res.Header())
		}
	}
}

// Catches: a website that reaches the server through a port-forward, or a person who can't, on another port than 18090.
func TestTheServerIsOnlyOpenedFromThisMachine(t *testing.T) {
	pages, err := ClusterHandler(&api.Service{}, false, netip.Prefix{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, path, host, header string
		status                     int
	}{
		{"GET", "/", "127.0.0.1:5555", "", 200},
		{"GET", "/api/jobs", "localhost", "", 503},
		{"GET", "/api/jobs", "evil.example:18090", "", 403},
		{"GET", "/api/jobs", "127.0.0.1.evil.example", "", 403},
		{"GET", "/healthz", "10.42.0.9:8080", "", 403}, // the probe has a port of its own
		{"POST", "/api/environments/alpha", "127.0.0.1:5555", "", 403},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader("{}"))
		req.Host = c.host
		req.Header.Set("X-Ploceus", c.header)
		res := httptest.NewRecorder()
		pages.ServeHTTP(res, req)
		if res.Code != c.status {
			t.Errorf("%s %s of %s: %d %s", c.method, c.path, c.host, res.Code, res.Body)
		}
	}
}

// Catches: a path of the API served here, beside the table, so no description has it.
func TestTheAPIComesFromTheTableOnly(t *testing.T) {
	raw, err := os.ReadFile("ui.go")
	if err != nil {
		t.Fatal(err)
	}
	if found := regexp.MustCompile(`"(?:[A-Z]+ )?/api\b[^"\n]*"`).FindAll(raw, -1); found != nil {
		t.Errorf("ui.go names paths of the API: %s", found)
	}
}
