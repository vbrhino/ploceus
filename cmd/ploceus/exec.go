package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/checkout"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/offload"
	"github.com/vbrhino/ploceus/internal/runs"
)

// execOptions are the flags of ploceus exec, with the command after --.
type execOptions struct {
	NS      string
	Image   string
	Memory  string
	CPU     string
	Timeout time.Duration
	Given   map[string]bool
	Include []string
	Reports []string
	Out     string
	Wake    bool
	Command []string

	signals <-chan os.Signal
}

// stopLimit is how long the log goes on after the first signal while the command stops: the command gets TERM and
// 30 s. A variable, so that a test can lower it.
var stopLimit = 40 * time.Second

// runExec runs exec with the signals of a person: Ctrl-C and TERM ask it to stop the run.
func runExec(out, errs io.Writer, o execOptions) error {
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	o.signals = sigs
	return execCommand(context.Background(), out, errs, o)
}

// gate drops what comes after it closes, and closing doesn't wait for a write that is under way: a goroutine of
// the log can outlive the command and block on its writer.
type gate struct {
	mu      sync.Mutex
	writeMu sync.Mutex
	w       io.Writer
	closed  bool
}

func (g *gate) Write(p []byte) (int, error) {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return len(p), nil
	}
	g.mu.Unlock()
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return len(p), nil
	}
	return g.w.Write(p)
}

func (g *gate) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// stopSignal says whether sig asks a run to stop.
func stopSignal(sig os.Signal) bool { return sig == os.Interrupt || sig == syscall.SIGTERM }

// signalCode is what a shell gives a command stopped by sig.
func signalCode(sig os.Signal) int {
	if sig == syscall.SIGTERM {
		return 143
	}
	return 130
}

type stoppedBy struct{ code int }

// waitSignal runs f while listening for a stop signal. The first cancels the context and is kept in first;
// second says that another signal came before f was done.
func waitSignal[T any](cancel context.CancelCauseFunc, sigs <-chan os.Signal, first **stoppedBy, f func() T) (T, bool) {
	done := make(chan T, 1)
	go func() { done <- f() }()
	for {
		select {
		case v := <-done:
			return v, false
		case sg := <-sigs:
			if !stopSignal(sg) {
				continue
			}
			if *first == nil {
				*first = &stoppedBy{code: signalCode(sg)}
				cancel(context.Canceled)
				continue
			}
			var zero T
			return zero, true
		}
	}
}

// pendingSignal takes a stop signal that is already waiting without blocking. second says it came after the first.
func pendingSignal(sigs <-chan os.Signal, first **stoppedBy, cancel context.CancelCauseFunc) (second bool) {
	for {
		select {
		case sg := <-sigs:
			if !stopSignal(sg) {
				continue
			}
			if *first == nil {
				*first = &stoppedBy{code: signalCode(sg)}
				cancel(context.Canceled)
			} else {
				return true
			}
		default:
			return false
		}
	}
}

