package offload

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// repo is a git repository with these files.
func repo(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	for name, content := range files {
		write(t, dir, name, content, 0o644)
	}
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=ada", "-c", "user.email=ada@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// pod is "io" of a run behind kubectl exec.
type pod struct {
	t *testing.T
	f Folders

	mu     sync.Mutex // one question at a time, so that a broken one is done with before the next
	verbs  []string
	chunks []string // the hashes of the whole chunks that "receive" read
	// before and after are around a question. after gives the exit code.
	before func(verb string, e kubetest.Exec)
	after  func(verb string, code int) int
	drop   bool // a line that is gone before the question doesn't bring it there
}

// sends has a cluster whose pods take the source, and a send that waits for no real time.
func sends(t *testing.T) (*kubetest.Cluster, *pod) {
	t.Helper()
	c := aCluster(t)
	set(t, &sendWaits, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	set(t, &sayEvery, 0)
	f, _ := folders1(t)
	p := &pod{t: t, f: f, drop: true}
	onLook(c, func(int) {
		for _, j := range jobs(t) {
			if name := meta(j)["name"].(string); j["spec"].(map[string]any)["suspend"] == true {
				release(t, name)
				podIs(c, name, status{"phase": "Running", "containerStatuses": []status{running("run"), running("io")}})
			}
		}
	})
	c.OnExec(p.answer)
	return c, p
}

func (p *pod) answer(e kubetest.Exec) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(e.Args) != 3 || e.Args[0] != "ploceus" || e.Args[1] != "offload" || e.Container != "io" {
		p.t.Errorf("asked %q in %q", e.Args, e.Container)
		return 1
	}
	verb := e.Args[2]
	p.verbs = append(p.verbs, verb)
	if p.drop {
		select {
		case <-e.Gone:
			return 1
		default:
		}
	}
	if p.before != nil {
		p.before(verb, e)
	}
	var read bytes.Buffer
	in := e.In
	if verb == "receive" {
		in = io.TeeReader(in, &read)
	}
	code := p.f.Answer(verb, in, e.Out, e.Err)
	if verb == "receive" {
		p.chunks = append(p.chunks, hashesIn(read.Bytes())...)
	}
	if p.after != nil {
		code = p.after(verb, code)
	}
	return code
}

// hashesIn are the hashes of the whole chunks of a compressed batch, which may be cut.
func hashesIn(batch []byte) (hashes []string) {
	z, err := gzip.NewReader(bytes.NewReader(batch))
	if err != nil {
		return nil
	}
	for {
		var head [36]byte
		if _, err := io.ReadFull(z, head[:4]); err != nil {
			return hashes
		}
		n := binary.BigEndian.Uint32(head[:4])
		if n == 0 {
			return hashes
		}
		if _, err := io.ReadFull(z, head[4:]); err != nil {
			return hashes
		}
		if _, err := io.CopyN(io.Discard, z, int64(n)); err != nil {
			return hashes
		}
		hashes = append(hashes, hex.EncodeToString(head[4:]))
	}
}

func (p *pod) asked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.verbs)
}

// received are the chunks that "receive" read so far.
func (p *pod) received() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.chunks)
}

// started says whether the runner got the manifest.
func (p *pod) started() bool { return exists(p.f.ctl(manifestName)) }

// built is the folder as the runner builds it.
func (p *pod) built() string {
	p.t.Helper()
	data, err := os.ReadFile(p.f.ctl(manifestName))
	if err != nil {
		p.t.Fatal(err)
	}
	m, err := ReadManifest(bytes.NewReader(data))
	if err != nil {
		p.t.Fatal(err)
	}
	dir := p.t.TempDir()
	if err := Assemble(p.f.Chunks, m, open1(p.t, dir)); err != nil {
		p.t.Fatal(err)
	}
	return dir
}

