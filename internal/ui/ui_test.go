package ui

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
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
		{"GET", "/api/jobs", "localhost:1", "", 200},
		{"GET", "/api/jobs", "evil.example", "", 403},
		{"GET", "/", "evil.example", "", 403},
		{"POST", "/api/environments/alpha", "127.0.0.1:1", "", 403},
		{"POST", "/api/environments/alpha", "127.0.0.1:1", "1", 400}, // past the guard: no action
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

// Catches: an import that slips in, so that the server starts and then fails for want of a laptop.
func TestTheClusterPartNeedsNoLaptop(t *testing.T) {
	const module = "github.com/vbrhino/ploceus/internal/"
	// Listed from here, and only this package: a change in what it imports builds the test again, so no cached result hides it.
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	needed := strings.Fields(string(out))
	if err != nil || !slices.Contains(needed, module+"api") || !slices.Contains(needed, module+"ui") {
		t.Fatalf("go list: %v %s", err, out)
	}
	for _, name := range []string{"laptop", "checkout"} {
		if slices.Contains(needed, module+name) {
			t.Errorf("internal/api or internal/ui imports internal/%s", name)
		}
	}
}
