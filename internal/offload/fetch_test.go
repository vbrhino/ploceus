package offload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

func reportArchive(t *testing.T, items ...tarItem) ([]byte, Reports) {
	t.Helper()
	archive := tgzOf(t, rawTar(items...))
	sum := sha256.Sum256(archive)
	return archive, Reports{Size: int64(len(archive)), Sum: hex.EncodeToString(sum[:]), Files: len(items)}
}

func putReports(t *testing.T, f Folders, archive []byte, rep Reports) {
	t.Helper()
	write(t, f.Out, reportsName, archive, 0o644)
	putLog(t, f, "done\n")
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len("done\n")), Reports: &rep})
}

func followInto(t *testing.T, ctx context.Context, run Started, w *bytes.Buffer, lines *heard, folder string) (*End, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return Follow(ctx, env(), run, w, lines.say, folder, FollowOptions{})
}

func entriesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func onlyFailure(t *testing.T, lines heard) {
	t.Helper()
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "the reports couldn't be fetched: ") {
		t.Fatalf("said %q", lines)
	}
}

// Catches: done told before the reports are asked for.
func TestFetchComesBeforeDone(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putReports(t, f, archive, rep)
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || end.Exit != 0 || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	asked := p.said()
	reported := slices.IndexFunc(asked, func(verb string) bool { return strings.HasPrefix(verb, "reports ") })
	done := slices.Index(asked, "done")
	if reported < 0 || done < 0 || reported > done {
		t.Fatalf("asked %v", asked)
	}
	if got := string(mustRead(t, filepath.Join(folder, "r.xml"))); got != "report" {
		t.Errorf("file: %q", got)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Catches: a cut line of the archive losing bytes, asking from 0 again, or not asking again at all.
func TestFetchResumesAfterACutLine(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t,
		tarItem{name: "a.xml", body: []byte(strings.Repeat("a", 200))},
		tarItem{name: "b.xml", body: []byte("b")},
	)
	putReports(t, f, archive, rep)
	const cut = 25
	c.Cut(3, cut, false)
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || end.Exit != 0 || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	var asked []string
	for _, verb := range p.said() {
		if strings.HasPrefix(verb, "reports ") {
			asked = append(asked, verb)
		}
	}
	if len(asked) < 2 || asked[0] != "reports 0" || asked[1] != fmt.Sprintf("reports %d", cut) {
		t.Fatalf("asked %v", asked)
	}
	for name, want := range map[string]string{"a.xml": strings.Repeat("a", 200), "b.xml": "b"} {
		if got := string(mustRead(t, filepath.Join(folder, name))); got != want {
			t.Errorf("%s = %q", name, got)
		}
	}
}

// Catches: a call that ends with 0 before the whole archive, also without a byte, taken for the last one.
func TestFetchResumesAfterAQuietCut(t *testing.T) {
	const part = 25
	for name, c := range map[string]struct {
		cut   int64 // of the first call, none when below 0
		empty int   // the call that ends with 0 and without a byte, none when 0
		asked []string
	}{
		"before the first byte":        {cut: 0, asked: []string{"reports 0", "reports 0"}},
		"after some bytes":             {cut: part, asked: []string{"reports 0", "reports 25"}},
		"an empty answer after a part": {cut: part, empty: 2, asked: []string{"reports 0", "reports 25", "reports 25"}},
	} {
		t.Run(name, func(t *testing.T) {
			cl, p, f, run := followSetup(t)
			archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte(strings.Repeat("r", 200))})
			putReports(t, f, archive, rep)
			cl.Cut(3, c.cut, true)
			var calls int
			p.reportFn = func(e kubetest.Exec, from int64) int {
				if calls++; calls == c.empty {
					return 0
				}
				return p.doReport(e, from)
			}
			folder := filepath.Join(t.TempDir(), "out")
			var out bytes.Buffer
			var lines heard
			cl.OnExec(p.answer)
			end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
			if err != nil || end == nil || state != "" {
				t.Fatalf("end %+v state %q err %v", end, state, err)
			}
			asked := p.said()
			if len(asked) == 0 || asked[len(asked)-1] != "done" {
				t.Errorf("done isn't last: %v", asked)
			}
			asked = slices.DeleteFunc(asked, func(verb string) bool { return !strings.HasPrefix(verb, "reports ") })
			if !slices.Equal(asked, c.asked) {
				t.Errorf("asked %v, want %v", asked, c.asked)
			}
			data, err := os.ReadFile(filepath.Join(folder, "r.xml"))
			if err != nil || string(data) != strings.Repeat("r", 200) {
				t.Errorf("file %q, %v; said %q", data, err, lines)
			}
		})
	}
}

