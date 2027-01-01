package offload

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

const chunkAge = 7 * 24 * time.Hour // a chunk that nobody asked for this long goes

var keepName = regexp.MustCompile(`^[a-z0-9]{1,64}$`)

// PrepareVolume makes the folders of a volume that stays between runs: "chunks" and "paths/<name>" for each name of
// keep, open to every user. It removes old chunks and touches nothing inside a "paths/<name>". A command of an earlier
// run wrote there, so it follows no link.
func PrepareVolume(dir string, keep []string) error {
	for _, name := range keep {
		if !keepName.MatchString(name) {
			return fmt.Errorf("--keep=%q: a name is 1 to 64 characters of a-z and 0-9", name)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return volumeError(err)
	}
	defer func() { _ = root.Close() }()
	if err := openFolder(root, "chunks"); err != nil {
		return volumeError(err)
	}
	// Before the caches are made: on a full volume this makes the room for them.
	if err := removeOld(root); err != nil {
		return volumeError(err)
	}
	if len(keep) == 0 {
		return nil
	}
	if err := openFolder(root, "paths"); err != nil {
		return volumeError(err)
	}
	for _, name := range keep {
		if err := openFolder(root, filepath.Join("paths", name)); err != nil {
			return volumeError(err)
		}
	}
	return nil
}

// A variable, so that a test can refuse it as for a folder of another user.
var chmod = (*os.Root).Chmod

// openFolder makes the folder, or takes the one that is there, with mode 0777. A cache that is there and may not be
// changed stays as it is.
func openFolder(root *os.Root, name string) error {
	// os.Root follows a link that stays inside it, so each level is looked at.
	made := root.Mkdir(name, 0o777)
	if made != nil && !errors.Is(made, fs.ErrExist) {
		return made
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if err := isFolder(root, name, info); err != nil {
		return err
	}
	// Only when it differs: another user's folder can't be changed.
	if info.Mode().Perm() == 0o777 {
		return nil
	}
	err = chmod(root, name, 0o777)
	// A command that runs as root can give its cache another owner and a narrower mode: the image that did so can still
	// use it, and an error would stop every later run.
	if errors.Is(err, fs.ErrPermission) && made != nil && filepath.Dir(name) == "paths" {
		return nil
	}
	return err
}

func isFolder(root *os.Root, name string, info fs.FileInfo) error {
	switch path := filepath.Join(root.Name(), name); {
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%q is a link", path)
	case !info.IsDir():
		return fmt.Errorf("%q is not a folder", path)
	}
	return nil
}

// removeOld removes the old files of chunks/<2 characters>. What can't be read or removed stays: it only costs room.
func removeOld(root *os.Root) error {
	before := time.Now().Add(-chunkAge)
	above, _ := fs.ReadDir(root.FS(), "chunks")
	for _, a := range above {
		if len(a.Name()) != 2 {
			continue
		}
		dir := filepath.Join("chunks", a.Name())
		info, err := root.Lstat(dir)
		if err != nil || info.Mode().IsRegular() {
			continue
		}
		if err := isFolder(root, dir, info); err != nil {
			return err
		}
		files, _ := fs.ReadDir(root.FS(), "chunks/"+a.Name())
		for _, f := range files {
			name := filepath.Join(dir, f.Name())
			// Read right before the removal: a run sets the time of a chunk that it uses.
			if info, err := root.Lstat(name); err == nil && info.Mode().IsRegular() && info.ModTime().Before(before) {
				_ = root.Remove(name)
			}
		}
	}
	return nil
}

func full(err error) bool { return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) }

// volumeError says what to do about an error of the volume, in one line. The advice comes first, as a long line is cut,
// and it is for who has no way into the pod.
func volumeError(err error) error {
	switch {
	case full(err):
		return fmt.Errorf("no room is left on the volume of the repository: start again with --fresh, which costs only this repository its caches, and with --cache-size for a larger volume: %w", err)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("not allowed to write on the volume of the repository: its storage may ignore fsGroup, so ask who runs the cluster for a storage class that honours it: %w", err)
	}
	return fmt.Errorf("the volume of the repository can't be used; start again with --fresh, which costs only this repository its caches: %w", err)
}
