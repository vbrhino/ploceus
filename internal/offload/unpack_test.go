package offload

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

type tarItem struct {
	name, link string
	typ        byte
	mode       int64
	body       []byte
}

func tgzOf(t *testing.T, raw []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func tarHeader(name string, typ byte, mode, size int64, link string) []byte {
	b := make([]byte, 512)
	copy(b[0:100], name)
	putOctal(b[100:108], mode)
	putOctal(b[108:116], 0)
	putOctal(b[116:124], 0)
	putOctal(b[124:136], size)
	putOctal(b[136:148], 0)
	for i := 148; i < 156; i++ {
		b[i] = ' '
	}
	b[156] = typ
	copy(b[157:257], link)
	copy(b[257:263], "ustar\x00")
	copy(b[263:265], "00")
	var sum int
	for _, c := range b {
		sum += int(c)
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

func putOctal(dst []byte, v int64) {
	s := strconv.FormatInt(v, 8)
	clear(dst)
	for i := range len(dst) - 1 - len(s) {
		dst[i] = '0'
	}
	copy(dst[len(dst)-1-len(s):], s)
	dst[len(dst)-1] = 0
}

func paxRecord(k, v string) string {
	body := " " + k + "=" + v + "\n"
	n := len(strconv.Itoa(len(body))) + len(body)
	for {
		s := strconv.Itoa(n)
		if len(s)+len(body) == n {
			return s + body
		}
		n = len(s) + len(body)
	}
}

func padBlock(b *bytes.Buffer, n int64) {
	if rem := n % 512; rem != 0 {
		b.Write(make([]byte, 512-rem))
	}
}

func rawTar(items ...tarItem) []byte {
	var b bytes.Buffer
	for _, it := range items {
		typ := it.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		mode := it.mode
		if mode == 0 {
			mode = 0o644
		}
		name := it.name
		if len(name) > 100 && (typ == tar.TypeReg || typ == tar.TypeDir) {
			rec := paxRecord("path", name)
			b.Write(tarHeader("PaxHeaders/file", tar.TypeXHeader, 0o644, int64(len(rec)), ""))
			b.WriteString(rec)
			padBlock(&b, int64(len(rec)))
			name = "file"
		}
		b.Write(tarHeader(name, typ, mode, int64(len(it.body)), it.link))
		b.Write(it.body)
		padBlock(&b, int64(len(it.body)))
	}
	b.Write(make([]byte, 1024))
	return b.Bytes()
}

func unpackIn(t *testing.T, raw []byte) (string, *os.Root) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "root")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, open1(t, dir)
}

func foldsCase(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Probe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Lstat(filepath.Join(dir, "probe"))
	return err == nil
}

func TestUnpackFilesAndCounts(t *testing.T) {
	raw := rawTar(
		tarItem{name: "a", body: []byte("hello")},
		tarItem{name: "d/b", body: []byte("wor")},
		tarItem{name: "empty", body: nil},
	)
	dir, root := unpackIn(t, raw)
	got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err != nil {
		t.Fatal(err)
	}
	if got != (Unpacked{Files: 3, Bytes: 8, Skipped: 0}) {
		t.Errorf("%+v", got)
	}
	for name, want := range map[string]string{"a": "hello", "d/b": "wor", "empty": ""} {
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(content) != want {
			t.Errorf("%s: %q, %v", name, content, err)
		}
	}
	if info, err := os.Lstat(filepath.Join(dir, "d")); err != nil || info.Mode() != os.ModeDir|0o755 {
		t.Errorf("folder d: %v, %v", info.Mode(), err)
	}
}

func TestUnpackWantsAnEmptyFolder(t *testing.T) {
	raw := rawTar(tarItem{name: "a", body: []byte("x")})
	dir := t.TempDir()
	write(t, dir, "mine", []byte("keep"), 0o644)
	root := open1(t, dir)
	if _, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root); err == nil || !strings.Contains(err.Error(), "isn't empty") || !strings.Contains(err.Error(), "unpack") {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(dir, "mine")); err != nil || string(content) != "keep" {
		t.Errorf("existing file changed: %q, %v", content, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
		t.Error("wrote into a folder that wasn't empty")
	}
}

func TestUnpackRefusesNamesOutside(t *testing.T) {
	for _, name := range []string{"../x", "/x", "a/../../x", "a//x", "", `a\b`, "a\nb", "a\x1bb", "a\xffb"} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			raw := rawTar(tarItem{name: name, body: []byte("x")})
			tmp := t.TempDir()
			dir := filepath.Join(tmp, "root")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			root := open1(t, dir)
			_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) {
				t.Fatalf("err %v, name %q", err, name)
			}
			if entries := tree(t, dir); len(entries) != 0 {
				t.Errorf("wrote inside: %v", entries)
			}
			if _, err := os.Lstat(filepath.Join(tmp, "x")); !os.IsNotExist(err) {
				t.Error("wrote outside")
			}
		})
	}
}