// Catches: a folder looked at under one path and removed under another, when "link/.." stands in it.
func TestFetchTakesOnePathThroughALink(t *testing.T) {
	for name, taken := range map[string]bool{"a folder beside the link": true, "none": false} {
		t.Run(name, func(t *testing.T) {
			c, p, f, run := followSetup(t)
			var items []tarItem
			if !taken {
				items = []tarItem{{name: "r.xml", body: []byte("report")}}
			}
			archive, rep := reportArchive(t, items...)
			putReports(t, f, archive, rep)
			base := t.TempDir()
			deep := filepath.Join(base, "elsewhere", "deep")
			if err := os.MkdirAll(deep, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(deep, filepath.Join(base, "link")); err != nil {
				t.Fatal(err)
			}
			if taken {
				write(t, filepath.Join(base, "out"), "precious", []byte("keep"), 0o644)
			}
			var out bytes.Buffer
			var lines heard
			c.OnExec(p.answer)
			// Not filepath.Join, which would clean the path before Follow sees it.
			end, state, err := followInto(t, context.Background(), run, &out, &lines, base+"/link/../out")
			if err != nil || end == nil || state != "" {
				t.Fatalf("end %+v state %q err %v", end, state, err)
			}
			if got := entriesIn(t, filepath.Join(base, "elsewhere")); !slices.Equal(got, []string{"deep"}) {
				t.Errorf("elsewhere holds %v", got)
			}
			folder := filepath.Join(base, "out")
			want := fmt.Sprintf("reports: 1 files in %s", folder)
			file, content := "r.xml", "report"
			if taken {
				onlyFailure(t, lines)
				want = fmt.Sprintf("the reports couldn't be fetched: the folder %s is there already: no reports are written over it", folder)
				file, content = "precious", "keep"
			}
			if !slices.Equal(lines, heard{want}) {
				t.Errorf("said %q, want %q", lines, want)
			}
			if data, err := os.ReadFile(filepath.Join(folder, file)); err != nil || string(data) != content {
				t.Errorf("%s: %q, %v", file, data, err)
			}
		})
	}
}

// Catches: a wrong sum unpacked anyway, and the failure changing the end or its code.
func TestFetchWrongSumLeavesNoFolder(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	rep.Sum = strings.Repeat("0", len(rep.Sum))
	putReports(t, f, archive, rep)
	parent := t.TempDir()
	folder := filepath.Join(parent, "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || state != "" || end == nil || end.Exit != 0 {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	onlyFailure(t, lines)
	if !strings.Contains(lines[0], "sum") {
		t.Errorf("said %q", lines)
	}
	if _, err := os.Lstat(folder); !os.IsNotExist(err) {
		t.Errorf("folder stays: %v", err)
	}
	if got := entriesIn(t, parent); len(got) != 0 {
		t.Errorf("parent holds %v", got)
	}
	if p.count("done") != 1 {
		t.Errorf("done asked %d times", p.count("done"))
	}
	if code, _ := Outcome(end, state, Settings{}); code != 0 {
		t.Errorf("exit code %d", code)
	}
}

// Catches: an end whose size lies in either direction, or is below zero or over the limit, being believed.
func TestFetchRefusesASizeThatLies(t *testing.T) {
	t.Run("larger than what comes", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		set(t, &fetchGiveUp, 300*time.Millisecond)
		archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
		rep.Size += 10
		putReports(t, f, archive, rep)
		parent := t.TempDir()
		folder := filepath.Join(parent, "out")
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
		if err != nil || end == nil || state != "" {
			t.Fatalf("end %+v state %q err %v", end, state, err)
		}
		want := fmt.Sprintf(" of %d bytes: ", rep.Size) // how many came depends on the machine
		if len(lines) == 0 || !strings.HasPrefix(lines[len(lines)-1], "the reports couldn't be fetched: ") ||
			!strings.Contains(lines[len(lines)-1], want) {
			t.Fatalf("said %q, want %q", lines, want)
		}
		if _, err := os.Lstat(folder); !os.IsNotExist(err) {
			t.Errorf("folder stays: %v", err)
		}
		if got := entriesIn(t, parent); len(got) != 0 {
			t.Errorf("parent holds %v", got)
		}
	})
	t.Run("smaller than what comes", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
		rep.Size -= 10
		putReports(t, f, archive, rep)
		p.reportFn = func(e kubetest.Exec, from int64) int {
			_, _ = e.Out.Write(archive)
			select {
			case <-e.Gone:
			case <-time.After(5 * time.Second):
				t.Error("reports kubectl stays after too many bytes")
			}
			return 1
		}
		parent := t.TempDir()
		folder := filepath.Join(parent, "out")
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
		if err != nil || end == nil || state != "" {
			t.Fatalf("end %+v state %q err %v", end, state, err)
		}
		onlyFailure(t, lines)
		if _, err := os.Lstat(folder); !os.IsNotExist(err) {
			t.Errorf("folder stays: %v", err)
		}
		if got := entriesIn(t, parent); len(got) != 0 {
			t.Errorf("parent holds %v", got)
		}
	})
	t.Run("below zero", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
		rep.Size = -1
		putReports(t, f, archive, rep)
		parent := t.TempDir()
		folder := filepath.Join(parent, "out")
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
		if err != nil || end == nil || state != "" {
			t.Fatalf("end %+v state %q err %v", end, state, err)
		}
		onlyFailure(t, lines)
		if p.count("reports") != 0 {
			t.Errorf("asked %v", p.said())
		}
		if _, err := os.Lstat(folder); !os.IsNotExist(err) {
			t.Errorf("folder stays: %v", err)
		}
		if got := entriesIn(t, parent); len(got) != 0 {
			t.Errorf("parent holds %v", got)
		}
	})
	t.Run("over the limit", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		set(t, &fetchLimit, int64(10))
		archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
		rep.Size = 11
		putReports(t, f, archive, rep)
		parent := t.TempDir()
		folder := filepath.Join(parent, "out")
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
		if err != nil || end == nil || state != "" {
			t.Fatalf("end %+v state %q err %v", end, state, err)
		}
		onlyFailure(t, lines)
		if p.count("reports") != 0 {
			t.Errorf("asked %v", p.said())
		}
		if _, err := os.Lstat(folder); !os.IsNotExist(err) {
			t.Errorf("folder stays: %v", err)
		}
		if got := entriesIn(t, parent); len(got) != 0 {
			t.Errorf("parent holds %v", got)
		}
	})
}

