package offload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/runs"
)

// followPod is "io" of a run behind kubectl exec, with the real Folders.
type followPod struct {
	t *testing.T
	f Folders

	mu      sync.Mutex
	verbs   []string
	logs    int
	ends    int
	reports int
	dones   int

	logFn    func(e kubetest.Exec, from int64, n int) int
	endFn    func(e kubetest.Exec, n int) int
	reportFn func(e kubetest.Exec, from int64) int
	doneFn   func(e kubetest.Exec) int
	before   func(verb string, e kubetest.Exec)
	after    func(verb string, code int) int
}

func (p *followPod) answer(e kubetest.Exec) int {
	if e.Container != "io" || len(e.Args) < 3 || e.Args[0] != "ploceus" || e.Args[1] != "offload" {
		p.t.Errorf("asked %q in %q", e.Args, e.Container)
		return 1
	}
	verb := e.Args[2]
	if p.before != nil {
		p.before(verb, e)
	}
	var code int
	switch verb {
	case "log":
		if len(e.Args) != 5 || e.Args[3] != "--from" {
			p.t.Errorf("log asked as %q", e.Args)
			return 1
		}
		from, err := strconv.ParseInt(e.Args[4], 10, 64)
		if err != nil {
			p.t.Errorf("log from %q: %v", e.Args[4], err)
			return 1
		}
		p.mu.Lock()
		p.logs++
		n := p.logs
		p.verbs = append(p.verbs, "log "+e.Args[4])
		p.mu.Unlock()
		if p.logFn != nil {
			code = p.logFn(e, from, n)
		} else {
			code = p.doLog(e, from)
		}
	case "end":
		p.mu.Lock()
		p.ends++
		n := p.ends
		p.verbs = append(p.verbs, "end")
		p.mu.Unlock()
		if p.endFn != nil {
			code = p.endFn(e, n)
		} else {
			code = p.doEnd(e)
		}
	case "reports":
		if len(e.Args) != 5 || e.Args[3] != "--from" {
			p.t.Errorf("reports asked as %q", e.Args)
			return 1
		}
		from, err := strconv.ParseInt(e.Args[4], 10, 64)
		if err != nil {
			p.t.Errorf("reports from %q: %v", e.Args[4], err)
			return 1
		}
		p.mu.Lock()
		p.reports++
		p.verbs = append(p.verbs, "reports "+e.Args[4])
		p.mu.Unlock()
		if p.reportFn != nil {
			code = p.reportFn(e, from)
		} else {
			code = p.doReport(e, from)
		}
	case "done":
		p.mu.Lock()
		p.dones++
		p.verbs = append(p.verbs, "done")
		p.mu.Unlock()
		if p.doneFn != nil {
			code = p.doneFn(e)
		} else {
			code = p.doDone(e)
		}
	default:
		p.t.Errorf("asked %q", e.Args)
		return 1
	}
	if p.after != nil {
		code = p.after(verb, code)
	}
	return code
}

func (p *followPod) doLog(e kubetest.Exec, from int64) int {
	if err := p.f.Log(from, e.Out); err != nil {
		fmt.Fprintln(e.Err, err)
		return 1
	}
	return 0
}

func (p *followPod) doEnd(e kubetest.Exec) int {
	err := p.f.End(e.Out)
	switch {
	case errors.Is(err, ErrNoEnd):
		return 3
	case err != nil:
		fmt.Fprintln(e.Err, err)
		return 1
	}
	return 0
}

func (p *followPod) doReport(e kubetest.Exec, from int64) int {
	if err := p.f.Report(from, e.Out); err != nil {
		fmt.Fprintln(e.Err, err)
		return 1
	}
	return 0
}

func (p *followPod) doDone(e kubetest.Exec) int {
	if err := p.f.Done(); err != nil {
		fmt.Fprintln(e.Err, err)
		return 1
	}
	return 0
}

func (p *followPod) said() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.verbs)
}