// execCommand runs a command in the environment, with the working copy sent to its pod.
func execCommand(ctx context.Context, out, errs io.Writer, o execOptions) error {
	if out == nil {
		out = io.Discard
	}
	if errs == nil {
		errs = io.Discard
	}
	gout, gerrs := &gate{w: out}, &gate{w: errs}
	defer gout.close()
	defer gerrs.close()
	out, errs = gout, gerrs
	fail := func(err error) error {
		fmt.Fprintln(errs, "error:", err)
		return exitCode(125)
	}
	if len(o.Command) == 0 {
		return fail(errors.New("ploceus exec needs a command after --"))
	}
	root, err := checkout.RepoRoot("")
	if err != nil {
		return fail(err)
	}
	file, err := deploy.ExecOf(root)
	if err != nil {
		return fail(err)
	}
	cfg, err := mergeExec(file, o)
	if err != nil {
		return fail(err)
	}
	if cfg.Image == "" {
		return fail(errors.New("name the image that the command runs in: --image maven:3-eclipse-temurin-21, or exec.image in ploceus.yaml"))
	}
	reportsTo, err := outFolder(cfg.Reports, o)
	if err != nil {
		return fail(err)
	}
	k, err := kube.Developer(o.NS)
	if err != nil {
		return fail(err)
	}
	src, err := offload.Read(".", o.Include)
	if err != nil {
		return fail(err)
	}
	srcClosed := false
	defer func() {
		if !srcClosed {
			_ = src.Close()
		}
	}()
	left := &leftList{w: errs, seen: map[string]bool{}}
	left.print(src.Left)
	dir, err := dirFromRoot(root)
	if err != nil {
		return fail(err)
	}
	s := offload.Settings{
		Repo:    deploy.Name(root),
		Command: o.Command,
		Dir:     dir,
		Image:   cfg.Image,
		Memory:  cfg.Memory,
		CPU:     cfg.CPU,
		Timeout: cfg.Timeout,
		Who:     userName(),
		Reports: cfg.Reports,
	}
	first, code, stop, err := beforeLaunch(ctx, k, errs, o)
	if stop {
		return exitCode(code)
	}
	if err != nil {
		return fail(err)
	}
	say := func(line string) { fmt.Fprintln(errs, kube.OneLine(line, 600)) }
	launchCtx, cancelLaunch := context.WithCancelCause(ctx)
	defer cancelLaunch(nil)
	type launchResult struct {
		run offload.Started
		err error
	}
	launchDone := make(chan launchResult, 1)
	go func() {
		run, err := offload.Launch(launchCtx, k, s, src, say)
		launchDone <- launchResult{run, err}
	}()
	var launched launchResult
	for launching := true; launching; {
		select {
		case launched = <-launchDone:
			launching = false
		case sg := <-o.signals:
			if !stopSignal(sg) {
				continue
			}
			if first == nil {
				first = &stoppedBy{code: signalCode(sg)}
				cancelLaunch(context.Canceled)
				continue
			}
			fmt.Fprintf(errs, "a run may be left in %s\n", o.NS)
			srcClosed = true
			go func() { <-launchDone; _ = src.Close() }()
			return exitCode(first.code)
		}
	}
	left.print(src.Left)
	run, err := launched.run, launched.err
	if err != nil {
		if code, ok := launchError(ctx, errs, err, first); ok {
			return exitCode(code)
		}
		return fail(startAgain(err))
	}
	fmt.Fprintf(errs, "run %s in %s\n", run.ID, o.NS)
	folder := newRunFolder(o.NS, run.ID, say)
	defer folder.close()
	err = followRun(ctx, k, run, s, folder.alongside(out), errs, say, first, o.signals, o.NS, folder.reports(cfg.Reports, reportsTo))
	folder.sayLog(errs)
	return err
}

// beforeLaunch checks whether the environment sleeps and wakes it when asked, listening for signals meanwhile.
// stop says that a signal or the end of ctx ended the command with code; first is the signal when there was one.
func beforeLaunch(ctx context.Context, k kube.Cluster, errs io.Writer, o execOptions) (first *stoppedBy, code int, stop bool, err error) {
	earlyCtx, cancelEarly := context.WithCancelCause(ctx)
	defer cancelEarly(nil)
	ak := k
	ak.Context = earlyCtx
	type asleepResult struct {
		asleep bool
		err    error
	}
	ar, second := waitSignal(cancelEarly, o.signals, &first, func() asleepResult {
		sleeps, err := offload.Asleep(ak)
		return asleepResult{asleep: sleeps, err: err}
	})
	if !second {
		second = pendingSignal(o.signals, &first, cancelEarly)
	}
	if second || first != nil {
		return first, first.code, true, nil
	}
	if ctx.Err() != nil {
		return nil, stoppedCode(ctx), true, nil
	}
	if ar.err != nil {
		fmt.Fprintf(errs, "can't tell whether the environment sleeps: %s\n", kube.OneLine(ar.err.Error(), 600))
	} else if ar.asleep {
		if o.Wake {
			werr, second := waitSignal(cancelEarly, o.signals, &first, func() error {
				return offload.Wake(earlyCtx, k, errs)
			})
			if !second {
				second = pendingSignal(o.signals, &first, cancelEarly)
			}
			if second || first != nil {
				return first, first.code, true, nil
			}
			if werr != nil {
				if ctx.Err() != nil {
					return nil, stoppedCode(ctx), true, nil
				}
				return nil, 0, false, werr
			}
		} else {
			fmt.Fprintln(errs, "this environment sleeps, so its services don't answer; --wake wakes it first")
		}
	}
	second = pendingSignal(o.signals, &first, cancelEarly)
	if second || first != nil {
		return first, first.code, true, nil
	}
	return first, 0, false, nil
}

// launchError gives the exit code of a Launch that failed after a signal or the end of ctx, and says
// what it knows of a Job that may be left. ok is false for an ordinary failure.
func launchError(ctx context.Context, errs io.Writer, err error, first *stoppedBy) (code int, ok bool) {
	if first == nil && ctx.Err() == nil {
		return 0, false
	}
	var left offload.Left
	if errors.As(err, &left) {
		fmt.Fprintln(errs, "error:", err)
	}
	if first != nil {
		return first.code, true
	}
	return stoppedCode(ctx), true
}

