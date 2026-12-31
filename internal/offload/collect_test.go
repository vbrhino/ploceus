package offload

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

type packedEntry struct {
	Header tar.Header
	Body   string
}

func readPacked(t *testing.T, data []byte) []packedEntry {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var all []packedEntry
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return all
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, packedEntry{Header: *hdr, Body: string(body)})
	}
}

func collectIn(t *testing.T, dir string, patterns ...string) (Collected, []byte, error) {
	t.Helper()
	var buf bytes.Buffer
	got, err := Collect(open1(t, dir), patterns, &buf)
	return got, buf.Bytes(), err
}

// Catches: a pack that begins before its patterns are checked.
func TestCollectChecksThePatternsFirst(t *testing.T) {
	var buf bytes.Buffer
	if _, err := Collect(open1(t, t.TempDir()), []string{"../x"}, &buf); err == nil || buf.Len() != 0 {
		t.Errorf("%v, %d bytes", err, buf.Len())
	}
}

// Catches: ** not matching no folders, or taking only a file and not the folder whole.
func TestDoubleStarMatchesRootAndDeep(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "target/surefire-reports/root.xml", []byte("root"), 0o644)
	write(t, dir, "target/surefire-reports/sub/extra.txt", []byte("extra"), 0o644)
	write(t, dir, "a/b/c/target/surefire-reports/deep.xml", []byte("deep"), 0o644)
	write(t, dir, "a/b/other.xml", []byte("other"), 0o644)
	got, data, err := collectIn(t, dir, "**/target/surefire-reports")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 3 || got.Bytes != 13 || got.Skipped != 0 || got.Incomplete {
		t.Errorf("Collected = %+v", got)
	}
	entries := readPacked(t, data)
	want := map[string]string{
		"a/b/c/target/surefire-reports/deep.xml": "deep",
		"target/surefire-reports/root.xml":       "root",
		"target/surefire-reports/sub/extra.txt":  "extra",
	}
	if len(entries) != len(want) {
		t.Fatalf("%d entries, want %d", len(entries), len(want))
	}
	for _, e := range entries {
		body, ok := want[e.Header.Name]
		if !ok || e.Body != body {
			t.Errorf("%q = %q, want %q, ok %v", e.Header.Name, e.Body, body, ok)
		}
	}
}

func TestEachMatchedFileComesOnce(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a/a.xml", []byte("a"), 0o644)
	write(t, dir, "a/b.xml", []byte("b"), 0o644)
	write(t, dir, "a/c.txt", []byte("c"), 0o644)
	got, data, err := collectIn(t, dir, "**/*.xml", "a/a.xml", "a/*.xml")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 2 || got.Bytes != 2 || got.Skipped != 0 {
		t.Errorf("Collected = %+v", got)
	}
	var names []string
	for _, e := range readPacked(t, data) {
		names = append(names, e.Header.Name)
	}
	if !slices.Equal(names, []string{"a/a.xml", "a/b.xml"}) {
		t.Errorf("names = %v", names)
	}
}

func TestArchiveHasOnlyRegularFilesWithFixedHeaders(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a/b.txt", []byte("hello"), 0o755)
	_, data, err := collectIn(t, dir, "**")
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !zr.Header.ModTime.IsZero() || zr.Header.Name != "" || zr.Header.Comment != "" {
		t.Errorf("gzip header = %+v", zr.Header)
	}
	_ = zr.Close()
	entries := readPacked(t, data)
	if len(entries) != 1 {
		t.Fatalf("%d entries", len(entries))
	}
	e := entries[0]
	if e.Header.Name != "a/b.txt" || e.Body != "hello" {
		t.Errorf("entry = %q %q", e.Header.Name, e.Body)
	}
	if e.Header.Typeflag != tar.TypeReg || e.Header.Mode != 0o644 {
		t.Errorf("type %v mode %o", e.Header.Typeflag, e.Header.Mode)
	}
	if e.Header.Uid != 0 || e.Header.Gid != 0 || e.Header.Uname != "" || e.Header.Gname != "" {
		t.Errorf("owner = %d/%d %q/%q", e.Header.Uid, e.Header.Gid, e.Header.Uname, e.Header.Gname)
	}
	if e.Header.ModTime.Unix() != 0 || !e.Header.AccessTime.IsZero() || !e.Header.ChangeTime.IsZero() {
		t.Errorf("time = %v %v %v", e.Header.ModTime, e.Header.AccessTime, e.Header.ChangeTime)
	}
}