func (p *followPod) count(verb string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch verb {
	case "log":
		return p.logs
	case "end":
		return p.ends
	case "reports":
		return p.reports
	case "done":
		return p.dones
	}
	return 0
}

// followSetup has a cluster with a run that started and the real folders of its pod.
func followSetup(t *testing.T) (*kubetest.Cluster, *followPod, Folders, Started) {
	t.Helper()
	quick(t)
	c := aCluster(t)
	set(t, &sendWaits, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	set(t, &followWait, 5*time.Millisecond)
	set(t, &doneLimit, 2*time.Second)
	set(t, &overWait, 5*time.Millisecond)
	set(t, &overLimit, 100*time.Millisecond)
	f, _ := folders1(t)
	p := &followPod{t: t, f: f}
	onLook(c, func(int) {
		for _, j := range jobs(t) {
			if name := meta(j)["name"].(string); j["spec"].(map[string]any)["suspend"] == true {
				release(t, name)
				podIs(c, name, status{"phase": "Running", "containerStatuses": []status{running("run"), running("io")}})
			}
		}
	})
	var lines heard
	run, err := start(t, context.Background(), aStart("shop"), &lines)
	if err != nil {
		t.Fatal(err)
	}
	return c, p, f, run
}

func followWith(t *testing.T, ctx context.Context, run Started, w io.Writer, lines *heard) (*End, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return Follow(ctx, env(), run, w, lines.say, "", FollowOptions{})
}

func putLog(t *testing.T, f Folders, text string) {
	t.Helper()
	write(t, f.Out, logName, []byte(text), 0o644)
}

func appendLog(t *testing.T, f Folders, text string) {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(f.Out, logName), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func putEnd(t *testing.T, f Folders, end End) {
	t.Helper()
	raw, err := json.Marshal(end)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.Out, endName, raw, 0o644)
}

// staleRunner makes the log end with 0 without an end after the runner stops showing itself.
func staleRunner(t *testing.T, f Folders) {
	t.Helper()
	set(t, &aliveStale, 30*time.Millisecond)
	if err := touch(filepath.Join(f.Out, aliveName)); err != nil {
		t.Fatal(err)
	}
}

// Catches: a cut log that loses a byte or writes one twice, and a wait that isn't started anew after a byte.
func TestACutLogIsAskedAgainWithoutLosingAByte(t *testing.T) {
	c, p, f, run := followSetup(t)
	whole := strings.Repeat("0123456789\n", 200)
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	cuts := []int64{100, 70, 130}
	c.Cut(1, cuts[0], false)
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if n < len(cuts) {
			c.Cut(1, cuts[n], false)
		}
		return p.doLog(e, from)
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if out.String() != whole {
		t.Errorf("got %d bytes, want %d", out.Len(), len(whole))
	}
	if n := p.count("log"); n != 4 {
		t.Errorf("%d log calls, want 4", n)
	}
	if got := lines; len(got) != 3 {
		t.Errorf("said %q", got)
	}
	for _, line := range lines {
		if line != "the line is down, tries again" {
			t.Errorf("said %q", line)
		}
	}
}

// Catches: an end whose log is longer taken as complete, before the rest of the bytes came.
func TestAnEndBeforeTheLastBytesAsksForThemFirst(t *testing.T) {
	c, p, f, run := followSetup(t)
	whole := "abcdef"
	putLog(t, f, "abc")
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if n == 2 {
			putLog(t, f, whole)
		}
		return p.doLog(e, from)
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if out.String() != whole {
		t.Errorf("got %q, want %q", out.String(), whole)
	}
	if got, want := p.said(), []string{"log 0", "end", "log 3", "end", "done"}; !slices.Equal(got, want) {
		t.Errorf("asked %v, want %v", got, want)
	}
}

// Catches: a log that ends with 0 without an end ending the follow, instead of looking at the run and going on.
func TestASilentLogWithoutEndGoesOnUntilTheEndComes(t *testing.T) {
	c, p, f, run := followSetup(t)
	staleRunner(t, f)
	putLog(t, f, "first\n")
	whole := "first\nlast\n"
	wrote := false
	p.after = func(verb string, code int) int {
		if verb == "end" && code == 3 && !wrote {
			wrote = true
			appendLog(t, f, "last\n")
			putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
		}
		return code
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if out.String() != whole {
		t.Errorf("got %q, want %q", out.String(), whole)
	}
	if p.count("log") < 2 || p.count("done") != 1 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: a deleted pod waited for until the give-up, instead of its state without an end.
func TestAPodThatIsDeletedEndsWithItsState(t *testing.T) {
	c, p, _, run := followSetup(t)
	set(t, &followGiveUp, 300*time.Millisecond)
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if n != 1 {
			return p.doLog(e, from)
		}
		if _, err := e.Out.Write([]byte("some log\n")); err != nil {
			t.Error(err)
		}
		if _, err := env().Run(nil, "delete", "--raw", "/api/v1/namespaces/"+envNS+"/pods/"+run.Pod); err != nil {
			t.Error(err)
		}
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if end != nil || state != runs.Lost {
		t.Errorf("end %+v state %q", end, state)
	}
}

// Catches: a run killed for memory without an end going on as if it still ran.
func TestAnOutOfMemoryRunWithoutEndGivesItsState(t *testing.T) {
	c, p, f, run := followSetup(t)
	staleRunner(t, f)
	putLog(t, f, "boom\n")
	podIs(c, run.Job, status{"phase": "Running",
		"containerStatuses": []status{stopped("run", "OOMKilled", 137, ""), running("io")}})
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end != nil || state != runs.OutOfMemory {
		t.Errorf("end %+v state %q", end, state)
	}
	if p.count("end") != 2 || p.count("done") != 0 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: a run out of memory called lost once five newer runs that are over push it out of runs.From.
func TestARunOutOfMemoryIsNotLostBehindFiveNewerRuns(t *testing.T) {
	c, p, f, run := followSetup(t)
	staleRunner(t, f)
	putLog(t, f, "boom\n")
	podIs(c, run.Job, status{"phase": "Running",
		"containerStatuses": []status{stopped("run", "OOMKilled", 137, ""), running("io")}})
	all := jobs(t)
	for _, j := range all {
		if meta(j)["name"] == run.Job {
			meta(j)["creationTimestamp"] = "2030-01-01T09:00:00Z"
		}
	}
	for i := range 5 {
		all = append(all, map[string]any{
			"apiVersion": "batch/v1", "kind": "Job",
			"metadata": map[string]any{
				"name":              fmt.Sprintf("newer-%d", i),
				"uid":               fmt.Sprintf("newer%02d0000000", i),
				"creationTimestamp": fmt.Sprintf("2030-01-01T10:0%d:00Z", i),
				"labels":            map[string]any{kube.RunLabel: "shop"},
			},
			"status": map[string]any{"succeeded": 1},
		})
	}
	c.Jobs(envNS, all...)
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end != nil || state != runs.OutOfMemory {
		t.Errorf("end %+v state %q", end, state)
	}
}

// Catches: a log call that hangs without a byte not ended and asked again from the same byte.
func TestAQuietLogIsAskedAgain(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &quietLimit, 2*time.Second)
	putLog(t, f, "later\n")
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len("later\n"))})
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if n != 1 {
			return p.doLog(e, from)
		}
		select {
		case <-e.Gone:
		case <-time.After(20 * time.Second):
			t.Error("the quiet kubectl wasn't ended")
		}
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if out.String() != "later\n" || p.count("log") != 2 {
		t.Errorf("got %q after %v", out.String(), p.said())
	}
	if len(lines) != 0 {
		t.Errorf("said %q", lines)
	}
}

