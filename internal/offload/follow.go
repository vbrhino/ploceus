package offload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

// The times of following a run. Variables, so that a test can lower them.
var (
	quietLimit   = 5 * time.Minute        // without a byte from the log
	followGiveUp = 30 * time.Minute       // of an outage of the line
	shortGiveUp  = 5 * time.Minute        // of an end that waits for bytes, well under ioAfter
	followWait   = time.Second            // between two looks at a run that is still going, or at missing log
	overWait     = 500 * time.Millisecond // between two looks at the pod after done
	overLimit    = 15 * time.Second       // of waiting for the pod to let the command go
)

// doneLimit is the limit of telling the pod that the log is done. A variable, so that a test can lower it.
var doneLimit = 30 * time.Second

// following is one follower of a run.
type following struct {
	talk
	w         io.Writer
	say       func(string)
	reports   string
	opts      FollowOptions
	n         atomic.Int64 // bytes of the log that w took
	down      time.Time    // since the first break of an outage, zero when the line answered or took bytes
	short     time.Time    // since log ends with 0 and no byte while an end asks for more, zero else
	shortWant int64        // the bytes of the log that an end asked for
	tries     int          // breaks since the last byte
	told      bool         // the line is down was said in this outage
}

// ErrLineDown says that a follow gave up on the line.
var ErrLineDown = errors.New("the line stays down")

// FollowOptions is what a follow does beside the log. The zero value is what the start of a run does.
type FollowOptions struct {
	Ended     func()     // told when the end and the whole log are there
	Fetching  func(bool) // told when the fetching of reports begins and ends: the command has ended by then
	Unfetched func()     // the reports didn't come and the pod is kept, so a later follow can bring them
	KeepPod   bool       // don't say done: the pod holds its log for another follower
	Silent    bool       // say nothing of an end without reports, as who follows didn't ask for them
}

// Follow writes the log of a run to w until the runner wrote how it ended, or until the run is over without an end.
// It gives that end, or nil and the state of the run as internal/runs names it. say gets what a person wants to know
// meanwhile. With reports, they are fetched into that folder, which mustn't be there. Nothing in the cluster is deleted;
// on this machine, the archive that was fetched is removed, and the folder that was made after a failure or when no file
// matched.
func Follow(ctx context.Context, k kube.Cluster, run Started, w io.Writer, say func(string), reports string, opts FollowOptions) (*End, string, error) {
	if w == nil {
		w = io.Discard
	}
	if say == nil {
		say = func(string) {}
	}
	// Steady: the Ctrl-C that ends ctx must not end the reads of the follow either; command has a group of its own.
	k.Steady, k.Context, k.Limit = true, ctx, kube.RunLimit
	f := &following{talk: talk{ctx: ctx, k: k, run: run}, w: w, say: say, reports: reports, opts: opts}
	return f.follow()
}

func (f *following) follow() (*End, string, error) {
	for {
		if err := f.ctx.Err(); err != nil {
			return nil, "", err
		}
		before := f.n.Load()
		mode, err := f.logOnce()
		if err := f.ctx.Err(); err != nil {
			return nil, "", err
		}
		if f.n.Load() > before {
			f.sawByte()
		}
		var end *End
		var state string
		var final bool
		switch {
		case err != nil:
			var line broken
			if !errors.As(err, &line) {
				return nil, "", err
			}
			end, state, final, err = f.onBreak()
		case mode == logQuiet:
			// A silent call says nothing about the log.
			f.answered()
			f.short = time.Time{}
			continue
		default:
			end, state, final, err = f.afterLog()
		}
		if err != nil {
			return nil, "", err
		}
		if final {
			return end, state, nil
		}
		if end == nil {
			continue
		}
		if end.Log > f.n.Load() {
			if err := f.waitForMore(end.Log); err != nil {
				return nil, "", err
			}
			continue
		}
		f.short, f.shortWant = time.Time{}, 0
		if f.opts.Ended != nil {
			f.opts.Ended()
		}
		again := f.reports != "" && f.fetch(end)
		switch {
		case again && f.opts.Unfetched != nil:
			f.opts.Unfetched()
		case !again && !f.opts.KeepPod:
			f.doneOnce()
			f.waitOver()
		}
		return end, "", nil
	}
}

func (f *following) fetch(end *End) (again bool) {
	if told := f.opts.Fetching; end.Reports != nil && told != nil {
		told(true)
		defer told(false)
	}
	return fetchReports(f.talk, end, f.reports, f.opts.Silent, f.say)
}

