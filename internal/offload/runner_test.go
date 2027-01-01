package offload

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// The test binary is also the runner and the command that it runs: only a
// process of its own can be signalled, die and have its children taken.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 {
		switch os.Args[1] {
		case "as-runner":
			asRunner(os.Args[2:])
		case "as-command":
			asCommand(os.Args[2], os.Args[3:])
		}
	}
	os.Exit(kubetest.Run(m))
}

// Catches: a helper mode of the test program that runs on without an end.
func TestHelperModesEnd(t *testing.T) {
	_, base := folders1(t)
	for _, c := range []struct {
		name string
		args []string
	}{
		{"runner", []string{"as-runner", base, "", "1h", "0", "--"}},
		{"command", []string{"as-command", "ignore"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], c.args...)
			cmd.Env = append(os.Environ(), "PLOCEUS_TEST_HELPER_END=200ms", "GORACE=atexit_sleep_ms=0")
			kubetest.EndsByKill(t, cmd)
		})
	}
}

const timesVariable = "OFFLOAD_TEST_TIMES"

// asRunner is: as-runner <base> <dir> <timeout> <strays> -- <command>...
func asRunner(args []string) {
	kubetest.EndsWithin(2 * time.Minute)
	for _, set := range strings.Fields(os.Getenv(timesVariable)) {
		name, value, _ := strings.Cut(set, "=")
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			panic(err)
		}
		if name == "logLimit" {
			logLimit = n
			continue
		}
		if name == "fileLimit" { // as a full disk
			if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: uint64(n), Max: uint64(n)}); err != nil {
				panic(err)
			}
			continue
		}
		*map[string]*time.Duration{"look": &look, "aliveEvery": &aliveEvery, "stopGrace": &stopGrace,
			"leftGrace": &leftGrace, "drainGrace": &drainGrace, "sourceWait": &sourceWait, "summaryTime": &summaryTime}[name] = time.Duration(n)
	}
	syscall.Umask(0o077)
	timeout, _ := time.ParseDuration(args[2])
	strays, _ := strconv.Atoi(args[3])
	leaveStrays(strays)
	var reports []string
	if raw := os.Getenv("OFFLOAD_TEST_REPORTS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &reports); err != nil {
			panic(err)
		}
	}
	if hold := os.Getenv("OFFLOAD_TEST_REPORT_HOLD"); hold != "" {
		d, err := time.ParseDuration(hold)
		if err != nil {
			panic(err)
		}
		marker := os.Getenv("OFFLOAD_TEST_REPORT_MARKER")
		beforeReportCopy = func(string) {
			if marker != "" {
				_ = os.WriteFile(marker, nil, 0o644)
			}
			time.Sleep(d)
		}
	}
	if hold := os.Getenv("OFFLOAD_TEST_SUMMARY_HOLD"); hold != "" {
		beforeSummary = func() { // until the file of that name is there
			_ = os.WriteFile(hold+".held", nil, 0o644)
			for !exists(hold) {
				time.Sleep(10 * time.Millisecond)
			}
		}
	}
	end, err := Run(under(args[0]), Command{Args: args[5:], Reports: reports, Dir: args[1], Timeout: timeout}, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(98)
	}
	var status syscall.WaitStatus
	if pid, _ := syscall.Wait4(-1, &status, syscall.WNOHANG, nil); strays > 0 && pid > 0 {
		os.Exit(99) // a child was left for somebody else to reap
	}
	os.Exit(end.Exit)
}

// leaveStrays starts short children that nobody waits for, as those are that
// lost their parent, and returns when all have ended.
func leaveStrays(n int) {
	if n == 0 {
		return
	}
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	for range n {
		cmd := exec.Command(os.Args[0], "as-command", "exit", "3")
		cmd.Stdout = w
		if err := cmd.Start(); err != nil {
			panic(err)
		}
	}
	w.Close()
	_, _ = io.ReadAll(r)
}

