package offload

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
)

func TestOnlyWhatChangedIsSent(t *testing.T) {
	big := random(3*chunkSize, 1)
	root, m := folder(t, map[string][]byte{"big": big, "copy/big": big, "small": []byte("s")})
	store := t.TempDir()
	missing, err := Missing(store, m)
	if err != nil || len(missing) != 4 || !slices.Equal(missing, allChunks(m)) {
		t.Fatal("two equal files need their chunks once, in order:", len(missing), err)
	}
	send(t, store, root, m)
	big[chunkSize+5]++
	_, m = folder(t, map[string][]byte{"big": big, "small": []byte("s")})
	missing, err = Missing(store, m)
	if err != nil || !slices.Equal(missing, []string{m.Entries[0].Chunks[1]}) {
		t.Fatal(missing, err)
	}
}

func TestMissingCountsAWrongSizeAndSetsTheTime(t *testing.T) {
	root, m := folder(t, map[string][]byte{"a": []byte("abc"), "b": []byte("de")})
	store := t.TempDir()
	send(t, store, root, m)
	long := time.Now().Add(-48 * time.Hour)
	for _, h := range allChunks(m) {
		if err := os.Chtimes(chunkFile(store, h), long, long); err != nil {
			t.Fatal(err)
		}
	}
	damaged := m.Entries[0].Chunks[0]
	if err := os.WriteFile(chunkFile(store, damaged), []byte("ab"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(chunkFile(store, damaged))
	if err != nil {
		t.Fatal(err)
	}
	missing, err := Missing(store, m)
	if err != nil || !slices.Equal(missing, []string{damaged}) {
		t.Fatal(missing, err)
	}
	info, err := os.Stat(chunkFile(store, m.Entries[1].Chunks[0]))
	if err != nil || time.Since(info.ModTime()) > time.Hour {
		t.Error("the time of a chunk that is there:", info.ModTime(), err)
	}
	send(t, store, root, m)
	if got, err := os.ReadFile(chunkFile(store, damaged)); err != nil || string(got) != "abc" {
		t.Error("the chunk of another size is not replaced:", string(got), err)
	}
	// Renamed into its place, not written there.
	if after, err := os.Stat(chunkFile(store, damaged)); err != nil || os.SameFile(before, after) {
		t.Error("the chunk is written under its own name", err)
	}
}

func TestAnotherUserCanReadTheStoreWhateverTheUmask(t *testing.T) {
	root, m := folder(t, map[string][]byte{"a": []byte("abc")})
	above := filepath.Join(t.TempDir(), "above") // neither it nor the store exists
	store := filepath.Join(above, "store")
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	send(t, store, root, m)
	name := chunkFile(store, m.Entries[0].Chunks[0])
	for p, want := range map[string]os.FileMode{above: os.ModeDir | 0o755, store: os.ModeDir | 0o755, filepath.Dir(name): os.ModeDir | 0o755, name: 0o644} {
		info, err := os.Stat(p)
		if err != nil || info.Mode() != want {
			t.Error(p, info.Mode(), "want", want, err)
		}
	}
}

func TestADamagedChunkOfTheRightSizeIsSentAgain(t *testing.T) {
	root, m := folder(t, map[string][]byte{"a": []byte("secret")})
	store := t.TempDir()
	send(t, store, root, m)
	h := m.Entries[0].Chunks[0]
	if err := os.WriteFile(chunkFile(store, h), []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing, err := Missing(store, m)
	if err != nil || !slices.Equal(missing, []string{h}) {
		t.Fatal("missing:", missing, err)
	}
	send(t, store, root, m)
	if err := Assemble(store, m, open1(t, t.TempDir())); err != nil {
		t.Fatal(err)
	}
}

func TestAStoreThatIsALinkToNothingIsAnError(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store")
	symlink(t, filepath.Dir(store), "store", "gone")
	a := []byte("first")
	if err := Receive(store, bytes.NewReader(slices.Concat(chunk(5, sum(a), a), end))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

// chunk is one chunk as it is in a batch.
func chunk(length uint32, hash string, content []byte) []byte {
	raw, _ := hex.DecodeString(hash)
	return slices.Concat(binary.BigEndian.AppendUint32(nil, length), raw, content)
}

var end = make([]byte, 4)

// kept is the names of all files in the store.
func kept(t *testing.T, store string) (names []string) {
	t.Helper()
	all, err := filepath.Glob(filepath.Join(store, "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	temp, err := filepath.Glob(filepath.Join(store, "*", ".*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range slices.Compact(slices.Sorted(slices.Values(append(all, temp...)))) {
		names = append(names, filepath.Base(f))
	}
	return names
}

func TestACutBatchKeepsEveryWholeChunk(t *testing.T) {
	a, b := []byte("first"), []byte("second")
	first := chunk(5, sum(a), a)
	batch := slices.Concat(first, chunk(6, sum(b), b), end)
	for name, cut := range map[string]struct {
		at    int
		whole []string
	}{
		"nothing":               {0, nil},
		"in the length":         {2, nil},
		"after the length":      {4, nil},
		"in the hash":           {20, nil},
		"after the head":        {36, nil},
		"in the content":        {38, nil},
		"between two":           {len(first), []string{sum(a)}},
		"after the second head": {len(first) + 36, []string{sum(a)}},
		"in the second content": {len(first) + 39, []string{sum(a)}},
		"before the end":        {len(batch) - 4, []string{sum(a), sum(b)}},
		"in the end of a batch": {len(batch) - 1, []string{sum(a), sum(b)}},
	} {
		t.Run(name, func(t *testing.T) {
			store := t.TempDir()
			if err := Receive(store, bytes.NewReader(batch[:cut.at])); !errors.Is(err, errCut) {
				t.Error(err)
			}
			if got := kept(t, store); !slices.Equal(got, slices.Sorted(slices.Values(cut.whole))) {
				t.Error("kept", got)
			}
		})
	}
	t.Run("a connection that breaks", func(t *testing.T) {
		broken := errors.New("reset")
		err := Receive(t.TempDir(), io.MultiReader(bytes.NewReader(first), iotest.ErrReader(broken)))
		if !errors.Is(err, errCut) || !errors.Is(err, broken) {
			t.Error(err)
		}
	})
}

func TestTheSameBatchTwice(t *testing.T) {
	a := []byte("first")
	batch := slices.Concat(chunk(5, sum(a), a), end)
	store := t.TempDir()
	if err := Receive(store, bytes.NewReader(batch)); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(chunkFile(store, sum(a)))
	if err != nil {
		t.Fatal(err)
	}
	if err := Receive(store, bytes.NewReader(batch)); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(chunkFile(store, sum(a)))
	if err != nil || !os.SameFile(before, after) {
		t.Error("the chunk that was there is written again", err)
	}
}

func TestReceiveRefuses(t *testing.T) {
	a := []byte("first")
	good := chunk(5, sum(a), a)
	full := random(chunkSize, 1)
	for name, c := range map[string]struct {
		next []byte
		says string
	}{
		"a wrong hash":    {chunk(6, sum(a), []byte("second")), "another hash"},
		"above the limit": {chunk(chunkSize+1, sum(a), append(slices.Clone(full), 0)), "a chunk of"},
		"a negative one":  {chunk(0xffffffff, sum(a), a), "a chunk of"},
		"a huge length":   {chunk(1<<31, sum(a), a), "a chunk of"},
	} {
		t.Run(name, func(t *testing.T) {
			store := t.TempDir()
			err := Receive(store, bytes.NewReader(slices.Concat(good, c.next, end)))
			if err == nil || errors.Is(err, errCut) || !strings.Contains(err.Error(), c.says) {
				t.Error(err)
			}
			if got := kept(t, store); !slices.Equal(got, []string{sum(a)}) {
				t.Error("kept", got)
			}
		})
	}
	t.Run("exactly a full chunk", func(t *testing.T) {
		store := t.TempDir()
		if err := Receive(store, bytes.NewReader(slices.Concat(chunk(chunkSize, sum(full), full), end))); err != nil {
			t.Error(err)
		}
	})
	t.Run("a batch of too much", func(t *testing.T) {
		b := []byte("other")
		batch := slices.Concat(good, chunk(5, sum(b), b), end)
		set(t, &maxBatch, 10)
		if err := Receive(t.TempDir(), bytes.NewReader(batch)); err != nil {
			t.Error("exactly at:", err)
		}
		set(t, &maxBatch, 9)
		store := t.TempDir()
		err := Receive(store, bytes.NewReader(batch))
		if err == nil || !strings.Contains(err.Error(), "a batch of more than") {
			t.Error("one over:", err)
		}
		if got := kept(t, store); !slices.Equal(got, []string{sum(a)}) {
			t.Error("kept", got)
		}
	})
}

func TestABatchHoldsWhatFits(t *testing.T) {
	root, m := folder(t, map[string][]byte{"a": []byte("12345"), "b": []byte("67890"), "c": []byte("x")})
	set(t, &maxBatch, 10)
	rest, err := Batch(io.Discard, root, m, allChunks(m))
	if err != nil || !slices.Equal(rest, m.Entries[2].Chunks) {
		t.Fatal(rest, err)
	}
	set(t, &maxBatch, 9)
	if got := send(t, t.TempDir(), root, m); got != 2 {
		t.Error("batches:", got)
	}
}

func TestAFileThatChangedIsNotSent(t *testing.T) {
	old := append(random(chunkSize, 1), "tail"...)
	for name, change := range map[string]func(t *testing.T, dir string){
		"other content": func(t *testing.T, dir string) { write(t, dir, "d/f", append(random(chunkSize, 2), "tail"...), 0o644) },
		"longer":        func(t *testing.T, dir string) { write(t, dir, "d/f", append(slices.Clone(old), '!'), 0o644) },
		"shorter":       func(t *testing.T, dir string) { write(t, dir, "d/f", old[:5], 0o644) },
		"gone": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "d/f")); err != nil {
				t.Fatal(err)
			}
		},
		"a link now": func(t *testing.T, dir string) {
			write(t, dir, "d/g", old, 0o644)
			if err := os.Remove(filepath.Join(dir, "d/f")); err != nil {
				t.Fatal(err)
			}
			symlink(t, dir, "d/f", "g")
		},
		"a link on the way now": func(t *testing.T, dir string) {
			if err := os.Rename(filepath.Join(dir, "d"), filepath.Join(dir, "e")); err != nil {
				t.Fatal(err)
			}
			symlink(t, dir, "d", "e")
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "d/f", old, 0o644)
			root := open1(t, dir)
			m, err := Describe(root, []string{"d/f"})
			if err != nil {
				t.Fatal(err)
			}
			change(t, dir)
			var b bytes.Buffer
			_, err = Batch(&b, root, m, m.Entries[0].Chunks[:1])
			if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "d/f") {
				t.Fatal(err)
			}
			if b.Len() != 0 {
				t.Error("bytes written:", b.Len())
			}
		})
	}
}
