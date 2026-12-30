package offload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// good is a manifest that is accepted, which a test makes hostile.
func good() Manifest {
	return Manifest{Version: 1, Entries: []Entry{
		{Path: "a/b", Size: 1, Chunks: []string{sum([]byte("x"))}},
		{Path: "a/l", Target: "../c"},
		{Path: "c"},
	}}
}

func TestAHostileManifestIsRefusedAndNothingIsWritten(t *testing.T) {
	add := func(e ...Entry) func(*Manifest) {
		return func(m *Manifest) { m.Entries = append(m.Entries, e...) }
	}
	file := func(p string) func(*Manifest) { return add(Entry{Path: p}) }
	link := func(p, target string) func(*Manifest) { return add(Entry{Path: p, Target: target}) }
	hash := func(h string) func(*Manifest) { return func(m *Manifest) { m.Entries[0].Chunks[0] = h } }
	long := strings.Repeat("a/", 2048) + "a"
	for _, c := range []struct {
		name   string
		change func(*Manifest)
		says   string
	}{
		{"another version", func(m *Manifest) { m.Version = 2 }, "version"},
		{"no version", func(m *Manifest) { m.Version = 0 }, "version"},
		{"up", file("../x"), "isn't local"},
		{"up after a name", file("a/../../x"), "isn't local"},
		{"absolute", file("/tmp/x"), "isn't local"},
		{"empty", file(""), "isn't local"},
		{"the folder itself", file("."), "isn't clean"},
		{"dot first", file("./x"), "isn't clean"},
		{"two slashes", file("d//x"), "isn't clean"},
		{"slash last", file("d/"), "isn't clean"},
		{"NUL", file("x\x00"), "a path with a NUL"},
		{"not UTF-8", file("x\xff"), "isn't UTF-8"},
		{".git", file(".git"), ".git isn't sent"},
		{"in .git", file("d/.GiT/config"), ".git isn't sent"},
		{"twice", file("c"), "comes twice"},
		{"a file as folder", file("c/x"), "also a folder"},
		{"a file as folder further up", add(Entry{Path: "c-d"}, Entry{Path: "c/d/e"}), "also a folder"},
		{"a link as folder", add(Entry{Path: "d", Target: "a"}, Entry{Path: "d/x"}), "also a folder"},
		{"a link to /tmp as folder", add(Entry{Path: "d", Target: "/tmp"}, Entry{Path: "d/x"}), "absolute"},
		{"too few chunks", func(m *Manifest) { m.Entries[0].Chunks = nil }, "don't fit"},
		{"too many chunks", func(m *Manifest) { m.Entries[0].Size = 0 }, "don't fit"},
		{"a size of two chunks", func(m *Manifest) { m.Entries[0].Size = chunkSize + 1 }, "don't fit"},
		{"negative size", add(Entry{Path: "d", Size: -1}), "bytes, not from"},
		{"huge size", func(m *Manifest) { m.Entries[0].Size = 1<<63 - 1 }, "bytes, not from"},
		{"short hash", hash("ab"), "hexadecimal"},
		{"capitals in a hash", hash(strings.Repeat("A", 64)), "hexadecimal"},
		{"a path as hash", hash("../" + strings.Repeat("a", 61)), "hexadecimal"},
		{"absolute target", link("d", "/etc/passwd"), "absolute"},
		{"target above", link("d", ".."), "leave the folder"},
		{"target above the folder of the link", link("a/m", "../../x"), "leave the folder"},
		{"up after a name in a target", link("a/m", "l/.."), "leave the folder"},
		{"NUL in a target", link("d", "x\x00"), "a target with a NUL"},
		{"target not UTF-8", link("d", "x\xff"), "a target that isn't UTF-8"},
		{"link with a size", add(Entry{Path: "d", Target: "c", Size: 1}), "content of a file"},
		{"executable link", add(Entry{Path: "d", Target: "c", Exec: true}), "content of a file"},
		{"link with chunks", add(Entry{Path: "d", Target: "c", Chunks: []string{sum(nil)}}), "content of a file"},
		{"long path", file(long), "a path of more than"},
		{"long target", link("d", long), "a target of more than"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := good()
			if err := check(m); err != nil {
				t.Fatal("the manifest before the change:", err)
			}
			c.change(&m)
			store := t.TempDir()
			write(t, store, sum([]byte("x"))[:2]+"/"+sum([]byte("x")), []byte("x"), 0o644)
			dir := t.TempDir()
			for what, err := range map[string]error{
				"check":    check(m),
				"Assemble": Assemble(store, m, open1(t, dir)),
			} {
				if err == nil || !strings.Contains(err.Error(), c.says) {
					t.Errorf("%s: %v, want %q", what, err, c.says)
				}
			}
			if _, err := Missing(store, m); err == nil {
				t.Error("Missing took it")
			}
			if in, _ := os.ReadDir(dir); len(in) != 0 {
				t.Error("written:", in)
			}
		})
	}
}

