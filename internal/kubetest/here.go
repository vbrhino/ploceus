package kubetest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// The API server of a record, on this machine and elsewhere, and the address of the server that was signed in to.
const (
	HereServer  = "https://127.0.0.1:6443"
	ThereServer = "https://api.example.test"
	ThereLogin  = "https://ui.example.test"
)

// Refusal is what command says in a folder of the cluster elsewhere.
func Refusal(command string) string {
	return command + " works with a cluster on this machine only; this folder belongs to " + ThereServer +
		": use the page of the server at " + ThereLogin
}

// Recorded is a folder of credentials of its own, with the record of the cluster at server or none without one, and
// tools that only write down that they were called. untouched says that nothing was made or removed in the folder.
func Recorded(t *testing.T, server string) (calls func() string, untouched func() bool) {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	for _, tool := range []string{"kubectl", "docker", "helm"} {
		script := "#!/bin/sh\necho \"" + tool + " $*\" >> \"" + bin + "/calls\"\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"admin.yaml", "alpha.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv(kube.PodKubeconfig, "")
	config.Current = config.Config{}
	if server != "" {
		c := kube.Choice{Server: server, Certificate: "sha256:" + strings.Repeat("a", 64), How: kube.ByLoginAt, Login: ThereLogin,
			Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
		if err := kube.WriteChoice(c); err != nil {
			t.Fatal(err)
		}
	}
	// A file that is made and removed again leaves only the time of the folder.
	before := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(dir, before, before); err != nil {
		t.Fatal(err)
	}
	names := func() (all []string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			all = append(all, e.Name())
		}
		return all
	}
	made := names()
	calls = func() string { b, _ := os.ReadFile(filepath.Join(bin, "calls")); return string(b) }
	untouched = func() bool {
		info, err := os.Stat(dir)
		return err == nil && info.ModTime().Equal(before) && slices.Equal(names(), made)
	}
	return calls, untouched
}

// OnlyHere checks that run, the command of this name, is refused in a folder of a cluster elsewhere with nothing
// done, and goes ahead on this machine, without a record and in a pod. It goes ahead when it ends well, calls a tool
// or writes in the folder.
func OnlyHere(t *testing.T, command string, run func() error) {
	t.Helper()
	for name, c := range map[string]struct {
		server       string
		pod, refused bool
	}{
		"elsewhere":        {server: ThereServer, refused: true},
		"on this machine":  {server: HereServer},
		"without a record": {},
		"in a pod":         {server: ThereServer, pod: true},
	} {
		t.Run(name, func(t *testing.T) {
			calls, untouched := Recorded(t, c.server)
			if c.pod {
				t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
			}
			err := run()
			switch {
			case c.refused:
				if err == nil || err.Error() != Refusal(command) || calls() != "" || !untouched() {
					t.Errorf("%v, called %q, folder untouched: %v", err, calls(), untouched())
				}
			case err != nil && (strings.Contains(err.Error(), "on this machine only") || calls() == "" && untouched()):
				t.Errorf("didn't go ahead: %v", err)
			}
		})
	}
}