// snapshot is every file and link of a folder with its mode and content, without .git.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.Name() == ".git":
			return filepath.SkipDir
		case d.IsDir():
			return nil
		}
		name, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.Type() == fs.ModeSymlink {
			target, err := os.Readlink(p)
			all[name] = "link " + target
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		content, err := os.ReadFile(p)
		all[name] = info.Mode().Perm().String() + " " + string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func source(t *testing.T, dir string) *Source {
	t.Helper()
	src, err := Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = src.Close() })
	return src
}

func launch(t *testing.T, ctx context.Context, src *Source, lines *heard) error {
	t.Helper()
	ctx, done := context.WithTimeout(ctx, 60*time.Second) // a send that never ends ends the test
	t.Cleanup(done)
	_, err := Launch(ctx, env(), aStart("shop"), src, lines.say)
	return err
}

// big is three batches: of 4, 4 and 2 chunks.
func big(t *testing.T) string {
	return repo(t, map[string][]byte{"a": random(5<<20, 1), "b": random(5<<20, 2)})
}

// Catches: a folder that is built otherwise than the working copy: modes, links,
// an empty file, a new one, one that git ignores.
func TestTheSourceArrivesAsTheWorkingCopyIs(t *testing.T) {
	_, p := sends(t)
	dir := repo(t, map[string][]byte{"sub/deep/file": []byte("tracked"), "empty": nil, ".gitignore": []byte("ignored\n"),
		"large": random(chunkSize+17, 3)})
	write(t, dir, "run.sh", []byte("#!/bin/sh\n"), 0o755)
	symlink(t, dir, "link", "sub/deep/file")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "one")
	write(t, dir, "new", []byte("not added"), 0o644)
	write(t, dir, "ignored", []byte("stays"), 0o644)
	var lines heard
	if err := launch(t, context.Background(), source(t, dir), &lines); err != nil {
		t.Fatal(err)
	}
	want := snapshot(t, dir)
	delete(want, "ignored")
	got := snapshot(t, p.built())
	for name := range want {
		if got[name] != want[name] {
			t.Errorf("%s arrived as %.60q, not %.60q", name, got[name], want[name])
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d files arrived, not %d", len(got), len(want))
	}
	if !slices.Equal(lines, heard{"sends 7 files, 1 MiB; 0 B is there already"}) {
		t.Errorf("said %q", lines)
	}
}

// Catches: chunks that arrived sent again after a cut call, and giving up.
func TestACutCallSendsOnlyWhatDidNotArrive(t *testing.T) {
	c, p := sends(t)
	src := source(t, big(t))
	c.CutInput(3, 5<<19) // the second batch, in its third chunk
	var lines heard
	if err := launch(t, context.Background(), src, &lines); err != nil {
		t.Fatal(err)
	}
	if !p.started() {
		t.Fatal("not started")
	}
	got := slices.Sorted(slices.Values(p.received()))
	if len(got) != 10 || len(slices.Compact(got)) != 10 {
		t.Errorf("%d chunks were read, not each of 10 once", len(p.received()))
	}
	if want := []string{"missing", "receive", "receive", "missing", "receive", "start"}; !slices.Equal(p.asked(), want) {
		t.Errorf("asked %v", p.asked())
	}
	if !slices.Equal(lines, heard{"sends 2 files, 10 MiB; 0 B is there already", "6 MiB left", "4 MiB left"}) &&
		!slices.Equal(lines, heard{"sends 2 files, 10 MiB; 0 B is there already", "6 MiB left"}) {
		t.Errorf("said %q", lines)
	}
}

