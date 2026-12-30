package kubetest

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// running makes a Job with one pod, moves that pod on as a test does, and gives its name.
func running(t *testing.T, c *Cluster, ns, name string) string {
	t.Helper()
	c.Environment(ns, time.Hour, nil)
	if _, err := put(t, ns, aJob(name, released)); err != nil {
		t.Fatal(err)
	}
	c.Pod(ns, name, func(pod map[string]any) { above(pod, "status")["phase"] = "Running" })
	pod := aPod(t, ns, name)
	if pod == nil {
		t.Fatal("the Job has no pod")
	}
	return said(pod, "metadata", "name")
}

// kubectl runs the kubectl of the test and gives what it wrote and how it ended.
func kubectl(t *testing.T, args ...string) (out, errs string, code int) {
	t.Helper()
	cmd := exec.Command("kubectl", args...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	var is *exec.ExitError
	switch {
	case errors.As(err, &is):
		code = is.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return o.String(), e.String(), code
}

// nextLine reads one line of what the kubectl of the test wrote, and gives up when nothing comes: a stream
// that waits for the whole call would else stand here.
func nextLine(r *bufio.Reader) (string, error) {
	type line struct {
		s   string
		err error
	}
	coming := make(chan line, 1)
	go func() {
		s, err := r.ReadString('\n')
		coming <- line{s, err}
	}()
	select {
	case got := <-coming:
		return got.s, got.err
	case <-time.After(10 * time.Second):
		return "", errors.New("nothing came")
	}
}

// Catches: the exit code of an exec that is lost, and what it wrote to stderr.
func TestAnExecEndsWithItsCodeAndItsWords(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	c.OnExec(func(e Exec) int {
		if e.NS != "alpha" || e.Pod != pod || e.Container != "run" || !slices.Equal(e.Args, []string{"true"}) {
			t.Errorf("what an exec is asked with: %+v", e)
		}
		fmt.Fprint(e.Out, "what it printed\n")
		fmt.Fprint(e.Err, "what it complained\n")
		return 3
	})
	out, errs, code := kubectl(t, "-n", "alpha", "exec", pod, "-c", "run", "--", "true")
	if code != 3 {
		t.Errorf("the exit code of an exec: %d", code)
	}
	if out != "what it printed\n" {
		t.Errorf("what an exec printed: %q", out)
	}
	if errs != "what it complained\ncommand terminated with exit code 3\n" {
		t.Errorf("what an exec complained of: %q", errs)
	}
	if calls := c.Calls(); !slices.ContainsFunc(calls, func(s string) bool {
		return strings.Contains(s, "exec "+pod+" -c run -- true")
	}) {
		t.Errorf("Calls without the exec: %v", calls)
	}
}

// Catches: an exec that is carried out for a pod that isn't there or doesn't run.
func TestAnExecOfAPodThatDoesntRunIsRefused(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	if _, err := put(t, "alpha", aJob("run-1", released)); err != nil {
		t.Fatal(err)
	}
	pod := said(aPod(t, "alpha", "run-1"), "metadata", "name")
	called := false
	c.OnExec(func(e Exec) int {
		called = true
		return 0
	})
	_, errs, code := kubectl(t, "-n", "alpha", "exec", "there-is-no-such", "--", "pwd")
	if code != 1 || !strings.Contains(errs, `Error from server (NotFound): pods "there-is-no-such" not found`) {
		t.Errorf("an exec of a pod that isn't there: %d %q", code, errs)
	}
	_, errs, code = kubectl(t, "-n", "alpha", "exec", pod, "-c", "run", "--", "pwd")
	if code != 1 || !strings.Contains(errs, `unable to upgrade connection: container not found ("run")`) {
		t.Errorf("an exec of a pod that doesn't run: %d %q", code, errs)
	}
	if called {
		t.Error("the function was called for a pod that isn't running")
	}
}

// Catches: an exec that waits for input nobody was asked to send.
func TestAnExecWithoutInputIsAskedForNone(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	c.OnExec(func(e Exec) int {
		if n, err := e.In.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Errorf("the input of an exec without -i: %d, %v", n, err)
		}
		return 0
	})
	if _, errs, code := kubectl(t, "-n", "alpha", "exec", pod, "-c", "run", "--", "true"); code != 0 || errs != "" {
		t.Errorf("an exec without -i: %q, %d", errs, code)
	}
}

// Catches: output that only comes when the function is through.
func TestAnExecCarriesBothWaysAsTheyCome(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	c.OnExec(func(e Exec) int {
		fmt.Fprintln(e.Out, "ready")
		buf := make([]byte, 2)
		if _, err := io.ReadFull(e.In, buf); err != nil {
			t.Errorf("the input never came: %v", err)
			return 1
		}
		fmt.Fprintf(e.Out, "got %s\n", buf)
		return 0
	})
	cmd := exec.Command("kubectl", "-n", "alpha", "exec", "-i", pod, "-c", "run", "--", "cat")
	pipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var errs bytes.Buffer
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(out)
	// The first line has to be there before anything is sent: the function waits for input after it.
	first, err := nextLine(r)
	if err != nil || first != "ready\n" {
		t.Fatalf("the first output of an exec: %q, %v", first, err)
	}
	if _, err := pipe.Write([]byte("go")); err != nil {
		t.Fatal(err)
	}
	second, err := nextLine(r)
	if err != nil || second != "got go\n" {
		t.Errorf("what an exec answered its input with: %q, %v", second, err)
	}
	pipe.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("%v: %s", err, errs.String())
	}
}