func asCommand(what string, args []string) {
	kubetest.EndsWithin(2 * time.Minute)
	self := func(attr *syscall.SysProcAttr, args ...string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], append([]string{"as-command"}, args...)...)
		cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = os.Stdout, os.Stderr, attr
		if err := cmd.Start(); err != nil {
			panic(err)
		}
		return cmd
	}
	number := func() int { n, _ := strconv.Atoi(args[0]); return n }
	signals := make(chan os.Signal, 1)
	if what == "leave" || what == "detach" {
		signal.Notify(signals, syscall.SIGUSR1)
	}
	switch what {
	case "exit":
		os.Exit(number())
	case "die":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	case "echo":
		dir, _ := os.Getwd()
		content, _ := os.ReadFile("here")
		fmt.Printf("out %s %s %s\n", filepath.Base(dir), content, os.Getenv("FROM_CONTAINER"))
		fmt.Fprintln(os.Stderr, "err")
		os.Exit(0)
	case "trap": // says which signal it got
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
		fmt.Println("pid", os.Getpid())
		fmt.Println("ready")
		fmt.Println("got", <-signals)
		os.Exit(5)
	case "parent": // of one that traps, and outlives it
		signal.Ignore(syscall.SIGTERM)
		_ = self(nil, "trap").Wait()
		os.Exit(6)
	case "ignore":
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("pid", os.Getpid())
		if len(args) > 0 {
			_ = syscall.Kill(number(), syscall.SIGUSR1)
		}
		time.Sleep(time.Hour)
	case "leave", "detach": // a child that holds the output open
		if len(args) > 0 && args[0] == "say-parent" {
			fmt.Println("parent", os.Getpid())
		}
		self(&syscall.SysProcAttr{Setsid: what == "detach"}, "ignore", strconv.Itoa(os.Getpid()))
		<-signals // once it ignores TERM and said its pid
		os.Exit(0)
	case "orphans":
		for range 30 {
			self(nil, "exit", "3")
		}
		os.Exit(number())
	case "flood":
		line := []byte(strings.Repeat("x", 1023) + "\n")
		for range number() {
			if _, err := os.Stdout.Write(line); err != nil {
				os.Exit(1)
			}
		}
		fmt.Println("the last")
		os.Exit(0)
	case "lines":
		for i := range number() {
			fmt.Println("line", i)
			time.Sleep(2 * time.Millisecond)
		}
		os.Exit(0)
	case "reports":
		for i := 1; i+1 < len(args); i += 2 {
			writeReport(args[i], []byte(args[i+1]))
		}
		os.Exit(number())
	case "reports-stay":
		writeReport(args[0], []byte(args[1]))
		fmt.Println("ready")
		time.Sleep(time.Hour)
	case "reports-big":
		size, _ := strconv.Atoi(args[1])
		x := uint32(1)
		for n := range number() {
			buf := make([]byte, size)
			for i := range buf {
				x ^= x << 13
				x ^= x >> 17
				x ^= x << 5
				buf[i] = byte(x)
			}
			writeReport(fmt.Sprintf("r%d.xml", n), buf)
		}
		os.Exit(0)
	case "takeover":
		at := filepath.Join(os.Getenv("OFFLOAD_TEST_OUT"), "reports.tar.gz")
		switch args[0] {
		case "folder":
			if err := os.MkdirAll(filepath.Join(at, "in-the-way"), 0o755); err != nil {
				panic(err)
			}
		case "link":
			if err := os.Symlink(args[1], at); err != nil {
				panic(err)
			}
		}
		writeReport(args[2], []byte(args[3]))
		os.Exit(0)
	}
	os.Exit(2)
}

func writeReport(name string, content []byte) {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(name, content, 0o644); err != nil {
		panic(err)
	}
}

func under(base string) Folders {
	return Folders{Chunks: filepath.Join(base, "chunks"), Ctl: filepath.Join(base, "ctl"),
		Work: filepath.Join(base, "work"), Out: filepath.Join(base, "out"), Termination: filepath.Join(base, "termination-log")}
}

func folders1(t *testing.T) (Folders, string) {
	t.Helper()
	base := t.TempDir()
	f := under(base)
	for _, dir := range []string{f.Chunks, f.Ctl, f.Work, f.Out} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f, base
}