// Catches: a line that breaks again and again given up although chunks arrive.
func TestEveryNewChunkStartsTheWaitAnew(t *testing.T) {
	_, p := sends(t)
	set(t, &sendGiveUp, 5*time.Second)
	set(t, &maxBatch, chunkSize)
	src := source(t, repo(t, map[string][]byte{"a": random(8*chunkSize, 1)}))
	p.before = func(verb string, _ kubetest.Exec) {
		if verb == "receive" {
			time.Sleep(time.Second) // eight of these are longer than a send waits
		}
	}
	p.after = func(verb string, code int) int {
		if verb == "receive" { // the chunk arrived, the answer didn't
			return 1
		}
		return code
	}
	var lines heard
	if err := launch(t, context.Background(), src, &lines); err != nil {
		t.Fatal(err)
	}
	if !p.started() || len(p.received()) != 8 {
		t.Error("chunks:", len(p.received()))
	}
}

// Catches: half a list of what is missing taken for all of it, and a kubectl that
// ends with 0 without a word taken for an answer.
func TestAnAnswerThatIsNotWholeIsNotOne(t *testing.T) {
	for name, cut := range map[string]struct {
		n     int
		after int64
	}{
		"half a list of missing": {1, 65 + 10},
		"missing without a word": {1, 0},
		"receive without a word": {2, 0},
		"start without a word":   {3, 0},
		"half the word of start": {3, 3},
	} {
		t.Run(name, func(t *testing.T) {
			c, p := sends(t)
			dir := repo(t, map[string][]byte{"a": []byte("one"), "b": []byte("two"), "c": []byte("three")})
			src := source(t, dir)
			c.Cut(cut.n, cut.after, true)
			var lines heard
			if err := launch(t, context.Background(), src, &lines); err != nil {
				t.Fatal(err)
			}
			if !p.started() || len(p.asked()) < 4 {
				t.Fatalf("started %v after %v", p.started(), p.asked())
			}
			if got := snapshot(t, p.built()); len(got) != 3 {
				t.Error("arrived", got)
			}
		})
	}
}

