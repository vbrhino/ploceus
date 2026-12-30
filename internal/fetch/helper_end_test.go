package fetch

import (
	"os"
	"os/exec"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: the credential mode of the test program that runs on without an end.
func TestCredentialHelperEnds(t *testing.T) {
	cmd := exec.Command(os.Args[0], "credential", t.TempDir(), "get")
	cmd.Env = append(os.Environ(), "PLOCEUS_AS_CREDENTIAL=1", "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
	kubetest.EndsByKill(t, cmd)
}
