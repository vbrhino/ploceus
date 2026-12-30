package clean

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: the fake kubectl mode of the test program that runs on without an end.
func TestFakeKubectlEnds(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "get", "-o", "json", "namespaces")
	cmd.Env = append(os.Environ(), "CLEAN_FAKE="+file, "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
	kubetest.EndsByKill(t, cmd)
}