// Catches: a no of the pod tried again for as long as a broken line.
func TestANoOfThePodEndsTheSend(t *testing.T) {
	_, p := sends(t)
	if err := os.WriteFile(p.f.ctl(endedName), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var lines heard
	err := launch(t, context.Background(), source(t, repo(t, map[string][]byte{"a": []byte("one")})), &lines)
	if err == nil || !strings.HasSuffix(err.Error(), "its pod refused: this run waits for its source no longer") {
		t.Error(err)
	}
	if want := []string{"missing"}; !slices.Equal(p.asked(), want) {
		t.Errorf("asked %v", p.asked())
	}
	if n := len(jobs(t)); n != 0 {
		t.Error("jobs left:", n)
	}
}

// Catches: the pod asking for a chunk that the folder hasn't got, which else would be sent as nothing and the run
// started without its source.
func TestAChunkTheFolderHasNotGotEndsTheSend(t *testing.T) {
	_, p := sends(t)
	set(t, &sendGiveUp, 2*time.Second)
	set(t, &sendWaits, []time.Duration{10 * time.Millisecond})
	bogus := sum([]byte("not in the folder"))
	p.before = func(verb string, e kubetest.Exec) {
		if verb == "missing" {
			_, _ = fmt.Fprintf(e.Out, "%s\n", bogus)
		}
	}
	var lines heard
	err := launch(t, context.Background(), source(t, repo(t, map[string][]byte{"a": []byte("one")})), &lines)
	if err == nil || !strings.Contains(err.Error(), "the pod asks for a chunk that the folder hasn't got") {
		t.Fatal(err)
	}
	if want := []string{"missing"}; !slices.Equal(p.asked(), want) {
		t.Errorf("asked %v", p.asked())
	}
	if p.started() {
		t.Error("started without its source")
	}
	if n := len(jobs(t)); n != 0 {
		t.Error("jobs left:", n)
	}
}

// Catches: an answer of a question longer than its limit, taken for whole when the cap drops the end of it.
func TestAnAnswerPastItsLimitIsNotWhole(t *testing.T) {
	_, p := sends(t)
	set(t, &sendGiveUp, 2*time.Second)
	set(t, &sendWaits, []time.Duration{10 * time.Millisecond})
	// Hashes of the folder itself, so that only the length of the answer is at issue.
	pad := bytes.Repeat([]byte(sum([]byte("one"))+"\n"), answerLimit>>6)
	p.before = func(verb string, e kubetest.Exec) {
		if verb == "missing" {
			_, _ = e.Out.Write(pad)
		}
	}
	var lines heard
	err := launch(t, context.Background(), source(t, repo(t, map[string][]byte{"a": []byte("one")})), &lines)
	if err == nil || !strings.Contains(err.Error(), "no new chunk for 2s") {
		t.Fatal(err)
	}
	if asked := p.asked(); len(asked) < 2 || slices.Contains(asked, "receive") || slices.Contains(asked, "start") {
		t.Errorf("asked %d questions, %v", len(asked), asked[:min(len(asked), 3)])
	}
	if p.started() || len(p.received()) != 0 {
		t.Error("sent to a pod that said nothing whole")
	}
	if n := len(jobs(t)); n != 0 {
		t.Error("jobs left:", n)
	}
}

// Catches: the source sent to a pod that isn't the one of the run, and a pod that
// is gone or over waited for.
func TestAPodThatIsNotTheOneOfTheRunGetsNothing(t *testing.T) {
	for name, row := range map[string]struct {
		edit func(pod map[string]any)
		says string
	}{
		"another Job": {func(pod map[string]any) {
			meta(pod)["ownerReferences"] = []any{map[string]any{"kind": "Job", "name": "x", "uid": "other"}}
		}, "the pod of its name is that of another Job now"},
		"being taken away": {func(pod map[string]any) { meta(pod)["deletionTimestamp"] = kube.Now() }, "its pod is being taken away"},
		"failed":           {func(pod map[string]any) { pod["status"] = status{"phase": "Failed"} }, "its pod is over"},
		"io ended": {func(pod map[string]any) {
			pod["status"] = status{"phase": "Running", "containerStatuses": []status{stopped("io", "Error", 1, "")}}
		}, "its pod is over"},
	} {
		for _, when := range []string{"before the first question", "after a break"} {
			t.Run(name+" "+when, func(t *testing.T) {
				c, p := sends(t)
				src := source(t, repo(t, map[string][]byte{"a": []byte("one")}))
				var lines heard
				run, err := start(t, context.Background(), aStart("shop"), &lines)
				if err != nil {
					t.Fatal(err)
				}
				change := func() { c.Pod(envNS, run.Job, row.edit) }
				want := 0
				if when == "after a break" {
					want = 1
					p.before = func(string, kubetest.Exec) { change() }
					p.after = func(string, int) int { return 1 }
				} else {
					change()
				}
				ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
				defer done()
				err = Send(ctx, env(), run, src, nil)
				if err == nil || !strings.Contains(err.Error(), row.says) || ctx.Err() != nil {
					t.Error(err)
				}
				if len(p.asked()) != want || len(p.received()) != 0 {
					t.Errorf("asked %v", p.asked())
				}
				if n := len(jobs(t)); n != 0 {
					t.Error("jobs left:", n)
				}
			})
		}
	}
}

// Catches: a send that gives up on a command that ended, when only the answer of
// the start got lost.
func TestAStartWhoseAnswerIsLostIsAskedAgain(t *testing.T) {
	c, p := sends(t)
	src := source(t, repo(t, map[string][]byte{"a": []byte("one")}))
	lost := false
	p.after = func(verb string, code int) int {
		if verb != "start" || lost {
			return code
		}
		lost = true
		name, _ := onlyJob(t)
		podIs(c, name, status{"phase": "Running", "containerStatuses": []status{stopped("run", "Completed", 0, ""), running("io")}})
		return 1
	}
	var lines heard
	if err := launch(t, context.Background(), src, &lines); err != nil {
		t.Fatal(err)
	}
	if want := []string{"missing", "receive", "start", "missing", "start"}; !slices.Equal(p.asked(), want) {
		t.Errorf("asked %v", p.asked())
	}
}

// Catches: a source that arrives mixed of two states of a file, and a send
// without end of a file that changes all the time.
func TestAFileThatChangesWhileItIsSent(t *testing.T) {
	for _, always := range []bool{false, true} {
		t.Run(map[bool]string{false: "once", true: "all the time"}[always], func(t *testing.T) {
			_, p := sends(t)
			dir := repo(t, map[string][]byte{"a": random(5<<20, 1), "b": random(1<<20, 2)})
			src := source(t, dir)
			n := byte(10)
			change := func() {
				n++
				write(t, dir, "b", random(1<<20, n), 0o644)
			}
			p.before = func(verb string, _ kubetest.Exec) {
				// Between two batches; or before the first of every time.
				if always && verb == "missing" || !always && verb == "receive" && n == 10 {
					change()
				}
			}
			var lines heard
			err := launch(t, context.Background(), src, &lines)
			if always {
				if err == nil || !strings.HasSuffix(err.Error(), `"b": changed while it was sent`) {
					t.Error(err)
				}
				if want := []string{"missing", "receive", "missing"}; !slices.Equal(p.asked(), want) || len(jobs(t)) != 0 {
					t.Errorf("asked %v", p.asked())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, want := snapshot(t, p.built()), snapshot(t, dir)
			if got["a"] != want["a"] || got["b"] != want["b"] {
				t.Error("the folder isn't as it is now")
			}
		})
	}
}

// Catches: a file that changes while it is described not described again, or for
// ever.
func TestAFileThatChangesWhileItIsDescribed(t *testing.T) {
	dir := repo(t, map[string][]byte{"a": []byte("one")})
	for name, row := range map[string]struct {
		fails int
		with  error
	}{
		"once":       {1, ErrChanged},
		"gone once":  {1, fs.ErrNotExist},
		"every time": {99, ErrChanged},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			set(t, &describe, func(root *os.Root, paths []string) (Manifest, error) {
				if calls++; calls <= row.fails {
					return Manifest{}, &fileError{"a", row.with}
				}
				return Describe(root, paths)
			})
			src, err := Read(dir, nil)
			if row.fails == 1 {
				if err != nil || calls != 2 {
					t.Fatal(calls, err)
				}
				_ = src.Close()
				return
			}
			if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), `"a"`) || calls != 2 {
				t.Error(calls, err)
			}
		})
	}
}

