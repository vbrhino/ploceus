package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// kept is a folder with files of others, the file of an admin, and a record chosen this way; no record without one.
func kept(t *testing.T, how string) (dir string, asked func() bool) {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\ntouch \""+bin+"/asked\""), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"admin.yaml", "alpha.yaml", "login_key.yaml", "push.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
	if how != "" {
		c := kube.Choice{Server: "https://api.example.test", Certificate: "sha256:" + strings.Repeat("a", 64), How: how,
			Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
		if how == kube.ByLoginAt {
			c.Login = "https://ui.example.test"
		}
		if err := kube.WriteChoice(c); err != nil {
			t.Fatal(err)
		}
	}
	return dir, func() bool { _, err := os.Stat(filepath.Join(bin, "asked")); return err == nil }
}

func files(t *testing.T, dir string) (names []string) {
	t.Helper()
	all, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range all {
		names = append(names, f.Name())
	}
	return names
}

func ploceus(args ...string) (string, error) {
	var out strings.Builder
	err := dispatch(args, &out)
	return out.String(), err
}

// Catches: a record not shown in full, and a folder without one said to have one.
func TestClusterSaysWhichClusterTheFolderTakes(t *testing.T) {
	for how, want := range map[string][]string{
		"":             {"this folder takes a cluster on this machine only"},
		kube.ByAdmin:   {"https://api.example.test", "sha256:" + strings.Repeat("a", 64), "by an admin, 2026-01-02T03:04:05Z"},
		kube.ByLoginAt: {"https://api.example.test", "sha256:", "by signing in at https://ui.example.test, 2026-01-02T03:04:05Z"},
	} {
		_, asked := kept(t, how)
		said, err := ploceus("cluster")
		for _, w := range want {
			if err != nil || !strings.Contains(said, w) {
				t.Errorf("%q: %q %v", how, said, err)
			}
		}
		if asked() {
			t.Errorf("%q: a cluster was asked", how)
		}
	}
}

// Catches: forget leaving the file of the admin, taking other files, or saying it removed what it didn't.
func TestClusterForgetRemovesTheRecordAndTheFileOfItsAdmin(t *testing.T) {
	dir, asked := kept(t, kube.ByAdmin)
	said, err := ploceus("cluster", "forget")
	want := "removed " + filepath.Join(dir, "admin.yaml") + "\nremoved " + filepath.Join(dir, "cluster.json") + "\n"
	if err != nil || said != want || asked() {
		t.Errorf("%q %v, asked %v", said, err, asked())
	}
	if left := files(t, dir); !slices.Equal(left, []string{"alpha.yaml", "login_key.yaml", "push.json"}) {
		t.Errorf("left %v", left)
	}

	// Without the file of the admin, as after a run that was cut off.
	dir, _ = kept(t, kube.ByAdmin)
	if err := os.Remove(filepath.Join(dir, "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	if said, err := ploceus("cluster", "forget"); err != nil || said != "removed "+filepath.Join(dir, "cluster.json")+"\n" {
		t.Errorf("%q %v", said, err)
	}
}

// Catches: forget removing something without a record of an admin.
func TestClusterForgetRemovesNothingElse(t *testing.T) {
	for how, c := range map[string]struct{ said, fails string }{
		"":             {said: "nothing removed"},
		kube.ByLoginAt: {fails: "ploceus logout"},
		"damaged":      {fails: "cluster.json"},
	} {
		record := how
		if how == "damaged" {
			record = ""
		}
		dir, asked := kept(t, record)
		if how == "damaged" {
			if err := os.WriteFile(filepath.Join(dir, "cluster.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		before := files(t, dir)
		said, err := ploceus("cluster", "forget")
		if c.fails == "" && (err != nil || !strings.Contains(said, c.said)) || c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)) {
			t.Errorf("%q: %q %v", how, said, err)
		}
		if after := files(t, dir); !slices.Equal(before, after) || asked() {
			t.Errorf("%q: %v became %v, asked %v", how, before, after, asked())
		}
	}
}