// Catches: a context that ends leaving kubectl running, or asking for the end or deleting the run.
func TestTheEndOfTheContextEndsKubectlAndDeletesNothing(t *testing.T) {
	c, p, _, run := followSetup(t)
	started := make(chan struct{})
	gone := make(chan struct{})
	var once sync.Once
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		once.Do(func() { close(started) })
		select {
		case <-e.Gone:
			close(gone)
		case <-time.After(20 * time.Second):
			t.Error("kubectl stays")
		}
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	var lines heard
	var err error
	c.OnExec(p.answer)
	finished := make(chan struct{})
	go func() {
		_, _, err = Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
		close(finished)
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("no log call")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("follow goes on")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Error("kubectl stays")
	}
	for _, call := range c.Calls() {
		if slices.Contains(strings.Fields(call), "delete") {
			t.Errorf("deleted: %q", call)
		}
		if strings.Contains(call, "offload end") || strings.Contains(call, "offload done") {
			t.Errorf("asked after ctx ended: %q", call)
		}
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write(p []byte) (int, error) { return 0, w.err }

// Catches: a line that stays down tried for ever instead of giving up with its run named.
func TestALineThatStaysDownGivesUp(t *testing.T) {
	c, p, _, run := followSetup(t)
	set(t, &followGiveUp, 2*time.Second)
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if n == 1 {
			_, _ = e.Out.Write([]byte("x"))
		}
		fmt.Fprintln(e.Err, "error: connection reset")
		return 1
	}
	c.OnExec(p.answer)
	var out bytes.Buffer
	var lines heard
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	end, state, err := Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
	if err == nil || err.Error() != "the line stays down; run "+run.ID+" goes on" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if end != nil || state != "" {
		t.Errorf("end %+v state %q", end, state)
	}
	if got := lines; !slices.Equal(got, heard{"the line is down, tries again"}) {
		t.Errorf("said %q", got)
	}
	if p.count("log") < 2 || p.count("end") != 0 || p.count("done") != 0 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: a writer that fails followed for ever, with the log asked again and again.
func TestAWriterThatFailsEndsTheFollow(t *testing.T) {
	c, p, f, run := followSetup(t)
	putLog(t, f, "one\n")
	logDone := make(chan struct{})
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		defer close(logDone)
		return p.doLog(e, from)
	}
	want := errors.New("the writer is full")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var lines heard
	c.OnExec(p.answer)
	end, state, err := Follow(ctx, env(), run, failingWriter{want}, lines.say, "", FollowOptions{})
	if !errors.Is(err, want) || end != nil || state != "" {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len("one\n"))})
	select {
	case <-logDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the log call goes on")
	}
	if p.count("end") != 0 || p.count("done") != 0 || p.count("log") != 1 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: done asked before the whole log came, never, or more than once, and a done that fails ending the follow.