// Catches: a file that is rewritten while it is hashed arriving with chunks of
// both states, when a chunk of the old one isn't read from it again.
func TestAFileRewrittenWhileItIsHashedArrivesWhole(t *testing.T) {
	for _, always := range []bool{false, true} {
		t.Run(map[bool]string{false: "once", true: "every time"}[always], func(t *testing.T) {
			_, p := sends(t)
			// "copy" has the chunks of "a", and is where they are read from.
			content := random(2*chunkSize, 1)
			dir := repo(t, map[string][]byte{"a": content, "copy": content})
			// Long ago, so that a clock with coarse steps still shows the write.
			past := time.Now().Add(-time.Hour)
			if err := os.Chtimes(filepath.Join(dir, "a"), past, past); err != nil {
				t.Fatal(err)
			}
			n := byte(1)
			set(t, &chunkHashed, func(path string) {
				if path == "a" && (n == 1 || always) {
					n++
					write(t, dir, "a", random(2*chunkSize, n), 0o644)
					at := past.Add(time.Duration(n) * time.Minute)
					if err := os.Chtimes(filepath.Join(dir, "a"), at, at); err != nil {
						t.Error(err)
					}
				}
			})
			src, err := Read(dir, nil)
			if always {
				if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), `"a"`) {
					t.Error(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = src.Close() }()
			var lines heard
			if err := launch(t, context.Background(), src, &lines); err != nil {
				t.Fatal(err)
			}
			built := snapshot(t, p.built())
			for name, want := range snapshot(t, dir) {
				if built[name] != want {
					t.Errorf("%q isn't as it is on disk", name)
				}
			}
		})
	}
}

