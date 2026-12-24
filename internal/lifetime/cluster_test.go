package lifetime

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

const absent = `echo 'Error from server (NotFound): namespaces "alpha" not found' >&2; exit 1`

// server is a fake kubectl for a cluster as the server sees it. It answers for the namespace alpha as told, and the
// first "refused" applies fail with the error. It gives the calls, what was applied, and the folder of the credentials.
func server(t *testing.T, namespace, refused, reason string) (calls, applied func() string, home string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *"get -o json namespace "*) ` + namespace + `;;
  *"get -o json configmap ploceus-policy"*) echo '{"data":{}}';;
  *"apply -f -"*) cat > applied; echo x >> applies; [ $(grep -c x applies) -gt ` + refused + ` ] || { echo '` + reason + `' >&2; exit 1; };;
  *) cat >/dev/null;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv(kube.PodKubeconfig, "")
	config.Current = config.Config{SecretStore: "vault", Variables: map[string]string{"TOKEN": "key"}}
	t.Cleanup(func() { config.Current = config.Config{} })
	read := func(name string) func() string {
		return func() string { raw, _ := os.ReadFile(filepath.Join(dir, name)); return string(raw) }
	}
	return read("calls"), read("applied"), dir
}

const forbidden = "Error from server (Forbidden): serviceaccounts is forbidden"

// Catches: the server mints tokens or writes keys; an environment of the server without its variables; a wait for them
// that the time limit of the server cuts off.
func TestCreateForTheServerMakesNoKeyAndWaitsForTheVariables(t *testing.T) {
	calls, applied, home := server(t, absent, "0", "")
	var out strings.Builder
	if err := CreateIn(&out, kube.Cluster{Steady: true, OwnClock: true}, "alpha", "alice"); err != nil {
		t.Fatal(err)
	}
	made := calls()
	files, _ := filepath.Glob(filepath.Join(home, "alpha*"))
	if strings.Contains(made, "create token") || len(files) != 0 {
		t.Errorf("files %v, calls %s", files, made)
	}
	if !strings.Contains(applied(), "kind: ExternalSecret") {
		t.Errorf("applied %s", applied())
	}
	if !strings.Contains(made, "externalsecret/ploceus-variables --timeout=150s --request-timeout=160s\n") {
		t.Errorf("calls %s", made)
	}
	if !strings.Contains(out.String(), "ploceus env create alpha --owner alice") {
		t.Errorf("answer %q", out.String())
	}
}

// Catches: a new environment refused to the server, whose rights in it arrive a moment after it was made.
func TestCreateAppliesAgainUntilTheRightsAreThere(t *testing.T) {
	calls, _, _ := server(t, absent, "2", forbidden)
	if err := CreateIn(io.Discard, kube.Cluster{}, "alpha", "alice"); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(calls(), "apply -f -"); n != 3 {
		t.Errorf("applied %d times", n)
	}
}

// Catches: an error that no waiting solves, repeated until the person gives up.
func TestCreateRepeatsOnlyWhatIsForbidden(t *testing.T) {
	calls, _, _ := server(t, absent, "2", "error: invalid manifest")
	if err := CreateIn(io.Discard, kube.Cluster{}, "alpha", "alice"); err == nil || strings.Count(calls(), "apply -f -") != 1 {
		t.Error(err, calls())
	}
}

// Catches: whoever makes an environment again on the server drops the times that an admin gave it, or is told to run a
// command that drops them.
func TestCreateForTheServerKeepsTheTimesOfAnEnvironment(t *testing.T) {
	_, applied, _ := server(t, `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice"},"annotations":{"ploceus.dev/delete-after":"30d","ploceus.dev/sleep-after":"2h"}}}'`, "0", "")
	var out strings.Builder
	if err := CreateIn(&out, kube.Cluster{}, "alpha", "alice"); err != nil {
		t.Fatal(err)
	}
	if doc := applied(); !strings.Contains(doc, `ploceus.dev/delete-after: "30d"`) || !strings.Contains(doc, `ploceus.dev/sleep-after: "2h"`) {
		t.Errorf("applied %s", doc)
	}
	if !strings.Contains(out.String(), "--owner alice --delete-after 30d --sleep-after 2h\n") {
		t.Errorf("answer %q", out.String())
	}
}