func TestUnpackNamesLimitsAndCutsTheReport(t *testing.T) {
	if goodName("a") == false || goodName(strings.Repeat("a/", 49)+"a") == false {
		t.Error("a good name was refused")
	}
	tooMany := strings.TrimSuffix(strings.Repeat("a/", 51), "/")
	long := strings.Repeat("x", 4097)
	for _, name := range []string{tooMany, long} {
		dir, root := unpackIn(t, nil)
		raw := rawTar(tarItem{name: name, body: []byte("x")})
		_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
		if err == nil {
			t.Fatalf("%d bytes accepted", len(name))
		}
		want := fmt.Sprintf("%q", name[:min(len(name), 200)])
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't show %q", err, want)
		}
		if len(name) > 200 && strings.Contains(err.Error(), name[:201]) {
			t.Errorf("error wasn't cut at 200 bytes")
		}
		if entries := tree(t, dir); len(entries) != 0 {
			t.Errorf("wrote: %v", entries)
		}
	}
}

func TestUnpackAcceptsALongNameWithItsPAXHeader(t *testing.T) {
	name := strings.Repeat("n", 150)
	raw := rawTar(tarItem{name: name, body: []byte("ok")})
	dir, root := unpackIn(t, raw)
	got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err != nil || got.Files != 1 || got.Bytes != 2 {
		t.Fatal(got, err)
	}
	if content, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(content) != "ok" {
		t.Errorf("%q, %v", content, err)
	}
	// A PAX header is part of its file, not a file of its own.
	set(t, &unpackFiles, 1)
	_, root = unpackIn(t, raw)
	if got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root); err != nil || got.Files != 1 {
		t.Fatal(got, err)
	}
}

func TestUnpackFollowsPAXSizeOverride(t *testing.T) {
	body := []byte(strings.Repeat("hello ", 100))
	rec := paxRecord("path", "paxed") + paxRecord("size", strconv.Itoa(len(body)))
	var raw bytes.Buffer
	raw.Write(tarHeader("PaxHeaders/p", tar.TypeXHeader, 0o644, int64(len(rec)), ""))
	raw.WriteString(rec)
	padBlock(&raw, int64(len(rec)))
	raw.Write(tarHeader("raw", tar.TypeReg, 0o644, 0, ""))
	raw.Write(body)
	padBlock(&raw, int64(len(body)))
	raw.Write(make([]byte, 1024))
	dir, root := unpackIn(t, raw.Bytes())
	got, err := Unpack(bytes.NewReader(tgzOf(t, raw.Bytes())), root)
	if err != nil || got != (Unpacked{Files: 1, Bytes: int64(len(body))}) {
		t.Fatal(got, err)
	}
	if content, err := os.ReadFile(filepath.Join(dir, "paxed")); err != nil || !bytes.Equal(content, body) {
		t.Errorf("%q, %v", content, err)
	}
}

func TestUnpackPassesOverFolders(t *testing.T) {
	raw := rawTar(
		tarItem{name: "empty/", typ: tar.TypeDir, mode: 0o755},
		tarItem{name: "a", body: []byte("x")},
	)
	dir, root := unpackIn(t, raw)
	got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err != nil || got.Files != 1 || got.Bytes != 1 {
		t.Fatal(got, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "empty")); !os.IsNotExist(err) {
		t.Error("a folder entry made a folder")
	}
}

