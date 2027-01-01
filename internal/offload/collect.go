package offload

// Packing the reports of a run into one tar.gz.

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/runs"
)

// The limits of a pack, as variables so that a test can lower them.
var (
	maxReportBytes int64 = 100 << 20
	maxReportFiles       = 10_000
)

// beforeReportCopy lets a test change a file after its header is written.
var beforeReportCopy = func(string) {}

// Collected is what a pack holds, and what it passed over.
type Collected struct {
	Files      int
	Bytes      int64
	Skipped    int
	Incomplete bool
}

type reportPattern []string

func compileReports(patterns []string) []reportPattern {
	out := make([]reportPattern, len(patterns))
	for i, p := range patterns {
		parts := make(reportPattern, 0, len(p))
		for part := range strings.SplitSeq(p, "/") {
			if part == "" || part == "." {
				continue
			}
			parts = append(parts, part)
		}
		out[i] = parts
	}
	return out
}

// matchStates is the dynamic programming row of every pattern after the
// matched path: every state is reached once, so many ** cost no more than
// their number.
type matchStates [][]bool

func initialStates(patterns []reportPattern) matchStates {
	states := make(matchStates, len(patterns))
	for j, parts := range patterns {
		cur := make([]bool, len(parts)+1)
		cur[0] = true
		for i := 1; i <= len(parts); i++ {
			cur[i] = parts[i-1] == "**" && cur[i-1]
		}
		states[j] = cur
	}
	return states
}

func advanceStates(patterns []reportPattern, states matchStates, seg string) matchStates {
	nextStates := make(matchStates, len(patterns))
	for j, parts := range patterns {
		cur := states[j]
		next := make([]bool, len(parts)+1)
		for i := 1; i <= len(parts); i++ {
			part := parts[i-1]
			switch {
			case part == "**":
				next[i] = next[i-1] || cur[i]
			case cur[i-1]:
				if strings.ContainsAny(part, "*?[") {
					next[i], _ = path.Match(part, seg)
				} else {
					next[i] = part == seg
				}
			}
		}
		nextStates[j] = next
	}
	return nextStates
}

func statesSelected(patterns []reportPattern, states matchStates) bool {
	for j, parts := range patterns {
		if states[j][len(parts)] {
			return true
		}
	}
	return false
}

func statesPossible(states matchStates) bool {
	for _, row := range states {
		if slices.Contains(row, true) {
			return true
		}
	}
	return false
}

// Collect packs the regular files that the patterns take from work into one
// tar.gz written to w.
func Collect(work *os.Root, patterns []string, w io.Writer) (Collected, error) {
	c, _, err := collect(work, patterns, w)
	return c, err
}

// collect is Collect, and also gives the paths of the files that it packed.
func collect(work *os.Root, patterns []string, w io.Writer) (Collected, []string, error) {
	if err := runs.Reports(patterns); err != nil {
		return Collected{}, nil, err
	}
	compiled := compileReports(patterns)
	c := &collector{
		work:     work,
		patterns: compiled,
		zw:       gzip.NewWriter(w),
	}
	c.tw = tar.NewWriter(c.zw)
	states := initialStates(compiled)
	covered := statesSelected(compiled, states)
	if err := c.walk("", states, covered); err != nil {
		return c.c, nil, err
	}
	if err := c.tw.Close(); err != nil {
		return c.c, nil, fmt.Errorf("write reports: %w", err)
	}
	if err := c.zw.Close(); err != nil {
		return c.c, nil, fmt.Errorf("write reports: %w", err)
	}
	return c.c, c.paths, nil
}

type collector struct {
	work     *os.Root
	patterns []reportPattern
	tw       *tar.Writer
	zw       *gzip.Writer
	c        Collected
	paths    []string // of the files that are packed
	stop     bool
	buf      []byte
	zeros    []byte
}

func (c *collector) readDir(dir string) []fs.DirEntry {
	f, err := c.openDir(dir)
	if err != nil {
		c.c.Skipped++
		return nil
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		c.c.Skipped++
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})
	return entries
}

func (c *collector) walk(dir string, states matchStates, covered bool) error {
	for _, e := range c.readDir(dir) {
		if c.stop {
			return nil
		}
		name := e.Name()
		child := name
		if dir != "" {
			child = dir + "/" + name
		}
		childStates := advanceStates(c.patterns, states, name)
		selected := covered || statesSelected(c.patterns, childStates)
		if !selected && !statesPossible(childStates) {
			continue
		}
		info, err := c.work.Lstat(child)
		if err != nil {
			if selected {
				c.c.Skipped++
			}
			continue
		}
		switch {
		case info.IsDir():
			if err := c.walk(child, childStates, selected); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			switch {
			case !selected:
			case !goodName(child):
				c.c.Skipped++
			default:
				if err := c.addFile(child, info); err != nil {
					return err
				}
			}
		default:
			if selected {
				c.c.Skipped++
			}
		}
	}
	return nil
}

func (c *collector) openDir(dir string) (*os.File, error) {
	if dir == "" {
		return c.work.Open(".")
	}
	info, err := c.work.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("not a folder")
	}
	return open(c.work, dir, info)
}

func (c *collector) addFile(name string, seen fs.FileInfo) error {
	f, err := open(c.work, name, seen)
	if err != nil {
		c.c.Skipped++
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		c.c.Skipped++
		return nil
	}
	if c.c.Files >= maxReportFiles {
		c.c.Incomplete = true
		c.stop = true
		return nil
	}
	size := info.Size()
	if size > maxReportBytes-c.c.Bytes {
		c.c.Incomplete = true
		return nil
	}
	hdr := &tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}
	if err := c.tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write reports: %w", err)
	}
	beforeReportCopy(name)
	short, failed, err := c.copy(f, size)
	if err != nil {
		return err
	}
	grew := false
	if !short && !failed {
		var one [1]byte
		n, rerr := f.Read(one[:])
		switch {
		case n > 0:
			grew = true
		case rerr != nil && !errors.Is(rerr, io.EOF):
			failed = true
		}
	}
	c.c.Files++
	c.paths = append(c.paths, name)
	c.c.Bytes += size
	if seen.Size() != size || short || failed || grew {
		c.c.Skipped++
	}
	return nil
}

func (c *collector) copy(f *os.File, size int64) (short, failed bool, err error) {
	if c.buf == nil {
		c.buf = make([]byte, 32<<10)
		c.zeros = make([]byte, len(c.buf))
	}
	left := size
	for left > 0 {
		want := min(int64(len(c.buf)), left)
		n, rerr := f.Read(c.buf[:want])
		if n > 0 {
			if _, werr := c.tw.Write(c.buf[:n]); werr != nil {
				return false, false, fmt.Errorf("write reports: %w", werr)
			}
			left -= int64(n)
		}
		if rerr == nil && n == 0 {
			failed = true
			rerr = io.ErrNoProgress
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				failed = true
			}
			if left > 0 {
				short = true
				if err := c.pad(left); err != nil {
					return false, false, err
				}
			}
			break
		}
	}
	return short, failed, nil
}

func (c *collector) pad(n int64) error {
	for n > 0 {
		w := min(int64(len(c.zeros)), n)
		if _, err := c.tw.Write(c.zeros[:w]); err != nil {
			return fmt.Errorf("write reports: %w", err)
		}
		n -= w
	}
	return nil
}