// Catches: a source that can't be sent making a Job.
func TestAFolderThatCantBeReadMakesNoSource(t *testing.T) {
	set(t, &maxFiles, 2)
	if _, err := Read(repo(t, map[string][]byte{"a": []byte("one")}), nil); err == nil || !strings.Contains(err.Error(), "more than 2") {
		t.Error("over the limit:", err)
	}
	if _, err := Read(t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "git repository") {
		t.Error("no repository:", err)
	}
}

// Catches: a small stream that fills the volume, and a cut one taken for a no.
func TestWhatUnpacksToTooMuchIsRefused(t *testing.T) {
	f, _ := folders1(t)
	set(t, &maxBatch, 2*chunkSize)
	var batch bytes.Buffer
	for i := range 3 {
		content := bytes.Repeat([]byte{byte(i)}, chunkSize)
		batch.Write(chunk(chunkSize, sum(content), content))
	}
	batch.Write(end)
	small := zipped(t, batch.Bytes())
	if small.Len() > 1<<20 {
		t.Fatal("not small:", small.Len())
	}
	var errs bytes.Buffer
	if code := f.Answer("receive", small, io.Discard, &errs); code != Refused || !strings.Contains(errs.String(), "a batch of more than") {
		t.Error(code, errs.String())
	}
	if got := kept(t, f.Chunks); len(got) != 0 {
		t.Error("kept", got)
	}
	whole := zipped(t, slices.Concat(chunk(3, sum([]byte("one")), []byte("one")), end)).Bytes()
	for name, q := range map[string]struct {
		verb string
		in   []byte
	}{
		"no stream":       {"receive", nil},
		"a cut stream":    {"receive", whole[:len(whole)/2]},
		"a cut manifest":  {"missing", []byte(`{"version":1,"entries":[`)},
		"no manifest yet": {"missing", nil},
	} {
		var out bytes.Buffer
		if code := f.Answer(q.verb, bytes.NewReader(q.in), &out, io.Discard); code != 1 || out.Len() != 0 {
			t.Errorf("%s: %d %q", name, code, out.String())
		}
	}
}