// Catches: a hostile archive leaving a file outside, its folder, or disturbing what stood beside it.
func TestFetchHostileArchiveLeavesNothingOutside(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t, tarItem{name: "../x", body: []byte("evil")})
	putReports(t, f, archive, rep)
	parent := t.TempDir()
	write(t, parent, "beside", []byte("keep"), 0o644)
	folder := filepath.Join(parent, "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	onlyFailure(t, lines)
	if _, err := os.Lstat(folder); !os.IsNotExist(err) {
		t.Errorf("folder stays: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(parent, "x")); !os.IsNotExist(err) {
		t.Errorf("wrote outside: %v", err)
	}
	if got := string(mustRead(t, filepath.Join(parent, "beside"))); got != "keep" {
		t.Errorf("beside changed: %q", got)
	}
	if got := entriesIn(t, parent); !slices.Equal(got, []string{"beside"}) {
		t.Errorf("parent holds %v", got)
	}
}

// Catches: reports written over a folder that is there, with a file in it or empty.
func TestFetchWillNotWriteOverAnExistingFolder(t *testing.T) {
	for name, fill := range map[string]bool{"with a file": true, "empty": false} {
		t.Run(name, func(t *testing.T) {
			c, p, f, run := followSetup(t)
			archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
			putReports(t, f, archive, rep)
			parent := t.TempDir()
			folder := filepath.Join(parent, "out")
			if fill {
				write(t, folder, "keep", []byte("keep"), 0o644)
			} else if err := os.Mkdir(folder, 0o755); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			var lines heard
			c.OnExec(p.answer)
			end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
			if err != nil || end == nil || state != "" {
				t.Fatalf("end %+v state %q err %v", end, state, err)
			}
			onlyFailure(t, lines)
			want := fmt.Sprintf("the folder %s is there already: no reports are written over it", folder)
			if !strings.Contains(lines[0], want) {
				t.Errorf("said %q, want %q", lines[0], want)
			}
			if p.count("reports") != 0 {
				t.Errorf("asked %v", p.said())
			}
			if fill {
				if got := string(mustRead(t, filepath.Join(folder, "keep"))); got != "keep" {
					t.Errorf("file changed: %q", got)
				}
			} else if got := entriesIn(t, folder); len(got) != 0 {
				t.Errorf("folder holds %v", got)
			}
			if got := entriesIn(t, parent); !slices.Equal(got, []string{"out"}) {
				t.Errorf("parent holds %v", got)
			}
		})
	}
}

// Catches: fetching changing the exit code of a run whose command ended with 7.
func TestFetchKeepsTheExitCode(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	write(t, f.Out, reportsName, archive, 0o644)
	putLog(t, f, "done\n")
	putEnd(t, f, End{Why: Ended, Exit: 7, Log: int64(len("done\n")), Reports: &rep})
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || end.Exit != 7 || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if code, _ := Outcome(end, state, Settings{}); code != 7 {
		t.Errorf("exit code %d", code)
	}
	if got := string(mustRead(t, filepath.Join(folder, "r.xml"))); got != "report" {
		t.Errorf("file: %q", got)
	}
}

// Catches: the temporary archive left beside the folder after success, failure, or a context that ends.
func TestFetchLeavesNoArchiveBehind(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
		putReports(t, f, archive, rep)
		parent := t.TempDir()
		folder := filepath.Join(parent, "out")
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
		if err != nil || end == nil || state != "" {
			t.Fatalf("end %+v state %q err %v", end, state, err)
		}
		if got := entriesIn(t, parent); !slices.Equal(got, []string{"out"}) {
			t.Errorf("parent holds %v", got)
		}
	})
	t.Run("failure", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
		rep.Sum = strings.Repeat("0", len(rep.Sum))
		putReports(t, f, archive, rep)
		parent := t.TempDir()
		folder := filepath.Join(parent, "out")
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
		if err != nil || end == nil || state != "" {
			t.Fatalf("end %+v state %q err %v", end, state, err)
		}
		onlyFailure(t, lines)
		if got := entriesIn(t, parent); len(got) != 0 {
			t.Errorf("parent holds %v", got)
		}
	})
	t.Run("context ends", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
		putReports(t, f, archive, rep)
		parent := t.TempDir()
		folder := filepath.Join(parent, "out")
		started := make(chan struct{})
		p.reportFn = func(e kubetest.Exec, from int64) int {
			if _, err := e.Out.Write(archive[:5]); err != nil {
				t.Error(err)
			}
			close(started)
			select {
			case <-e.Gone:
			case <-time.After(5 * time.Second):
				t.Error("reports kubectl stays")
			}
			return 1
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		type result struct {
			end   *End
			state string
			err   error
		}
		done := make(chan result, 1)
		go func() {
			end, state, err := Follow(ctx, env(), run, &out, lines.say, folder, FollowOptions{})
			done <- result{end, state, err}
		}()
		select {
		case <-started:
		case r := <-done:
			t.Fatalf("follow ended before the archive came: %+v", r)
		case <-time.After(5 * time.Second):
			t.Fatal("reports were not asked for")
		}
		names := entriesIn(t, parent)
		if len(names) != 1 {
			t.Fatalf("parent holds %v, want the temporary archive", names)
		}
		info, err := os.Lstat(filepath.Join(parent, names[0]))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("temporary archive mode %v, %v", info.Mode(), err)
		}
		cancel()
		select {
		case r := <-done:
			if r.err != nil || r.end == nil || r.state != "" {
				t.Fatalf("end %+v state %q err %v", r.end, r.state, r.err)
			}
			if !slices.Equal(lines, heard{"no reports came: the fetching was ended"}) {
				t.Errorf("said %q", lines)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("follow waits for the reports after its context ended")
		}
		if got := entriesIn(t, parent); len(got) != 0 {
			t.Errorf("parent holds %v", got)
		}
	})
}