func (f *following) sawByte() {
	f.down, f.short = time.Time{}, time.Time{}
	f.tries, f.told = 0, false
}

// answered records an answer of the line, which ends its outage so a later break is told anew.
func (f *following) answered() { f.down, f.told = time.Time{}, false }

func (f *following) beginOutage() {
	if f.down.IsZero() {
		f.down = time.Now()
	}
}

func (f *following) sayDown() {
	if !f.told {
		f.told = true
		f.say("the line is down, tries again")
	}
}

func (f *following) lineDownError() error {
	return fmt.Errorf("%w; run %s goes on", ErrLineDown, f.run.ID)
}

// afterLog asks how the run ended, after a log call ended with 0. That says nothing by itself: a cut can do it too.
func (f *following) afterLog() (*End, string, bool, error) {
	end, noEnd, err := f.endOnce()
	if err := f.ctx.Err(); err != nil {
		return nil, "", false, err
	}
	if err != nil {
		return f.onBreak()
	}
	if noEnd {
		f.answered()
		return f.settle()
	}
	f.answered()
	return end, "", false, nil
}

// missing says that an end asked for more log than came.
func (f *following) missing() bool { return f.n.Load() < f.shortWant }

// waitForMore waits between the questions when an end says that the log has more bytes than came.
func (f *following) waitForMore(want int64) error {
	f.shortWant = want
	if f.short.IsZero() {
		f.short = time.Now()
	}
	if err := f.tooShort(); err != nil {
		return err
	}
	return f.wait(followWait)
}

func (f *following) tooShort() error {
	if f.short.IsZero() || time.Since(f.short) < shortGiveUp {
		return nil
	}
	return f.incompleteLog()
}

func (f *following) incompleteLog() error {
	return fmt.Errorf("the log stops at %d of %d bytes: run %s ended and its log is incomplete", f.n.Load(), f.shortWant, f.run.ID)
}

