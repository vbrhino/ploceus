package platform

import (
	"os"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

func TestMain(m *testing.M) {
	// One of the shell would give every fake run of local/up.sh the stand-in.
	if err := os.Unsetenv("PLOCEUS_STAND_IN"); err != nil {
		panic(err)
	}
	os.Exit(kubetest.Run(m))
}