// Catches: a broken line waited on although the pod is gone.
func TestFetchEndsAtOnceWhenThePodIsGone(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putReports(t, f, archive, rep)
	p.reportFn = func(e kubetest.Exec, from int64) int {
		if _, err := env().Run(nil, "delete", "--raw", "/api/v1/namespaces/"+envNS+"/pods/"+run.Pod); err != nil {
			t.Error(err)
		}
		_, _ = fmt.Fprintln(e.Err, "error: connection reset")
		return 1
	}
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	onlyFailure(t, lines)
	if !strings.Contains(lines[0], "its pod is gone") {
		t.Errorf("said %q", lines)
	}
	if p.count("reports") != 1 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: making the folder with another mode, or those above it with another.
func TestFetchMakesTheFolderAndThoseAbove(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putReports(t, f, archive, rep)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	base := t.TempDir()
	above := filepath.Join(base, "a", "b")
	folder := filepath.Join(above, "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	for path, want := range map[string]os.FileMode{
		filepath.Join(base, "a"):      os.ModeDir | 0o700,
		filepath.Join(base, "a", "b"): os.ModeDir | 0o700,
		folder:                        os.ModeDir | 0o755,
	} {
		info, err := os.Lstat(path)
		if err != nil || info.Mode() != want {
			t.Errorf("%s: %v, want %v (%v)", path, info.Mode(), want, err)
		}
	}
}

// Catches: reports saying the wrong count, leaving out what was skipped or the incomplete mark.
func TestFetchSaysWhatCame(t *testing.T) {
	t.Run("files, left out and incomplete", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		archive, rep := reportArchive(t,
			tarItem{name: "a.xml", body: []byte("a")},
			tarItem{name: "b.xml", body: []byte("b")},
		)
		rep.Skipped, rep.Incomplete = 3, true
		putReports(t, f, archive, rep)
		folder := filepath.Join(t.TempDir(), "out")
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
		if err != nil || end == nil || state != "" {
			t.Fatalf("end %+v state %q err %v", end, state, err)
		}
		want := fmt.Sprintf("reports: 2 files in %s, 3 left out, incomplete: over the limit of 100 MiB or 10,000 files", folder)
		if !slices.Equal(lines, heard{want}) {
			t.Errorf("said %q, want %q", lines, want)
		}
	})
	t.Run("no file matched", func(t *testing.T) {
		c, p, f, run := followSetup(t)
		archive, rep := reportArchive(t)
		putReports(t, f, archive, rep)
		folder := filepath.Join(t.TempDir(), "out")
		var out bytes.Buffer
		var lines heard
		c.OnExec(p.answer)
		end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
		if err != nil || end == nil || state != "" {
			t.Fatalf("end %+v state %q err %v", end, state, err)
		}
		if !slices.Equal(lines, heard{"reports: no file matched"}) {
			t.Errorf("said %q", lines)
		}
		if _, err := os.Lstat(folder); !os.IsNotExist(err) {
			t.Errorf("folder stays: %v", err)
		}
	})
}

