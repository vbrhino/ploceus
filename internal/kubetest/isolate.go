package kubetest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	isolated = "PLOCEUS_TEST_ISOLATED"
	nowhere  = "/nowhere/no-test-reaches-a-real-cluster"
)

// realTools act on whatever the person who runs the tests is signed in to.
var realTools = []string{"kubectl", "helm", "docker"}

// Run is what TestMain calls in place of m.Run in every package whose tests fake kubectl. Until the last goroutine is
// gone, with or without its fake, there is no real cluster to reach. A test that starts its own binary again passes its
// fakes on: that child is left as it is.
func Run(m *testing.M) int {
	if url := os.Getenv(fakeCluster); url != "" {
		EndsWithin(2 * time.Minute)
		if _, exec := execOf(os.Args[1:]); exec {
			return asExec(os.Getenv(fakeExec))
		}
		return asKubectl(url)
	}
	cleanup, err := isolate()
	if err != nil {
		panic(err)
	}
	defer cleanup()
	return m.Run()
}

// isolate takes the real tools off PATH and points kubectl at no settings. Their neighbours, such as git, stay.
func isolate() (cleanup func(), err error) {
	if os.Getenv(isolated) != "" {
		return func() {}, nil
	}
	links, err := os.MkdirTemp("", "path")
	if err != nil {
		return nil, err
	}
	cleanup = func() { _ = os.RemoveAll(links) }
	var path []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if slices.ContainsFunc(realTools, func(tool string) bool { _, err := os.Lstat(filepath.Join(dir, tool)); return err == nil }) {
			if dir, err = without(links, dir); err != nil {
				cleanup()
				return nil, err
			}
		}
		path = append(path, dir)
	}
	for name, value := range map[string]string{"PATH": join(path), "KUBECONFIG": nowhere, isolated: "1"} {
		if err := os.Setenv(name, value); err != nil {
			cleanup()
			return nil, err
		}
	}
	return cleanup, nil
}

// without makes a directory in parent that holds all of dir but the real tools.
func without(parent, dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	to, err := os.MkdirTemp(parent, "bin")
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !slices.Contains(realTools, e.Name()) {
			if err := os.Symlink(filepath.Join(dir, e.Name()), filepath.Join(to, e.Name())); err != nil {
				return "", err
			}
		}
	}
	return to, nil
}

func join(path []string) string { return strings.Join(path, string(os.PathListSeparator)) }