// give brings a source to the run, as the three questions do it.
func give(t *testing.T, f Folders, files map[string][]byte) {
	t.Helper()
	root, m := folder(t, files)
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := f.Missing(bytes.NewReader(data), &out); err != nil {
		t.Fatal(err)
	}
	for hashes := strings.Fields(out.String()); len(hashes) > 0; {
		var b bytes.Buffer
		if hashes, err = Batch(&b, root, m, hashes); err != nil {
			t.Fatal(err)
		}
		if err := f.Receive(zipped(t, b.Bytes())); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Start(); err != nil {
		t.Fatal(err)
	}
}

// output collects what is written while the test reads it.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// eventually waits for what happens in another process or goroutine.
func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !is(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never: " + what)
		}
	}
}

type runner struct {
	t              *testing.T
	f              Folders
	cmd            *exec.Cmd
	stdout, stderr output
	done           chan struct{}
}

type how struct {
	dir          string
	timeout      time.Duration
	strays       int
	times        map[string]time.Duration
	limit        int64
	full         int64    // no file of the runner gets longer
	stdout       *os.File // of the runner, instead of one that the test reads
	reports      []string
	reportHold   time.Duration
	reportMarker string
	summaryHold  string // a file that the reading of the tests waits for
}

// run starts a runner with a command of this binary.
func run(t *testing.T, f Folders, h how, command ...string) *runner {
	t.Helper()
	return runProgram(t, f, h, append([]string{os.Args[0], "as-command"}, command...)...)
}

func runProgram(t *testing.T, f Folders, h how, command ...string) *runner {
	t.Helper()
	// The grace to stop stays long, so that a test sees what ends without KILL.
	times := map[string]time.Duration{"look": 10 * time.Millisecond, "leftGrace": 300 * time.Millisecond}
	for name, d := range h.times {
		times[name] = d
	}
	var set []string
	for name, d := range times {
		set = append(set, fmt.Sprintf("%s=%d", name, d))
	}
	if h.limit > 0 {
		set = append(set, fmt.Sprintf("logLimit=%d", h.limit))
	}
	if h.full > 0 {
		set = append(set, fmt.Sprintf("fileLimit=%d", h.full))
	}
	r := &runner{t: t, f: f, done: make(chan struct{})}
	args := append([]string{"as-runner", filepath.Dir(f.Out), h.dir, h.timeout.String(), strconv.Itoa(h.strays), "--"}, command...)
	r.cmd = exec.Command(os.Args[0], args...)
	env := append(os.Environ(), timesVariable+"="+strings.Join(set, " "), "FROM_CONTAINER=kept", "GORACE=atexit_sleep_ms=0",
		"OFFLOAD_TEST_OUT="+f.Out)
	if len(h.reports) > 0 {
		raw, err := json.Marshal(h.reports)
		if err != nil {
			t.Fatal(err)
		}
		env = append(env, "OFFLOAD_TEST_REPORTS="+string(raw))
	}
	if h.reportHold > 0 {
		env = append(env, "OFFLOAD_TEST_REPORT_HOLD="+h.reportHold.String(), "OFFLOAD_TEST_REPORT_MARKER="+h.reportMarker)
	}
	if h.summaryHold != "" {
		env = append(env, "OFFLOAD_TEST_SUMMARY_HOLD="+h.summaryHold)
	}
	r.cmd.Env = env
	r.cmd.Stdout, r.cmd.Stderr = &r.stdout, &r.stderr
	r.cmd.WaitDelay = time.Second
	if h.stdout != nil {
		r.cmd.Stdout = h.stdout
	}
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(r.done)
		_ = r.cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = r.cmd.Process.Kill()
		<-r.done
		// What a broken runner left: every command that stays says its pid.
		for _, pid := range pids(r.stdout.String()) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return r
}

func pids(said string) (all []int) {
	for line := range strings.Lines(said) {
		if number, ok := strings.CutPrefix(strings.TrimSpace(line), "pid "); ok {
			if pid, err := strconv.Atoi(number); err == nil {
				all = append(all, pid)
			}
		}
	}
	return all
}

