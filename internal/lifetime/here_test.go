package lifetime

import (
	"io"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: an environment made from a folder of a cluster elsewhere.
func TestCreatingNeedsAClusterOnThisMachine(t *testing.T) {
	kubetest.OnlyHere(t, "env create", func() error { return Create(io.Discard, "alpha", "alice", nil) })
}
