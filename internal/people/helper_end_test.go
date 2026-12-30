package people

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a fake program of the test program that runs on without an end.
func TestFakeProgramsEnd(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kubectl", "helm", "docker"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, name)
			if err := os.Symlink(self, bin); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bin)
			cmd.Env = append(os.Environ(), "FAKE_CLUSTER="+dir, "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
			kubetest.EndsByKill(t, cmd)
		})
	}
}
