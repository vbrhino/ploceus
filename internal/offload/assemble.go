package offload

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
)

// Assemble builds the folder of the manifest in an empty one, from the chunks of
// the store.
func Assemble(store string, m Manifest, root *os.Root) error {
	if err := check(m); err != nil {
		return err
	}
	if err := empty(root); err != nil {
		return err
	}
	made := map[string]bool{".": true}
	for _, e := range m.Entries {
		if e.Target != "" {
			continue
		}
		err := folders(root, path.Dir(e.Path), made)
		if err == nil {
			err = writeFile(store, root, e)
		}
		if err != nil {
			return fmt.Errorf("%q: %w", e.Path, err)
		}
	}
	// Links last, so that no file goes through one.
	for _, e := range m.Entries {
		if e.Target == "" {
			continue
		}
		err := folders(root, path.Dir(e.Path), made)
		if err == nil {
			err = root.Symlink(e.Target, e.Path)
		}
		if err != nil {
			return fmt.Errorf("%q: %w", e.Path, err)
		}
	}
	return nil
}

func empty(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	switch _, err := dir.Readdirnames(1); {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return err
	}
	return errors.New("the folder to assemble in isn't empty")
}

// folders makes a folder and those above it, with 0755 whatever the umask.
func folders(root *os.Root, dir string, made map[string]bool) error {
	if made[dir] {
		return nil
	}
	if err := folders(root, path.Dir(dir), made); err != nil {
		return err
	}
	if err := root.Mkdir(dir, 0o755); err != nil {
		return err
	}
	made[dir] = true
	return root.Chmod(dir, 0o755)
}

func writeFile(store string, root *os.Root, e Entry) (err error) {
	mode := fs.FileMode(0o644)
	if e.Exec {
		mode = 0o755
	}
	f, err := root.OpenFile(e.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	for i, h := range e.Chunks {
		content, err := stored(store, h, chunkLen(e.Size, i))
		if err != nil {
			return err
		}
		if _, err := f.Write(content); err != nil {
			return err
		}
	}
	return nil
}

// stored reads a chunk and hashes it again: the store can be of an earlier run.
func stored(store, hash string, size int) ([]byte, error) {
	f, err := os.Open(chunkFile(store, hash))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	content, err := io.ReadAll(io.LimitReader(f, int64(size)+1))
	if err != nil {
		return nil, err
	}
	if len(content) != size || sum(content) != hash {
		return nil, fmt.Errorf("chunk %s in the store is damaged", hash)
	}
	return content, nil
}
