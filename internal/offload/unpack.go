package offload

// Unpack unpacks the tar.gz archive of a run into an empty folder. Every byte
// of the archive is hostile: names stay inside root, entries are regular files
// only, and both what is written and what is read are limited.

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The limits of an archive, as variables so that a test can lower them.
var (
	unpackBytes   = int64(100 << 20)
	unpackFiles   = 10_000
	unpackFolders = 100_000
)

// Unpacked is what an archive wrote into the folder.
type Unpacked struct {
	Files   int
	Bytes   int64
	Skipped int
}

var errUnpackLimit = errors.New("the archive is over its limit")

// Unpack writes the regular files of a tar.gz archive into an empty folder.
func Unpack(r io.Reader, root *os.Root) (Unpacked, error) {
	if err := empty(root, "unpack into"); err != nil {
		return Unpacked{}, err
	}
	z, err := gzip.NewReader(r)
	if err != nil {
		return Unpacked{}, fmt.Errorf("the archive isn't a gzip stream: %w", err)
	}
	defer func() { _ = z.Close() }()
	z.Multistream(false)

	var out Unpacked
	entries := 0
	madeFolders := 0
	var contentRead int64
	// A header gets at most 8 KiB per entry, and the stream as a whole at most
	// the content limit plus that allowance.
	allowance := func() int64 {
		n := entries + 1
		if n > unpackFiles {
			n = unpackFiles
		}
		if n < 0 {
			n = 0
		}
		return int64(n) * (8 << 10)
	}
	countEntry := func() error {
		entries++
		if entries > unpackFiles {
			return fmt.Errorf("%w: more than %d entries", errUnpackLimit, unpackFiles)
		}
		return nil
	}
	countFolder := func() error {
		madeFolders++
		if madeFolders > unpackFolders {
			return fmt.Errorf("%w: more than %d folders", errUnpackLimit, unpackFolders)
		}
		return nil
	}
	zr := &cappedReader{r: z, limit: func() int64 {
		return unpackBytes + allowance()
	}, allowance: allowance}
	tr := tar.NewReader(zr)
	made := map[string]bool{".": true}
	seen := map[string]bool{}
	buf := make([]byte, 32<<10)
	var endAt, endPad int64

	for {
		zr.content = false
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if zr.read != endAt+endPad+1024 {
				return Unpacked{}, fmt.Errorf("the archive is cut: missing its end")
			}
			break
		}
		if err != nil {
			if errors.Is(err, errUnpackLimit) {
				return Unpacked{}, err
			}
			return Unpacked{}, badArchive(err)
		}
		if err := countEntry(); err != nil {
			return Unpacked{}, err
		}
		name := h.Name
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !goodName(name) {
			return Unpacked{}, fmt.Errorf("the entry name %q is not allowed", cutName(h.Name))
		}
		switch h.Typeflag {
		case tar.TypeDir:
			endAt, endPad = zr.read, 0
			continue
		case tar.TypeReg:
		default:
			return Unpacked{}, fmt.Errorf("the entry %q is not a regular file", cutName(h.Name))
		}

		name = strings.Clone(h.Name)
		if seen[name] {
			return Unpacked{}, fmt.Errorf("the entry %q comes twice", cutName(name))
		}
		seen[name] = true

		if err := makeFolders(root, path.Dir(name), made, countFolder); err != nil {
			return Unpacked{}, fmt.Errorf("the entry %q can't be made: %w", cutName(name), err)
		}
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			info, lerr := root.Lstat(name)
			if lerr == nil && info.Mode().IsRegular() {
				out.Skipped++
				before := contentRead
				zr.content = true
				if err := consumeEntry(tr, nil, &out, &contentRead, buf); err != nil {
					return Unpacked{}, fmt.Errorf("the entry %q: %w", cutName(name), err)
				}
				endAt = zr.read
				endPad = (512 - (contentRead-before)%512) % 512
				continue
			}
		}
		if err != nil {
			return Unpacked{}, fmt.Errorf("the entry %q can't be made: %w", cutName(name), err)
		}
		before := contentRead
		zr.content = true
		if err := consumeEntry(tr, f, &out, &contentRead, buf); err != nil {
			return Unpacked{}, fmt.Errorf("the entry %q: %w", cutName(name), err)
		}
		endAt = zr.read
		endPad = (512 - (contentRead-before)%512) % 512
		out.Files++
	}

	// Verify the gzip trailer, but do not follow an endless tail after the tar.
	zr.content = true
	if _, err := io.Copy(io.Discard, io.LimitReader(zr, 1<<20)); err != nil {
		if errors.Is(err, errUnpackLimit) {
			return Unpacked{}, err
		}
		return Unpacked{}, badArchive(err)
	}
	return out, nil
}