func (r *runner) says(what string) {
	r.t.Helper()
	eventually(r.t, what+" in the output", func() bool { return strings.Contains(r.stdout.String(), what) })
}

// end waits for the runner, within less than the grace to stop, and gives end.json.
func (r *runner) end(exit int, why string) End {
	r.t.Helper()
	select {
	case <-r.done:
	case <-time.After(20 * time.Second):
		r.t.Fatalf("the run goes on: %s%s", r.stdout.String(), r.stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(r.f.Out, "end.json"))
	var end End
	if err == nil {
		err = json.Unmarshal(data, &end)
	}
	if err != nil {
		r.t.Fatalf("end.json: %v; %s", err, r.stderr.String())
	}
	if code := r.cmd.ProcessState.ExitCode(); code != exit || end.Exit != exit || end.Why != why {
		r.t.Fatalf("runner %d, end %+v, not %d %q; %s%s", code, end, exit, why, r.stdout.String(), r.stderr.String())
	}
	if end.Start.IsZero() || end.End.Before(end.Start) {
		r.t.Errorf("from %v to %v", end.Start, end.End)
	}
	if log := r.log(); int64(len(log)) != end.Log {
		r.t.Errorf("a log of %d bytes, end.json says %d", len(log), end.Log)
	}
	return end
}

func (r *runner) log() string {
	r.t.Helper()
	log, err := os.ReadFile(filepath.Join(r.f.Out, "log"))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(log)
}

func ready(t *testing.T) Folders {
	t.Helper()
	f, _ := folders1(t)
	give(t, f, map[string][]byte{"sub/here": []byte("content")})
	return f
}

// Catches: a command that starts before the source is there, outside the folder
// that was asked, without the environment of the container, one of its streams
// lost in the log or in the output of the container, files that the other
// container can't read.
func TestARunWaitsForItsSourceAndRunsTheCommandInIt(t *testing.T) {
	f, _ := folders1(t)
	r := run(t, f, how{dir: "sub"}, "echo")
	alive := filepath.Join(f.Out, "alive")
	eventually(t, "a sign of life while waiting", func() bool { _, err := os.Stat(alive); return err == nil })
	give(t, f, map[string][]byte{"sub/here": []byte("content")})
	r.end(0, Ended)
	for _, said := range []string{r.log(), r.stdout.String()} {
		if !strings.Contains(said, "out sub content kept\n") || !strings.Contains(said, "err\n") {
			t.Errorf("said %q", said)
		}
	}
	for _, name := range []string{"log", "end.json", "alive"} {
		if info, err := os.Stat(filepath.Join(f.Out, name)); err != nil || info.Mode().Perm() != 0o644 {
			t.Errorf("%s: %v %v", name, info.Mode(), err)
		}
	}
}

// Catches: the exit code of the command lost, or that of a signal.
func TestARunEndsWithTheCodeOfItsCommand(t *testing.T) {
	run(t, ready(t), how{}, "exit", "3").end(3, Ended)
	run(t, ready(t), how{}, "die").end(128+int(syscall.SIGKILL), Ended)
}

// Catches: a sign of life that stops, or that follows a link that the command
// put there.
func TestTheRunnerKeepsShowingItself(t *testing.T) {
	f := ready(t)
	r := run(t, f, how{times: map[string]time.Duration{"aliveEvery": 20 * time.Millisecond}}, "trap")
	r.says("ready")
	alive, other := filepath.Join(f.Out, "alive"), filepath.Join(t.TempDir(), "other")
	old := time.Now().Add(-time.Hour)
	if err := errors.Join(os.WriteFile(other, nil, 0o600), os.Chtimes(other, old, old), os.Remove(alive), os.Symlink(other, alive)); err != nil {
		t.Fatal(err)
	}
	var first time.Time
	eventually(t, "a file again", func() bool {
		info, err := os.Lstat(alive)
		if err == nil && info.Mode().IsRegular() {
			first = info.ModTime()
		}
		return !first.IsZero()
	})
	eventually(t, "a newer time", func() bool { info, err := os.Lstat(alive); return err == nil && info.ModTime().After(first) })
	if info, err := os.Stat(other); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("the target of the link was touched: %v", err)
	}
}

