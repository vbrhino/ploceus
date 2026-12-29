package kube

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	// Catches: an error that names neither the file nor what to do about it.
	if _, err := Admin(); err == nil || !strings.Contains(err.Error(), file+".gone, which "+PodKubeconfig+" names; install the platform again") {
		t.Errorf("a missing file: %v", err)
	}
}

// Catches: kubectl in a pod without a file reading the file of a home folder, with a cluster of somebody else.
func TestAPodWithoutAFileReadsNoHomeFolder(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBECONFIG", "/from/outside")
	for file, want := range map[string]string{"": "KUBECONFIG=" + os.DevNull, "/a/file": "KUBECONFIG=/a/file"} {
		got := slices.DeleteFunc(Cluster{Config: file}.Environ(), func(kv string) bool { return !strings.HasPrefix(kv, "KUBECONFIG=") })
		if !slices.Equal(got, []string{want}) {
			t.Errorf("file %q: %v", file, got)
		}
	}
}
