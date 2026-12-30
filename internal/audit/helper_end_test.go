package audit

import (
	"os"
	"os/exec"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: the fake kubectl mode of the test program that runs on without an end.
func TestFakeKubectlEnds(t *testing.T) {
	cmd := exec.Command(os.Args[0], "get", "configmap")
	cmd.Env = append(os.Environ(), "FAKE_KUBECTL="+t.TempDir(), "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
	kubetest.EndsByKill(t, cmd)
}