// Catches: TERM or INT that don't reach the command or what it started.
func TestASignalToTheRunnerReachesTheWholeGroup(t *testing.T) {
	for sig, c := range map[syscall.Signal]struct {
		command string
		exit    int
	}{syscall.SIGTERM: {"parent", 6}, syscall.SIGINT: {"trap", 5}} {
		r := run(t, ready(t), how{}, c.command)
		r.says("ready")
		if err := r.cmd.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		r.end(c.exit, Stopped)
		if !strings.Contains(r.log(), "got "+sig.String()) {
			t.Errorf("%v: %q", sig, r.log())
		}
	}
}

// Catches: a runner that can't be stopped while it waits for its source.
func TestARunStopsWhileItWaits(t *testing.T) {
	f, _ := folders1(t)
	r := run(t, f, how{}, "exit", "0")
	eventually(t, "a sign of life", func() bool { _, err := os.Stat(filepath.Join(f.Out, "alive")); return err == nil })
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	r.end(128+int(syscall.SIGTERM), Stopped)
}

// Catches: a runner that waits for ever for a source that nobody can call off.
func TestARunWithoutIOStopsWaiting(t *testing.T) {
	f, _ := folders1(t)
	r := run(t, f, how{times: map[string]time.Duration{"sourceWait": 200 * time.Millisecond}}, "exit", "0")
	if end := r.end(125, Failed); end.Message != "the source never came" {
		t.Errorf("%q", end.Message)
	}
}

// Catches: a command that ignores TERM and lives on past its time limit or a stop.
func TestACommandThatIgnoresTermIsKilled(t *testing.T) {
	short := map[string]time.Duration{"stopGrace": 100 * time.Millisecond}
	end := run(t, ready(t), how{timeout: 3 * time.Second, times: short}, "ignore").end(137, TimedOut)
	if d := end.End.Sub(end.Start); d < 3*time.Second {
		t.Errorf("ended after %v", d)
	}
	r := run(t, ready(t), how{times: short}, "ignore")
	r.says("pid")
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	r.end(137, Stopped)
}

// Catches: the time limit taken for another end.
func TestTheTimeLimitEndsTheCommandWithTerm(t *testing.T) {
	run(t, ready(t), how{timeout: 2 * time.Second}, "trap").end(5, TimedOut)
}

// Catches: a child in the background that keeps the run open, also one that left
// the group, or one of the group that stays alive.
func TestAChildInTheBackgroundDoesNotKeepTheRunGoing(t *testing.T) {
	for _, command := range []string{"leave", "detach"} {
		r := run(t, ready(t), how{times: map[string]time.Duration{"drainGrace": 100 * time.Millisecond}}, command)
		r.end(0, Ended)
		child := pids(r.stdout.String())
		if len(child) != 1 {
			t.Fatalf("%s said %q", command, r.stdout.String())
		}
		if command == "leave" {
			eventually(t, "the child of the group is gone", func() bool { return errors.Is(syscall.Kill(child[0], 0), syscall.ESRCH) })
		}
	}
}

// Catches: a child that lost its parent left as a zombie, or reaping that takes
// the exit code of the command.
func TestTheRunnerReapsEveryChildAndKeepsTheCodeOfItsCommand(t *testing.T) {
	for range 3 {
		run(t, ready(t), how{strays: 20}, "exit", "7").end(7, Ended)
		run(t, ready(t), how{}, "orphans", "7").end(7, Ended)
	}
}

// Catches: a log that goes on past its limit, or a command that blocks there.
func TestTheLogStopsAtItsLimitAndTheCommandGoesOn(t *testing.T) {
	r := run(t, ready(t), how{limit: 10_000}, "flood", "1000")
	r.end(0, Ended)
	want := strings.Repeat("x", 1023) + "\n"
	want = strings.Repeat(want, 10)[:10_000] + "\n[ploceus: the log stops here, at 10000 bytes]\n"
	if log := r.log(); log != want {
		t.Errorf("a log of %d bytes that ends in %q", len(log), log[max(0, len(log)-80):])
	}
	if said := r.stdout.String(); len(said) != 1000*1024+len("the last\n") {
		t.Errorf("the container said %d bytes", len(said))
	}
}

