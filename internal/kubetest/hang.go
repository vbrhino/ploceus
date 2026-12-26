package kubetest

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Hanging puts this script on the PATH as kubectl and gives its folder, in which it runs. The function "hang" in it
// starts a child that holds the output open, and waits for it: 20 s, so that a call without a limit fails a test and
// doesn't stop it. What still runs after the test is stopped.
func Hanging(t *testing.T, body string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := "#!/bin/sh\ncd '" + dir + "'\nhang() { sleep 20 & echo $! >> children; wait; }\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Cleanup(func() {
		raw, _ := os.ReadFile(filepath.Join(dir, "children"))
		for _, line := range strings.Fields(string(raw)) {
			if pid, err := strconv.Atoi(line); err == nil {
				if child, err := os.FindProcess(pid); err == nil {
					_ = child.Kill()
				}
			}
		}
	})
	return dir
}