func TestDoneIsAskedOnceAfterTheWholeLog(t *testing.T) {
	for name, fails := range map[string]bool{"done works": false, "done fails": true} {
		t.Run(name, func(t *testing.T) {
			c, p, f, run := followSetup(t)
			whole := "one\ntwo\n"
			putLog(t, f, "one\n")
			putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
			p.logFn = func(e kubetest.Exec, from int64, n int) int {
				if n == 2 {
					putLog(t, f, whole)
				}
				return p.doLog(e, from)
			}
			var out output
			p.doneFn = func(e kubetest.Exec) int {
				if got := int64(len(out.String())); got != int64(len(whole)) {
					t.Errorf("done after %d bytes of %d", got, len(whole))
				}
				if fails {
					fmt.Fprintln(e.Err, "no")
					return 1
				}
				return p.doDone(e)
			}
			var lines heard
			c.OnExec(p.answer)
			end, state, err := followWith(t, context.Background(), run, &out, &lines)
			if err != nil {
				t.Fatal(err)
			}
			if end == nil || end.Log != int64(len(whole)) || state != "" {
				t.Fatalf("end %+v state %q", end, state)
			}
			if out.String() != whole {
				t.Errorf("got %q, want %q", out.String(), whole)
			}
			if got, want := p.said(), []string{"log 0", "end", "log 4", "end", "done"}; !slices.Equal(got, want) {
				t.Errorf("asked %v, want %v", got, want)
			}
		})
	}
}

