package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: the verb of "server" swallowing what runs in the cluster, a command that isn't wired, or one that is given
// no policies of the server to look for.
func TestServerCheck(t *testing.T) {
	kubetest.Kubectl(t, "false")
	var out strings.Builder
	if err := dispatch([]string{"server"}, &out); err == nil || !strings.Contains(err.Error(), "server runs inside the cluster") {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$*\" in *jsonpath=*server*) printf https://127.0.0.1:1;; *) echo '{\"items\":[]}';; esac\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	err := dispatch([]string{"server", "check", "http://ui.example"}, &out)
	if err == nil || !strings.HasPrefix(out.String(), "address: http://ui.example\n") ||
		!strings.Contains(out.String(), "ValidatingAdmissionPolicy ploceus-pods: isn't there") {
		t.Error(err, out.String())
	}
}
