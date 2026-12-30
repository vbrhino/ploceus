package kubetest

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// EndsWithin ends this process with SIGKILL after d, so a helper that lost its parent ends too. A test lowers d
// with PLOCEUS_TEST_HELPER_END. PLOCEUS_TEST_HELPER_HOLD keeps a helper here until the kill, so that testing a
// helper mode doesn't depend on what the mode would wait for.
func EndsWithin(d time.Duration) {
	if s := os.Getenv("PLOCEUS_TEST_HELPER_END"); s != "" {
		if shorter, err := time.ParseDuration(s); err == nil && shorter < d {
			d = shorter
		}
	}
	time.AfterFunc(d, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL) })
	if os.Getenv("PLOCEUS_TEST_HELPER_HOLD") != "" {
		time.Sleep(time.Hour)
	}
}

// EndsByKill waits until cmd ends and fails unless SIGKILL ended it. A command that still runs after a minute is
// killed and fails the test.
func EndsByKill(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var ended *exec.ExitError
		if !errors.As(err, &ended) {
			t.Fatalf("ended with %v, want SIGKILL", err)
		}
		status, ok := ended.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Fatalf("ended with %v, want SIGKILL", err)
		}
	case <-time.After(time.Minute):
		_ = cmd.Process.Kill()
		err := <-done
		t.Fatalf("the helper still runs a minute after its start: %v", err)
	}
}
