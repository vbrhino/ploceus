package offload

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// quick lowers how often one looks. Set it before the goroutines of a test start.
func quick(t *testing.T) {
	t.Helper()
	set(t, &look, 10*time.Millisecond)
}

// held is Hold in a goroutine of its own.
type held struct {
	t    *testing.T
	done chan struct{}
	err  error
}

func hold(t *testing.T, f Folders) *held {
	t.Helper()
	h := &held{t: t, done: make(chan struct{})}
	go func() {
		defer close(h.done)
		h.err = f.Hold()
	}()
	// Before the limits are put back: a test that gave up leaves no loop running.
	t.Cleanup(func() {
		_ = os.RemoveAll(filepath.Join(f.Out, "end.json"))
		_ = os.WriteFile(filepath.Join(f.Out, "end.json"), []byte(`{"why":"ended"}`), 0o644)
		_ = touch(f.ctl(doneName))
		select {
		case <-h.done:
		case <-time.After(5 * time.Second): // a broken one: the test failed already
		}
	})
	return h
}

func (h *held) ends() {
	h.t.Helper()
	select {
	case <-h.done:
		if h.err != nil {
			h.t.Fatal(h.err)
		}
	case <-time.After(20 * time.Second):
		h.t.Fatal("io goes on")
	}
}

func (h *held) holds(d time.Duration) {
	h.t.Helper()
	select {
	case <-h.done:
		h.t.Fatalf("io ended: %v", h.err)
	case <-time.After(d):
	}
}

