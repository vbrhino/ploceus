package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: --make that makes without --yes, --yes that makes nothing, and the piece for the values on another output
// than stdout.
func TestServerSecretsMakeNeedsYes(t *testing.T) {
	calls := kubetest.Kubectl(t, "false")
	dir := os.Getenv("PLOCEUS_HOME")
	// A cluster without the chart and without anything in it.
	script := `#!/bin/sh
echo "$*" >> "` + dir + `/calls"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"create -f -"*) cat >/dev/null; printf 'u 1';;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args    string
		creates int
		stdout  string
	}{
		{"server secrets --make", 0, ""},
		{"server secrets --make --yes", 2, "certificates:\n  webhook:\n    ca: |\n      -----BEGIN CERTIFICATE-----\n"},
	} {
		var out strings.Builder
		if err := dispatch(strings.Fields(c.args), &out); err != nil {
			t.Fatal(c.args, err)
		}
		if got := strings.Count(calls(), "create -f -"); got != c.creates {
			t.Errorf("%s: %d creates, want %d:\n%s", c.args, got, c.creates, calls())
		}
		if !strings.HasPrefix(out.String(), c.stdout) || c.stdout == "" && out.Len() > 0 {
			t.Errorf("%s: stdout %q", c.args, out.String())
		}
	}
}