func TestUnpackRefusesLinksDevicesAndPipes(t *testing.T) {
	for name, typ := range map[string]byte{
		"link":        tar.TypeSymlink,
		"hard link":   tar.TypeLink,
		"device":      tar.TypeChar,
		"block":       tar.TypeBlock,
		"pipe":        tar.TypeFifo,
		"global head": tar.TypeXGlobalHeader,
	} {
		t.Run(name, func(t *testing.T) {
			raw := rawTar(tarItem{name: "link", typ: typ, link: "../elsewhere"})
			dir, root := unpackIn(t, raw)
			if _, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root); err == nil {
				t.Fatal("accepted")
			}
			if entries := tree(t, dir); len(entries) != 0 {
				t.Errorf("wrote: %v", entries)
			}
		})
	}
	raw := rawTar(
		tarItem{name: "link", typ: tar.TypeSymlink, link: "../outside"},
		tarItem{name: "link/file", body: []byte("evil")},
	)
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "root")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), open1(t, dir))
	if err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatal(err)
	}
	if strings.Contains(err.Error(), "evil") {
		t.Errorf("error holds content: %v", err)
	}
	if entries := tree(t, dir); len(entries) != 0 {
		t.Errorf("wrote: %v", entries)
	}
	if _, err := os.Lstat(filepath.Join(tmp, "outside")); !os.IsNotExist(err) {
		t.Error("wrote through the link")
	}
}

func TestUnpackRefusesTheSameNameTwice(t *testing.T) {
	raw := rawTar(
		tarItem{name: "a", body: []byte("first")},
		tarItem{name: "a", body: []byte("second")},
	)
	dir, root := unpackIn(t, raw)
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err == nil || !strings.Contains(err.Error(), `"a"`) {
		t.Fatal(err)
	}
	for _, content := range []string{"first", "second"} {
		if strings.Contains(err.Error(), content) {
			t.Errorf("error holds content: %v", err)
		}
	}
	content, err := os.ReadFile(filepath.Join(dir, "a"))
	if err != nil || string(content) != "first" {
		t.Errorf("%q, %v", content, err)
	}
}

func TestUnpackSkipsAFileOfOtherCase(t *testing.T) {
	raw := rawTar(
		tarItem{name: "Case", body: []byte("first")},
		tarItem{name: "case", body: []byte("second")},
	)
	dir, root := unpackIn(t, raw)
	got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if foldsCase(t) {
		if err != nil || got != (Unpacked{Files: 1, Bytes: 5, Skipped: 1}) {
			t.Fatal(got, err)
		}
		entries := tree(t, dir)
		if len(entries) != 1 {
			t.Errorf("made another file: %v", entries)
		}
	} else {
		if err != nil || got != (Unpacked{Files: 2, Bytes: 11}) {
			t.Fatal(got, err)
		}
		for name, want := range map[string]string{"Case": "first", "case": "second"} {
			if content, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(content) != want {
				t.Errorf("%s: %q, %v", name, content, err)
			}
		}
	}
	if content, err := os.ReadFile(filepath.Join(dir, "Case")); err != nil || string(content) != "first" {
		t.Errorf("%q, %v", content, err)
	}
}

func TestUnpackRefusesAHeaderThatLies(t *testing.T) {
	var raw bytes.Buffer
	raw.Write(tarHeader("lies", tar.TypeReg, 0o644, 1<<30, ""))
	raw.WriteString("tiny")
	dir, root := unpackIn(t, nil)
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw.Bytes())), root)
	if err == nil {
		t.Fatal("accepted a header larger than its content")
	}
	if strings.Contains(err.Error(), "tiny") {
		t.Errorf("error holds content: %v", err)
	}
	if content, rerr := os.ReadFile(filepath.Join(dir, "lies")); rerr != nil || string(content) != "tiny" {
		t.Errorf("what was written: %q, %v", content, rerr)
	}
}

func TestUnpackRefusesAHugePAXHeader(t *testing.T) {
	size := int64(2 << 20)
	var raw bytes.Buffer
	raw.Write(tarHeader("PaxHeaders/big", tar.TypeXHeader, 0o644, size, ""))
	raw.Write(make([]byte, size))
	raw.Write(make([]byte, 1024))
	dir, root := unpackIn(t, nil)
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw.Bytes())), root)
	if err == nil || !strings.Contains(err.Error(), "header") {
		t.Fatal(err)
	}
	if entries := tree(t, dir); len(entries) != 0 {
		t.Errorf("wrote: %v", entries)
	}
}

func TestUnpackReadsOnlyOneGzipStream(t *testing.T) {
	first := tgzOf(t, rawTar(tarItem{name: "one", body: []byte("1")}))
	second := tgzOf(t, rawTar(tarItem{name: "two", body: []byte("2")}))
	archive := append(append([]byte{}, first...), second[:len(second)-1]...)
	dir, root := unpackIn(t, nil)
	got, err := Unpack(bytes.NewReader(archive), root)
	if err != nil || got != (Unpacked{Files: 1, Bytes: 1}) {
		t.Fatal(got, err)
	}
	if entries := tree(t, dir); len(entries) != 1 {
		t.Errorf("entries: %v", entries)
	}
	if _, err := os.Lstat(filepath.Join(dir, "two")); !os.IsNotExist(err) {
		t.Error("the second gzip stream was unpacked")
	}
}

