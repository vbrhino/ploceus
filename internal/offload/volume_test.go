package offload

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const day = 24 * time.Hour

func aged(t *testing.T, name string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(name, at, at); err != nil {
		t.Fatal(err)
	}
}

// listing is every path under dir with its mode, its time and where a link goes.
func listing(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		to, _ := os.Readlink(path)
		fmt.Fprintln(&all, path, info.Mode(), info.ModTime().UnixNano(), to)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// Catches: folders that an image with another user can't write in.
func TestTheVolumeIsOpenToEveryUser(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir := t.TempDir()
	narrow := filepath.Join(dir, "paths", "there")
	if err := os.MkdirAll(narrow, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PrepareVolume(dir, []string{"there", strings.Repeat("a", 64), "0"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"chunks", "paths", "paths/there", "paths/0", "paths/" + strings.Repeat("a", 64)} {
		if info, err := os.Lstat(filepath.Join(dir, name)); err != nil || !info.IsDir() || info.Mode().Perm() != 0o777 {
			t.Errorf("%s: %v %v", name, info, err)
		}
	}
}

// Catches: a chunk that a run uses, removed as old, and old ones that stay for ever.
func TestOnlyOldChunksGo(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "chunks")
	used, unused, young, later := sum([]byte("used")), sum([]byte("unused")), sum([]byte("young")), sum([]byte("later"))
	for content, age := range map[string]time.Duration{"used": 8 * day, "unused": 8 * day, "young": 6 * day, "later": -30 * day} {
		if err := put(store, sum([]byte(content)), []byte(content)); err != nil {
			t.Fatal(err)
		}
		aged(t, chunkFile(store, sum([]byte(content))), age)
	}
	left := filepath.Join(store, used[:2], ".new-1")
	write(t, dir, filepath.Join("chunks", used[:2], ".new-1"), nil, 0o600)
	aged(t, left, 8*day)
	missing, err := Missing(store, Manifest{Version: 1, Entries: []Entry{{Path: "f", Size: 4, Chunks: []string{used}}}})
	if err != nil || len(missing) > 0 {
		t.Fatal(missing, err)
	}
	if err := PrepareVolume(dir, nil); err != nil {
		t.Fatal(err)
	}
	for name, stays := range map[string]bool{
		chunkFile(store, used): true, chunkFile(store, young): true, chunkFile(store, later): true,
		chunkFile(store, unused): false, left: false, filepath.Dir(chunkFile(store, unused)): true,
	} {
		if exists(name) != stays {
			t.Errorf("%s: there %v", name, !stays)
		}
	}
}

// Catches: a cache that is cleaned as the chunks are.
func TestACacheStaysAsItIs(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"paths/go/old", "paths/go/ab/old"} {
		write(t, dir, name, []byte("cache"), 0o600)
		aged(t, filepath.Join(dir, name), 30*day)
	}
	before := listing(t, filepath.Join(dir, "paths", "go", "ab"))
	if err := PrepareVolume(dir, []string{"go"}); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(dir, "paths/go/old")) || listing(t, filepath.Join(dir, "paths", "go", "ab")) != before {
		t.Error("the cache changed")
	}
}

// Catches: a link of an earlier command that is followed, out of the volume or to a cache in it.
func TestALinkOnTheVolumeIsNotFollowed(t *testing.T) {
	for _, link := range []string{"chunks", "chunks/ab", "paths", "paths/go"} {
		for _, inside := range []bool{false, true} {
			t.Run(fmt.Sprint(link, " ", inside), func(t *testing.T) {
				base := t.TempDir()
				dir := filepath.Join(base, "volume")
				other := filepath.Join(base, "other")
				if inside {
					other = filepath.Join(dir, "other")
				}
				for _, name := range []string{"ab/old", "go/old"} {
					write(t, other, name, nil, 0o600)
					aged(t, filepath.Join(other, name), 30*day)
				}
				if err := os.Chmod(other, 0o700); err != nil {
					t.Fatal(err)
				}
				to, err := filepath.Rel(filepath.Dir(filepath.Join(dir, link)), other)
				if err != nil {
					t.Fatal(err)
				}
				symlink(t, dir, link, to)
				before := listing(t, other)
				err = PrepareVolume(dir, []string{"go"})
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q is a link", filepath.Join(dir, link))) {
					t.Error(err)
				}
				if after := listing(t, other); after != before {
					t.Errorf("the other folder changed:\n%s%s", before, after)
				}
			})
		}
	}
	dir, outside := t.TempDir(), t.TempDir()
	write(t, outside, "old", nil, 0o600)
	aged(t, filepath.Join(outside, "old"), 30*day)
	symlink(t, dir, "chunks/ab/link", filepath.Join(outside, "old"))
	if err := PrepareVolume(dir, nil); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(outside, "old")) {
		t.Error("the file outside is gone")
	}
}

