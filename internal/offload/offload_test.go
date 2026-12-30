package offload

import (
	"bytes"
	"compress/gzip"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// set changes a limit for the length of a test.
func set[T any](t *testing.T, limit *T, to T) {
	t.Helper()
	old := *limit
	*limit = to
	t.Cleanup(func() { *limit = old })
}

// random is content of which no two chunks are alike.
func random(n int, seed byte) []byte {
	b := make([]byte, n)
	rand.NewChaCha8([32]byte{seed}).Read(b)
	return b
}

func open1(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func write(t *testing.T, dir, name string, content []byte, mode os.FileMode) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, content, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, mode); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, dir, name, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

// folder is a folder with these files, and the manifest of them.
func folder(t *testing.T, files map[string][]byte) (*os.Root, Manifest) {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for name, content := range files {
		write(t, dir, name, content, 0o644)
		paths = append(paths, name)
	}
	root := open1(t, dir)
	m, err := Describe(root, paths)
	if err != nil {
		t.Fatal(err)
	}
	return root, m
}

// send brings every chunk that the store lacks to it, and gives the batches.
func send(t *testing.T, store string, root *os.Root, m Manifest) int {
	t.Helper()
	missing, err := Missing(store, m)
	if err != nil {
		t.Fatal(err)
	}
	batches := 0
	for ; len(missing) > 0; batches++ {
		var b bytes.Buffer
		if missing, err = Batch(&b, root, m, missing); err != nil {
			t.Fatal(err)
		}
		if err := Receive(store, &b); err != nil {
			t.Fatal(err)
		}
	}
	return batches
}

func allChunks(m Manifest) (all []string) {
	for _, e := range m.Entries {
		for _, h := range e.Chunks {
			if !slices.Contains(all, h) {
				all = append(all, h)
			}
		}
	}
	return all
}

// zipped is a batch as it comes to "io".
func zipped(t *testing.T, batch []byte) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, err := z.Write(batch)
	if err := errors.Join(err, z.Close()); err != nil {
		t.Fatal(err)
	}
	return &b
}
