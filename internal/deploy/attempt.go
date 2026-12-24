package deploy

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

var beatEvery = 30 * time.Second // tests beat faster

// Tests replace both: the flag behind them can't be reset.
var askToStop, stopAsked = stop.Ask, stop.Asked

var askOvertaken = stop.Overtaken

// ErrRunning is in the error of a deploy that another one of the repository keeps out.
var ErrRunning = errors.New("another deploy")

// ErrOvertaken is in the error of a deploy whose entry another deploy or a destroy took.
var ErrOvertaken = errors.New("another deploy or a destroy of this repository came after it")

// overtakenError is that error. What else went wrong stays in it.
type overtakenError struct {
	ns  string
	err error // nil when the deploy itself ended well
}

func (e overtakenError) Error() string {
	text := fmt.Sprintf("%v in %s, so this one stopped; what it applied stays", ErrOvertaken, e.ns)
	if e.err != nil && !errors.Is(e.err, stop.ErrStopped) {
		text += "; " + e.err.Error()
	}
	return text
}

func (e overtakenError) Unwrap() []error { return []error{ErrOvertaken, e.err} }

const (
	// Bytes as they stand in the record, which stays below 1 KiB per repository.
	refSize    = 100
	reasonSize = 300
	stampForm  = "2006-01-02T15:04:05.000Z07:00"
)

// StoppedEarly is the reason of a deploy that was asked to stop.
const StoppedEarly = "stopped before the end"

// attempt keeps what became of a deploy in the environment, and keeps a second deploy of the repository out. Only its
// start can make the deploy fail; a later write that fails gives a note. One that finds the entry taken over also asks
// the deploy to stop.
type attempt struct {
	k       kube.Cluster
	repo    string
	mu      sync.Mutex // one write at a time: the beat and the infra step both write
	record  kube.Attempt
	written string        // what is in the cluster, as far as we know
	lost    bool          // the entry is no longer ours to write
	gone    bool          // and another deploy or a destroy has taken it
	ahead   time.Duration // the clock of the cluster minus ours
	ended   bool
	applied bool
	infra   bool // it is preparing the infra
	secrets []string
	quiet   func() // ends the beating and waits for it
}

// begin lets one deploy of a repository at a time into an environment, wherever it was started.
func begin(k kube.Cluster, repo, commit, ref string) (*attempt, error) {
	k.Steady = true // Ctrl-C must not cut off the last write
	a := &attempt{k: k, repo: repo, record: kube.Attempt{ID: rand.Text()[:10], Commit: commit, Ref: kube.OneLine(ref, refSize)}}
	if err := a.start(); err != nil {
		return nil, err
	}
	a.beat()
	return a, nil
}

// Claim writes the entry of a deploy that a Job is going to do, unless another one of the repository runs. Nobody
// renews it from here: who watches the Job does, until the Job takes it up. It gives the ID of the entry.
func Claim(k kube.Cluster, repo, ref, job string) (id string, err error) {
	a := &attempt{k: k, repo: repo, record: kube.Attempt{ID: rand.Text()[:10], Ref: kube.OneLine(ref, refSize), Job: job}}
	return a.record.ID, a.start()
}

// Renew keeps the entry of a Job alive while no container of it does.
func Renew(k kube.Cluster, repo, job string) error {
	return rewrite(k, repo, job, open, func(record *kube.Attempt, now string) { record.Seen = now })
}

// Close writes the end of a Job that ended without writing it itself. An empty reason says that it succeeded.
func Close(k kube.Cluster, repo, job, reason string) error {
	return rewrite(k, repo, job, open, func(record *kube.Attempt, now string) {
		record.Seen, record.Ended, record.Reason = now, now, kube.OneLine(reason, reasonSize)
	})
}

// Cancelled writes who cancelled the deploy of a Job as the reason of its end: the program in the Job only knows that it
// was stopped. An end that says that it succeeded, or why it failed by itself, stays, and so does the entry of another
// claim than the one with this ID.
func Cancelled(k kube.Cluster, repo, job, id, reason string) error {
	stopped := func(record kube.Attempt) bool {
		return record.ID == id && (open(record) || record.Reason == StoppedEarly)
	}
	return rewrite(k, repo, job, stopped, func(record *kube.Attempt, now string) {
		record.Seen, record.Ended, record.Reason, record.Step = now, cmp.Or(record.Ended, now), kube.OneLine(reason, reasonSize), ""
	})
}

func open(record kube.Attempt) bool { return record.Ended == "" }

// rewrite changes the entry only while it is that of the Job and may says so. One that changed meanwhile is left alone:
// whoever changed it knows more.
func rewrite(k kube.Cluster, repo, job string, may func(kube.Attempt) bool, change func(record *kube.Attempt, now string)) error {
	entry, err := k.AttemptEntry(repo)
	if err != nil {
		return err
	}
	record := kube.ParseAttempt(entry)
	if record.Job != job || !may(record) {
		return nil
	}
	now, err := k.Time()
	if err != nil {
		return err
	}
	change(&record, now.UTC().Format(stampForm))
	next, err := encode(record)
	if err != nil {
		return err
	}
	return k.RecordAttempt(repo, entry, next)
}