// Catches: a container whose output nobody takes any more ending the runner.
func TestAClosedOutputOfTheContainerEndsNothing(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r.Close()
	run := run(t, ready(t), how{stdout: w}, "flood", "100")
	run.end(0, Ended)
	if log := run.log(); !strings.HasSuffix(log, "the last\n") {
		t.Errorf("a log of %d bytes", len(log))
	}
}

// Catches: a log that can't be written taken for a failure of the command.
func TestAFullDiskDoesNotChangeTheCodeOfTheCommand(t *testing.T) {
	end := run(t, ready(t), how{full: 4096}, "flood", "100").end(0, Ended)
	if end.Log != 4096 || !strings.HasPrefix(end.Message, "the log couldn't be written") {
		t.Errorf("%+v", end)
	}
}

// Catches: a time limit that passes during a stop, which starts the grace again.
func TestTheTimeLimitDoesNotProlongAStop(t *testing.T) {
	r := run(t, ready(t), how{timeout: 3 * time.Second, times: map[string]time.Duration{"stopGrace": 6 * time.Second}}, "ignore")
	r.says("pid")
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	r.end(137, Stopped)
}

// Catches: a command or folder that isn't there taken for one that ran.
func TestARunThatCannotStartSaysWhy(t *testing.T) {
	for _, c := range []struct {
		dir, says string
		command   []string
	}{
		{"", `the command "no-such-program" couldn't be started`, []string{"no-such-program"}},
		{"other", `there is no folder "other" in the source`, []string{"true"}},
		{"..", `the folder ".." isn't inside the source`, []string{"true"}},
	} {
		end := runProgram(t, ready(t), how{dir: c.dir}, c.command...).end(125, Failed)
		if !strings.Contains(end.Message, c.says) {
			t.Errorf("%q, not %q", end.Message, c.says)
		}
	}
	f := ready(t)
	write(t, f.Work, "there", nil, 0o644)
	if end := run(t, f, how{}, "exit", "0").end(125, Failed); !strings.HasPrefix(end.Message, "the folder couldn't be built") {
		t.Errorf("%q", end.Message)
	}
}

func unpackReports(t *testing.T, f Folders) (Unpacked, string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.Out, reportsName))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	got, err := Unpack(bytes.NewReader(data), root)
	if err != nil {
		t.Fatal(err)
	}
	return got, dir
}

// Catches: reports packed only when the command ended with 0.
func TestAFailedCommandStillBringsItsReports(t *testing.T) {
	f := ready(t)
	end := run(t, f, how{reports: []string{"**/*.xml"}}, "reports", "7", "reports/out.xml", "failed").end(7, Ended)
	if end.Reports == nil {
		t.Fatal("no reports")
	}
	got, dir := unpackReports(t, f)
	content, err := os.ReadFile(filepath.Join(dir, "reports", "out.xml"))
	if err != nil || string(content) != "failed" || got.Files != 1 || got.Bytes != 6 {
		t.Errorf("unpacked %+v, %q %v", got, content, err)
	}
	if info, err := os.Stat(filepath.Join(f.Out, reportsName)); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("archive: %v %v", info, err)
	}
}

// Catches: reports packed only when the command didn't reach its time limit.
func TestTheTimeLimitStillBringsItsReports(t *testing.T) {
	f := ready(t)
	end := run(t, f, how{timeout: time.Second, reports: []string{"r.xml"}}, "reports-stay", "r.xml", "slow").end(143, TimedOut)
	if end.Reports == nil {
		t.Fatal("no reports")
	}
	got, dir := unpackReports(t, f)
	content, err := os.ReadFile(filepath.Join(dir, "r.xml"))
	if err != nil || string(content) != "slow" || got.Files != 1 || got.Bytes != 4 {
		t.Errorf("unpacked %+v, %q %v", got, content, err)
	}
}