// Catches: a name that gets out of "paths", or that is refused only after others were made.
func TestANameOfACacheStaysInItsPlace(t *testing.T) {
	for _, name := range []string{"..", "a/b", "", "A", strings.Repeat("a", 65)} {
		base := t.TempDir()
		dir := filepath.Join(base, "volume")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		before := listing(t, base)
		if err := PrepareVolume(dir, []string{"good", name}); err == nil {
			t.Errorf("%q is taken", name)
		}
		if after := listing(t, base); after != before {
			t.Errorf("%q made:\n%s", name, after)
		}
	}
}

// Catches: a second run on the volume that changes it or fails.
func TestAPreparedVolumeIsLeftAsItIs(t *testing.T) {
	dir := t.TempDir()
	if err := PrepareVolume(dir, []string{"go"}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "paths/go/file", []byte("cache"), 0o600)
	write(t, dir, "chunks/ab/abcd", []byte("chunk"), 0o644)
	before := listing(t, dir)
	if err := PrepareVolume(dir, []string{"go"}); err != nil {
		t.Fatal(err)
	}
	if after := listing(t, dir); after != before {
		t.Errorf("changed:\n%s%s", before, after)
	}
}

// Catches: a run that an old chunk which can't be removed keeps from starting.
func TestAChunkThatCantBeRemovedIsNoError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may remove it")
	}
	dir := t.TempDir()
	for _, name := range []string{"chunks/ab/old", "chunks/cd/old"} {
		write(t, dir, name, nil, 0o600)
		aged(t, filepath.Join(dir, name), 30*day)
	}
	for name, mode := range map[string]os.FileMode{"chunks/ab": 0o555, "chunks/cd": 0} {
		path := filepath.Join(dir, name)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
	}
	if err := PrepareVolume(dir, nil); err != nil {
		t.Error(err)
	}
}

// Catches: an error of the volume that doesn't say what to do.
func TestAnErrorOfTheVolumeSaysWhatToDo(t *testing.T) {
	full := volumeError(&fs.PathError{Op: "mkdirat", Path: "paths", Err: syscall.ENOSPC}).Error()
	if !strings.Contains(full, "no room") || !strings.Contains(full, "--fresh") || !strings.Contains(full, "--cache-size") {
		t.Error(full)
	}
	if other := volumeError(syscall.EROFS).Error(); !strings.Contains(other, syscall.EROFS.Error()) || !strings.Contains(other, "--fresh") {
		t.Error(other)
	}
	if os.Getuid() == 0 {
		t.Skip("root may write")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	err := PrepareVolume(dir, nil)
	if err == nil || !strings.Contains(err.Error(), "fsGroup") || strings.Contains(err.Error(), "\n") {
		t.Error(err)
	}
}

// Catches: more removed than old files of chunks/<2 characters>: a folder of another name, a folder, a link.
func TestOnlyOldFilesOfAChunkFolderGo(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "chunks/tmp/x", nil, 0o600)
	if err := os.MkdirAll(filepath.Join(dir, "chunks", "ab", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	symlink(t, dir, "chunks/ab/link", "nowhere")
	// os.Chtimes would set the time of what the link names.
	if out, err := exec.Command("touch", "-h", "-t", "200001010000", filepath.Join(dir, "chunks/ab/link")).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	aged(t, filepath.Join(dir, "chunks/tmp/x"), 30*day)
	aged(t, filepath.Join(dir, "chunks/ab/empty"), 30*day)
	if err := PrepareVolume(dir, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"chunks/tmp/x", "chunks/ab/empty", "chunks/ab/link"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
}

// Catches: a file that stands where the chunks go, taken for the folder, and one beside them that stops a run.
func TestAFileInPlaceOfAFolder(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "chunks", nil, 0o600)
	if err := PrepareVolume(dir, nil); err == nil || !strings.Contains(err.Error(), "is not a folder") {
		t.Error(err)
	}
	dir = t.TempDir()
	write(t, dir, "chunks/xy", nil, 0o600)
	if err := PrepareVolume(dir, nil); err != nil {
		t.Error(err)
	}
}

// Catches: a folder of caches that nobody asked for.
func TestNoPathsWithoutACache(t *testing.T) {
	dir := t.TempDir()
	if err := PrepareVolume(dir, nil); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "paths")) {
		t.Error("paths was made")
	}
}

// Catches: a full volume while the source comes, of which the person reads no more than that.
func TestNoRoomForWhatIsSentSaysWhatToDo(t *testing.T) {
	got := noRoomForSent(&fs.PathError{Op: "open", Path: "/chunks/ab/.new-1", Err: syscall.ENOSPC})
	if at := strings.Index(got.Error(), "--fresh"); !errors.Is(got, syscall.ENOSPC) || at < 0 || at > whyLimit/2 {
		t.Error(got)
	}
	if other := noRoomForSent(syscall.EROFS); other.Error() != syscall.EROFS.Error() {
		t.Error(other)
	}
}