func TestLinksAreSkippedNotFollowed(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	write(t, outside, "secret.txt", []byte("outside-secret"), 0o644)
	write(t, dir, "real.txt", []byte("in"), 0o644)
	symlink(t, dir, "to-file.xml", filepath.Join(outside, "secret.txt"))
	symlink(t, dir, "to-dir", outside)
	symlink(t, dir, "inside-link", "real.txt")
	got, data, err := collectIn(t, dir, "**")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 1 || got.Bytes != 2 || got.Skipped != 3 || got.Incomplete {
		t.Errorf("Collected = %+v", got)
	}
	entries := readPacked(t, data)
	if len(entries) != 1 || entries[0].Header.Name != "real.txt" || entries[0].Body != "in" {
		t.Fatalf("entries = %+v", entries)
	}
	if bytes.Contains(data, []byte("outside-secret")) {
		t.Error("the target of a link came into the archive")
	}
	got, _, err = collectIn(t, dir, "real.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 1 || got.Skipped != 0 {
		t.Errorf("links not taken by the pattern counted: %+v", got)
	}
}

// Catches: opening a pipe blocks the walk.
func TestPipeDoesNotHoldUpCollect(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.txt", []byte("a"), 0o644)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := open1(t, dir)
	type result struct {
		got  Collected
		data []byte
		err  error
	}
	done := make(chan result, 1)
	var buf bytes.Buffer
	go func() {
		got, err := Collect(root, []string{"**"}, &buf)
		done <- result{got: got, data: buf.Bytes(), err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.got.Files != 1 || r.got.Bytes != 1 || r.got.Skipped != 1 {
			t.Errorf("Collected = %+v", r.got)
		}
		entries := readPacked(t, r.data)
		if len(entries) != 1 || entries[0].Header.Name != "a.txt" {
			t.Errorf("entries = %+v", entries)
		}
	case <-time.After(time.Second):
		t.Fatal("a pipe held up Collect")
	}
}

func TestFileTooLargeIsPassedOverAndLaterSmallOneGoes(t *testing.T) {
	set(t, &maxReportBytes, 10)
	dir := t.TempDir()
	write(t, dir, "a-big.xml", []byte("01234567890"), 0o644)
	write(t, dir, "b-small.xml", []byte("yes"), 0o644)
	got, data, err := collectIn(t, dir, "**")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 1 || got.Bytes != 3 || !got.Incomplete {
		t.Errorf("Collected = %+v", got)
	}
	entries := readPacked(t, data)
	if len(entries) != 1 || entries[0].Header.Name != "b-small.xml" || entries[0].Body != "yes" {
		t.Errorf("entries = %+v", entries)
	}
}

func TestPatternsWithEmptyAndDotPartsMatch(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "target/surefire-reports/r.xml", []byte("r"), 0o644)
	write(t, dir, "a/b/x.xml", []byte("x"), 0o644)
	write(t, dir, "other.txt", []byte("o"), 0o644)
	for _, tc := range []struct {
		name    string
		pattern string
		want    string
	}{
		{"trailing slash", "target/", "target/surefire-reports/r.xml"},
		{"leading dot", "./target", "target/surefire-reports/r.xml"},
		{"doubled slash", "a//b", "a/b/x.xml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, data, err := collectIn(t, dir, tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			if got.Files != 1 || got.Bytes != 1 || got.Skipped != 0 || got.Incomplete {
				t.Errorf("Collected = %+v", got)
			}
			entries := readPacked(t, data)
			if len(entries) != 1 || entries[0].Header.Name != tc.want {
				t.Errorf("entries = %+v", entries)
			}
		})
	}
}