// Catches: a stop that comes while a timed-out command is still ending not keeping its reports back.
func TestAStopAfterTheTimeLimitLeavesNoReports(t *testing.T) {
	f := ready(t)
	r := run(t, f, how{timeout: 300 * time.Millisecond,
		times:      map[string]time.Duration{"stopGrace": 600 * time.Millisecond},
		reports:    []string{"**/here"},
		reportHold: 4 * time.Second,
	}, "ignore")
	r.says("pid")
	time.Sleep(500 * time.Millisecond)
	began := time.Now()
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	end := r.end(137, TimedOut)
	if waited := time.Since(began); waited > 3*time.Second {
		t.Errorf("the end came after %v", waited)
	}
	if end.Reports != nil {
		t.Errorf("reports = %+v", end.Reports)
	}
	if _, err := os.Lstat(filepath.Join(f.Out, reportsName)); !os.IsNotExist(err) {
		t.Errorf("an archive was left: %v", err)
	}
}

// Catches: a stop while what is left of the command's group lingers not keeping its reports back.
func TestAStopWhileAChildLingersLeavesNoReports(t *testing.T) {
	f := ready(t)
	r := run(t, f, how{
		times:      map[string]time.Duration{"leftGrace": 2 * time.Second},
		reports:    []string{"**/here"},
		reportHold: 4 * time.Second,
	}, "leave", "say-parent")
	r.says("pid")
	r.says("parent")
	parent := 0
	for line := range strings.Lines(r.stdout.String()) {
		if number, ok := strings.CutPrefix(strings.TrimSpace(line), "parent "); ok {
			parent, _ = strconv.Atoi(number)
		}
	}
	if parent == 0 {
		t.Fatalf("no parent pid in %q", r.stdout.String())
	}
	eventually(t, "the command to be reaped", func() bool {
		return errors.Is(syscall.Kill(parent, 0), syscall.ESRCH)
	})
	began := time.Now()
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	end := r.end(0, Ended)
	if waited := time.Since(began); waited > 3*time.Second {
		t.Errorf("the end came after %v", waited)
	}
	if end.Reports != nil {
		t.Errorf("reports = %+v", end.Reports)
	}
	if _, err := os.Lstat(filepath.Join(f.Out, reportsName)); !os.IsNotExist(err) {
		t.Errorf("an archive was left: %v", err)
	}
}

// Catches: a stop during the packing waited for or taken for the end of the command.
func TestAStopDuringPackingLeavesNoReportsAndStillWritesTheEnd(t *testing.T) {
	f := ready(t)
	marker := filepath.Join(t.TempDir(), "packing")
	r := run(t, f, how{reports: []string{"**/*.xml"}, reportHold: 5 * time.Second, reportMarker: marker},
		"reports", "0", "r.xml", "body")
	eventually(t, "the packing to begin", func() bool { _, err := os.Stat(marker); return err == nil })
	began := time.Now()
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	end := r.end(0, Ended)
	if waited := time.Since(began); waited > 2*time.Second {
		t.Errorf("the end came after %v", waited)
	}
	if end.Reports != nil {
		t.Error("reports after a stop")
	}
	if _, err := os.Lstat(filepath.Join(f.Out, reportsName)); !os.IsNotExist(err) {
		t.Errorf("an archive was left: %v", err)
	}
}

// Catches: a sign of life that stops while the reports are packed.
func TestTheSignOfLifeGoesOnWhileReportsArePacked(t *testing.T) {
	f := ready(t)
	marker := filepath.Join(t.TempDir(), "packing")
	r := run(t, f, how{reports: []string{"**/*.xml"}, reportHold: 700 * time.Millisecond, reportMarker: marker,
		times: map[string]time.Duration{"aliveEvery": 20 * time.Millisecond}},
		"reports", "0", "r.xml", "body")
	eventually(t, "the packing to begin", func() bool { _, err := os.Stat(marker); return err == nil })
	alive := filepath.Join(f.Out, aliveName)
	before, err := os.Stat(alive)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "a newer sign of life while packing", func() bool {
		info, err := os.Stat(alive)
		return err == nil && info.ModTime().After(before.ModTime())
	})
	if end := r.end(0, Ended); end.Reports == nil {
		t.Error("no reports")
	}
}

