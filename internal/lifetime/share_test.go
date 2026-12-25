package lifetime

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: a cluster that can't be read taken for an environment that isn't there, one that isn't there answered as a
// failure of the cluster, and a write that failed answered as done.
func TestShareSaysWhatFailed(t *testing.T) {
	const there = `echo '{"metadata":{"name":"a","resourceVersion":"1"}}'`
	for name, c := range map[string]struct {
		get, patch     string
		chosen, failed bool
	}{
		"unreadable": {"echo MARK >&2; exit 1", "", false, true},
		"not there":  {"echo 'Error from server (NotFound): no namespace' >&2; exit 1", "", true, false},
		"refused":    {there, "echo 'Error from server (Forbidden): MARK' >&2; exit 1", true, true},
	} {
		dir := t.TempDir()
		script := "#!/bin/sh\ncase \"$*\" in\n*get*) " + c.get + ";;\n*patch*) " + c.patch + ";;\nesac\n"
		for _, tool := range []string{"kubectl", "helm", "docker"} {
			if err := os.WriteFile(filepath.Join(dir, tool), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		chosen := false
		err := Share(kube.Cluster{}, "a", func(n kube.Namespace) ([]string, error) {
			chosen = true
			if n.Metadata.Name == "" {
				return nil, nil // nothing to write for what isn't there
			}
			return []string{"key"}, nil
		})
		if chosen != c.chosen || (err != nil) != c.failed || errors.Is(err, kube.ErrChanged) {
			t.Errorf("%s: %v, chosen %v", name, err, chosen)
		}
	}
}
