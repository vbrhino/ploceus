package main

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a question of kubectl exec that isn't wired to its answer, a flag
// after "--" taken by ploceus, a lost exit code, a broken config that stops the
// runner of a pod, and a role of a pod taken for a typed command.
func TestARunThroughTheHiddenCommands(t *testing.T) {
	if !inAPod([]string{"offload", "run"}) {
		t.Error("offload takes the cluster of a person")
	}
	base := t.TempDir()
	var folders []string
	for _, name := range []string{"chunks", "ctl", "work", "out"} {
		dir := filepath.Join(base, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		folders = append(folders, "--"+name, dir)
	}
	config := filepath.Join(base, "config.yaml")
	if err := os.WriteFile(config, []byte("no: such setting\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ploceus := func(stdin string, exit int, args ...string) string {
		t.Helper()
		// The folders first: what follows "--" is the command.
		args = append(append([]string{"-test.run=^TestAsMain$", "--", "offload"}, folders...), args...)
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "AS_MAIN=1", "PLOCEUS_CONFIG="+config, "GORACE=atexit_sleep_ms=0")
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		code := 0
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			code = failed.ExitCode()
		}
		if code != exit {
			t.Fatalf("%v ended with %d, not %d: %s", args, code, exit, out)
		}
		// Where main returns, the test that called it says that it passed, and with coverage how much it covered.
		said, _, _ := strings.Cut(string(out), "PASS\n")
		return said
	}
	content := "content"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	manifest := `{"version":1,"entries":[{"path":"sub/file","size":7,"chunks":["` + hash + `"]}]}`
	raw := sha256.Sum256([]byte(content))
	var zipped strings.Builder
	z := gzip.NewWriter(&zipped)
	_, err := z.Write([]byte(string(binary.BigEndian.AppendUint32(nil, 7)) + string(raw[:]) + content + "\x00\x00\x00\x00"))
	if err := errors.Join(err, z.Close()); err != nil {
		t.Fatal(err)
	}
	batch := zipped.String()

	tools := filepath.Join(base, "tools")
	if err := os.Mkdir(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	ploceus("", 0, "prepare", "--tools", tools)
	if _, err := os.Stat(filepath.Join(tools, "ploceus")); err != nil {
		t.Error("prepare:", err)
	}
	ploceus("", 3, "end")
	if said := ploceus(manifest, 0, "missing"); said != hash+"\nwhole\n" {
		t.Errorf("missing %q", said)
	}
	ploceus("", 9, "start") // before its chunk: a no, which no broken line gives
	ploceus(batch, 0, "receive")
	ploceus("", 0, "start")
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	said := ploceus("", 4, "run", "--dir", "sub", "--timeout", "1m", "--", self, "-test.run=^TestACommandOfARun$", "--", "--out", "file")
	if !strings.Contains(said, `[--out file] content`) {
		t.Errorf("run said %q", said)
	}
	if said := ploceus("", 0, "log", "--from", "1"); !strings.Contains(said, `--out file] content`) || strings.HasPrefix(said, "[") {
		t.Errorf("log %q", said)
	}
	if said := ploceus("", 0, "end"); !strings.Contains(said, `"exit":4,"why":"ended"`) {
		t.Errorf("end %q", said)
	}
	ploceus("", 0, "done")
	if said := ploceus("", 0, "io"); said != "" {
		t.Errorf("io said %q", said)
	}
}

// TestACommandOfARun is the command of the run above.
func TestACommandOfARun(*testing.T) {
	if os.Getenv("AS_MAIN") == "" {
		return
	}
	kubetest.EndsWithin(2 * time.Minute)
	content, _ := os.ReadFile("file")
	fmt.Println(flag.Args(), string(content))
	os.Exit(4)
}
