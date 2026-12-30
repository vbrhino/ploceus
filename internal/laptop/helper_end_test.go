package laptop

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a helper mode of the test program that runs on without an end.
func TestHelperModesEnd(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	kubectl := filepath.Join(dir, "kubectl")
	if err := os.Symlink(self, kubectl); err != nil {
		t.Fatal(err)
	}
	modes := []struct {
		name string
		bin  string
		args []string
		env  []string
	}{
		{"login helper", self, []string{"credentials"}, []string{"FAKE_SERVER=http://127.0.0.1:1", "PLOCEUS_HOME=" + t.TempDir()}},
		{"kubectl", kubectl, []string{"get", "namespaces"}, []string{"FAKE_CLUSTER=http://127.0.0.1:1"}},
		{"cli", self, []string{"cli", "0", "true"}, nil},
		{"ide", self, []string{"ide", "0", filepath.Join(t.TempDir(), "env")}, nil},
		{"guard", self, []string{"guard", ""}, nil},
		{"reaper", self, []string{"reaper"}, nil},
		{"testapp", self, []string{"testapp", "-1"}, nil},
		{"port child", self, []string{"-test.run=^TestAPortOfATestBelongsToOneProgram$"}, []string{"PORT_OF_ANOTHER=" + strconv.Itoa(freePort(t))}},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			cmd := exec.Command(m.bin, m.args...)
			cmd.Env = append(append(os.Environ(), m.env...), "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
			kubetest.EndsByKill(t, cmd)
		})
	}
}