// Catches: no reason said when a run with patterns brought no reports, or the wrong reason.
func TestFetchSaysWhyNoReportsCame(t *testing.T) {
	for name, c := range map[string]struct {
		why  string
		line string
	}{
		"stopped": {Stopped, "no reports: the run was stopped"},
		"ended":   {Ended, "no reports came back"},
	} {
		t.Run(name, func(t *testing.T) {
			cl, p, f, run := followSetup(t)
			putLog(t, f, "done\n")
			putEnd(t, f, End{Why: c.why, Exit: 0, Log: int64(len("done\n"))})
			folder := filepath.Join(t.TempDir(), "out")
			var out bytes.Buffer
			var lines heard
			cl.OnExec(p.answer)
			end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
			if err != nil || end == nil || state != "" {
				t.Fatalf("end %+v state %q err %v", end, state, err)
			}
			if !slices.Equal(lines, heard{c.line}) {
				t.Errorf("said %q, want %q", lines, c.line)
			}
			if _, err := os.Lstat(folder); !os.IsNotExist(err) {
				t.Errorf("folder stays: %v", err)
			}
		})
	}
}

// Catches: an old pod's text taken for archive bytes, or believed after retries.
func TestFetchRefusesAnAnswerThatIsNotTheArchive(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putReports(t, f, archive, rep)
	p.reportFn = func(e kubetest.Exec, from int64) int {
		_, _ = fmt.Fprintln(e.Out, "unknown command")
		return 1
	}
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	onlyFailure(t, lines)
	if !strings.HasSuffix(lines[0], ": unknown command") {
		t.Errorf("said %q", lines)
	}
	if p.count("reports") != 1 {
		t.Errorf("asked %v", p.said())
	}
	if _, err := os.Lstat(folder); !os.IsNotExist(err) {
		t.Errorf("folder stays: %v", err)
	}
}