func TestPathsThatDifferInCaseAreAccepted(t *testing.T) {
	m := Manifest{Version: 1, Entries: []Entry{{Path: "A"}, {Path: "a"}, {Path: "d/.github"}, {Path: "d/l", Target: "./../A"}}}
	if err := check(m); err != nil {
		t.Fatal(err)
	}
}

func TestReadManifest(t *testing.T) {
	data, err := json.Marshal(good())
	if err != nil {
		t.Fatal(err)
	}
	set(t, &maxManifest, len(data))
	m, err := ReadManifest(bytes.NewReader(data))
	if err != nil || len(m.Entries) != 3 {
		t.Fatal(m, err)
	}
	if _, err := ReadManifest(bytes.NewReader(append(data, ' '))); !errors.Is(err, errManifestSize) {
		t.Error("one byte over:", err)
	}
	endless := bytes.NewReader(make([]byte, 2*len(data)))
	if _, err := ReadManifest(endless); !errors.Is(err, errManifestSize) || endless.Len() != len(data)-1 {
		t.Error("more is read than tells that it is too large:", endless.Len(), err)
	}
	if _, err := ReadManifest(strings.NewReader(`{"version":1,"entries":[{"path":"../x"}]}`)); err == nil {
		t.Error("a hostile manifest was read")
	}
	if err := check(good()); err != nil {
		t.Error("exactly at:", err)
	}
	set(t, &maxManifest, len(data)-1)
	if err := check(good()); !errors.Is(err, errManifestSize) {
		t.Error("check, one over:", err)
	}
}