// Catches: a done that hangs keeping the follow from ending.
func TestADoneThatHangsEndsAtItsLimit(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &doneLimit, 2*time.Second)
	putLog(t, f, "one\n")
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len("one\n"))})
	gone := make(chan struct{})
	p.doneFn = func(e kubetest.Exec) int {
		select {
		case <-e.Gone:
			close(gone)
		case <-time.After(20 * time.Second):
			t.Error("done kubectl stays")
		}
		return 1
	}
	var out bytes.Buffer
	var lines heard
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c.OnExec(p.answer)
	end, state, err := Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("done kubectl stays")
	}
	if p.count("done") != 1 {
		t.Errorf("done %d times", p.count("done"))
	}
}

// Catches: the give-up counted from the last byte rather than from the first break of the outage.
func TestAQuietLineIsNotGivenUpAtItsFirstBreak(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &quietLimit, 100*time.Millisecond)
	set(t, &followGiveUp, 250*time.Millisecond)
	whole := "done\n"
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		switch {
		case n <= 5:
			select {
			case <-e.Gone:
			case <-time.After(20 * time.Second):
				t.Error("the quiet kubectl wasn't ended")
			}
			return 1
		case n == 6:
			_, _ = fmt.Fprintln(e.Err, "error: connection reset")
			return 1
		}
		return p.doLog(e, from)
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if out.String() != whole {
		t.Errorf("got %q, want %q", out.String(), whole)
	}
	if got := lines; !slices.Equal(got, heard{"the line is down, tries again"}) {
		t.Errorf("said %q", got)
	}
}

// Catches: a pod being deleted on a dead node followed for ever instead of giving up on the line.
func TestAPodBeingDeletedWithEveryExecFailingGivesUp(t *testing.T) {
	c, p, _, run := followSetup(t)
	set(t, &followGiveUp, 300*time.Millisecond)
	c.Pod(envNS, run.Job, func(pod map[string]any) {
		meta(pod)["deletionTimestamp"] = "2024-01-01T00:00:00Z"
	})
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		_, _ = fmt.Fprintln(e.Err, "error: container is being deleted")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
	want := "the line stays down; run " + run.ID + " goes on"
	if err == nil || err.Error() != want {
		t.Fatalf("end %+v state %q err %v out %d said %v lines %q", end, state, err, out.Len(), p.said(), lines)
	}
	if end != nil || state != "" {
		t.Errorf("end %+v state %q", end, state)
	}
	if got := lines; !slices.Equal(got, heard{"the line is down, tries again"}) {
		t.Errorf("said %q", got)
	}
	if p.count("log") < 2 || p.count("done") != 0 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: an end whose log is longer asked again back to back without a pause or a limit.
func TestAnEndThatAsksForMoreLogThanCameDoesNotSpin(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &followWait, 20*time.Millisecond)
	set(t, &shortGiveUp, 150*time.Millisecond)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: 100})
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	end, state, err := Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
	if err == nil || !strings.Contains(err.Error(), run.ID) || !strings.Contains(err.Error(), "the log stops at 0 of 100 bytes") {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if end != nil || state != "" {
		t.Errorf("end %+v state %q", end, state)
	}
	if n := p.count("log"); n > 20 {
		t.Errorf("%d log calls without a pause", n)
	}
	if p.count("done") != 0 {
		t.Errorf("done asked for a cut log: %v", p.said())
	}
}