// Catches: an outage said more than once, or a retry not going on after it.
func TestFetchSaysAnOutageOnce(t *testing.T) {
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putReports(t, f, archive, rep)
	var calls int
	p.reportFn = func(e kubetest.Exec, from int64) int {
		calls++
		if calls <= 2 {
			_, _ = fmt.Fprintln(e.Err, "error: connection reset")
			return 1
		}
		return p.doReport(e, from)
	}
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	want := heard{"the line is down, tries again", fmt.Sprintf("reports: 1 files in %s", folder)}
	if !slices.Equal(lines, want) {
		t.Errorf("said %q, want %q", lines, want)
	}
	if p.count("reports") != 3 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: retries that go on for ever when nothing comes.
func TestFetchGivesUpWhenNothingCame(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &fetchGiveUp, 100*time.Millisecond)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putReports(t, f, archive, rep)
	p.reportFn = func(e kubetest.Exec, from int64) int {
		_, _ = fmt.Fprintln(e.Err, "error: connection reset")
		return 1
	}
	parent := t.TempDir()
	folder := filepath.Join(parent, "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[len(lines)-1], "the reports couldn't be fetched: ") {
		t.Errorf("said %q", lines)
	}
	if _, err := os.Lstat(folder); !os.IsNotExist(err) {
		t.Errorf("folder stays: %v", err)
	}
	if got := entriesIn(t, parent); len(got) != 0 {
		t.Errorf("parent holds %v", got)
	}
}

// Catches: an answer of the pod that stays the same being asked again for minutes.
func TestFetchEndsAtOnceWhenTheArchiveIsMissing(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &fetchGiveUp, 2*time.Second)
	_, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putLog(t, f, "done\n")
	putEnd(t, f, End{Why: Ended, Log: int64(len("done\n")), Reports: &rep})
	p.reportFn = func(e kubetest.Exec, from int64) int { return f.AnswerReport(from, e.Out, e.Err) }
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	want := heard{"the reports couldn't be fetched: the archive of the reports is missing"}
	if !slices.Equal(lines, want) || p.count("reports") != 1 {
		t.Errorf("said %q, asked %v", lines, p.said())
	}
}

// Catches: a call that hangs waited on beyond the time without a byte of the reports.
func TestFetchGivesUpOnACallThatHangs(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &quietLimit, time.Hour)
	set(t, &fetchGiveUp, 300*time.Millisecond)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putReports(t, f, archive, rep)
	p.reportFn = func(e kubetest.Exec, from int64) int {
		<-e.Gone
		return 1
	}
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[len(lines)-1], "the reports couldn't be fetched: no reports came for 300ms") {
		t.Errorf("said %q", lines)
	}
}

// Catches: the time to give up counted from the start, so that a slow line that brings bytes is given up on.
func TestFetchStartsItsTimeAnewWithEveryByte(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &fetchGiveUp, time.Second)
	archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
	putReports(t, f, archive, rep)
	part := len(archive)/8 + 1
	p.reportFn = func(e kubetest.Exec, from int64) int {
		time.Sleep(200 * time.Millisecond)
		_, _ = e.Out.Write(archive[from:min(int(from)+part, len(archive))])
		return 0
	}
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if got := string(mustRead(t, filepath.Join(folder, "r.xml"))); got != "report" {
		t.Errorf("file %q, said %q", got, lines)
	}
}

// Catches: what the laptop didn't unpack not counted among what was left out.
func TestFetchCountsWhatTheLaptopLeftOut(t *testing.T) {
	if !foldsCase(t) {
		t.Skip("here no two names are one file, so nothing is left out")
	}
	c, p, f, run := followSetup(t)
	archive, rep := reportArchive(t,
		tarItem{name: "a.xml", body: []byte("a")},
		tarItem{name: "A.xml", body: []byte("again")},
	)
	rep.Skipped = 2
	putReports(t, f, archive, rep)
	folder := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followInto(t, context.Background(), run, &out, &lines, folder)
	if err != nil || end == nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	want := heard{fmt.Sprintf("reports: 1 files in %s, 3 left out", folder)}
	if !slices.Equal(lines, want) {
		t.Errorf("said %q, want %q", lines, want)
	}
}
