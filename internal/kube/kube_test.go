package kube

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Catches: a call with a time limit in a pod that goes to localhost, for want of the file or of the setting that names it.
func TestATimeLimitInAPodNeedsItsKubeconfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBECONFIG", "/from/outside")
	for setting, want := range map[string]bool{file: true, "": false} {
		t.Setenv(PodKubeconfig, setting)
		k, err := Admin()
		if err != nil {
			t.Fatal(err)
		}
		k.Steady = true
		cmd := k.Command("get", "namespaces")
		if got := slices.Contains(cmd.Args, "--request-timeout=8s"); got != want {
			t.Errorf("setting %q: %v", setting, cmd.Args)
		}
		if got := slices.Contains(cmd.Env, "KUBECONFIG="+setting); got != want || slices.Contains(cmd.Env, "KUBECONFIG=/from/outside") {
			t.Errorf("setting %q: the file in the environment is %v", setting, got)
		}
	}
	t.Setenv(PodKubeconfig, file+".gone")
	if _, err := Admin(); err == nil {
		t.Error("a missing file passes")
	}
}
