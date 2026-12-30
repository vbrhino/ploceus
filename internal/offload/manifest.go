// Package offload moves a working copy to a pod in chunks: a manifest says what
// the folder holds, the other side says which chunks it lacks, gets them in
// batches and builds the folder from them.
package offload

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

const (
	version   = 1
	chunkSize = 1 << 20
)

// The limits, which both sides hold. Variables, so that a test can lower them.
var (
	maxEntries  = 20_000
	maxFiles    = int64(200 << 20) // the content of all files
	maxBatch    = 4 << 20          // the content of one batch
	maxPath     = 4096             // of a path or the target of a link
	maxManifest = 32 << 20         // as JSON
	maxDepth    = 50               // folders above a path
	maxFolders  = 20_000           // that the paths make
)

// ErrChanged says that a file has another content than when it was described.
var ErrChanged = errors.New("changed since it was described")

var (
	errManifestSize   = errors.New("the manifest is too large")
	errManifestValues = errors.New("the manifest holds more values than the limits allow")
	errFolders        = errors.New("too many folders")
)

// Manifest says what a folder holds. Folders come from the paths.
type Manifest struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// Entry is a file, or a link when it has a target.
type Entry struct {
	Path   string   `json:"path"`
	Exec   bool     `json:"exec,omitempty"`
	Size   int64    `json:"size,omitempty"`
	Chunks []string `json:"chunks,omitempty"` // the sha256 of each, in order
	Target string   `json:"target,omitempty"`
}

// chunkLen is the length of chunk i of a file of this size.
func chunkLen(size int64, i int) int {
	return int(min(chunkSize, size-int64(i)*chunkSize))
}

func sum(content []byte) string {
	h := sha256.Sum256(content)
	return hex.EncodeToString(h[:])
}

// Describe lists these files and links of a folder. It follows no link.
func Describe(root *os.Root, paths []string) (Manifest, error) {
	m := Manifest{Version: version, Entries: []Entry{}}
	seen := map[string]fs.FileInfo{}
	for _, p := range slices.Sorted(slices.Values(paths)) {
		if err := checkPath(p); err != nil {
			return Manifest{}, err
		}
		info, err := lstat(root, p)
		if err != nil {
			return Manifest{}, fmt.Errorf("%q: %w", p, err)
		}
		e := Entry{Path: p}
		switch info.Mode().Type() {
		case 0:
			e.Size, e.Exec = info.Size(), info.Mode()&0o100 != 0
			seen[p] = info
		case fs.ModeSymlink:
			if e.Target, err = root.Readlink(p); err != nil {
				return Manifest{}, fmt.Errorf("%q: %w", p, err)
			}
		default:
			return Manifest{}, fmt.Errorf("%q: neither a file nor a link", p)
		}
		m.Entries = append(m.Entries, e)
	}
	// Before reading anything: a folder that is too large isn't hashed first.
	if _, err := checkTotals(m.Entries); err != nil {
		byCount := len(m.Entries) > maxEntries || errors.Is(err, errFolders)
		return Manifest{}, fmt.Errorf("%w; %s", err, largest(m.Entries, byCount))
	}
	buf := make([]byte, chunkSize)
	for i := range m.Entries {
		e := &m.Entries[i]
		if info, ok := seen[e.Path]; ok {
			if err := hashChunks(root, e, info, buf); err != nil {
				return Manifest{}, fmt.Errorf("%q: %w", e.Path, err)
			}
		}
	}
	if err := check(m); err != nil {
		if errors.Is(err, errManifestSize) {
			err = fmt.Errorf("%w; %s", err, largest(m.Entries, true))
		}
		return Manifest{}, err
	}
	return m, nil
}

// lstat is root.Lstat that follows no link on the way either: os.Root follows
// those that stay inside.
func lstat(root *os.Root, p string) (fs.FileInfo, error) {
	for i := range len(p) {
		if p[i] != '/' {
			continue
		}
		info, err := root.Lstat(p[:i])
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%q on the way is not a folder", p[:i])
		}
	}
	return root.Lstat(p)
}