func TestAManifestOfTooManyValuesIsNotDecoded(t *testing.T) {
	set(t, &maxEntries, 3)
	full := Manifest{Version: 1}
	for _, p := range []string{"a", "b", "c"} {
		full.Entries = append(full.Entries, Entry{Path: p, Exec: true, Size: 1, Chunks: []string{sum([]byte(p))}})
	}
	data, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(bytes.NewReader(data)); err != nil {
		t.Fatal("as full as it can be:", err)
	}
	for name, in := range map[string]string{
		"entries":                  `{"version":1,"entries":[` + strings.Repeat("{},", 1000) + `{}]}`,
		"chunks of one entry":      `{"version":1,"entries":[{"chunks":[` + strings.Repeat(`"",`, 1000) + `""]}]}`,
		"after a very large value": `{"x":1e999,"entries":[` + strings.Repeat("{},", 1000) + `{}]}`,
	} {
		if _, err := ReadManifest(strings.NewReader(in)); !errors.Is(err, errManifestValues) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheLimitsOfAManifest(t *testing.T) {
	for _, c := range []struct {
		name  string
		limit func(t *testing.T, over int)
		says  string
	}{
		{"entries", func(t *testing.T, over int) { set(t, &maxEntries, 3-over) }, "entries, more than"},
		{"bytes of files", func(t *testing.T, over int) { set(t, &maxFiles, int64(5-over)) }, "bytes of files, more than"},
		{"path", func(t *testing.T, over int) { set(t, &maxPath, 5-over) }, "a path of more than"},
		{"depth", func(t *testing.T, over int) { set(t, &maxDepth, 1-over) }, "a path of more than 0 folders"},
		{"folders", func(t *testing.T, over int) { set(t, &maxFolders, 1-over) }, "too many folders"},
		{"target", func(t *testing.T, over int) { set(t, &maxPath, 6-over) }, "a target of more than"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for over := range 2 {
				m := good()
				m.Entries[0].Size = 2
				m.Entries[2] = Entry{Path: "c", Size: 3, Chunks: m.Entries[0].Chunks}
				if c.name == "path" {
					m.Entries[2].Path = "ccccc"
				}
				if c.name == "target" {
					m.Entries[1].Target = "../c/d"
				}
				c.limit(t, over)
				err := check(m)
				if over == 0 && err != nil {
					t.Error("exactly at:", err)
				}
				if over == 1 && (err == nil || !strings.Contains(err.Error(), c.says)) {
					t.Error("one over:", err)
				}
			}
		})
	}
}

func TestTheLaptopNamesTheLargestFolders(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	add := func(p string, size int) {
		write(t, dir, p, random(size, 1), 0o644)
		paths = append(paths, p)
	}
	for i := range 6 {
		add(fmt.Sprintf("d%d/f", i), 10+i)
	}
	add("top", 100)
	for i := range 3 {
		add(fmt.Sprintf("many/%d", i), 1)
	}
	root := open1(t, dir)
	whole, err := Describe(root, paths)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(whole)
	if err != nil {
		t.Fatal(err)
	}
	bySize, byCount := []string{`"d5"`, `"d4"`, `"d3"`, `"d2"`, `"d1"`}, []string{`"many"`, `"d0"`, `"d1"`, `"d2"`, `"d3"`}
	for _, c := range []struct {
		name  string
		limit func(t *testing.T)
		names []string
	}{
		{"bytes", func(t *testing.T) { set(t, &maxFiles, 100) }, bySize},
		{"entries", func(t *testing.T) { set(t, &maxEntries, 9) }, byCount},
		{"manifest", func(t *testing.T) { set(t, &maxManifest, len(data)-1) }, byCount},
		{"folders", func(t *testing.T) { set(t, &maxFolders, 6) }, byCount},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.limit(t)
			_, err := Describe(root, paths)
			if err == nil {
				t.Fatal("accepted")
			}
			_, after, _ := strings.Cut(err.Error(), "the largest folders: ")
			var names []string
			for part := range strings.SplitSeq(after, ", ") {
				if name, _, ok := strings.Cut(part, " ("); ok {
					names = append(names, name)
				}
			}
			if !slices.Equal(names, c.names) {
				t.Error(err)
			}
		})
	}
}

func TestATooLargeFolderIsNotReadFirst(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "d/f", []byte("abc"), 0o000)
	set(t, &maxFiles, 2)
	_, err := Describe(open1(t, dir), []string{"d/f"})
	if err == nil || !strings.Contains(err.Error(), "bytes of files") {
		t.Fatal(err)
	}
}

func TestDescribeFollowsNoLink(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	write(t, outside, "x", []byte("x"), 0o644)
	write(t, dir, "real/x", []byte("x"), 0o644)
	symlink(t, dir, "in", "real")
	symlink(t, dir, "out", outside)
	for _, p := range []string{"in/x", "out/x"} {
		_, err := Describe(open1(t, dir), []string{p})
		if err == nil || !strings.Contains(err.Error(), "on the way is not a folder") || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestDescribeNamesWhatItCannotSend(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "d/x", nil, 0o644)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlink(t, dir, "away", "/etc")
	for p, says := range map[string]string{
		"pipe": "neither a file nor a link",
		"d":    "neither a file nor a link",
		"gone": "no such file",
		"away": "absolute",
		"../x": "isn't local",
	} {
		_, err := Describe(open1(t, dir), []string{p})
		if err == nil || !strings.Contains(err.Error(), says) || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: %v, want %q", p, err, says)
		}
	}
}

func TestOpenTakesOnlyTheFileThatWasSeen(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a", nil, 0o644)
	write(t, dir, "b", nil, 0o644)
	root := open1(t, dir)
	seen, err := root.Lstat("a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(root, "b", seen); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
}