// Catches: a cut stream that looks whole to the caller, of output and of input.
func TestACutOfTheLineEndsAnExec(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	c.OnExec(func(e Exec) int {
		fmt.Fprint(e.Out, "first second")
		select { // the line went, so this exec is through although the function isn't
		case <-e.Gone:
		case <-time.After(10 * time.Second):
			return 9
		}
		return 0
	})
	c.Cut(1, 5, false)
	out, errs, code := kubectl(t, "-n", "alpha", "exec", pod, "-c", "run", "--", "sh")
	if out != "first" || code != 1 || errs != "error: unexpected EOF\n" {
		t.Errorf("a line cut after 5 bytes: %q, %q, %d", out, errs, code)
	}
	c.Cut(1, 5, true)
	out, errs, code = kubectl(t, "-n", "alpha", "exec", pod, "-c", "run", "--", "sh")
	if out != "first" || code != 0 || errs != "" {
		t.Errorf("a quiet cut: %q, %q, %d", out, errs, code)
	}
}

// Catches: a line that is set to go at the last byte of the output, or before the first, and stays whole.
func TestACutAtTheEndsOfTheOutput(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	for _, k := range []struct {
		name, says string
		after      int64
		quiet      bool
		waits      bool
	}{
		{"all of it", "first second", 12, false, false},
		{"all of it, quiet", "first second", 12, true, true},
		{"all of it, with a function that goes on", "first second", 12, false, true},
		{"before anything, with nothing said", "", 0, false, false},
		{"before anything, with a function that goes on", "", 0, false, true},
	} {
		c.OnExec(func(e Exec) int {
			if k.says != "" { // a write of nothing would cut too
				fmt.Fprint(e.Out, k.says)
			}
			if k.waits {
				select {
				case <-e.Gone:
				case <-time.After(10 * time.Second):
					return 9
				}
			}
			return 0
		})
		c.Cut(1, k.after, k.quiet)
		out, errs, code := kubectl(t, "-n", "alpha", "exec", pod, "-c", "run", "--", "sh")
		wantErrs, wantCode := "error: unexpected EOF\n", 1
		if k.quiet {
			wantErrs, wantCode = "", 0
		}
		if out != k.says || errs != wantErrs || code != wantCode {
			t.Errorf("cut %s: %q, %q, %d", k.name, out, errs, code)
		}
	}
}

// Catches: a line that is set to go before the first byte of input, under a function that never reads.
func TestACutBeforeTheInput(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	c.OnExec(func(e Exec) int { return 0 })
	c.CutInput(1, 0)
	_, errs, code := kubectl(t, "-n", "alpha", "exec", "-i", pod, "-c", "run", "--", "cat")
	if code != 1 || errs != "error: unexpected EOF\n" {
		t.Errorf("a line cut before the input: %q, %d", errs, code)
	}
}

// unread starts an exec with more input than fits on its way to a function that reads none of it, and
// returns once that input had the time to pile up.
func unread(t *testing.T, pod string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("kubectl", "-n", "alpha", "exec", "-i", pod, "-c", "run", "--", "cat")
	cmd.Stdin = bytes.NewReader(make([]byte, 1<<20))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := nextLine(bufio.NewReader(out)); err != nil || line != "up\n" {
		t.Fatalf("an exec that never started: %q, %v", line, err)
	}
	time.Sleep(500 * time.Millisecond)
	return cmd
}