// open opens the file that lstat saw, and nothing that took its place.
func open(root *os.Root, p string, seen fs.FileInfo) (*os.File, error) {
	// Without O_NONBLOCK a pipe that took the place of the file blocks for ever.
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !os.SameFile(seen, info) {
		err = ErrChanged
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// chunkHashed follows every chunk that is described. A variable, so that a test can change the file meanwhile.
var chunkHashed = func(path string) {}

func hashChunks(root *os.Root, e *Entry, seen fs.FileInfo, buf []byte) error {
	f, err := open(root, e.Path, seen)
	if err != nil {
		return err
	}
	defer f.Close()
	for i := 0; int64(i)*chunkSize < e.Size; i++ {
		content := buf[:chunkLen(e.Size, i)]
		if _, err := io.ReadFull(f, content); err != nil {
			return fmt.Errorf("%w: %w", ErrChanged, err)
		}
		e.Chunks = append(e.Chunks, sum(content))
		chunkHashed(e.Path)
	}
	// A file that is written while it is read gives chunks of two states of it, which was never on disk. Not all of
	// them are read again when they are sent.
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != seen.Size() || !info.ModTime().Equal(seen.ModTime()) {
		return ErrChanged
	}
	return nil
}

// largest names the five folders of the first level that hold the most.
func largest(entries []Entry, byCount bool) string {
	type folder struct {
		name  string
		files int
		size  int64
	}
	all := map[string]*folder{}
	for _, e := range entries {
		name, _, inFolder := strings.Cut(e.Path, "/")
		if !inFolder {
			continue
		}
		if all[name] == nil {
			all[name] = &folder{name: name}
		}
		all[name].files++
		all[name].size += e.Size
	}
	folders := make([]*folder, 0, len(all))
	for _, f := range all {
		folders = append(folders, f)
	}
	slices.SortFunc(folders, func(a, b *folder) int {
		more := cmp.Compare(b.size, a.size)
		if byCount {
			more = cmp.Compare(b.files, a.files)
		}
		return cmp.Or(more, cmp.Compare(a.name, b.name))
	})
	var names []string
	for _, f := range folders[:min(5, len(folders))] {
		names = append(names, fmt.Sprintf("%q (%d files, %d bytes)", f.name, f.files, f.size))
	}
	if names == nil {
		return "no folder, only files at the top"
	}
	return "the largest folders: " + strings.Join(names, ", ")
}

// ReadManifest reads the JSON of a manifest and checks it.
func ReadManifest(r io.Reader) (Manifest, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(maxManifest)+1))
	if err != nil {
		return Manifest{}, err
	}
	if len(data) > maxManifest {
		return Manifest{}, errManifestSize
	}
	// Before decoding: 32 MiB of small values take gigabytes as entries and chunks.
	if err := countValues(data); err != nil {
		return Manifest{}, fmt.Errorf("manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) && syntax.Offset >= int64(len(data)) { // it ends too soon
			err = fmt.Errorf("%w: %w", err, io.ErrUnexpectedEOF)
		}
		return Manifest{}, fmt.Errorf("manifest: %w", err)
	}
	if err := check(m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// countValues refuses JSON with more tokens than any manifest within the limits
// has: 16 for an entry, and one for each chunk.
func countValues(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber() // a number too large for a float would end the count
	for range 16*(maxEntries+1) + int(maxFiles/chunkSize) {
		if _, err := d.Token(); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}
	return errManifestValues
}

// check refuses a manifest as a whole. Who writes anything by one asks it first.
func check(m Manifest) error {
	if m.Version != version {
		return fmt.Errorf("manifest of version %d, not %d", m.Version, version)
	}
	if len(m.Entries) > maxEntries {
		_, err := checkTotals(m.Entries)
		return err
	}
	for _, e := range m.Entries {
		if err := checkEntry(e); err != nil {
			return err
		}
	}
	folders, err := checkTotals(m.Entries)
	if err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(data) > maxManifest {
		return errManifestSize
	}
	paths := map[string]bool{}
	for _, e := range m.Entries {
		if paths[e.Path] {
			return fmt.Errorf("%q comes twice", e.Path)
		}
		paths[e.Path] = true
	}
	for _, e := range m.Entries {
		if folders[e.Path] {
			return fmt.Errorf("%q is an entry and also a folder", e.Path)
		}
	}
	return nil
}

// checkTotals holds the limits on all entries together, and gives the folders
// that their paths make. The paths have passed checkPath, or are too many.
func checkTotals(entries []Entry) (map[string]bool, error) {
	if len(entries) > maxEntries {
		return nil, fmt.Errorf("%d entries, more than %d", len(entries), maxEntries)
	}
	var total int64
	for _, e := range entries {
		total += e.Size
	}
	if total > maxFiles {
		return nil, fmt.Errorf("%d bytes of files, more than %d", total, maxFiles)
	}
	folders := map[string]bool{}
	for _, e := range entries {
		for dir := path.Dir(e.Path); dir != "." && !folders[dir]; dir = path.Dir(dir) {
			folders[dir] = true
			if len(folders) > maxFolders {
				return nil, fmt.Errorf("%w: more than %d", errFolders, maxFolders)
			}
		}
	}
	return folders, nil
}

func checkPath(p string) error {
	switch {
	case len(p) > maxPath:
		return fmt.Errorf("%.100q…: a path of more than %d bytes", p, maxPath)
	case strings.Count(p, "/") > maxDepth:
		return fmt.Errorf("%.100q…: a path of more than %d folders", p, maxDepth)
	case !utf8.ValidString(p):
		return fmt.Errorf("%q: a path that isn't UTF-8", p)
	case strings.ContainsRune(p, 0):
		return fmt.Errorf("%q: a path with a NUL", p)
	case !filepath.IsLocal(p):
		return fmt.Errorf("%q: a path that isn't local", p)
	case p == "." || path.Clean(p) != p:
		return fmt.Errorf("%q: a path that isn't clean", p)
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(part, ".git") {
			return fmt.Errorf("%q: .git isn't sent", p)
		}
	}
	return nil
}

func checkEntry(e Entry) error {
	if err := checkPath(e.Path); err != nil {
		return err
	}
	if e.Target != "" {
		if e.Exec || e.Size != 0 || len(e.Chunks) != 0 {
			return fmt.Errorf("%q: a link with the content of a file", e.Path)
		}
		return checkTarget(e.Path, e.Target)
	}
	if e.Size < 0 || e.Size > maxFiles {
		return fmt.Errorf("%q: a size of %d bytes, not from 0 to %d", e.Path, e.Size, maxFiles)
	}
	if int64(len(e.Chunks)) != (e.Size+chunkSize-1)/chunkSize {
		return fmt.Errorf("%q: %d chunks don't fit a size of %d", e.Path, len(e.Chunks), e.Size)
	}
	for _, h := range e.Chunks {
		if len(h) != 2*sha256.Size || strings.Trim(h, "0123456789abcdef") != "" {
			return fmt.Errorf("%q: a hash that isn't %d small hexadecimal digits", e.Path, 2*sha256.Size)
		}
	}
	return nil
}

// checkTarget keeps the target of a link inside the folder. ".." may only come
// first: after a name it goes up from where that name leads, which is another
// place when the name is a link.
func checkTarget(p, target string) error {
	switch {
	case len(target) > maxPath:
		return fmt.Errorf("%q: a target of more than %d bytes", p, maxPath)
	case !utf8.ValidString(target):
		return fmt.Errorf("%q: a target that isn't UTF-8", p)
	case strings.ContainsRune(target, 0):
		return fmt.Errorf("%q: a target with a NUL", p)
	case path.IsAbs(target):
		return fmt.Errorf("%q: a link to an absolute path", p)
	}
	up, named := strings.Count(p, "/"), false
	for part := range strings.SplitSeq(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if up--; up < 0 || named {
				return fmt.Errorf("%q: a link that can leave the folder", p)
			}
		default:
			named = true
		}
	}
	return nil
}