// logOnce asks for the log from n and copies it to w. It ends when kubectl does, or after quietLimit without a byte,
// and then asks again.
func (f *following) logOnce() (int, error) {
	from := f.n.Load()
	callCtx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	cmd := f.command(callCtx, "log", []string{"--from", strconv.FormatInt(from, 10)}, false)
	errs := &capped{limit: saidLimit}
	cmd.Stderr = errs
	var mu sync.Mutex
	var wErr error
	var quietLast atomic.Int64
	quietLast.Store(time.Now().UnixNano())
	wake := make(chan struct{}, 1)
	cmd.Stdout = &logWriter{w: f.w, n: &f.n, quiet: &quietLast, wake: wake, cancel: cancel, mu: &mu, err: &wErr}
	if err := cmd.Start(); err != nil {
		return logWhole, broken("kubectl exec log: " + quiet(errs.String()+" "+err.Error()))
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	// Kill ends kubectl at once, also while a write to w holds Wait; nothing may be left when the context ends.
	kill := func() {
		cancel()
		_ = cmd.Process.Kill()
	}
	timer := time.NewTimer(quietLimit)
	defer timer.Stop()
	for {
		if err := f.ctx.Err(); err != nil {
			kill()
			return logWhole, err
		}
		select {
		case cmdErr := <-done:
			cancel()
			if err := f.ctx.Err(); err != nil {
				return logWhole, err
			}
			mu.Lock()
			we := wErr
			mu.Unlock()
			if we != nil {
				return logWhole, we
			}
			if cmdErr != nil {
				return logWhole, broken("kubectl exec log: " + quiet(errs.String()+" "+cmdErr.Error()))
			}
			return logWhole, nil
		case <-wake:
			resetTimer(timer, quietLimit)
		case <-timer.C:
			idle := time.Since(time.Unix(0, quietLast.Load()))
			if idle < quietLimit {
				timer.Reset(quietLimit - idle)
				continue
			}
			kill()
			select {
			case err := <-done:
				_ = err // the quiet caller ended it, so its error says nothing about the run
			case <-f.ctx.Done():
				return logWhole, f.ctx.Err()
			}
			if err := f.ctx.Err(); err != nil {
				return logWhole, err
			}
			mu.Lock()
			we := wErr
			mu.Unlock()
			if we != nil {
				return logWhole, we
			}
			return logQuiet, nil
		case <-f.ctx.Done():
			kill()
			return logWhole, f.ctx.Err()
		}
	}
}

const (
	logWhole = iota
	logQuiet
)

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

type logWriter struct {
	w      io.Writer
	n      *atomic.Int64
	quiet  *atomic.Int64
	wake   chan<- struct{}
	cancel context.CancelFunc
	mu     *sync.Mutex
	err    *error
}

func (l *logWriter) Write(p []byte) (int, error) {
	n, err := l.w.Write(p)
	if n > 0 {
		l.n.Add(int64(n))
		l.quiet.Store(time.Now().UnixNano())
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
	if err != nil {
		l.mu.Lock()
		if *l.err == nil {
			*l.err = err
		}
		l.mu.Unlock()
		l.cancel()
	}
	return n, err
}

// endOnce asks the runner for end.json. noEnd says that it has none yet (code 3).
func (f *following) endOnce() (*End, bool, error) {
	limit := kube.RunLimit
	callCtx, cancel := context.WithTimeout(f.ctx, limit)
	defer cancel()
	cmd := f.command(callCtx, "end", nil, false)
	out, errs := &capped{limit: answerLimit}, &capped{limit: saidLimit}
	cmd.Stdout, cmd.Stderr = out, errs
	err := cmd.Run()
	if f.ctx.Err() != nil {
		return nil, false, f.ctx.Err()
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 3:
		return nil, true, nil
	case err != nil && callCtx.Err() != nil:
		return nil, false, broken(fmt.Sprintf("kubectl exec end timed out within %s", limit.Round(time.Second)))
	case err != nil:
		return nil, false, broken("kubectl exec end: " + quiet(errs.String()+" "+err.Error()))
	}
	end, ok := oneEnd(out.String())
	if !ok {
		return nil, false, broken("kubectl exec end ended without one object")
	}
	return end, false, nil
}

func oneEnd(s string) (*End, bool) {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	var end End
	if err := dec.Decode(&end); err != nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return &end, true
}

// onBreak looks whether the pod is still the one that runs, else waits as sendWaits says and asks the log again.
func (f *following) onBreak() (*End, string, bool, error) {
	if err := f.ctx.Err(); err != nil {
		return nil, "", false, err
	}
	f.beginOutage()
	if err := f.alive(); err != nil && !errors.As(err, new(broken)) {
		if f.missing() {
			return nil, "", false, f.incompleteLog()
		}
		return f.settle()
	}
	return f.lineDown()
}

func (f *following) lineDown() (*End, string, bool, error) {
	if err := f.ctx.Err(); err != nil {
		return nil, "", false, err
	}
	f.beginOutage()
	f.short = time.Time{} // an outage says nothing about the log either
	if time.Since(f.down) >= followGiveUp {
		return nil, "", false, f.lineDownError()
	}
	f.sayDown()
	wait := time.Duration(0)
	if len(sendWaits) > 0 {
		wait = sendWaits[min(f.tries, len(sendWaits)-1)]
	}
	f.tries++
	if err := f.wait(wait); err != nil {
		return nil, "", false, err
	}
	return nil, "", false, nil
}

// settle looks at the run as internal/runs sees it, and asks for the end once more when it is over or gone.
func (f *following) settle() (*End, string, bool, error) {
	if err := f.ctx.Err(); err != nil {
		return nil, "", false, err
	}
	state, found, err := f.stateOf()
	if err != nil {
		if f.ctx.Err() != nil {
			return nil, "", false, f.ctx.Err()
		}
		f.beginOutage()
		return f.lineDown()
	}
	if found && !overState(state) {
		if err := f.waitRunning(); err != nil {
			return nil, "", false, err
		}
		return nil, "", false, nil
	}
	if !found {
		state = runs.Lost
	}
	end, noEnd, err := f.endOnce()
	if err := f.ctx.Err(); err != nil {
		return nil, "", false, err
	}
	switch {
	case err != nil:
		// Only a pod that alive says is gone or over means that there is no end; any other failure is a break.
		if aerr := f.alive(); aerr != nil && !errors.As(aerr, new(broken)) {
			if f.missing() {
				return nil, "", false, f.incompleteLog()
			}
			return nil, state, true, nil
		}
		if err := f.ctx.Err(); err != nil {
			return nil, "", false, err
		}
		return f.lineDown()
	case noEnd:
		f.answered()
		if f.missing() {
			return nil, "", false, f.incompleteLog()
		}
		return nil, state, true, nil
	default:
		f.answered()
		return end, state, false, nil
	}
}

func (f *following) waitRunning() error {
	if f.down.IsZero() {
		return f.wait(followWait)
	}
	if time.Since(f.down) >= followGiveUp {
		return f.lineDownError()
	}
	f.sayDown()
	return f.wait(followWait)
}

func overState(state string) bool {
	return state == runs.Ended || state == runs.OutOfMemory || state == runs.Lost
}

func (f *following) stateOf() (string, bool, error) {
	var jobs struct{ Items []runs.Job }
	if err := f.k.Get(&jobs, "jobs", "-l", kube.RunLabel); err != nil {
		if f.ctx.Err() != nil {
			return "", false, f.ctx.Err()
		}
		return "", false, broken(quiet(err.Error()))
	}
	var pods struct{ Items []kube.Pod }
	if err := f.k.Get(&pods, "pods"); err != nil {
		if f.ctx.Err() != nil {
			return "", false, f.ctx.Err()
		}
		return "", false, broken(quiet(err.Error()))
	}
	mine := make([]runs.Job, 0, 1)
	for _, j := range jobs.Items {
		if j.Metadata.UID == f.run.UID {
			mine = append(mine, j)
		}
	}
	for _, r := range runs.From(mine, pods.Items, time.Now()) {
		if r.ID == f.run.ID {
			return r.State, true, nil
		}
	}
	return runs.Lost, false, nil
}

// waitOver waits until runs.Open no longer counts the run as unfinished, so that the next start of its repository
// finds room. It gives up on time, on a failed look, or when the context ends, without changing the end that was read.
func (f *following) waitOver() {
	deadline := time.Now().Add(overLimit)
	for {
		if f.ctx.Err() != nil {
			return
		}
		done, err := f.noRun(deadline)
		if err != nil || done {
			return
		}
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		timer := time.NewTimer(min(overWait, left))
		select {
		case <-f.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// noRun looks at the Job of this run by its UID and at the pods, through runs.Open as room does.
func (f *following) noRun(deadline time.Time) (bool, error) {
	k := f.k
	k.Context = f.ctx
	left := time.Until(deadline)
	if left <= 0 {
		return false, context.DeadlineExceeded
	}
	k.Limit = left
	var jobs struct{ Items []runs.Job }
	if err := k.Get(&jobs, "jobs", "-l", kube.RunLabel); err != nil {
		return false, err
	}
	left = time.Until(deadline)
	if left <= 0 {
		return false, context.DeadlineExceeded
	}
	k.Limit = left
	var pods struct{ Items []kube.Pod }
	if err := k.Get(&pods, "pods"); err != nil {
		return false, err
	}
	mine := make([]runs.Job, 0, 1)
	for _, j := range jobs.Items {
		if j.Metadata.UID == f.run.UID {
			mine = append(mine, j)
		}
	}
	unfinished, _ := runs.Open(mine, pods.Items, time.Now())
	return len(unfinished) == 0, nil
}

func (f *following) wait(d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-f.ctx.Done():
		return f.ctx.Err()
	case <-timer.C:
		return nil
	}
}

// doneOnce tells the pod that no more of the log is wanted, once, whatever it answers.
func (f *following) doneOnce() {
	ctx, cancel := context.WithTimeout(f.ctx, doneLimit)
	defer cancel()
	cmd := f.command(ctx, "done", nil, false)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	_ = cmd.Run()
}

// Found is a run that was started elsewhere or earlier, as the environment has it.
type Found struct {
	Run     Started
	By      string
	Memory  string
	Timeout time.Duration
	Reports bool   // its Job names patterns
	State   string // as internal/runs names it
	Exit    *int   // of the command, nil while none is recorded
	Holds   bool   // its pod has the log and answers
	Stopped bool   // somebody stopped it: its Job went while it waited, or its pod is being deleted under a command that goes on
	Taken   bool   // its pod was taken away, by a stop or, once its command had ended, by the start of another run
	gone    bool   // no pod of it holds or will hold its log
	waits   string // why it waits its turn
}

type foundJob struct {
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Name      string
					Args      []string
					Resources struct{ Limits map[string]string }
				}
			}
		}
	}
	Status struct{ Conditions []condition }
}