func cutName(name string) string {
	if len(name) > 200 {
		name = name[:200]
	}
	return name
}

// goodName says whether a run's reports can carry this name, on both sides.
func goodName(name string) bool {
	if name == "" || len(name) > 4096 || strings.Count(name, "/") >= 50 || !utf8.ValidString(name) {
		return false
	}
	if strings.Contains(name, `\`) || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	if !filepath.IsLocal(name) || path.Clean(name) != name {
		return false
	}
	return true
}

func badArchive(err error) error {
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("the archive is cut: %w", err)
	case errors.Is(err, tar.ErrHeader):
		return fmt.Errorf("the tar header is invalid: %w", err)
	case errors.Is(err, gzip.ErrHeader), errors.Is(err, gzip.ErrChecksum):
		return fmt.Errorf("the gzip stream is invalid: %w", err)
	default:
		return fmt.Errorf("the archive can't be read: %w", err)
	}
}

type cappedReader struct {
	r         io.Reader
	read      int64
	headers   int64
	content   bool
	limit     func() int64
	allowance func() int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	lim := c.limit()
	if lim < 0 {
		lim = 0
	}
	if c.read >= lim {
		return 0, fmt.Errorf("%w: more than %d bytes read", errUnpackLimit, lim)
	}
	if int64(len(p)) > lim-c.read {
		p = p[:lim-c.read]
	}
	if !c.content {
		allowed := c.allowance()
		if c.headers >= allowed {
			return 0, fmt.Errorf("%w: more than %d bytes of headers", errUnpackLimit, allowed)
		}
		if int64(len(p)) > allowed-c.headers {
			p = p[:allowed-c.headers]
		}
	}
	n, err := c.r.Read(p)
	c.read += int64(n)
	if !c.content {
		c.headers += int64(n)
	}
	return n, err
}

func consumeEntry(r io.Reader, f *os.File, out *Unpacked, read *int64, buf []byte) (err error) {
	if f != nil {
		defer func() { err = errors.Join(err, f.Close()) }()
		if err := f.Chmod(0o644); err != nil {
			return err
		}
	}
	for {
		want := len(buf)
		if rem := unpackBytes - *read; rem < int64(want) {
			want = int(min(int64(want), rem+1))
		}
		if want <= 0 {
			want = 1
		}
		n, rerr := r.Read(buf[:want])
		if n > 0 {
			*read += int64(n)
			over := *read - unpackBytes
			if over > 0 {
				keep := n - int(over)
				if keep > 0 && f != nil {
					if _, werr := f.Write(buf[:keep]); werr != nil {
						return werr
					}
					out.Bytes += int64(keep)
				}
				return fmt.Errorf("%w: more than %d bytes", errUnpackLimit, unpackBytes)
			}
			if f != nil {
				if _, werr := f.Write(buf[:n]); werr != nil {
					return werr
				}
				out.Bytes += int64(n)
			}
		}
		switch {
		case errors.Is(rerr, io.EOF):
			return nil
		case rerr != nil:
			if errors.Is(rerr, errUnpackLimit) {
				return rerr
			}
			return badArchive(rerr)
		}
	}
}