// Catches: an end that waits for bytes its log no longer gets until io leaves after ioAfter, losing the end and the error.
func TestAnEndThatAsksForMoreLogThanCameGivesUpBeforeHoldEnds(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &followWait, 20*time.Millisecond)
	set(t, &shortGiveUp, 150*time.Millisecond)
	set(t, &followGiveUp, 5*time.Second)
	set(t, &ioAfter, 2*time.Second)
	h := hold(t, f)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: 100})
	var ioGone atomic.Bool
	go func() {
		<-h.done
		ioGone.Store(true)
		podIs(c, run.Job, status{"phase": "Running",
			"containerStatuses": []status{stopped("run", "Completed", 0, ""), stopped("io", "Completed", 0, "")}})
	}()
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if ioGone.Load() {
			fmt.Fprintln(e.Err, "error: container is not running")
			return 1
		}
		return p.doLog(e, from)
	}
	p.endFn = func(e kubetest.Exec, n int) int {
		if ioGone.Load() {
			fmt.Fprintln(e.Err, "error: container is not running")
			return 1
		}
		return p.doEnd(e)
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	end, state, err := Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
	if err == nil || !strings.Contains(err.Error(), run.ID) || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if end != nil || state != "" {
		t.Errorf("end %+v state %q", end, state)
	}
	select {
	case <-h.done:
		t.Error("io left before the log was given up")
	default:
	}
	if p.count("done") != 0 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: a pod that leaves while an end asks for more bytes giving only its state, without the incomplete log.
func TestAnEndThatAsksForMoreLogThanCameAndItsPodLeavesGivesAnError(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &shortGiveUp, 5*time.Second)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: 100})
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if n == 1 {
			return p.doLog(e, from)
		}
		if _, err := env().Run(nil, "delete", "--raw", "/api/v1/namespaces/"+envNS+"/pods/"+run.Pod); err != nil {
			t.Error(err)
		}
		fmt.Fprintln(e.Err, "error: container is not running")
		return 1
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err == nil || !strings.Contains(err.Error(), run.ID) || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if end != nil || state != "" {
		t.Errorf("end %+v state %q", end, state)
	}
	if p.count("done") != 0 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: a quiet call not ending the outage, so a later break gives up at once.
func TestAQuietCallEndsTheOutage(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &quietLimit, 200*time.Millisecond)
	set(t, &followGiveUp, 500*time.Millisecond)
	whole := "after\n"
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		switch {
		case n == 1:
			_, _ = fmt.Fprintln(e.Err, "error: connection reset")
			return 1
		case n <= 4:
			select {
			case <-e.Gone:
			case <-time.After(20 * time.Second):
				t.Error("the quiet kubectl wasn't ended")
			}
			return 1
		case n == 5:
			_, _ = fmt.Fprintln(e.Err, "error: connection reset")
			return 1
		}
		return p.doLog(e, from)
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if out.String() != whole {
		t.Errorf("got %q, want %q", out.String(), whole)
	}
	if got := lines; !slices.Equal(got, heard{"the line is down, tries again", "the line is down, tries again"}) {
		t.Errorf("said %q", got)
	}
}

// Catches: a break of the second end taken for no end, finishing with a state and a cut log.
func TestABreakOfTheSecondEndIsAskedAgain(t *testing.T) {
	c, p, f, run := followSetup(t)
	first := "first\n"
	whole := first + "last\n"
	putLog(t, f, first)
	c.Cut(1, int64(len(first)), true)
	wrote := false
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if n == 1 {
			_, _ = e.Out.Write([]byte(first))
			return 0
		}
		return p.doLog(e, from)
	}
	p.endFn = func(e kubetest.Exec, n int) int {
		switch n {
		case 1:
			return p.doEnd(e)
		case 2:
			_, _ = fmt.Fprintln(e.Err, "error: connection reset")
			return 1
		}
		return p.doEnd(e)
	}
	p.after = func(verb string, code int) int {
		if verb == "end" && code == 3 && !wrote {
			wrote = true
			appendLog(t, f, "last\n")
			putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
			podIs(c, run.Job, status{"phase": "Running",
				"containerStatuses": []status{stopped("run", "Completed", 0, ""), running("io")}})
		}
		return code
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if out.String() != whole {
		t.Errorf("got %q, want %q", out.String(), whole)
	}
	if p.count("log") != 2 || p.count("end") != 3 || p.count("done") != 1 {
		t.Errorf("asked %v", p.said())
	}
}

