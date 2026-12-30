package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

const (
	aCopy   = "2026-12-29T10-00-00Z.yaml"
	wholeOf = "backup: {}\n# end of the backup\n"
)

// copiesPod fakes an installation: deployment is what the read of it does, and sent what the pod prints for a copy.
func copiesPod(t *testing.T, deployment, sent string) (calls func() string) {
	t.Helper()
	kubetest.Kubectl(t, "false")
	dir := os.Getenv("PLOCEUS_HOME")
	script := "#!/bin/sh\ncd '" + dir + "'\necho \"$*\" >> asked\ncase \"$*\" in\n" +
		"*jsonpath=*server*) printf https://127.0.0.1:1;;\n" +
		"*'get deployment copies'*) " + deployment + ";;\n" +
		"*'get configmap ploceus-copies'*) printf 'a copy is\\033[31m missing';;\n" +
		"*'-- ploceus copies list') echo '" + aCopy + "  41 bytes';;\n" +
		"*'-- ploceus copies get '*) cat sent;;\n" +
		"*) echo 'not faked' >&2; exit 1;; esac\n"
	for name, text := range map[string]string{"kubectl": script, "sent": sent} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return func() string { raw, _ := os.ReadFile(filepath.Join(dir, "asked")); return string(raw) }
}

const there = "echo deployment.apps/copies"

func dispatched(args ...string) (string, error) {
	var out strings.Builder
	err := dispatch(args, &out)
	return out.String(), err
}

// Catches: the commands not wired; the problem of the note not shown, or with what colours the terminal.
func TestBackupListAndGet(t *testing.T) {
	calls := copiesPod(t, there, wholeOf)
	out, err := dispatched("backup", "list")
	if err != nil || out != "problem: a copy is[31m missing\n"+aCopy+"  41 bytes\n" {
		t.Errorf("%v %q", err, out)
	}
	out, err = dispatched("backup", "get", aCopy)
	if err != nil || out != wholeOf {
		t.Errorf("%v %q", err, out)
	}
	if !strings.Contains(calls(), "-n ploceus-system exec deployment/copies -- ploceus copies get "+aCopy) {
		t.Error(calls())
	}
}

// Catches: a deleted note that looks like all being well.
func TestBackupListWithoutTheNote(t *testing.T) {
	copiesPod(t, there, wholeOf)
	file := filepath.Join(os.Getenv("PLOCEUS_HOME"), "kubectl")
	script, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	gone := strings.Replace(string(script), `printf 'a copy is\033[31m missing'`, `echo 'Error from server (NotFound)' >&2; exit 1`, 1)
	if err := os.WriteFile(file, []byte(gone), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := dispatched("backup", "list")
	if err != nil || !strings.HasPrefix(out, "problem: configmap ploceus-copies is missing") || !strings.HasSuffix(out, aCopy+"  41 bytes\n") {
		t.Errorf("%v %q", err, out)
	}
}

// Catches: a copy named after a clock that was ahead listed with that date alone.
func TestACopyNamedAheadSaysWhenItWasMade(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, aCopy)
	made := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	if err := errors.Join(os.WriteFile(file, []byte("abc"), 0o600), os.Chtimes(file, made, made)); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := podCopies(&out, dir); err != nil || out.String() != aCopy+"  3 bytes  made 2026-12-01T08:00:00Z\n" {
		t.Errorf("%v %q", err, out.String())
	}
}

// Catches: a name that isn't one of the list handed to the pod; half a copy written.
func TestBackupGetRefuses(t *testing.T) {
	calls := copiesPod(t, there, "backup: {}\n")
	for name, want := range map[string]string{"../x": "no name of a copy", "": "no name of a copy", "2026-01-01T00-00-00Z.yaml": "there is no copy"} {
		if out, err := dispatched("backup", "get", name); err == nil || out != "" || !strings.Contains(err.Error(), want) {
			t.Error(name, out, err)
		}
	}
	if strings.Contains(calls(), "copies get") {
		t.Error(calls())
	}
	if out, err := dispatched("backup", "get", aCopy); err == nil || out != "" || !strings.Contains(err.Error(), "did not arrive whole") {
		t.Error(out, err)
	}
}

// Catches: an installation without the pod that isn't told how to turn copies on; a refusal told as "off".
func TestBackupWithoutThePod(t *testing.T) {
	for _, args := range [][]string{{"backup", "list"}, {"backup", "get", aCopy}} {
		copiesPod(t, "true", "")
		if _, err := dispatched(args...); err == nil || !strings.Contains(err.Error(), "set backup.copies to true") {
			t.Error(args, err)
		}
		copiesPod(t, "echo 'Error from server (Forbidden)' >&2; exit 1", "")
		if _, err := dispatched(args...); err == nil || !strings.Contains(err.Error(), "Forbidden") || strings.Contains(err.Error(), "backup.copies") {
			t.Error(args, err)
		}
	}
	if _, err := dispatched("backup", "lsit"); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Error(err)
	}
}

// Catches: the pod of the copies taken for a command that a person types, which looks for the key of an admin; what it
// answers to kubectl exec.
func TestWhatThePodAnswers(t *testing.T) {
	if !inAPod([]string{"copies"}) || !inAPod([]string{"copies", "get"}) {
		t.Error("copies runs in a pod")
	}
	dir := t.TempDir()
	for name, text := range map[string]string{aCopy: wholeOf, "2026-12-29T10-00-01Z.incomplete.yaml": "abc"} {
		file, at := filepath.Join(dir, name), time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
		if err := errors.Join(os.WriteFile(file, []byte(text), 0o600), os.Chtimes(file, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	if err := podCopies(&out, dir); err != nil || out.String() != "2026-12-29T10-00-01Z.incomplete.yaml  3 bytes  not complete\n"+aCopy+"  31 bytes\n" {
		t.Errorf("%v %q", err, out.String())
	}
	out.Reset()
	if err := podCopy(&out, dir, aCopy); err != nil || out.String() != wholeOf {
		t.Errorf("%v %q", err, out.String())
	}
}