// Look reads the run with this id. Without one it gives runs.ErrNone.
func Look(ctx context.Context, k kube.Cluster, id string) (Found, error) {
	k.Steady, k.Context, k.Limit = true, ctx, kube.RunLimit
	var list struct{ Items []json.RawMessage }
	if err := k.Get(&list, "jobs", "-l", kube.RunLabel); err != nil {
		return Found{}, clean{err}
	}
	jobs := make([]runs.Job, len(list.Items))
	for i, raw := range list.Items {
		if err := json.Unmarshal(raw, &jobs[i]); err != nil {
			return Found{}, err
		}
	}
	job, err := runs.Find(jobs, id)
	if err != nil {
		return Found{}, err
	}
	var more foundJob
	for i := range jobs {
		if jobs[i].Metadata.UID == job.Metadata.UID {
			if err := json.Unmarshal(list.Items[i], &more); err != nil {
				return Found{}, err
			}
		}
	}
	var pods struct{ Items []kube.Pod }
	if err := k.Get(&pods, "pods"); err != nil {
		return Found{}, clean{err}
	}
	return found(job, more, pods.Items), nil
}

func found(job runs.Job, more foundJob, pods []kube.Pod) Found {
	r := runs.From([]runs.Job{job}, pods, time.Now())[0]
	f := Found{Run: Started{Job: job.Metadata.Name, UID: job.Metadata.UID, ID: r.ID}, By: r.By, State: r.State, Exit: r.Exit}
	for _, c := range more.Spec.Template.Spec.Containers {
		if c.Name != kube.RunContainer {
			continue
		}
		f.Memory = c.Resources.Limits["memory"]
		for _, arg := range c.Args {
			if arg == "--" {
				break
			}
			if value, ok := strings.CutPrefix(arg, "--timeout="); ok {
				f.Timeout, _ = time.ParseDuration(value) // without one the standard is named
			}
			f.Reports = f.Reports || strings.HasPrefix(arg, "--report=")
		}
	}
	pod := runs.Pod(job.Metadata.UID, pods)
	if pod == nil {
		f.gone = job.Over()
		f.Taken = f.gone && job.Status.Succeeded == 0 && lostItsPod(more.Status.Conditions)
	} else {
		f.Run.Pod = pod.Metadata.Name
		deleting := pod.Metadata.DeletionTimestamp != nil
		f.Stopped, f.Taken = deleting && r.Exit == nil, deleting && r.Exit != nil
		io, command := false, false
		ioOver := false
		for _, c := range pod.Status.ContainerStatuses {
			switch c.Name {
			case "io":
				io, ioOver = c.State.Running != nil, c.State.Terminated != nil
			case kube.RunContainer:
				command = c.State.Running != nil || c.State.Terminated != nil
			}
		}
		f.gone = deleting || ioOver || job.Over() || pod.Status.Phase == "Succeeded" || pod.Status.Phase == "Failed"
		f.Holds = !f.gone && io && command
	}
	if f.gone && f.Exit == nil && f.State != runs.OutOfMemory {
		f.State = runs.Lost
	}
	if r.State == runs.Queued {
		f.waits = r.Why
	}
	return f
}