func TestUnpackEndsAtTheByteLimit(t *testing.T) {
	body := make([]byte, 1<<20)
	raw := rawTar(tarItem{name: "bomb", body: body})
	dir, root := unpackIn(t, raw)
	set(t, &unpackBytes, int64(1000))
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatal(err)
	}
	if info, rerr := os.Stat(filepath.Join(dir, "bomb")); rerr != nil || info.Size() != 1000 {
		t.Errorf("size %d, %v", info.Size(), rerr)
	}
	// Exactly at the limit passes.
	raw = rawTar(tarItem{name: "exact", body: bytes.Repeat([]byte("x"), 1000)})
	_, root = unpackIn(t, raw)
	if got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root); err != nil || got.Bytes != 1000 {
		t.Fatal(got, err)
	}
	set(t, &unpackBytes, int64(999))
	_, root = unpackIn(t, raw)
	if _, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root); err == nil {
		t.Fatal("one byte over the limit passed")
	}
}

func TestUnpackEndsAtTheFileLimit(t *testing.T) {
	raw := rawTar(
		tarItem{name: "a", body: []byte("1")},
		tarItem{name: "b", body: []byte("2")},
		tarItem{name: "c", body: []byte("3")},
	)
	dir, root := unpackIn(t, raw)
	set(t, &unpackFiles, 2)
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatal(err)
	}
	for name := range map[string]bool{"a": true, "b": true} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "c")); !os.IsNotExist(err) {
		t.Error("the file over the limit was made")
	}
}

func TestUnpackEndsEndlessFolderEntries(t *testing.T) {
	var items []tarItem
	for i := range 100 {
		items = append(items, tarItem{name: fmt.Sprintf("d%d/", i), typ: tar.TypeDir, mode: 0o755})
	}
	raw := rawTar(items...)
	dir, root := unpackIn(t, raw)
	set(t, &unpackFiles, 10)
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatal(err)
	}
	if entries := tree(t, dir); len(entries) != 0 {
		t.Errorf("wrote: %v", entries)
	}
}

func TestUnpackRefusesACutArchive(t *testing.T) {
	raw := rawTar(tarItem{name: "a", body: []byte("hello")})
	gz := tgzOf(t, raw)
	for name, archive := range map[string][]byte{
		"gzip in the middle": gz[:len(gz)/2],
		"gzip trailer":       gz[:len(gz)-1],
		"tar in the middle":  tgzOf(t, raw[:len(raw)/2]),
		"one zero block":     tgzOf(t, raw[:len(raw)-512]),
		"last byte of tar":   tgzOf(t, raw[:len(raw)-1]),
	} {
		t.Run(name, func(t *testing.T) {
			_, root := unpackIn(t, nil)
			if _, err := Unpack(bytes.NewReader(archive), root); err == nil {
				t.Fatal("a cut archive passed")
			}
		})
	}
}

func TestUnpackIgnoresTheHeaderMode(t *testing.T) {
	raw := rawTar(tarItem{name: "f", mode: 0o4777, body: []byte("x")})
	dir, root := unpackIn(t, raw)
	if _, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(dir, "f"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0o644 {
		t.Errorf("mode %v, want 0644", info.Mode())
	}
}

func TestUnpackUmaskDecidesNothing(t *testing.T) {
	raw := rawTar(
		tarItem{name: "d/f", body: []byte("x")},
		tarItem{name: "g", body: []byte("y")},
	)
	dir, root := unpackIn(t, raw)
	old := syscall.Umask(0o077)
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	syscall.Umask(old)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{
		"d":   os.ModeDir | 0o755,
		"d/f": 0o644,
		"g":   0o644,
	} {
		if info, err := os.Lstat(filepath.Join(dir, name)); err != nil || info.Mode() != want {
			t.Errorf("%s is %v, want %v (%v)", name, info.Mode(), want, err)
		}
	}
}

func TestUnpackEndsAtTheByteLimitAcrossFiles(t *testing.T) {
	raw := rawTar(
		tarItem{name: "a", body: bytes.Repeat([]byte("a"), 600)},
		tarItem{name: "b", body: bytes.Repeat([]byte("b"), 600)},
	)
	dir, root := unpackIn(t, raw)
	set(t, &unpackBytes, int64(1000))
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatal(err)
	}
	var total int64
	for _, name := range []string{"a", "b"} {
		if info, rerr := os.Lstat(filepath.Join(dir, name)); rerr == nil {
			total += info.Size()
		}
	}
	if total > 1000 {
		t.Errorf("wrote %d bytes, over the limit", total)
	}
}