// hangUntilGone is a line that died without a word: nothing comes until kubectl is ended.
func hangUntilGone(t *testing.T, e kubetest.Exec) int {
	select {
	case <-e.Gone:
	case <-time.After(20 * time.Second):
		t.Error("the quiet kubectl wasn't ended")
	}
	return 1
}

// Catches: a silent call counted as time in which the log had no more, ending the follow while the pod has the rest.
func TestASilentLineIsNoProofThatTheLogIsCut(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &quietLimit, 2*time.Second)
	set(t, &shortGiveUp, 2*time.Second)
	whole := "first\nlast\n"
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	c.Cut(1, int64(len("first\n")), true)
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		switch n {
		case 2:
			return hangUntilGone(t, e)
		case 3:
			return 0
		}
		return p.doLog(e, from)
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if out.String() != whole {
		t.Errorf("got %q, want %q", out.String(), whole)
	}
	if p.count("log") != 4 || p.count("done") != 1 {
		t.Errorf("asked %v", p.said())
	}
}

// Catches: one more byte making the follow forget that an end asked for more, so a pod that leaves gives no error.
func TestAByteDoesNotForgetWhatTheEndAskedFor(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &shortGiveUp, 5*time.Second)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: 100})
	p.logFn = func(e kubetest.Exec, from int64, n int) int {
		if n == 1 {
			return p.doLog(e, from)
		}
		_, _ = e.Out.Write([]byte("x"))
		if _, err := env().Run(nil, "delete", "--raw", "/api/v1/namespaces/"+envNS+"/pods/"+run.Pod); err != nil {
			t.Error(err)
		}
		fmt.Fprintln(e.Err, "error: container is not running")
		return 1
	}
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err == nil || !strings.Contains(err.Error(), "the log stops at 1 of 100 bytes") {
		t.Fatalf("end %+v state %q err %v", end, state, err)
	}
	if end != nil || state != "" {
		t.Errorf("end %+v state %q", end, state)
	}
	if p.count("done") != 0 {
		t.Errorf("asked %v", p.said())
	}
}

func countCalls(calls []string, match func(string) bool) int {
	n := 0
	for _, call := range calls {
		if match(call) {
			n++
		}
	}
	return n
}

func isPodsLook(call string) bool { return strings.HasSuffix(call, "get -o json pods") }
func isJobsLook(call string) bool { return strings.Contains(call, "get -o json jobs -l") }

// Catches: Follow ending as soon as end.json is read while the pod still reports the command's container running,
// so that the next start of the repository is refused.
func TestTheNextBuildStartsAfterTheCommandIsNoLongerRunning(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &overWait, 2*time.Millisecond)
	set(t, &overLimit, 2*time.Second)
	whole := "done\n"
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	looks := 0
	c.Before(func(args string) string {
		if isPodsLook(args) {
			looks++
			if looks >= 3 {
				podIs(c, run.Job, status{"phase": "Running",
					"containerStatuses": []status{stopped("run", "Completed", 0, ""), running("io")}})
			}
		}
		return ""
	})
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if looks < 3 {
		t.Fatalf("follow returned after %d looks, before the container stopped", looks)
	}
	c.Before(readyHook(t, c))
	if _, err := start(t, context.Background(), aStart("shop"), &lines); err != nil {
		t.Fatalf("the next run of shop found no room: %v", err)
	}
}

// Catches: a wait after done that never ends when the status keeps saying the command runs.
func TestAStatusThatKeepsTheCommandRunningGivesUpAtTheLimit(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &overWait, 10*time.Millisecond)
	set(t, &overLimit, 500*time.Millisecond)
	whole := "done\n"
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	before := len(c.Calls())
	started := time.Now()
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	took := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	if looks := countCalls(c.Calls()[before:], isPodsLook); looks < 1 {
		t.Errorf("%d looks at the pod, want at least one", looks)
	}
	if took < overLimit/2 {
		t.Errorf("waited %s, want about %s", took, overLimit)
	}
	if took > 2*time.Second {
		t.Errorf("waited %s", took)
	}
}

