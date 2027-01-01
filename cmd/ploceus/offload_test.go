package main

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/offload"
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
	if made, err := os.ReadDir(tools); err != nil || len(made) != 1 {
		t.Error("prepare made", made, err)
	}
	volume := t.TempDir()
	ploceus("", 1, "prepare", "--tools", tools, "--volume", volume, "--keep=..")
	ploceus("", 0, "prepare", "--tools", tools, "--volume", volume, "--keep=go", "--keep", "npm")
	for _, name := range []string{"chunks", "paths/go", "paths/npm"} {
		if _, err := os.Stat(filepath.Join(volume, name)); err != nil {
			t.Error("prepare:", err)
		}
	}
	ploceus("", 3, "end")
	ploceus("", 3, "reports", "--from", "0")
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
	said := ploceus("", 4, "run", "--dir", "sub", "--timeout", "1m", "--report=sub/file", "--", self, "-test.run=^TestACommandOfARun$", "--", "--out", "file")
	if !strings.Contains(said, `[--out file] content`) {
		t.Errorf("run said %q", said)
	}
	if said := ploceus("", 0, "log", "--from", "1"); !strings.Contains(said, `--out file] content`) || strings.HasPrefix(said, "[") {
		t.Errorf("log %q", said)
	}
	if said := ploceus("", 0, "end"); !strings.Contains(said, `"exit":4,"why":"ended"`) || !strings.Contains(said, `"reports":{`) {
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

// Catches: the io process that ends at TERM before the runner writes the rest of
// its output and its end.
func TestOffloadIODoesNotEndAtTerm(t *testing.T) {
	base := t.TempDir()
	dirs := map[string]string{}
	var folders []string
	for _, name := range []string{"chunks", "ctl", "work", "out"} {
		dir := filepath.Join(base, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		dirs[name] = dir
		folders = append(folders, "--"+name, dir)
	}
	config := filepath.Join(base, "config.yaml")
	if err := os.WriteFile(config, []byte("no: such setting\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) *exec.Cmd {
		args = append(append([]string{"-test.run=^TestAsMain$", "--", "offload"}, folders...), args...)
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "AS_MAIN=1", "PLOCEUS_CONFIG="+config, "GORACE=atexit_sleep_ms=0")
		return cmd
	}
	run := func(stdin string, exit int, args ...string) string {
		t.Helper()
		cmd := command(args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		code := 0
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			code = failed.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != exit {
			t.Fatalf("%v ended with %d, not %d: %s", args, code, exit, out)
		}
		said, _, _ := strings.Cut(string(out), "PASS\n")
		return said
	}
	content := "content"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	manifest := `{"version":1,"entries":[{"path":"file","size":7,"chunks":["` + hash + `"]}]}`
	raw := sha256.Sum256([]byte(content))
	var zipped strings.Builder
	z := gzip.NewWriter(&zipped)
	_, err := z.Write([]byte(string(binary.BigEndian.AppendUint32(nil, 7)) + string(raw[:]) + content + "\x00\x00\x00\x00"))
	if err := errors.Join(err, z.Close()); err != nil {
		t.Fatal(err)
	}
	if said := run(manifest, 0, "missing"); said != hash+"\nwhole\n" {
		t.Fatalf("missing %q", said)
	}
	run(zipped.String(), 0, "receive")
	run("", 0, "start")

	logPath := filepath.Join(base, "log.out")
	start := func(name string, args ...string) (*exec.Cmd, chan struct{}, *error, string) {
		t.Helper()
		path := filepath.Join(base, name+".out")
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		cmd := command(args...)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			out.Close()
			t.Fatal(err)
		}
		out.Close()
		done := make(chan struct{})
		var waitErr error
		go func() { waitErr = cmd.Wait(); close(done) }()
		t.Cleanup(func() {
			select {
			case <-done:
			default:
				_ = cmd.Process.Kill()
				<-done
			}
		})
		return cmd, done, &waitErr, path
	}
	ioCmd, ioDone, ioErr, ioPath := start("io", "io")
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	runnerCmd, runnerDone, runnerErr, runnerPath := start("runner", "run", "--timeout", "1m", "--", self, "-test.run=^TestACommandAfterTerm$")
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(dirs["work"], "go-on"), []byte("go\n"), 0o644)
		select {
		case <-runnerDone:
		default:
			_ = runnerCmd.Process.Kill()
			<-runnerDone
		}
	})
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logCmd := command("log", "--from", "0")
	logCmd.Stdout = logFile
	logErrPath := filepath.Join(base, "log.err")
	logErrs, err := os.Create(logErrPath)
	if err != nil {
		t.Fatal(err)
	}
	logCmd.Stderr = logErrs
	if err := logCmd.Start(); err != nil {
		t.Fatal(err)
	}
	logFile.Close()
	logErrs.Close()
	logDone := make(chan struct{})
	var logErr error
	go func() { logErr = logCmd.Wait(); close(logDone) }()
	t.Cleanup(func() {
		select {
		case <-logDone:
		default:
			_ = logCmd.Process.Kill()
			<-logDone
		}
	})
	read := func(path string) string {
		data, _ := os.ReadFile(path)
		return string(data)
	}
	waitFor := func(what string, is func() bool) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !is(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no %s; runner %q, log %q", what, read(runnerPath), read(logPath))
			}
		}
	}
	waitFor("first line in the runner's log and in the log asked before", func() bool {
		return strings.Contains(read(filepath.Join(dirs["out"], "log")), "first\n") &&
			strings.Contains(read(logPath), "first\n")
	})
	if err := ioCmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirs["work"], "go-on"), []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, wait := range []struct {
		what string
		done chan struct{}
		err  *error
		path string
	}{
		{"runner", runnerDone, runnerErr, runnerPath},
		{"log", logDone, &logErr, logErrPath},
	} {
		select {
		case <-wait.done:
			if *wait.err != nil {
				t.Fatalf("%s ended: %v; %s", wait.what, *wait.err, read(wait.path))
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s goes on", wait.what)
		}
	}
	if got, _, _ := strings.Cut(read(logPath), "PASS\n"); got != "first\nafter\n" {
		t.Errorf("log %q", got)
	}
	if said := run("", 0, "end"); !strings.Contains(said, `"exit":0,"why":"ended"`) {
		t.Errorf("end %q", said)
	}
	select {
	case <-ioDone:
		t.Fatalf("io ended after TERM before done: %v; %s", *ioErr, read(ioPath))
	default:
	}
	run("", 0, "done")
	select {
	case <-ioDone:
		if *ioErr != nil {
			t.Fatalf("io ended: %v; %s", *ioErr, read(ioPath))
		}
	case <-time.After(7 * time.Second): // below ioStop, which would end it too
		t.Fatal("io goes on after done")
	}
}

// TestACommandAfterTerm is the command of the run above: it writes again after
// the marker that the test writes after TERM to io.
func TestACommandAfterTerm(*testing.T) {
	if os.Getenv("AS_MAIN") == "" {
		return
	}
	kubetest.EndsWithin(2 * time.Minute)
	fmt.Println("first")
	for {
		if _, err := os.Stat("go-on"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println("after")
	os.Exit(0)
}

// Catches: names of caches that are taken without a volume and then ignored.
func TestKeepWantsAVolume(t *testing.T) {
	tools := t.TempDir()
	err := offloadInPod(io.Discard, offload.InPod, tools, "", []string{"go"}, []string{"prepare"}, offload.Command{}, 0)
	if err == nil || !strings.Contains(err.Error(), "--volume") {
		t.Error(err)
	}
	if made, _ := filepath.Glob(filepath.Join(tools, "*")); len(made) > 0 {
		t.Error("made", made)
	}
}
