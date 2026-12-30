package offload

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// tree is what a folder holds: of every path the mode, and the content or the
// target.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		file := filepath.Join(dir, p)
		var content []byte
		switch {
		case d.Type() == fs.ModeSymlink:
			target, err := os.Readlink(file)
			all[p] = "link to " + target
			return err
		case !d.IsDir():
			if content, err = os.ReadFile(file); err != nil {
				return err
			}
		}
		all[p] = info.Mode().String() + " " + string(content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestATreeArrivesAsItWas(t *testing.T) {
	from, to, store := t.TempDir(), t.TempDir(), t.TempDir()
	files := map[string][]byte{
		"empty":      nil,
		"one":        random(chunkSize, 1),
		"one more":   random(chunkSize+1, 2),
		"d/deep/é x": []byte("é"),
		"new\nline":  []byte("n"),
	}
	var paths []string
	for name, content := range files {
		write(t, from, name, content, 0o644)
		paths = append(paths, name)
	}
	write(t, from, "run", []byte("#!/bin/sh\n"), 0o755)
	paths = append(paths, "run")
	for name, target := range map[string]string{
		"to file": "one", "d/to folder": "deep", "to nothing": "d/nothing", "d/only/up": "../../run",
	} {
		symlink(t, from, name, target)
		paths = append(paths, name)
	}
	root := open1(t, from)
	m, err := Describe(root, paths)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.IsSortedFunc(m.Entries, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) }) {
		t.Error("the entries aren't sorted by path")
	}
	send(t, store, root, m)
	if err := Assemble(store, m, open1(t, to)); err != nil {
		t.Fatal(err)
	}
	want, got := tree(t, from), tree(t, to)
	if !reflect.DeepEqual(got, want) {
		for p := range want {
			if got[p] != want[p] {
				t.Errorf("%q differs", p)
			}
		}
		t.Error(len(got), "paths, want", len(want))
	}
}

func TestTheUmaskDecidesNothing(t *testing.T) {
	root, m := folder(t, map[string][]byte{"a/b/f": []byte("f"), "a/x": []byte("x")})
	m.Entries[1].Exec = true
	store := t.TempDir()
	send(t, store, root, m)
	for _, umask := range []int{0o000, 0o077, 0o777} {
		to := t.TempDir()
		into := open1(t, to)
		old := syscall.Umask(umask)
		err := Assemble(store, m, into)
		syscall.Umask(old)
		if err != nil {
			t.Fatalf("umask %o: %v", umask, err)
		}
		for p, want := range map[string]fs.FileMode{"a": fs.ModeDir | 0o755, "a/b": fs.ModeDir | 0o755, "a/b/f": 0o644, "a/x": 0o755} {
			info, err := os.Lstat(filepath.Join(to, p))
			if err != nil || info.Mode() != want {
				t.Errorf("umask %o: %s is %v, want %v (%v)", umask, p, info.Mode(), want, err)
			}
		}
	}
}

func TestADamagedChunkDoesNotArrive(t *testing.T) {
	root, m := folder(t, map[string][]byte{"d/f": []byte("secret")})
	for name, content := range map[string]string{"other bytes": "SECRET", "longer": "secret!", "shorter": "secre"} {
		t.Run(name, func(t *testing.T) {
			store := t.TempDir()
			send(t, store, root, m)
			if err := os.WriteFile(chunkFile(store, m.Entries[0].Chunks[0]), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			to := t.TempDir()
			err := Assemble(store, m, open1(t, to))
			if err == nil || !strings.Contains(err.Error(), "d/f") || !strings.Contains(err.Error(), "damaged") {
				t.Fatal(err)
			}
			if strings.Contains(strings.ToLower(err.Error()), "secre") {
				t.Error("the error holds content:", err)
			}
			if got, _ := os.ReadFile(filepath.Join(to, "d/f")); len(got) != 0 {
				t.Errorf("arrived: %q", got)
			}
		})
	}
	// A size that doesn't fit what the chunk of this hash holds.
	store := t.TempDir()
	send(t, store, root, m)
	m.Entries[0].Size = 10
	if err := Assemble(store, m, open1(t, t.TempDir())); err == nil {
		t.Error("another size was taken")
	}
}

func TestAssembleWantsAnEmptyFolder(t *testing.T) {
	root, m := folder(t, map[string][]byte{"a/x": []byte("x")})
	store := t.TempDir()
	send(t, store, root, m)
	for name, fill := range map[string]func(t *testing.T, dir, outside string){
		"a file":           func(t *testing.T, dir, _ string) { write(t, dir, "other", nil, 0o644) },
		"a link as folder": func(t *testing.T, dir, outside string) { symlink(t, dir, "a", outside) },
	} {
		t.Run(name, func(t *testing.T) {
			to, outside := t.TempDir(), t.TempDir()
			fill(t, to, outside)
			before := tree(t, to)
			err := Assemble(store, m, open1(t, to))
			if err == nil || !strings.Contains(err.Error(), "isn't empty") {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(tree(t, to), before) || len(tree(t, outside)) != 0 {
				t.Error("written")
			}
		})
	}
}

// The manifest refuses what would write a file over another or through a link.
// Should one get past, the file system still does.
func TestAssembleOverwritesNothing(t *testing.T) {
	store := t.TempDir()
	var batch bytes.Buffer
	batch.Write(chunk(1, sum([]byte("x")), []byte("x")))
	batch.Write(end)
	if err := Receive(store, &batch); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir, "f", []byte("mine"), 0o644)
	err := writeFile(store, open1(t, dir), Entry{Path: "f", Size: 1, Chunks: []string{sum([]byte("x"))}})
	if !os.IsExist(err) {
		t.Fatal(err)
	}
}