type followResult struct {
	end   *offload.End
	state string
	err   error
}

type stopResult struct {
	said string
	err  error
}

// runStop is what a signal starts while a run is followed.
type runStop struct {
	k        kube.Cluster
	run      offload.Started
	ns       string
	errs     io.Writer
	started  bool
	returned bool
	ended    bool
	failed   bool
	first    *stoppedBy
	cancel   context.CancelFunc
	timer    *time.Timer
	timerC   <-chan time.Time
	done     chan stopResult
}

func (s *runStop) begin(sig stoppedBy) {
	s.started = true
	s.first = &sig
	fmt.Fprintf(s.errs, "stops run %s; once more leaves it running\n", s.run.ID)
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	k := s.k
	k.Context, k.Steady, k.Limit = ctx, true, kube.RunLimit
	s.done = make(chan stopResult, 1)
	go func() {
		said, err := runs.Stop(k, s.run.ID)
		s.done <- stopResult{said, err}
	}()
	s.timer = time.NewTimer(stopLimit)
	s.timerC = s.timer.C
}

func (s *runStop) handle(sr stopResult) {
	s.returned = true
	if errors.Is(sr.err, runs.ErrNone) {
		s.ended = true
		return
	}
	if sr.err != nil {
		if !s.failed {
			s.failed = true
			why := kube.OneLine(sr.err.Error(), 600)
			fmt.Fprintf(s.errs, "run %s couldn't be stopped (%s) and goes on in %s until its time limit\n", s.run.ID, why, s.ns)
		}
		return
	}
	if sr.said == "run "+s.run.ID+" has ended already" {
		s.ended = true
	}
}

func (s *runStop) sayMayGoOn() {
	fmt.Fprintf(s.errs, "run %s may go on in %s\n", s.run.ID, s.ns)
}

func (s *runStop) clear() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.timer != nil {
		s.timer.Stop()
	}
}

// followRun follows a started run and handles the signals that ask it to stop.
func followRun(ctx context.Context, k kube.Cluster, run offload.Started, s offload.Settings, out, errs io.Writer,
	say func(string), first *stoppedBy, signals <-chan os.Signal, ns, reports string) error {
	followCtx, cancelFollow := context.WithCancel(ctx)
	defer cancelFollow()
	followDone := make(chan followResult, 1)
	var fetching atomic.Bool // the command has ended and its reports come
	leaving := false
	late := false // the limit passed where it mustn't cut the follow, so a stop isn't waited for after it
	go func() {
		end, state, err := offload.Follow(followCtx, k, run, out, say, reports, fetching.Store)
		followDone <- followResult{end, state, err}
	}()
	st := &runStop{k: k, run: run, ns: ns, errs: errs}
	defer st.clear()
	if first != nil {
		st.begin(*first)
	}
	for {
		select {
		case fr := <-followDone:
			for !st.started {
				select {
				case sg := <-signals:
					if stopSignal(sg) {
						st.begin(stoppedBy{code: signalCode(sg)})
					}
				default:
					goto followEnded
				}
			}
		followEnded:
			if st.started && !st.returned && !late {
				for !st.returned {
					select {
					case sr := <-st.done:
						st.handle(sr)
					case sg := <-signals:
						if !stopSignal(sg) {
							continue
						}
						st.sayMayGoOn()
						return exitCode(st.first.code)
					case <-st.timerC:
						if !st.returned {
							st.sayMayGoOn()
						}
						return exitCode(st.first.code)
					}
				}
			}
			return finishFollow(fr, st, s, errs, run, ctx)
		case sg := <-signals:
			if !stopSignal(sg) {
				continue
			}
			if fetching.Load() {
				// Nothing is left to stop, so a signal is about the reports alone.
				if !st.started && !leaving {
					leaving = true
					fmt.Fprintf(errs, "run %s has ended; once more leaves its reports\n", run.ID)
					continue
				}
				cancelFollow()
				return finishFollow(<-followDone, st, s, errs, run, ctx)
			}
			if !st.started {
				st.begin(stoppedBy{code: signalCode(sg)})
				continue
			}
			st.sayMayGoOn()
			cancelFollow()
			<-followDone // Follow returns only after its kubectl was ended or killed, before main exits.
			return exitCode(st.first.code)
		case sr := <-st.done:
			st.handle(sr)
		case <-st.timerC:
			// The limit is for a command that stops: one that has ended takes what its log and reports take.
			if st.ended || fetching.Load() {
				st.timerC, late = nil, true
				continue
			}
			if !st.returned {
				st.sayMayGoOn()
			}
			cancelFollow()
			<-followDone // Follow returns only after its kubectl was ended or killed, before main exits.
			return exitCode(st.first.code)
		}
	}
}

