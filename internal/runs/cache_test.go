package runs

import (
	"fmt"
	"strings"
	"testing"
)

// Catches: a path that the Job can't have, or that hides what a run has of its own, being accepted; one that is fine
// being refused.
func TestCacheRefusesWhatCantBeMounted(t *testing.T) {
	good := []string{"/root/.m2/repository", "/home/node/.npm", "/workspace", "/var/lib/x", "/var/run/other", "/opt/a",
		"/opt/ab", "/usr/local/cargo/registry", "/usr/lib/node_modules", "/" + strings.Repeat("x", longestPath-1)}
	if err := Cache(good); err != nil {
		t.Fatal(err)
	}
	var ten []string
	for i := range mostCaches {
		ten = append(ten, fmt.Sprint("/c/", i))
	}
	if err := Cache(ten); err != nil {
		t.Fatal(err)
	}
	if err := Cache(append(ten, "/c/more")); err == nil {
		t.Error("more than the limit of folders was accepted")
	}
	bad := map[string]string{"": "out in full", "a/b": "out in full", "~/.m2": "out in full", "$HOME/.m2": "out in full",
		"/": "whole file system", "/a/../b": `write it as "/b"`, "/a//b": `write it as "/a/b"`, "/a/": `write it as "/a"`,
		"/a/.": `write it as "/a"`, "/" + strings.Repeat("x", longestPath): "longer than", "/a\nb": "control", "/a\x7f": "control",
		"/a:b": "Kubernetes", "/var": "of its own", "/var/run": "of its own", "/run": "of its own"}
	for _, own := range []string{"/work", "/out", "/ctl", "/tools", "/chunks", "/cache", "/proc", "/sys", "/dev", "/etc",
		"/var/run/secrets", "/run/secrets"} {
		bad[own], bad[own+"/x"] = "of its own", "of its own"
	}
	for _, of := range []string{"/usr", "/usr/local", "/bin", "/sbin", "/lib", "/lib64", "/usr/bin", "/usr/sbin", "/usr/lib", "/usr/local/bin"} {
		bad[of] = "hide the programs"
	}
	for path, why := range bad {
		err := Cache([]string{path})
		if err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("%q: ", path)) || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v", path, err)
		}
	}
	for _, two := range [][]string{{"/a", "/a"}, {"/a", "/a/b"}, {"/a/b", "/a"}} {
		if err := Cache(two); err == nil || !strings.Contains(err.Error(), "lies in it") {
			t.Errorf("%q: %v", two, err)
		}
	}
}
