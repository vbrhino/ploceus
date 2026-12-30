package kubetest

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// Catches: an end that can be caught or ignored, or no end at all.
func TestEndsWithin(t *testing.T) {
	if os.Getenv("KUBETEST_ENDS_WITHIN_HELPER") != "" {
		signal.Ignore(syscall.SIGTERM)
		EndsWithin(200 * time.Millisecond)
		time.Sleep(time.Hour)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestEndsWithin$")
	cmd.Env = append(os.Environ(), "KUBETEST_ENDS_WITHIN_HELPER=1", "PLOCEUS_TEST_HELPER_END=")
	start := time.Now()
	EndsByKill(t, cmd)
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Errorf("ended after %v, before its time", d)
	}
}

// Catches: the fake kubectl mode of Run that runs on without an end.
func TestFakeKubectlEnds(t *testing.T) {
	cmd := exec.Command(os.Args[0], "get", "namespaces")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	cmd.Env = append(os.Environ(), "PLOCEUS_FAKE_CLUSTER=http://127.0.0.1:1",
		"PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
	EndsByKill(t, cmd)
}