// term sends TERM until Hold takes it. The guard keeps an early one from ending
// the test process before Hold is ready for it.
func term(t *testing.T, h *held, within time.Duration) time.Duration {
	t.Helper()
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)
	began, deadline := time.Now(), time.Now().Add(within)
	for {
		select {
		case <-h.done:
			return time.Since(began)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("io goes on after TERM")
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func manifestOf(t *testing.T, m Manifest) io.Reader {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(data)
}

// Catches: a start with chunks missing, a second one that fails, another source
// for a run that has one, a source taken after io gave up, files that the runner
// can't read.
func TestStartGivesTheRunnerAWholeManifestOnce(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	f, _ := folders1(t)
	root, m := folder(t, map[string][]byte{"a": []byte("one")})
	_, other := folder(t, map[string][]byte{"a": []byte("two")})
	if err := f.Start(); err == nil || !strings.Contains(err.Error(), "ask what is missing first") {
		t.Errorf("start without a manifest: %v", err)
	}
	var hashes bytes.Buffer
	if err := f.Missing(manifestOf(t, m), &hashes); err != nil {
		t.Fatal(err)
	}
	if hashes.String() != m.Entries[0].Chunks[0]+"\n" {
		t.Errorf("missing %q", hashes.String())
	}
	if err := f.Start(); err == nil || !strings.Contains(err.Error(), "1 chunks are missing") {
		t.Errorf("start without its chunk: %v", err)
	}
	if exists(f.ctl("manifest.json")) {
		t.Fatal("the runner got a manifest")
	}
	var batch bytes.Buffer
	if _, err := Batch(&batch, root, m, strings.Fields(hashes.String())); err != nil {
		t.Fatal(err)
	}
	if err := f.Receive(zipped(t, batch.Bytes())); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(); err != nil {
		t.Fatal(err)
	}
	// A second one looks at nothing again.
	chunk := chunkFile(f.Chunks, m.Entries[0].Chunks[0])
	kept, err := os.ReadFile(chunk)
	if err := errors.Join(err, os.Remove(chunk)); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(); err != nil {
		t.Errorf("a second start: %v", err)
	}
	if err := errors.Join(os.WriteFile(chunk, kept, 0o644), os.Chmod(chunk, 0o644)); err != nil {
		t.Fatal(err)
	}
	if given, err := f.giveUp(); given || err != nil || exists(f.ctl("ended")) {
		t.Errorf("gave up after the start: %v %v", given, err)
	}
	hashes.Reset()
	if err := f.Missing(manifestOf(t, m), &hashes); err != nil || hashes.Len() != 0 {
		t.Errorf("the same manifest again: %q %v", hashes.String(), err)
	}
	if err := f.Missing(manifestOf(t, other), io.Discard); err == nil || !strings.Contains(err.Error(), "another manifest") {
		t.Errorf("another manifest: %v", err)
	}
	if started, err := os.Open(f.ctl("manifest.json")); err != nil {
		t.Error(err)
	} else if got, err := ReadManifest(started); err != nil || got.Entries[0].Chunks[0] != m.Entries[0].Chunks[0] {
		t.Errorf("%+v %v", got, err)
	}
	if err := f.Done(); err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(filepath.Dir(f.Ctl), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasPrefix(p, f.Ctl) && !strings.HasPrefix(p, f.Chunks)) {
			return err
		}
		if info, err := d.Info(); err != nil || info.Mode().Perm() != 0o644 {
			t.Errorf("%s: %v %v", p, info.Mode(), err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Catches: io that ends while a source still comes slowly, within a batch or as
// questions; that doesn't end when it stops; a runner that goes on waiting then.
func TestIOWaitsForASourceAsLongAsItComes(t *testing.T) {
	quick(t)
	set(t, &ioIdle, 2*time.Second)
	f, _ := folders1(t)
	h := hold(t, f)
	content := []byte(strings.Repeat("slow", 10))
	r, w := io.Pipe()
	received := make(chan error, 1)
	go func() { received <- f.Receive(r) }()
	raw := append(binary.BigEndian.AppendUint32(nil, uint32(len(content))), make([]byte, 32)...)
	raw = append(raw, content...)
	// One batch that takes longer than the limit, and no other question meanwhile.
	z := gzip.NewWriter(w)
	part := func(p []byte) {
		t.Helper()
		_, err := z.Write(p)
		if err := errors.Join(err, z.Flush()); err != nil {
			t.Fatal(err)
		}
	}
	part(raw[:36])
	for i := 36; i < 36+30; i++ {
		part(raw[i : i+1])
		h.holds(100 * time.Millisecond)
	}
	w.Close()
	<-received
	// Then questions.
	for range 30 {
		if err := f.End(io.Discard); !errors.Is(err, ErrNoEnd) {
			t.Fatal(err)
		}
		h.holds(100 * time.Millisecond)
	}
	h.ends()
	if !exists(f.ctl("ended")) {
		t.Error("the runner isn't told")
	}
	if err := f.Start(); !errors.Is(err, errGivenUp) {
		t.Errorf("start after that: %v", err)
	}
	if err := f.Missing(manifestOf(t, Manifest{Version: version}), io.Discard); !errors.Is(err, errGivenUp) {
		t.Errorf("missing after that: %v", err)
	}
	if end := run(t, f, how{}, "exit", "0").end(125, Failed); end.Message != "the source never came" {
		t.Errorf("%q", end.Message)
	}
}

// Catches: questions that keep a run without a source, or without a runner, for ever.
func TestIOEndsAfterItsLongestWait(t *testing.T) {
	quick(t)
	set(t, &ioTotal, time.Second)
	for _, started := range []bool{false, true} {
		f, _ := folders1(t)
		if started {
			give(t, f, map[string][]byte{"a": []byte("one")})
		}
		h := hold(t, f)
		asking := time.NewTicker(50 * time.Millisecond)
		defer asking.Stop()
		deadline := time.After(20 * time.Second)
		for ended := false; !ended; {
			select {
			case <-h.done:
				ended = true
			case <-asking.C:
				if err := f.sign(); err != nil {
					t.Fatal(err)
				}
			case <-deadline:
				t.Fatal("io goes on")
			}
		}
	}
}

// Catches: io that ends before the run did, or doesn't end once it did.
func TestIOEndsAfterTheRunWhenToldOrInTime(t *testing.T) {
	quick(t)
	set(t, &ioIdle, 100*time.Millisecond) // which holds only before the start
	f := ready(t)
	h := hold(t, f)
	r := run(t, f, how{}, "trap")
	r.says("ready")
	h.holds(500 * time.Millisecond)
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	r.end(5, Stopped)
	h.holds(500 * time.Millisecond)
	if err := f.Done(); err != nil {
		t.Fatal(err)
	}
	h.ends()

	set(t, &ioAfter, 300*time.Millisecond)
	f = ready(t)
	run(t, f, how{}, "exit", "0").end(0, Ended)
	began := time.Now()
	hold(t, f).ends()
	if waited := time.Since(began); waited < 300*time.Millisecond {
		t.Errorf("ended after %v", waited)
	}
}

// Catches: io that ends at TERM before the run has even started.
func TestIOEndsAfterTermWithoutAManifest(t *testing.T) {
	quick(t)
	f, _ := folders1(t)
	h := hold(t, f)
	waited := term(t, h, 5*time.Second)
	if h.err != nil {
		t.Fatal(h.err)
	}
	if waited > time.Second {
		t.Errorf("ended after %v", waited)
	}
}

// Catches: io that waits ioAfter after TERM when nobody says done, rather than ioStop.
func TestIOAfterTermEndsAtIOStopWithoutDone(t *testing.T) {
	quick(t)
	set(t, &ioStop, 2*time.Second)
	set(t, &ioAfter, 30*time.Second)
	f := ready(t)
	h := hold(t, f)
	run(t, f, how{}, "exit", "0").end(0, Ended)
	waited := term(t, h, 20*time.Second)
	if h.err != nil {
		t.Fatal(h.err)
	}
	if waited < 500*time.Millisecond || waited > 15*time.Second {
		t.Errorf("ended after %v, not after ioStop", waited)
	}
}

// Catches: a run that ended before TERM held for the whole ioStop again.
func TestIOAfterTermEndsAtOnceForARunThatEndedLongAgo(t *testing.T) {
	quick(t)
	set(t, &ioStop, time.Second)
	set(t, &ioAfter, 30*time.Second)
	f := ready(t)
	h := hold(t, f)
	run(t, f, how{}, "exit", "0").end(0, Ended)
	time.Sleep(ioStop + 500*time.Millisecond)
	waited := term(t, h, 5*time.Second)
	if h.err != nil {
		t.Fatal(h.err)
	}
	if waited > 900*time.Millisecond {
		t.Errorf("ended after %v, not at once", waited)
	}
}

// Catches: a pod that stays for ever because its runner was killed, and a log of
// it that never ends.
func TestIOAndLogEndWhenTheRunnerIsGone(t *testing.T) {
	quick(t)
	set(t, &aliveStale, time.Second)
	set(t, &ioAfter, 100*time.Millisecond)
	f := ready(t)
	h := hold(t, f)
	r := run(t, f, how{times: map[string]time.Duration{"aliveEvery": 50 * time.Millisecond}}, "ignore")
	r.says("pid")
	var log output
	logged := make(chan error, 1)
	go func() { logged <- f.Log(0, &log) }()
	h.holds(2 * time.Second) // while it shows itself
	select {
	case err := <-logged:
		t.Fatalf("the log ended while the runner runs: %v", err)
	default:
	}
	if err := r.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	h.ends()
	select {
	case err := <-logged:
		if err != nil || !strings.HasPrefix(log.String(), "pid ") {
			t.Errorf("%q %v", log.String(), err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the log goes on")
	}
}

// Catches: a time of the sign of life, long ago or in the future, believed over
// the own clock.
func TestASignOfLifeGetsStaleByTheOwnClock(t *testing.T) {
	quick(t)
	set(t, &aliveStale, time.Second)
	f, _ := folders1(t)
	alive, out := filepath.Join(f.Out, "alive"), open1(t, f.Out)
	for _, off := range []time.Duration{-time.Hour, time.Hour} {
		at := time.Now().Add(off)
		if err := errors.Join(touch(alive), os.Chtimes(alive, at, at)); err != nil {
			t.Fatal(err)
		}
		var p pulse
		if p.stale(out) {
			t.Fatalf("%v: stale at the first sight", off)
		}
		eventually(t, "stale", func() bool { return p.stale(out) })
	}
}

// Catches: a runner that stood still for a while taken for gone for good.
func TestARunnerThatShowsItselfAgainIsNotGone(t *testing.T) {
	quick(t)
	set(t, &aliveStale, 500*time.Millisecond)
	set(t, &ioAfter, 3*time.Second)
	f := ready(t)
	alive := filepath.Join(f.Out, "alive")
	showing := func(d time.Duration) {
		for until := time.Now().Add(d); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
			if err := touch(alive); err != nil {
				t.Fatal(err)
			}
		}
	}
	showing(50 * time.Millisecond)
	h := hold(t, f)
	showing(200 * time.Millisecond)
	h.holds(time.Second) // silent for longer than aliveStale
	showing(4 * time.Second)
	select {
	case <-h.done:
		t.Fatal("io ended under a runner that runs")
	default:
	}
}

// Catches: a reader that starts somewhere, or while the log grows, that misses
// or repeats a byte, or ends before the last one.
func TestReadersOfTheLogGetEveryByteOnce(t *testing.T) {
	quick(t)
	f := ready(t)
	starts := []int64{0, 1, 100, 1000}
	logs := make([]output, len(starts))
	var readers sync.WaitGroup
	for i, from := range starts {
		readers.Go(func() {
			if err := f.Log(from, &logs[i]); err != nil {
				t.Error(err)
			}
		})
	}
	r := run(t, f, how{}, "lines", "300")
	r.end(0, Ended)
	finished := make(chan struct{})
	go func() { readers.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatal("a log goes on") // the cleanup of the folders ends nothing, so fail
	}
	whole := r.log()
	if !strings.HasSuffix(whole, "line 299\n") {
		t.Fatalf("a log of %d bytes", len(whole))
	}
	for i, from := range starts {
		if logs[i].String() != whole[from:] {
			t.Errorf("from %d: %d bytes of %d", from, len(logs[i].String()), len(whole[from:]))
		}
	}
	var rest, nothing bytes.Buffer
	if err := errors.Join(f.Log(int64(len(whole))-9, &rest), f.Log(int64(len(whole))+9, &nothing)); err != nil {
		t.Fatal(err)
	}
	if rest.String() != "line 299\n" || nothing.Len() != 0 {
		t.Errorf("%q %q", rest.String(), nothing.String())
	}
	if err := f.Log(-1, io.Discard); err == nil {
		t.Error("a log from byte -1")
	}
}

// Catches: a log that ends at an end.json before all of its length is read, and
// one that waits for a length that never comes.
func TestTheLogStopsAtTheLengthOfTheEnd(t *testing.T) {
	quick(t)
	for _, c := range []struct{ end, want string }{
		{`{"why":"ended","log":3}`, "abc"},
		{`{"why":"ended","log":1000000000000}`, "abcdef"},
		{`{"why":"ended","log":-4}`, ""},
	} {
		f, _ := folders1(t)
		write(t, f.Out, "log", []byte("abcdef"), 0o644)
		write(t, f.Out, "end.json", []byte(c.end), 0o644)
		var got bytes.Buffer
		if err := f.Log(0, &got); err != nil || got.String() != c.want {
			t.Errorf("%s: %q %v", c.end, got.String(), err)
		}
	}
}

// Catches: what a command can put in /out followed, waited on, read without end
// or taken for the end of its run.
func TestNothingInOutIsBelieved(t *testing.T) {
	quick(t)
	set(t, &aliveStale, 300*time.Millisecond)
	set(t, &ioAfter, 100*time.Millisecond)
	valid := []byte(`{"why":"ended","log":3}`)
	for name, put := range map[string]func(t *testing.T, f Folders, at string){
		"a link to a file of ctl": func(t *testing.T, f Folders, at string) {
			write(t, f.Ctl, "secret", valid, 0o644)
			symlink(t, filepath.Dir(at), filepath.Base(at), "../ctl/secret")
		},
		"a link to a file beside it": func(t *testing.T, f Folders, at string) {
			write(t, f.Out, "beside", valid, 0o644)
			symlink(t, filepath.Dir(at), filepath.Base(at), "beside")
		},
		"a link to a device": func(t *testing.T, _ Folders, at string) {
			symlink(t, filepath.Dir(at), filepath.Base(at), "/dev/zero")
		},
		"a pipe": func(t *testing.T, _ Folders, at string) {
			if err := syscall.Mkfifo(at, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a folder": func(t *testing.T, _ Folders, at string) {
			if err := os.Mkdir(at, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"1 GiB": func(t *testing.T, _ Folders, at string) {
			// Zeroes would end the JSON too early to show a limit: spaces don't.
			if err := os.WriteFile(at, append(valid, bytes.Repeat([]byte(" "), 70<<10)...), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(at, 1<<30); err != nil {
				t.Fatal(err)
			}
		},
		"just too long": func(t *testing.T, f Folders, at string) {
			write(t, f.Out, filepath.Base(at), append(valid, bytes.Repeat([]byte(" "), 70<<10)...), 0o644)
		},
		"no JSON": func(t *testing.T, f Folders, at string) {
			write(t, f.Out, filepath.Base(at), []byte("ended"), 0o644)
		},
		"nothing in JSON": func(t *testing.T, f Folders, at string) {
			write(t, f.Out, filepath.Base(at), []byte("null"), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := ready(t)
			put(t, f, filepath.Join(f.Out, "end.json"))
			var got bytes.Buffer
			if err := f.End(&got); !errors.Is(err, ErrNoEnd) || got.Len() != 0 {
				t.Errorf("end: %d bytes, %v", got.Len(), err)
			}
			// A log that is one of the things that aren't files gives nothing either.
			if info, err := os.Lstat(filepath.Join(f.Out, "end.json")); err != nil || !info.Mode().IsRegular() {
				put(t, f, filepath.Join(f.Out, "log"))
			}
			if err := touch(filepath.Join(f.Out, "alive")); err != nil {
				t.Fatal(err)
			}
			got.Reset()
			logged := make(chan error, 1)
			go func() { logged <- f.Log(0, &got) }()
			select {
			case err := <-logged:
				if err != nil || got.Len() != 0 {
					t.Errorf("log: %d bytes, %v", got.Len(), err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the log goes on")
			}
			h := &held{t: t, done: make(chan struct{})}
			go func() { defer close(h.done); h.err = f.Hold() }()
			h.ends() // by the sign of life that stopped
		})
	}
}

// Catches: an end.json that a command put there kept, or one in its way.
func TestTheRunnerWritesItsEndOverWhatIsThere(t *testing.T) {
	f := ready(t)
	write(t, f.Out, "end.json/in-the-way", nil, 0o644)
	run(t, f, how{}, "exit", "2").end(2, Ended)
	var got bytes.Buffer
	if err := f.End(&got); err != nil || !strings.HasPrefix(got.String(), `{"exit":2,"why":"ended"`) {
		t.Errorf("%q %v", got.String(), err)
	}
}

// Catches: reports that wait, ignore the end or its length, or follow what isn't a file.
func TestReportsAreReadFromAByteUpToTheSizeOfTheEnd(t *testing.T) {
	quick(t)
	f, _ := folders1(t)
	var got bytes.Buffer
	if err := f.Report(0, &got); !errors.Is(err, ErrNoEnd) || got.Len() != 0 {
		t.Fatalf("before an end: %d bytes, %v", got.Len(), err)
	}
	if _, err := os.Stat(f.ctl(askedName)); err != nil {
		t.Error("no sign of life", err)
	}
	archive := []byte("0123456789")
	write(t, f.Out, reportsName, archive, 0o644)
	data, err := json.Marshal(End{Why: Ended, Reports: &Reports{Size: int64(len(archive)), Sum: "sum"}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.Out, endName, data, 0o644)
	got.Reset()
	if err := f.Report(0, &got); err != nil || got.String() != string(archive) {
		t.Errorf("whole: %q %v", got.String(), err)
	}
	var rest bytes.Buffer
	if err := f.Report(4, &rest); err != nil || rest.String() != string(archive[4:]) {
		t.Errorf("middle: %q %v", rest.String(), err)
	}
	if got.String()[:4]+rest.String() != string(archive) {
		t.Error("the two parts don't give the whole")
	}
	var empty bytes.Buffer
	if err := f.Report(int64(len(archive)), &empty); err != nil || empty.Len() != 0 {
		t.Errorf("at the end: %q %v", empty.String(), err)
	}
	for _, from := range []int64{-1, int64(len(archive)) + 1} {
		if err := f.Report(from, io.Discard); err == nil {
			t.Errorf("from %d passed", from)
		}
	}
	write(t, f.Out, endName, []byte(`{"why":"ended"}`), 0o644)
	if err := f.Report(0, io.Discard); err == nil || !strings.Contains(err.Error(), "no reports") {
		t.Errorf("without reports: %v", err)
	}
	f2, _ := folders1(t)
	write(t, f2.Out, endName, data, 0o644)
	other := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(f2.Out, reportsName)); err != nil {
		t.Fatal(err)
	}
	if err := f2.Report(0, io.Discard); err == nil {
		t.Error("a link was followed")
	}
}
