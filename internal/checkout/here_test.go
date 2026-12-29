package checkout

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a ref unpacked, or the environment of a folder remembered, for a cluster elsewhere, and a watch that
// goes on there.
func TestSendingACheckoutNeedsAClusterOnThisMachine(t *testing.T) {
	dir, _ := repository(t)
	if err := os.WriteFile(filepath.Join(dir, "ploceus.yaml"), []byte("name: shop\nbuild: {app: .}\ndeploy: [echo]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitAs(t, dir, "add", "ploceus.yaml")
	gitAs(t, dir, "commit", "-qm", "v2")
	for name, c := range map[string]struct {
		command string
		run     func() error
	}{
		"the working copy": {"deploy", func() error { return Deploy(dir, "alpha", "", false) }},
		"a ref":            {"deploy", func() error { return Deploy(dir, "alpha", "HEAD", false) }},
		"push":             {"push", func() error { return Push(io.Discard, dir, "alpha", false) }},
	} {
		t.Run(name, func(t *testing.T) { kubetest.OnlyHere(t, c.command, c.run) })
	}
	// Without an environment: the refusal comes before the question which one. And --watch ends at once.
	for _, watch := range []bool{false, true} {
		calls, untouched := kubetest.Recorded(t, kubetest.ThereServer)
		if err := Push(io.Discard, dir, "", watch); err == nil || err.Error() != kubetest.Refusal("push") || calls() != "" || !untouched() {
			t.Errorf("watch %v: %v, called %q", watch, err, calls())
		}
	}
}