func TestFileLimitEndsTheWalkIncomplete(t *testing.T) {
	set(t, &maxReportFiles, 2)
	dir := t.TempDir()
	for _, name := range []string{"a.xml", "b.xml", "c.xml"} {
		write(t, dir, name, []byte(name), 0o644)
	}
	got, data, err := collectIn(t, dir, "**")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 2 || !got.Incomplete {
		t.Errorf("Collected = %+v", got)
	}
	var names []string
	for _, e := range readPacked(t, data) {
		names = append(names, e.Header.Name)
	}
	if !slices.Equal(names, []string{"a.xml", "b.xml"}) {
		t.Errorf("names = %v", names)
	}
}

func TestFileLimitCountsExactlyAsComplete(t *testing.T) {
	set(t, &maxReportFiles, 2)
	dir := t.TempDir()
	write(t, dir, "a.xml", []byte("a"), 0o644)
	write(t, dir, "b.xml", []byte("b"), 0o644)
	write(t, dir, "c.txt", []byte("c"), 0o644)
	got, data, err := collectIn(t, dir, "*.xml")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 2 || got.Bytes != 2 || got.Skipped != 0 || got.Incomplete {
		t.Errorf("Collected = %+v", got)
	}
	var names []string
	for _, e := range readPacked(t, data) {
		names = append(names, e.Header.Name)
	}
	if !slices.Equal(names, []string{"a.xml", "b.xml"}) {
		t.Errorf("names = %v", names)
	}
}

// Catches: a name that the laptop refuses costing the other reports.
func TestOddNamesStayBehind(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "good.xml", []byte("g"), 0o644)
	write(t, dir, "line\nbreak.xml", []byte("l"), 0o644)
	write(t, dir, `back\slash.xml`, []byte("b"), 0o644)
	got, data, err := collectIn(t, dir, "**")
	if err != nil {
		t.Fatal(err)
	}
	if want := (Collected{Files: 1, Bytes: 1, Skipped: 2}); got != want {
		t.Errorf("Collected = %+v, want %+v", got, want)
	}
	if entries := readPacked(t, data); len(entries) != 1 || entries[0].Header.Name != "good.xml" {
		t.Errorf("entries = %+v", entries)
	}
	// Not every file system can hold these.
	for name, want := range map[string]bool{
		"a\xff.xml": false, strings.Repeat("a", 4097): false, strings.Repeat("a/", 50) + "x": false, strings.Repeat("a/", 49) + "é.xml": true,
	} {
		if goodName(name) != want {
			t.Errorf("%.80q: want %v", name, want)
		}
	}
}

// Catches: many ** over a deep tree taking exponential time.
func TestManyDoubleStarsEndWithinASecond(t *testing.T) {
	dir := t.TempDir()
	parts := []string{dir}
	for i := range 45 {
		parts = append(parts, fmt.Sprintf("d%d", i))
	}
	deep := filepath.Join(parts...)
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, deep, "report.xml", []byte("x"), 0o644)
	missing := strings.Repeat("**/", 35) + "missing.xml"
	found := strings.Repeat("**/", 35) + "report.xml"
	root := open1(t, dir)
	done := make(chan error, 1)
	go func() {
		var buf bytes.Buffer
		got, err := Collect(root, []string{missing, found}, &buf)
		if err == nil && (got.Files != 1 || got.Bytes != 1) {
			err = fmt.Errorf("Collected = %+v", got)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("many ** took more than a second")
	}
}