// lostItsPod says whether a Job without a pod failed because that was taken: one fails too when its own time is up,
// and then nobody stopped it.
func lostItsPod(all []condition) bool {
	return slices.ContainsFunc(all, func(c condition) bool {
		return c.Type == "Failed" && c.Status == "True" && c.Reason != "DeadlineExceeded"
	})
}

// Await comes back with the run once its pod holds its log, or once none will. say gets why it waits its turn, each
// time that changes.
func Await(ctx context.Context, k kube.Cluster, id string, say func(string)) (Found, error) {
	var unread time.Time
	var seen *Found
	told := ""
	for {
		f, err := Look(ctx, k, id)
		switch {
		case ctx.Err() != nil:
			return Found{}, ctx.Err()
		case errors.Is(err, runs.ErrNone) && seen != nil:
			// Stopping a run that waits takes its Job away.
			seen.gone, seen.Stopped, seen.Taken, seen.Run.Pod = true, true, false, ""
			return *seen, nil
		case err != nil && seen == nil: // nothing is known of it, so nothing is waited for
			return Found{}, err
		case err != nil && unread.IsZero():
			unread = time.Now()
		case err != nil && time.Since(unread) >= unreadLimit:
			return Found{}, fmt.Errorf("run %s can't be followed: %w", id, err)
		case err == nil:
			unread, seen = time.Time{}, &f
			if f.Holds || f.gone {
				return f, nil
			}
			if f.waits != "" && f.waits != told {
				told = f.waits
				say("waits its turn: " + f.waits)
			}
		}
		select {
		case <-ctx.Done():
			return Found{}, ctx.Err()
		case <-time.After(startLook):
		}
	}
}