// Catches: a sum and a size not taken from the bytes written into the archive.
func TestReportsSizeAndSumAreOfTheWrittenArchive(t *testing.T) {
	f := ready(t)
	end := run(t, f, how{reports: []string{"**/*.xml"}}, "reports", "0", "r.xml", "abc").end(0, Ended)
	if end.Reports == nil {
		t.Fatal("no reports")
	}
	data, err := os.ReadFile(filepath.Join(f.Out, reportsName))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	want := Reports{Size: int64(len(data)), Sum: hex.EncodeToString(sum[:]), Files: 1, Skipped: 0, Incomplete: false}
	if *end.Reports != want {
		t.Errorf("reports = %+v, want %+v", *end.Reports, want)
	}
}

// Catches: no archive made when no file matched, or a report counted that didn't match.
func TestNoMatchingReportStillMakesAnArchive(t *testing.T) {
	f := ready(t)
	end := run(t, f, how{reports: []string{"none.xml"}}, "exit", "0").end(0, Ended)
	if end.Reports == nil || end.Reports.Files != 0 {
		t.Fatalf("reports = %+v", end.Reports)
	}
	got, _ := unpackReports(t, f)
	if got.Files != 0 {
		t.Errorf("unpacked %+v", got)
	}
}

// Catches: the folder or link that the command left as reports.tar.gz believed or followed.
func TestTheCommandsOwnReportsArchiveIsReplaced(t *testing.T) {
	for _, kind := range []string{"folder", "link"} {
		t.Run(kind, func(t *testing.T) {
			f := ready(t)
			outsideDir := t.TempDir()
			write(t, outsideDir, "outside.txt", []byte("keep"), 0o644)
			outside := filepath.Join(outsideDir, "outside.txt")
			end := run(t, f, how{reports: []string{"**/*.xml"}}, "takeover", kind, outside, "r.xml", "content").end(0, Ended)
			if end.Reports == nil {
				t.Fatal("no reports")
			}
			info, err := os.Lstat(filepath.Join(f.Out, reportsName))
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
				t.Errorf("archive: %v %v", info, err)
			}
			if content, err := os.ReadFile(outside); err != nil || string(content) != "keep" {
				t.Errorf("outside changed: %q %v", content, err)
			}
			got, dir := unpackReports(t, f)
			content, err := os.ReadFile(filepath.Join(dir, "r.xml"))
			if err != nil || string(content) != "content" || got.Files != 1 {
				t.Errorf("unpacked %+v, %q %v", got, content, err)
			}
		})
	}
}

// Catches: a run without patterns that makes reports or changes end.json.
func TestARunWithoutPatternsHasNoReports(t *testing.T) {
	f := ready(t)
	end := run(t, f, how{}, "exit", "0").end(0, Ended)
	if end.Reports != nil {
		t.Errorf("reports = %+v", end.Reports)
	}
	data, err := os.ReadFile(filepath.Join(f.Out, endName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(`"reports"`)) {
		t.Errorf("end.json has reports: %s", data)
	}
	if _, err := os.Lstat(filepath.Join(f.Out, reportsName)); !os.IsNotExist(err) {
		t.Errorf("an archive was made: %v", err)
	}
}

// Catches: a full disk while packing that changes the exit code, leaves an archive, or says nothing.
func TestFailedPackingLeavesNoArchiveAndNoReportsButSaysWhy(t *testing.T) {
	f := ready(t)
	end := run(t, f, how{full: 1024, reports: []string{"**/*.xml"}}, "reports-big", "3", "800").end(0, Ended)
	if end.Reports != nil {
		t.Errorf("reports = %+v", end.Reports)
	}
	if end.Message == "" || !strings.Contains(end.Message, "reports") {
		t.Errorf("message %q", end.Message)
	}
	if _, err := os.Lstat(filepath.Join(f.Out, reportsName)); !os.IsNotExist(err) {
		t.Errorf("an archive was left: %v", err)
	}
}