func TestUnpackEndsASkippedFileOverTheLimit(t *testing.T) {
	raw := rawTar(
		tarItem{name: "A", body: []byte("1")},
		tarItem{name: "a", body: bytes.Repeat([]byte("z"), 1<<20)},
	)
	dir, root := unpackIn(t, raw)
	set(t, &unpackBytes, int64(1000))
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatal(err)
	}
	if entries := tree(t, dir); len(entries) == 0 {
		t.Error("the first file was not unpacked")
	}
}

func TestUnpackFoldersDifferingOnlyByCase(t *testing.T) {
	raw := rawTar(
		tarItem{name: "Dir/x", body: []byte("x")},
		tarItem{name: "dir/y", body: []byte("y")},
	)
	dir, root := unpackIn(t, raw)
	got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err != nil || got != (Unpacked{Files: 2, Bytes: 2}) {
		t.Fatal(got, err)
	}
	for name, want := range map[string]string{"Dir/x": "x", "dir/y": "y"} {
		if content, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(content) != want {
			t.Errorf("%s: %q, %v", name, content, err)
		}
	}
}

func TestUnpackSkipsAFileThatExistsUnderAnotherForm(t *testing.T) {
	probe := t.TempDir()
	if err := os.WriteFile(filepath.Join(probe, "caf\u00e9"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(probe, "cafe\u0301")); err != nil {
		t.Skip("the file system keeps both forms")
	}
	raw := rawTar(
		tarItem{name: "caf\u00e9", body: []byte("first")},
		tarItem{name: "cafe\u0301", body: []byte("second")},
	)
	dir, root := unpackIn(t, raw)
	got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err != nil || got != (Unpacked{Files: 1, Bytes: 5, Skipped: 1}) {
		t.Fatal(got, err)
	}
	if content, err := os.ReadFile(filepath.Join(dir, "caf\u00e9")); err != nil || string(content) != "first" {
		t.Errorf("%q, %v", content, err)
	}
	if entries := tree(t, dir); len(entries) != 1 {
		t.Errorf("made %d entries: %v", len(entries), entries)
	}
}

func TestUnpackAcceptsUnpackFilesInsideAFolder(t *testing.T) {
	for _, n := range []int{20, 10_000} {
		t.Run(fmt.Sprintf("%d", n), func(t *testing.T) {
			items := make([]tarItem, n)
			for i := range n {
				items[i] = tarItem{name: fmt.Sprintf("reports/f%d", i), body: []byte("x")}
			}
			raw := rawTar(items...)
			dir, root := unpackIn(t, raw)
			set(t, &unpackFiles, n)
			got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
			if err != nil || got.Files != n || got.Bytes != int64(n) {
				t.Fatal(got, err)
			}
			if content, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("reports/f%d", n-1))); err != nil || string(content) != "x" {
				t.Errorf("%q, %v", content, err)
			}
		})
	}
}

func TestUnpackEndsAtTheFolderLimit(t *testing.T) {
	raw := rawTar(tarItem{name: "d0/d1/d2/d3/d4/f", body: []byte("x")})
	_, root := unpackIn(t, raw)
	set(t, &unpackFolders, 5)
	if got, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root); err != nil || got.Files != 1 {
		t.Fatal(got, err)
	}

	raw = rawTar(
		tarItem{name: "d0/d1/d2/d3/d4/f", body: []byte("x")},
		tarItem{name: "g/f", body: []byte("y")},
	)
	dir, root := unpackIn(t, raw)
	set(t, &unpackFolders, 5)
	_, err := Unpack(bytes.NewReader(tgzOf(t, raw)), root)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "g/f")); !os.IsNotExist(err) {
		t.Error("the file over the folder limit was made")
	}
}

