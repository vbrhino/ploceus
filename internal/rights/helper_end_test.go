package rights

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: the fake kubectl mode of the test program that runs on without an end.
func TestFakeKubectlEnds(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	kubectl := filepath.Join(dir, "kubectl")
	if err := os.Symlink(self, kubectl); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(kubectl, "-n", "alpha", "create", "-f", "-")
	cmd.Env = append(os.Environ(), "FAKE_CLUSTER="+dir, "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
	kubetest.EndsByKill(t, cmd)
}