// Catches: the same tree giving different bytes twice, and entries coming in
// the order the filesystem returns them rather than the order of their names.
func TestSameTreePacksToTheSameBytes(t *testing.T) {
	dir := t.TempDir()
	files := []struct{ name, body string }{
		{"z.xml", "zed"},
		{"b/2.xml", "two"},
		{"a/1.xml", "one"},
		{"root.xml", "root"},
	}
	for _, f := range files {
		write(t, dir, f.name, []byte(f.body), 0o644)
	}
	_, first, err := collectIn(t, dir, "**/*.xml", "root.xml")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range readPacked(t, first) {
		names = append(names, e.Header.Name)
	}
	if want := []string{"a/1.xml", "b/2.xml", "root.xml", "z.xml"}; !slices.Equal(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
	for _, f := range files {
		if err := os.Chtimes(filepath.Join(dir, f.name), time.Unix(100, 0), time.Unix(100, 0)); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, f.name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, second, err := collectIn(t, dir, "**/*.xml", "root.xml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Error("the same tree gave different bytes")
	}
}

func TestShrunkAndGrownFilesArePaddedAndCut(t *testing.T) {
	old := beforeReportCopy
	t.Cleanup(func() { beforeReportCopy = old })

	t.Run("shrunk", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "a.xml", []byte("abcdefghij"), 0o644)
		beforeReportCopy = func(name string) {
			if name == "a.xml" {
				if err := os.Truncate(filepath.Join(dir, name), 4); err != nil {
					t.Error(err)
				}
			}
		}
		got, data, err := collectIn(t, dir, "**")
		if err != nil {
			t.Fatal(err)
		}
		if got.Files != 1 || got.Bytes != 10 || got.Skipped != 1 || got.Incomplete {
			t.Errorf("Collected = %+v", got)
		}
		entries := readPacked(t, data)
		if len(entries) != 1 || entries[0].Header.Size != 10 {
			t.Fatalf("entries = %+v", entries)
		}
		if want := "abcd\x00\x00\x00\x00\x00\x00"; entries[0].Body != want {
			t.Errorf("body = %q, want %q", entries[0].Body, want)
		}
	})

	t.Run("grown", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "a.xml", []byte("abcd"), 0o644)
		beforeReportCopy = func(name string) {
			if name == "a.xml" {
				f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Error(err)
					return
				}
				_, err = f.WriteString("efgh")
				_ = f.Close()
				if err != nil {
					t.Error(err)
				}
			}
		}
		got, data, err := collectIn(t, dir, "**")
		if err != nil {
			t.Fatal(err)
		}
		if got.Files != 1 || got.Bytes != 4 || got.Skipped != 1 || got.Incomplete {
			t.Errorf("Collected = %+v", got)
		}
		entries := readPacked(t, data)
		if len(entries) != 1 || entries[0].Header.Size != 4 || entries[0].Body != "abcd" {
			t.Errorf("entries = %+v", entries)
		}
	})
}

func TestUnreadableFileAndFolderAreSkippedAndTheRestGoesOn(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	write(t, dir, "a.txt", []byte("a"), 0o644)
	write(t, dir, "shut/inside.xml", []byte("hidden"), 0o644)
	write(t, dir, "shutfile.xml", []byte("hidden"), 0o644)
	write(t, dir, "z.txt", []byte("z"), 0o644)
	for name, back := range map[string]os.FileMode{"shut": 0o755, "shutfile.xml": 0o644} {
		if err := os.Chmod(filepath.Join(dir, name), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, name), back) })
	}
	got, data, err := collectIn(t, dir, "**")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 2 || got.Bytes != 2 || got.Skipped != 2 {
		t.Errorf("Collected = %+v", got)
	}
	var names []string
	for _, e := range readPacked(t, data) {
		names = append(names, e.Header.Name)
	}
	if !slices.Equal(names, []string{"a.txt", "z.txt"}) {
		t.Errorf("names = %v", names)
	}
}

func TestUnreachableFolderIsNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	write(t, dir, "target/x.xml", []byte("x"), 0o644)
	write(t, dir, "node_modules/deep/hidden.xml", []byte("hidden"), 0o644)
	if err := os.Chmod(filepath.Join(dir, "node_modules"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "node_modules"), 0o755) })
	got, data, err := collectIn(t, dir, "target/x.xml")
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 1 || got.Bytes != 1 || got.Skipped != 0 || got.Incomplete {
		t.Errorf("Collected = %+v", got)
	}
	entries := readPacked(t, data)
	if len(entries) != 1 || entries[0].Header.Name != "target/x.xml" {
		t.Errorf("entries = %+v", entries)
	}
}

type failedWriter struct{ err error }

func (w failedWriter) Write([]byte) (int, error) { return 0, w.err }

func TestWriterErrorEndsCollect(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.xml", []byte("a"), 0o644)
	boom := errors.New("the writer failed")
	if _, err := Collect(open1(t, dir), []string{"**"}, failedWriter{boom}); !errors.Is(err, boom) {
		t.Errorf("err = %v, want the writer's error", err)
	}
}
