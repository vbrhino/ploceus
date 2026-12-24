package lifetime

import (
	"io"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: "env delete admin" removes the credentials of the admin.
func TestDeleteRefusesAdmin(t *testing.T) {
	calls := kubetest.Kubectl(t, kubetest.Environment("alice"))
	if err := Delete(io.Discard, "admin", true); err == nil || calls() != "" {
		t.Error(err, calls())
	}
}