// Catches: Gone that stays open when the caller is killed, or the test ends, while input waits unread.
func TestGoneClosesWhileInputWaitsUnread(t *testing.T) {
	deaf := func(through chan struct{}) func(Exec) int {
		return func(e Exec) int {
			fmt.Fprintln(e.Out, "up")
			<-e.Gone
			close(through)
			return 0
		}
	}
	wait := func(t *testing.T, through chan struct{}) {
		t.Helper()
		select {
		case <-through:
		case <-time.After(10 * time.Second):
			t.Error("Gone stayed open")
		}
	}
	t.Run("the caller is killed", func(t *testing.T) {
		c := Fake(t)
		pod := running(t, c, "alpha", "run-1")
		through := make(chan struct{})
		c.OnExec(deaf(through))
		cmd := unread(t, pod)
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		cmd.Wait()
		wait(t, through)
	})
	through := make(chan struct{})
	t.Run("the test ends", func(t *testing.T) {
		c := Fake(t)
		pod := running(t, c, "alpha", "run-1")
		c.OnExec(deaf(through))
		unread(t, pod)
	})
	wait(t, through)
}

// stalled starts an exec whose caller reads no output yet, and gives the two ends the caller holds. An exec that
// still goes on after 20 seconds is killed, so that a test which would hang fails.
func stalled(t *testing.T, pod string) (cmd *exec.Cmd, in io.WriteCloser, out io.Reader, errs *bytes.Buffer) {
	t.Helper()
	cmd = exec.Command("kubectl", "-n", "alpha", "exec", "-i", pod, "-c", "run", "--", "cat")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err = cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	errs = &bytes.Buffer{}
	cmd.Stderr = errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	late := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
	t.Cleanup(func() { late.Stop() })
	return cmd, in, out, errs
}

// pour writes n bytes piece by piece: one that is written at once would reach the kubectl of the test whole.
func pour(w io.Writer, n int) {
	for piece := make([]byte, 32<<10); n > 0; n -= len(piece) {
		if _, err := w.Write(piece); err != nil {
			return
		}
	}
}

// Catches: input that stops while output waits to be read.
func TestInputGoesOnWhileOutputWaitsUnread(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	const sent, said = 8 << 20, 4 << 20
	through := make(chan int64, 1)
	c.OnExec(func(e Exec) int {
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			pour(e.Out, said)
		}()
		n, _ := io.Copy(io.Discard, e.In)
		<-wrote
		through <- n
		return 0
	})
	cmd, in, out, errs := stalled(t, pod)
	if _, err := in.Write(make([]byte, sent)); err != nil {
		t.Fatalf("input stood still while output waited: %v", err)
	}
	in.Close()
	if n, err := io.Copy(io.Discard, out); n != said || err != nil {
		t.Errorf("the caller read %d of the output, %v", n, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("%v: %s", err, errs)
	}
	if n := <-through; n != sent {
		t.Errorf("the function read %d of the input", n)
	}
}

// Catches: a cut of the input that waits until the output is read.
func TestACutOfTheInputDoesntWaitForTheOutput(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	gone := make(chan bool, 1)
	c.OnExec(func(e Exec) int {
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			pour(e.Out, 4<<20)
		}()
		time.Sleep(500 * time.Millisecond) // the output fills everything on its way
		go func() { _, _ = io.Copy(io.Discard, e.In) }()
		select {
		case <-e.Gone:
			gone <- true
		case <-time.After(10 * time.Second):
			gone <- false
		}
		<-wrote
		return 0
	})
	c.CutInput(1, 5)
	cmd, in, out, errs := stalled(t, pod)
	if _, err := in.Write([]byte("abcdefghij")); err != nil {
		t.Fatal(err)
	}
	if !<-gone {
		t.Error("Gone stayed open while output waited")
	}
	_, _ = io.Copy(io.Discard, out)
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 1 || errs.String() != "error: unexpected EOF\n" {
		t.Errorf("the caller of a cut input: %q, %d", errs, code)
	}
}

// Catches: an input that looks whole after its line went.
func TestACutOfTheInputEndsAnExec(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	through := make(chan string, 1)
	c.OnExec(func(e Exec) int {
		all, err := io.ReadAll(e.In)
		through <- fmt.Sprintf("%q %v", all, err)
		return 0
	})
	c.CutInput(1, 5)
	cmd := exec.Command("kubectl", "-n", "alpha", "exec", "-i", pod, "-c", "run", "--", "cat")
	pipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := pipe.Write([]byte("abcdefghij")); err != nil {
		t.Fatal(err)
	}
	pipe.Close()
	err = cmd.Wait()
	var is *exec.ExitError
	if !errors.As(err, &is) || is.ExitCode() != 1 {
		t.Errorf("the caller of a cut input: %v", err)
	}
	if out.String() != "" || errs.String() != "error: unexpected EOF\n" {
		t.Errorf("what a cut input left behind: %q, %q", out.String(), errs.String())
	}
	if got := <-through; got != `"abcde" unexpected EOF` {
		t.Errorf("what the function read of a cut input: %s", got)
	}
}