// Catches: a failed look after done losing the end that was read.
func TestAFailedLookAfterDoneKeepsTheEnd(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &overLimit, time.Second)
	whole := "done\n"
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	before := len(c.Calls())
	c.Before(func(args string) string {
		if isJobsLook(args) || isPodsLook(args) {
			return "Error from server (InternalError): no"
		}
		return ""
	})
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	calls := c.Calls()[before:]
	if countCalls(calls, func(call string) bool { return isJobsLook(call) || isPodsLook(call) }) == 0 {
		t.Error("no look after done")
	}
	if len(lines) != 0 {
		t.Errorf("said %q", lines)
	}
}

// Catches: a context that ends during the wait turning the end that was read into an error.
func TestAContextThatEndsDuringTheWaitStillGivesTheEnd(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &overWait, 50*time.Millisecond)
	set(t, &overLimit, 5*time.Second)
	whole := "done\n"
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	looked := make(chan struct{})
	var once sync.Once
	c.Before(func(args string) string {
		if isPodsLook(args) {
			once.Do(func() { close(looked) })
		}
		return ""
	})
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
		end, state, err := Follow(ctx, env(), run, &out, lines.say, "", FollowOptions{})
		done <- result{end, state, err}
	}()
	select {
	case <-looked:
	case r := <-done:
		t.Fatalf("follow came back before looking at the pod: end %+v state %q err %v", r.end, r.state, r.err)
	case <-time.After(5 * time.Second):
		t.Fatal("no look after done")
	}
	cancel()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("err %v", r.err)
		}
		if r.end == nil || r.end.Log != int64(len(whole)) || r.state != "" {
			t.Fatalf("end %+v state %q", r.end, r.state)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("follow goes on after the context ended")
	}
}

// Catches: no look after done when the run is already over, or more than one look.
func TestARunThatIsOverAtOnceIsLookedAtOnce(t *testing.T) {
	c, p, f, run := followSetup(t)
	set(t, &overWait, 10*time.Millisecond)
	set(t, &overLimit, time.Second)
	whole := "done\n"
	putLog(t, f, whole)
	putEnd(t, f, End{Why: Ended, Exit: 0, Log: int64(len(whole))})
	podIs(c, run.Job, status{"phase": "Running",
		"containerStatuses": []status{stopped("run", "Completed", 0, ""), running("io")}})
	before := len(c.Calls())
	var out bytes.Buffer
	var lines heard
	c.OnExec(p.answer)
	end, state, err := followWith(t, context.Background(), run, &out, &lines)
	if err != nil {
		t.Fatal(err)
	}
	if end == nil || end.Log != int64(len(whole)) || state != "" {
		t.Fatalf("end %+v state %q", end, state)
	}
	calls := c.Calls()[before:]
	if n := countCalls(calls, isPodsLook); n != 1 {
		t.Errorf("%d looks at the pods, want 1", n)
	}
	if n := countCalls(calls, isJobsLook); n != 1 {
		t.Errorf("%d looks at the Job, want 1", n)
	}
}

// Catches: an answer with more than one object, or with words after it, taken for how the run ended.
func TestOneEndWantsOneObject(t *testing.T) {
	if end, ok := oneEnd(`{"exit":3,"log":10}`); !ok || end.Exit != 3 || end.Log != 10 {
		t.Errorf("%+v, %v", end, ok)
	}
	if end, ok := oneEnd("  \n {\"exit\":0}\n"); !ok || end == nil {
		t.Errorf("%+v, %v", end, ok)
	}
	for _, s := range []string{"", "null", "not json", "{} {}", `{"exit":0}{"exit":1}`, `{"exit":0} trailing`, `{"exit":0} {"a":1}`} {
		if end, ok := oneEnd(s); ok {
			t.Errorf("%q was taken as an end: %+v", s, end)
		}
	}
}