// resume goes on with the entry that was claimed for a Job: the server made it, and each container of the Job takes it
// up. One of another deploy, one that ended, or one that another pod of the Job took up stops this one.
func resume(k kube.Cluster, repo, job, pod, commit string) (*attempt, error) {
	k.Steady = true
	entry, err := k.AttemptEntry(repo)
	if err != nil {
		return nil, err
	}
	record := kube.ParseAttempt(entry)
	if job == "" || record.Job != job || record.Ended != "" || record.Pod != "" && record.Pod != pod {
		return nil, ErrOvertaken
	}
	record.Pod = pod
	if commit != "" {
		record.Commit = commit
	}
	now, err := k.Time()
	if err != nil {
		return nil, err
	}
	a := &attempt{k: k, repo: repo, record: record, written: entry, ahead: time.Until(now)}
	if err := a.save(); err != nil {
		return nil, err
	}
	a.beat()
	return a, nil
}

// beat renews the entry until quiet is called.
func (a *attempt) beat() {
	quit, gone := make(chan struct{}), make(chan struct{})
	a.quiet = func() { close(quit); <-gone }
	go func() { // prints nothing: the deploy sets the output meanwhile
		defer close(gone)
		for {
			select {
			case <-quit:
				return
			case <-time.After(beatEvery):
			}
			if errors.Is(a.save(), ErrOvertaken) { // after any other error the next beat or the end tries again
				if a.overtaken() {
					askOvertaken()
				} else { // the server wrote the end of the Job
					askToStop()
				}
				return
			}
		}
	}()
}

func (a *attempt) start() error {
	now, err := a.k.Time()
	if err != nil {
		return err
	}
	a.ahead = time.Until(now)
	a.record.Started = time.Now().Add(a.ahead).UTC().Format(stampForm)
	a.record.Seen = a.record.Started
	entry, err := encode(a.record)
	if err != nil {
		return err
	}
	running, err := a.k.StartAttempt(a.repo, entry, now)
	if err != nil {
		return err
	}
	if running != nil {
		return fmt.Errorf("%w of %s runs in %s (%s, since %s); wait until it ends. One that was killed lets go within 2 minutes",
			ErrRunning, a.repo, a.k.NS, version(running.Ref, running.Commit), running.Started)
	}
	a.written = entry
	return nil
}

// rolling notes in the entry that Helm changes the release of the infra, until the function it gives is called. The
// server decides by it how long a cancel may take, so it is written at once. A write that fails is left to the beat.
func (a *attempt) rolling() (done func()) {
	note := func(step string) {
		a.mu.Lock()
		a.record.Step = step
		if step == "" {
			a.record.Rolled = time.Now().Add(a.ahead).UTC().Format(stampForm)
		}
		a.mu.Unlock()
		_ = a.save()
	}
	note(kube.StepInfra)
	return func() { note("") }
}

func (a *attempt) save() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lost {
		return ErrOvertaken
	}
	a.record.Seen = time.Now().Add(a.ahead).UTC().Format(stampForm)
	if a.ended {
		a.record.Ended = a.record.Seen
	}
	next, err := encode(a.record)
	if err != nil {
		return err
	}
	err = a.k.RecordAttempt(a.repo, a.written, next)
	if errors.Is(err, kube.ErrChanged) {
		err = a.reclaim(next)
	}
	if err != nil {
		return err
	}
	a.written = next
	return nil
}

// reclaim deals with an entry that changed. One of ours without an end is an earlier write whose reply got lost. Anything
// else means that another deploy began while this machine slept, that destroy removed the entry, or that the server
// wrote the end of a Job.
func (a *attempt) reclaim(next string) error {
	now, err := a.k.AttemptEntry(a.repo)
	if err != nil {
		return err
	}
	if now == next {
		return nil
	}
	if held := kube.ParseAttempt(now); held.ID != a.record.ID || held.Ended != "" {
		a.lost, a.gone = true, held.ID != a.record.ID
		return ErrOvertaken
	}
	return a.k.RecordAttempt(a.repo, now, next)
}

// stillOurs reads the entry again, because the beat can be half a minute behind and what comes next changes the
// environment. It leaves what the beat writes alone.
func (a *attempt) stillOurs() error {
	entry, err := a.k.AttemptEntry(a.repo)
	if err != nil {
		return err
	}
	if kube.ParseAttempt(entry).ID != a.record.ID {
		a.mu.Lock()
		a.lost, a.gone = true, true
		a.mu.Unlock()
		askOvertaken()
		return stop.ErrStopped
	}
	return nil
}