// Catches: Gone that stays open when the kubectl of the test is killed.
func TestGoneClosesWhenTheCallerIsKilled(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	through := make(chan struct{})
	c.OnExec(func(e Exec) int {
		fmt.Fprintln(e.Out, "up")
		<-e.Gone
		close(through)
		return 0
	})
	cmd := exec.Command("kubectl", "-n", "alpha", "exec", pod, "-c", "run", "--", "sh")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := nextLine(bufio.NewReader(out)); err != nil || line != "up\n" {
		t.Fatalf("an exec that never started: %q, %v", line, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	select {
	case <-through:
	case <-time.After(10 * time.Second):
		t.Error("Gone stayed open when the caller was killed")
	}
}

// Catches: an exec that goes on after the test that started it is through.
func TestAnExecEndsWhenItsTestIsThrough(t *testing.T) {
	through := make(chan struct{})
	t.Run("one of its own", func(t *testing.T) {
		c := Fake(t)
		pod := running(t, c, "alpha", "run-1")
		c.OnExec(func(e Exec) int {
			fmt.Fprintln(e.Out, "up")
			<-e.Gone
			close(through)
			return 0
		})
		cmd := exec.Command("kubectl", "-n", "alpha", "exec", pod, "-c", "run", "--", "sh")
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if line, err := nextLine(bufio.NewReader(out)); err != nil || line != "up\n" {
			t.Fatalf("an exec that never started: %q, %v", line, err)
		}
		// The test is through with the exec while it goes on: no wait, no kill.
	})
	select {
	case <-through:
	case <-time.After(10 * time.Second):
		t.Error("the exec went on after its test was through")
	}
}

// Catches: two execs that wait for each other.
func TestTwoExecsGoOnAtTheSameTime(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	var mu sync.Mutex
	var came int
	both := make(chan struct{})
	c.OnExec(func(e Exec) int {
		fmt.Fprintln(e.Out, "up")
		mu.Lock()
		came++
		if came == 2 {
			close(both)
		}
		mu.Unlock()
		select {
		case <-both:
		case <-time.After(10 * time.Second):
			return 7 // it stood alone
		}
		return 0
	})
	var going []*exec.Cmd
	for range 2 {
		cmd := exec.Command("kubectl", "-n", "alpha", "exec", pod, "-c", "run", "--", "sh")
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var errs bytes.Buffer
		cmd.Stderr = &errs
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if line, err := nextLine(bufio.NewReader(out)); err != nil || line != "up\n" {
			t.Fatalf("an exec that never started: %q, %v", line, err)
		}
		going = append(going, cmd)
	}
	for _, cmd := range going {
		if err := cmd.Wait(); err != nil {
			t.Errorf("two execs side by side: %v", err)
		}
	}
}

// Catches: input that is kept whole in memory instead of read as it comes.
func TestFiftyMegabytesOfInputGoOneReadAtATime(t *testing.T) {
	c := Fake(t)
	pod := running(t, c, "alpha", "run-1")
	type seen struct {
		all, reads, largest int
	}
	through := make(chan seen, 1)
	c.OnExec(func(e Exec) int {
		got := seen{}
		buf := make([]byte, 32<<10)
		for {
			n, err := e.In.Read(buf)
			got.all += n
			got.reads++
			got.largest = max(got.largest, n)
			if got.reads == 1 {
				time.Sleep(500 * time.Millisecond) // what comes while nobody reads has to wait
			}
			if err != nil {
				break
			}
		}
		through <- got
		return 0
	})
	cmd := exec.Command("kubectl", "-n", "alpha", "exec", "-i", pod, "-c", "run", "--", "cat")
	pipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	chunk := make([]byte, 1<<20)
	for range 50 {
		if _, err := pipe.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	pipe.Close()
	runtime.GC()
	runtime.ReadMemStats(&after)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	got, grown := <-through, int64(after.HeapAlloc)-int64(before.HeapAlloc)
	if got.all != 50<<20 {
		t.Errorf("the function read %d of the input", got.all)
	}
	if got.largest > 32<<10 || got.reads < 100 {
		t.Errorf("%d bytes in %d reads, the largest %d", got.all, got.reads, got.largest)
	}
	if grown > 16<<20 {
		t.Errorf("the fake kept %d bytes of the input in memory", grown)
	}
}
