package kubetest

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(Run(m)) }

func plant(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// Catches: a test, or a goroutine that outlived one, finds the kubectl, helm or docker of whoever runs the tests.
func TestWithoutAFakeNothingIsFound(t *testing.T) {
	dir := t.TempDir()
	plant(t, dir, "kubectl", "helm", "docker", "git")
	t.Setenv("PATH", dir)
	t.Setenv("KUBECONFIG", "/somebody/.kube/config")
	t.Setenv(isolated, "")
	cleanup, err := isolate()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, tool := range realTools {
		if found, err := exec.LookPath(tool); err == nil {
			t.Errorf("found %s", found)
		}
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Error("its neighbour is gone:", err)
	}
	if _, err := os.Stat(os.Getenv("KUBECONFIG")); err == nil || os.Getenv("KUBECONFIG") == "/somebody/.kube/config" {
		t.Error("there are settings to read:", os.Getenv("KUBECONFIG"))
	}
}

// Catches: a test that starts its own binary again loses the fake it put on PATH.
func TestAChildKeepsTheFakes(t *testing.T) {
	dir := t.TempDir()
	plant(t, dir, "kubectl")
	t.Setenv("PATH", dir)
	cleanup, err := isolate()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := exec.LookPath("kubectl"); err != nil {
		t.Error(err)
	}
}

// Catches: a new package fakes kubectl and leaves the real one within reach.
func TestEveryPackageThatFakesKubectlIsIsolated(t *testing.T) {
	fakes, isolates := map[string]bool{}, map[string]bool{}
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		text, dir := string(raw), filepath.Dir(path)
		onPath := strings.Contains(text, "PATH") && strings.Contains(text, "kubectl")
		if onPath || strings.Contains(text, "kubetest.Kubectl(") || strings.Contains(text, "kubetest.Expiring(") {
			fakes[dir] = true
		}
		if strings.Contains(text, "kubetest.Run(m)") || strings.Contains(text, "os.Exit(Run(m))") {
			isolates[dir] = true
		}
		return err
	})
	if err != nil || len(fakes) == 0 {
		t.Fatal("nothing read:", err)
	}
	for dir := range fakes {
		if !isolates[dir] {
			t.Error(dir, "fakes kubectl: its TestMain has to end in os.Exit(kubetest.Run(m))")
		}
	}
}
