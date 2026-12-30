package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

func TestHelperModesEnd(t *testing.T) {
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	kubectl := filepath.Join(dir, "kubectl")
	if err := os.Symlink(self, kubectl); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		bin  string
		args []string
		env  []string
	}{
		{"fake kubectl", kubectl, []string{"get", "-o", "json", "namespace", "alpha"}, []string{"FAKE_KUBECTL=" + dir}},
		{"interrupted deploy", os.Args[0], []string{"-test.run=^TestAnInterruptedDeployLeavesNoKey$"}, []string{"INTERRUPT_WITH=INT", "INTERRUPTED=deploy"}},
		{"unread deploy", os.Args[0], []string{"-test.run=^TestADeployWhoseOutputIsNotReadLeavesNoKey$"}, []string{"UNREAD=deploy", "RESULT=" + filepath.Join(dir, "left")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command(c.bin, c.args...)
			cmd.Env = append(append(os.Environ(), c.env...), "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
			kubetest.EndsByKill(t, cmd)
		})
	}
}