func TestUnpackEndsAtHugeHeaders(t *testing.T) {
	t.Run("folder size then PAX headers", func(t *testing.T) {
		var raw bytes.Buffer
		raw.Write(tarHeader("d/", tar.TypeDir, 0o755, 8_000_000_000, ""))
		for i := range 500 {
			rec := paxRecord("path", fmt.Sprintf("f%d", i))
			raw.Write(tarHeader("PaxHeaders/x", tar.TypeXHeader, 0o644, int64(len(rec)), ""))
			raw.WriteString(rec)
			padBlock(&raw, int64(len(rec)))
		}
		raw.Write(tarHeader("f", tar.TypeReg, 0o644, 0, ""))
		raw.Write(make([]byte, 1024))
		dir, root := unpackIn(t, nil)
		set(t, &unpackBytes, int64(1024))
		set(t, &unpackFiles, 10)
		if _, err := Unpack(bytes.NewReader(tgzOf(t, raw.Bytes())), root); err == nil || !strings.Contains(err.Error(), "more than") {
			t.Fatal(err)
		}
		if entries := tree(t, dir); len(entries) != 0 {
			t.Errorf("wrote: %v", entries)
		}
	})

	t.Run("PAX size override then empty size", func(t *testing.T) {
		var raw bytes.Buffer
		rec := paxRecord("size", "8000000000") + paxRecord("size", "")
		for range 500 {
			raw.Write(tarHeader("PaxHeaders/s", tar.TypeXHeader, 0o644, int64(len(rec)), ""))
			raw.WriteString(rec)
			padBlock(&raw, int64(len(rec)))
		}
		raw.Write(tarHeader("f", tar.TypeReg, 0o644, 0, ""))
		raw.Write(make([]byte, 1024))
		dir, root := unpackIn(t, nil)
		set(t, &unpackBytes, int64(1024))
		set(t, &unpackFiles, 10)
		if _, err := Unpack(bytes.NewReader(tgzOf(t, raw.Bytes())), root); err == nil || !strings.Contains(err.Error(), "more than") {
			t.Fatal(err)
		}
		if entries := tree(t, dir); len(entries) != 0 {
			t.Errorf("wrote: %v", entries)
		}
	})

	t.Run("GNU long-name headers", func(t *testing.T) {
		var raw bytes.Buffer
		body := append([]byte(strings.Repeat("n", 150)), 0)
		for range 100 {
			raw.Write(tarHeader("GNULongName", tar.TypeGNULongName, 0o644, int64(len(body)), ""))
			raw.Write(body)
			padBlock(&raw, int64(len(body)))
		}
		raw.Write(tarHeader("f", tar.TypeReg, 0o644, 0, ""))
		raw.Write(make([]byte, 1024))
		dir, root := unpackIn(t, nil)
		set(t, &unpackFiles, 10)
		if _, err := Unpack(bytes.NewReader(tgzOf(t, raw.Bytes())), root); err == nil || !strings.Contains(err.Error(), "more than") {
			t.Fatal(err)
		}
		if entries := tree(t, dir); len(entries) != 0 {
			t.Errorf("wrote: %v", entries)
		}
	})

	t.Run("large PAX comment", func(t *testing.T) {
		var raw bytes.Buffer
		rec := paxRecord("path", "big") + paxRecord("comment", strings.Repeat("c", 200<<10))
		raw.Write(tarHeader("PaxHeaders/c", tar.TypeXHeader, 0o644, int64(len(rec)), ""))
		raw.WriteString(rec)
		padBlock(&raw, int64(len(rec)))
		raw.Write(tarHeader("raw", tar.TypeReg, 0o644, 0, ""))
		raw.Write(make([]byte, 1024))
		dir, root := unpackIn(t, nil)
		if _, err := Unpack(bytes.NewReader(tgzOf(t, raw.Bytes())), root); err == nil || !strings.Contains(err.Error(), "more than") {
			t.Fatal(err)
		}
		if entries := tree(t, dir); len(entries) != 0 {
			t.Errorf("wrote: %v", entries)
		}
	})
}

func TestUnpackDoesNotFollowATailAfterTheTar(t *testing.T) {
	raw := append(rawTar(tarItem{name: "a", body: []byte("x")}), random(2<<20, 9)...)
	archive := tgzOf(t, raw)
	br := bytes.NewReader(archive)
	dir, root := unpackIn(t, nil)
	got, err := Unpack(br, root)
	if err != nil || got != (Unpacked{Files: 1, Bytes: 1}) {
		t.Fatal(got, err)
	}
	if br.Len() == 0 {
		t.Error("the whole tail was read")
	}
	if content, err := os.ReadFile(filepath.Join(dir, "a")); err != nil || string(content) != "x" {
		t.Errorf("%q, %v", content, err)
	}
}