// Catches: a Job or a kubectl that stays when the send ends in the middle.
func TestTheEndOfTheContextTakesTheRunAway(t *testing.T) {
	_, p := sends(t)
	src := source(t, big(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.before = func(verb string, e kubetest.Exec) {
		if verb != "receive" {
			return
		}
		if _, err := io.ReadFull(e.In, make([]byte, 100)); err != nil {
			t.Error(err)
		}
		cancel()
		select {
		case <-e.Gone:
		case <-time.After(20 * time.Second):
			t.Error("kubectl goes on")
		}
	}
	var lines heard
	err := launch(t, ctx, src, &lines)
	if !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	p.asked() // the question is done with
	if n := len(jobs(t)); n != 0 {
		t.Error("jobs left:", n)
	}
}

// Catches: a line that stays down tried for ever, leaving the Job, said at every
// try, and the password of an address in a text.
func TestALineThatStaysDownEndsTheSend(t *testing.T) {
	_, p := sends(t)
	set(t, &sendGiveUp, 5*time.Second)
	set(t, &sendWaits, []time.Duration{100 * time.Millisecond})
	p.before = func(_ string, e kubetest.Exec) {
		_, _ = io.WriteString(e.Err, "dial https://ada:hunter2@10.0.0.1: refused\n")
	}
	p.after = func(string, int) int { return 1 }
	var lines heard
	err := launch(t, context.Background(), source(t, repo(t, map[string][]byte{"a": []byte("one")})), &lines)
	if err == nil || !strings.Contains(err.Error(), "no new chunk for 5s") || !strings.Contains(err.Error(), "https://10.0.0.1: refused") {
		t.Fatal(err)
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "\n") {
		t.Error(err)
	}
	if !slices.Equal(lines, heard{"the line is down, tries again"}) {
		t.Errorf("said %q", lines)
	}
	if len(p.asked()) < 3 || len(jobs(t)) != 0 {
		t.Error("asked", p.asked())
	}
}

// Catches: a question without a limit of its own, which hangs for ever.
func TestAQuestionThatHangsIsABrokenLine(t *testing.T) {
	_, p := sends(t)
	set(t, &sendBase, 5*time.Second)
	hung := false
	p.before = func(_ string, e kubetest.Exec) {
		if hung {
			return
		}
		hung = true
		select {
		case <-e.Gone:
		case <-time.After(30 * time.Second):
			t.Error("the question has no limit")
		}
	}
	var lines heard
	if err := launch(t, context.Background(), source(t, repo(t, map[string][]byte{"a": []byte("one")})), &lines); err != nil {
		t.Fatal(err)
	}
	if !p.started() {
		t.Error("not started")
	}
}

// Catches: the content of a file in a text, and a name that makes lines of its
// own there.
func TestNoContentAndNoSecondLineInAText(t *testing.T) {
	_, p := sends(t)
	dir := repo(t, map[string][]byte{"odd\nname": []byte("hunter2-content"), "x\nkey.pem": []byte("hunter2-key")})
	src := source(t, dir)
	if len(src.Left) != 1 || src.Left[0].Path != "x key.pem" {
		t.Errorf("left %q", src.Left)
	}
	n := 0
	p.before = func(verb string, _ kubetest.Exec) {
		if verb == "missing" {
			n++
			write(t, dir, "odd\nname", []byte(strings.Repeat("hunter2-content", n+1)), 0o644)
		}
	}
	var lines heard
	err := launch(t, context.Background(), src, &lines)
	if err == nil || !strings.Contains(err.Error(), `"odd\nname"`) {
		t.Fatal(err)
	}
	for _, line := range append(lines, err.Error()) {
		if strings.Contains(line, "\n") || strings.Contains(line, "hunter2") {
			t.Errorf("%q", line)
		}
	}
}

// Catches: a name with a newline that makes lines of its own in the error of the
// system.
func TestAFileThatCantBeOpenedIsNamedInOneLine(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	dir := repo(t, map[string][]byte{"odd\nname": []byte("one")})
	if err := os.Chmod(filepath.Join(dir, "odd\nname"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, nil); err == nil || strings.Contains(err.Error(), "\n") || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("%q", err)
	}
}

// Catches: a sleeping environment woken by a send, or not by who asks for it.
func TestOnlyWhoAsksWakesAnEnvironment(t *testing.T) {
	c, _ := sends(t)
	c.Workloads(`{"items":[{"kind":"Deployment","metadata":{"name":"web","namespace":"team","annotations":{"ploceus.dev/replicas":"1"}},"spec":{"replicas":0}}]}`)
	woke := func() bool {
		return slices.ContainsFunc(c.Calls(), func(call string) bool { return strings.Contains(call, "patch Deployment") })
	}
	var lines heard
	if err := launch(t, context.Background(), source(t, repo(t, map[string][]byte{"a": []byte("one")})), &lines); err != nil {
		t.Fatal(err)
	}
	if asleep, err := Asleep(env()); err != nil || !asleep {
		t.Error("asleep:", asleep, err)
	}
	if woke() {
		t.Fatal("woken without being asked:", c.Calls())
	}
	var out bytes.Buffer
	ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
	defer done()
	if err := Wake(ctx, env(), &out); err != nil {
		t.Fatal(err)
	}
	if !woke() || !strings.HasPrefix(out.String(), "waking team first\n") {
		t.Errorf("%q %v", out.String(), c.Calls())
	}
	done()
	if err := Wake(ctx, env(), io.Discard); !errors.Is(err, context.Canceled) {
		t.Error("after the end:", err)
	}
}
