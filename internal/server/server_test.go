package server

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// Catches: a UI without login that listens on every address of a laptop.
func TestItRunsInTheClusterOnly(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	refused := make(chan error, 1)
	go func() { refused <- Run() }()
	select {
	case err := <-refused:
		if err == nil {
			t.Error("served outside a cluster")
		}
	case <-time.After(5 * time.Second):
		t.Error("serves outside a cluster")
	}
}

// Catches: the setting of the chart that says whether the pod of the copies runs here not reaching the server, so that
// the page is told about copies nobody makes, or told nothing while they are made.
func TestTheServerKnowsWhetherTheCopiesRunHere(t *testing.T) {
	for given, want := range map[string]bool{"true": true, "false": false, "": false, "True": false, "1": false} {
		t.Setenv("PLOCEUS_COPIES", given)
		s, _ := service(nil)
		if s.Copies != want {
			t.Errorf("PLOCEUS_COPIES %q: %v, want %v", given, s.Copies, want)
		}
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
			t.Errorf("internal/api, internal/ui or internal/server imports internal/%s", name)
		}
	}
}
