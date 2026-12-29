package deploy

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a deploy, a removal or an install of the shared infra that starts in a folder of a cluster elsewhere.
func TestDeployingNeedsAClusterOnThisMachine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ploceus.yaml"), []byte("name: shop\nbuild: {app: .}\ndeploy: [echo]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for command, run := range map[string]func() error{
		"deploy":         func() error { return Run(Source{Dir: dir}, "alpha") },
		"destroy":        func() error { return Destroy(io.Discard, "shop", "alpha") },
		"shared install": func() error { return InstallShared(io.Discard, "") },
	} {
		t.Run(command, func(t *testing.T) { kubetest.OnlyHere(t, command, run) })
	}
}