// overtaken says whether another deploy or a destroy is known to have taken the entry.
func (a *attempt) overtaken() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gone
}

// encode leaves <, > and & as they are: escaped they take six times the room.
func encode(record kube.Attempt) (string, error) {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(record)
	return strings.TrimSuffix(b.String(), "\n"), err
}

func (a *attempt) end(err error) {
	a.quiet()
	a.ended, a.record.Applied = true, a.applied
	if err != nil {
		a.record.Reason, a.record.Infra = reasonOf(err, a.secrets), a.infra && !stopAsked()
	}
	if err := a.save(); err != nil {
		fmt.Fprintf(output, "note: the environment doesn't keep the result of this deploy: %v\n", err)
	}
}

// reasonOf says in one line why a deploy failed. Everybody in the environment can read it, so it has no output of
// commands and no values of variables.
func reasonOf(err error, secrets []string) string {
	if tookTooLong() {
		return errTooLong().Error()
	}
	if stopAsked() {
		return StoppedEarly
	}
	text := err.Error()
	var q kube.Quoted
	if errors.As(err, &q) {
		text = q.Summary
	}
	return kube.OneLine(masked(text, hidden(secrets)), reasonSize)
}

// failedStep finds which command a deploy got to. Only names from the manifest count: the rest of the log is output.
func (m *manifest) failedStep(log string) string {
	for _, line := range slices.Backward(strings.Split(log, "\n")) {
		if at := strings.SplitN(line, " ", 3); at[0] == "==>" && len(at) == 3 && slices.Contains(m.deployNames, at[2]) {
			return fmt.Sprintf(" %q", at[2])
		}
	}
	return ""
}

// States says of every attempt how it stands. It asks the cluster for the time only when one has no end.
func States(k kube.Cluster, all map[string]kube.Attempt) map[string]string {
	var now time.Time // unknown: then nothing counts as running
	for _, a := range all {
		if a.Ended == "" {
			now, _ = k.Time()
			break
		}
	}
	states := map[string]string{}
	for repo, a := range all {
		states[repo] = a.State(now)
	}
	return states
}

// printLeftovers counts what a destroy would remove that the record doesn't name. Volumes stay.
func printLeftovers(out io.Writer, repo string, list, record []string, others map[string]bool) {
	n := 0
	for _, r := range list {
		if r != kube.MoreLeftovers && !others[r] && !slices.Contains(record, r) && !strings.HasPrefix(r, "persistentvolumeclaim/") {
			n++
		}
	}
	switch {
	case n == 1:
		fmt.Fprintf(out, "%s: 1 object that isn't part of what is on record is still here; destroy removes it too\n", repo)
	case n > 1:
		fmt.Fprintf(out, "%s: %d objects that aren't part of what is on record are still here; destroy removes them too\n", repo, n)
	}
}

func version(ref, commit string) string {
	if ref == "" {
		ref = "working copy"
	}
	return strings.TrimSpace(ref + " " + commit[:min(7, len(commit))])
}

// RepoStatus prints what runs of every repository, and how its last deploy ended when that is something else.
func RepoStatus(k kube.Cluster, out io.Writer) error {
	attempts, err := k.Attempts() // first: a deploy that ends in between must not look half removed
	if err != nil {
		return err
	}
	lists, unread := k.Leftovers() // before the records: a name on its way to one must not be missed
	repos, err := k.Repos()
	if err != nil {
		return err
	}
	if unread != nil {
		fmt.Fprintf(out, "note: %v\n", unread)
	}
	states := States(k, attempts)
	names := slices.Concat(slices.Collect(maps.Keys(repos)), slices.Collect(maps.Keys(attempts)), slices.Collect(maps.Keys(lists)))
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		r, runs := repos[name]
		if runs {
			fmt.Fprintf(out, "%s: %s, deployed %s\n", name, version(r.Ref, r.Commit), r.At)
		}
		a := attempts[name]
		what := version(a.Ref, a.Commit)
		switch {
		case a.Applied && !runs && states[name] != "running": // applied without a record: destroy took that
			fmt.Fprintf(out, "%s: not fully removed; destroy may still be going on elsewhere, else run it again to finish\n", name)
		case states[name] == "failed":
			where := "the log is on the machine that deployed"
			if a.Job != "" {
				where = "the server deployed it, and its Job has the log for a week: " + a.Job
			}
			fmt.Fprintf(out, "%s: last deploy failed %s (%s): %s; %s\n", name, a.Ended, what, a.Reason, where)
		case states[name] == "running":
			fmt.Fprintf(out, "%s: deploying since %s (%s)\n", name, a.Started, what)
		case states[name] == "unfinished":
			fmt.Fprintf(out, "%s: last deploy started %s (%s) and never ended; deploy again to finish it\n", name, a.Started, what)
		}
		if states[name] != "running" {
			printLeftovers(out, name, lists[name], r.Resources, ofOthers(name, repos, lists))
		}
	}
	return nil
}
