package offload

// The store is a folder with a file per chunk, ab/abcdef…. A batch is a stream
// of chunks, each as its length in 4 bytes, big-endian, its sha256 in 32 bytes
// and its content. A length of 0 ends it, so that a cut one never looks whole.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

var (
	errCut  = errors.New("the batch was cut")
	errMuch = errors.New("a batch of more than")
)

// fileError is what went wrong with one file of a batch.
type fileError struct {
	path string
	err  error
}

func (e *fileError) Error() string { return fmt.Sprintf("%q: %v", e.path, e.err) }

func (e *fileError) Unwrap() error { return e.err }

func chunkFile(store, hash string) string {
	return filepath.Join(store, hash[:2], hash)
}

// has says whether the store holds this chunk. A damaged one it does not, also
// of the right size: it would never be replaced.
func has(store, hash string, size int) bool {
	name := chunkFile(store, hash)
	// Opening what isn't a file, such as a pipe, can block.
	if info, err := os.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, int64(size)+1))
	return err == nil && n == int64(size) && hex.EncodeToString(h.Sum(nil)) == hash
}

// Missing gives the chunks of the manifest that the store lacks, each once and
// in the order of the manifest. It sets the time of the others to now, which
// says that they are in use.
func Missing(store string, m Manifest) ([]string, error) {
	if err := check(m); err != nil {
		return nil, err
	}
	var missing []string
	seen := map[string]bool{}
	now := time.Now()
	for _, e := range m.Entries {
		for i, h := range e.Chunks {
			if seen[h] {
				continue
			}
			seen[h] = true
			name := chunkFile(store, h)
			if has(store, h, chunkLen(e.Size, i)) {
				// Not as missing when it fails: put leaves a whole chunk as it is, so
				// it would be missing for ever.
				err := os.Chtimes(name, now, now)
				if err == nil {
					continue
				}
				if !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
			}
			missing = append(missing, h)
		}
	}
	return missing, nil
}

type place struct {
	entry *Entry
	i     int
}

// Batch writes as many of these chunks of the described folder as fit in one
// batch, and gives the others. A file that changed gives ErrChanged.
func Batch(w io.Writer, root *os.Root, m Manifest, hashes []string) ([]string, error) {
	places := map[string]place{}
	for n := range m.Entries {
		for i, h := range m.Entries[n].Chunks {
			places[h] = place{&m.Entries[n], i}
		}
	}
	buf := make([]byte, chunkSize)
	total := 0
	var rest []string
	for n, h := range hashes {
		at, ok := places[h]
		if !ok {
			return nil, fmt.Errorf("chunk %q is not in the manifest", h)
		}
		content := buf[:chunkLen(at.entry.Size, at.i)]
		if total+len(content) > maxBatch {
			rest = hashes[n:]
			break
		}
		total += len(content)
		if err := readChunk(root, at, content); err != nil {
			return nil, &fileError{at.entry.Path, err}
		}
		if sum(content) != h {
			return nil, &fileError{at.entry.Path, ErrChanged}
		}
		raw, err := hex.DecodeString(h)
		if err != nil {
			return nil, err
		}
		head := append(binary.BigEndian.AppendUint32(nil, uint32(len(content))), raw...)
		if _, err := w.Write(head); err != nil {
			return nil, err
		}
		if _, err := w.Write(content); err != nil {
			return nil, err
		}
	}
	_, err := w.Write(make([]byte, 4))
	return rest, err
}

func readChunk(root *os.Root, at place, content []byte) error {
	info, err := lstat(root, at.entry.Path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrChanged, err)
	}
	// The size too: a file that grew can still have the chunk that is asked for.
	if !info.Mode().IsRegular() || info.Size() != at.entry.Size {
		return ErrChanged
	}
	f, err := open(root, at.entry.Path, info)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrChanged, err)
	}
	defer f.Close()
	if _, err := f.ReadAt(content, int64(at.i)*chunkSize); err != nil {
		return fmt.Errorf("%w: %w", ErrChanged, err)
	}
	return nil
}

// Receive keeps the chunks of a batch. Of a cut one it keeps every whole chunk, of one that holds too much none.
func Receive(store string, r io.Reader) error {
	var added []string // the files that this batch made
	buf := make([]byte, chunkSize)
	total := 0
	read := func(into []byte) error {
		if _, err := io.ReadFull(r, into); err != nil {
			return fmt.Errorf("%w: %w", errCut, err)
		}
		return nil
	}
	for {
		var length [4]byte
		if err := read(length[:]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(length[:])
		if n == 0 {
			return nil
		}
		if n > chunkSize {
			return fmt.Errorf("a chunk of %d bytes, more than %d", n, chunkSize)
		}
		if total += int(n); total > maxBatch {
			for _, name := range added {
				if err := os.Remove(name); err != nil {
					return err
				}
			}
			return fmt.Errorf("%w %d bytes", errMuch, maxBatch)
		}
		var hash [sha256.Size]byte
		if err := read(hash[:]); err != nil {
			return err
		}
		content := buf[:n]
		if err := read(content); err != nil {
			return err
		}
		h := hex.EncodeToString(hash[:])
		if sum(content) != h {
			return fmt.Errorf("chunk %s has another hash", h)
		}
		was := has(store, h, len(content))
		if err := put(store, h, content); err != nil {
			return err
		}
		if !was {
			added = append(added, chunkFile(store, h))
		}
	}
}

// makeDirs is os.MkdirAll that makes what it makes readable whatever the umask.
func makeDirs(dir string) error {
	switch err := os.Mkdir(dir, 0o755); {
	case errors.Is(err, fs.ErrExist):
		return nil
	case errors.Is(err, fs.ErrNotExist):
		above := filepath.Dir(dir)
		if err := makeDirs(above); err != nil {
			return err
		}
		// A link to nothing exists for Mkdir and not for what goes through it:
		// without this it recurses for ever.
		if _, err := os.Stat(above); err != nil {
			return err
		}
		return makeDirs(dir)
	case err != nil:
		return err
	}
	return os.Chmod(dir, 0o755)
}

// put writes a chunk under a temporary name first: a process that is killed
// leaves no half chunk under a real one.
func put(store, hash string, content []byte) error {
	name := chunkFile(store, hash)
	if has(store, hash, len(content)) {
		return nil
	}
	if err := makeDirs(filepath.Dir(name)); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // gone already after the rename
	// Another container, maybe of another user, reads it: 0644 whatever the umask.
	_, err = f.Write(content)
	if err := errors.Join(err, f.Chmod(0o644), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}