func finishFollow(fr followResult, st *runStop, s offload.Settings, errs io.Writer, run offload.Started, ctx context.Context) error {
	if fr.err != nil {
		if st.started {
			return exitCode(st.first.code)
		}
		if ctx.Err() != nil {
			fmt.Fprintf(errs, "run %s goes on in %s\n", run.ID, st.ns)
			return exitCode(stoppedCode(ctx))
		}
		fmt.Fprintln(errs, "error:", followStatus(run, fr.err))
		return exitCode(125)
	}
	code, line := offload.Outcome(fr.end, fr.state, s)
	if fr.end != nil && fr.end.Message != "" {
		msg := kube.OneLine(fr.end.Message, 300)
		if !strings.Contains(line, msg) {
			fmt.Fprintln(errs, msg)
		}
	}
	if line != "" {
		fmt.Fprintln(errs, line)
	}
	if st.started && !st.ended {
		code = st.first.code
	}
	if code != 0 {
		return exitCode(code)
	}
	return nil
}

// mergeExec applies the flags that were given over the section of ploceus.yaml.
func mergeExec(file deploy.Exec, o execOptions) (deploy.Exec, error) {
	cfg := file
	if o.Given["image"] {
		cfg.Image = o.Image
	}
	if o.Given["memory"] {
		if o.Memory == "" {
			return cfg, errors.New("--memory needs a value")
		}
		cfg.Memory = o.Memory
	}
	if o.Given["cpu"] {
		if o.CPU == "" {
			return cfg, errors.New("--cpu needs a value")
		}
		cfg.CPU = o.CPU
	}
	if o.Given["timeout"] {
		if err := runs.TimeoutLimit(o.Timeout); err != nil {
			return cfg, fmt.Errorf("--timeout: %w", err)
		}
		cfg.Timeout = o.Timeout
	}
	if o.Given["report"] {
		if err := runs.Reports(o.Reports); err != nil {
			return cfg, fmt.Errorf("--report: %w", err)
		}
		cfg.Reports = o.Reports
	}
	return cfg, nil
}

// stoppedCode is what a stopped command ends with, as a shell gives it.
func stoppedCode(ctx context.Context) int {
	if cause := context.Cause(ctx); cause != nil && strings.Contains(cause.Error(), "terminated") {
		return 143
	}
	return 130
}

// startAgain adds what to do to an error of a launch that never ran the command, unless the error already says it.
func startAgain(err error) error {
	if namesStep(err.Error()) {
		return err
	}
	return fmt.Errorf("%w; start it again", err)
}

// namesStep says whether an error already tells the person what to do.
func namesStep(text string) bool {
	lower := strings.ToLower(text)
	for _, step := range []string{"start again", "start it again", "run ploceus", "upgrade ploceus", "has to open it", "remove that file", "try again"} {
		if strings.Contains(lower, step) {
			return true
		}
	}
	return false
}

// followStatus names the run and says how to see how it stands.
func followStatus(run offload.Started, err error) error {
	prefix := "run " + run.ID + ": "
	if strings.Contains(err.Error(), "run "+run.ID) {
		prefix = ""
	}
	return fmt.Errorf("%s%w; ploceus status shows how it stands", prefix, err)
}

// userName is the account of the person on this machine, empty when it isn't known.
func userName() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.Username
}

// dirFromRoot is where the person stands, relative to the root of the repository, with "/".
func dirFromRoot(root string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	rel, err := filepath.Rel(root, cwd)
	if err != nil {
		return "", err
	}
	switch rel {
	case ".":
		return "", nil
	case "..":
		return "", fmt.Errorf("%s is outside the repository %s", cwd, root)
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the repository %s", cwd, root)
	}
	return filepath.ToSlash(rel), nil
}

// leftList prints what stays behind, at most 20 of each list and then how many more.
type leftList struct {
	w      io.Writer
	seen   map[string]bool
	header bool
}

func (l *leftList) print(all []checkout.Left) {
	var fresh []checkout.Left
	for _, x := range all {
		if l.seen[x.Path] {
			continue
		}
		l.seen[x.Path] = true
		fresh = append(fresh, x)
	}
	if len(fresh) == 0 {
		return
	}
	if !l.header {
		fmt.Fprintln(l.w, "not sent:")
		l.header = true
	}
	for i, x := range fresh {
		if i >= 20 {
			fmt.Fprintf(l.w, "  and %d more\n", len(fresh)-20)
			break
		}
		fmt.Fprintf(l.w, "  %s: %s\n", x.Path, x.Reason)
	}
}
