package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

var beatEvery = 30 * time.Second // tests beat faster

var errOvertaken = errors.New("another deploy or a destroy of this repository came after it")

const (
	// Bytes as they stand in the record, which stays below 1 KiB per repository.
	refSize    = 100
	reasonSize = 300
	stampForm  = "2006-01-02T15:04:05.000Z07:00"
)

// attempt keeps what became of a deploy in the environment. It never makes the deploy fail.
type attempt struct {
	k       kube.Cluster
	repo    string
	record  kube.Attempt
	written string        // what is in the cluster, as far as we know
	start   time.Time     // by our clock
	tried   bool          // to write, so what is read from now on can be newer than we are
	based   bool          // written was read
	lost    bool          // the entry is no longer ours to write
	ahead   time.Duration // the clock of the cluster minus ours
	ended   bool
	applied bool
	secrets []string
	quiet   func() // ends the beating and waits for it
}

func begin(k kube.Cluster, repo, commit, ref string) *attempt {
	k.Steady = true // Ctrl-C must not cut off the last write
	quit, gone := make(chan struct{}), make(chan struct{})
	a := &attempt{k: k, repo: repo, start: time.Now(), record: kube.Attempt{Commit: commit, Ref: oneLine(ref, refSize)}, quiet: func() { close(quit); <-gone }}
	go func() { // beside the deploy, which doesn't wait for it
		defer close(gone)
		for {
			_ = a.save() // the next beat or the end tries again
			select {
			case <-quit:
				return
			case <-time.After(beatEvery):
			}
		}
	}()
	return a
}

func (a *attempt) save() error {
	if a.lost {
		return errOvertaken
	}
	late := a.tried
	a.tried = true
	if a.record.Started == "" {
		now, err := a.k.Time()
		if err != nil {
			return err
		}
		a.ahead = time.Until(now)
		a.record.Started = a.start.Add(a.ahead).UTC().Format(stampForm)
	}
	if !a.based {
		if err := a.base(late); err != nil {
			return err
		}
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

// base reads what the first write replaces.
func (a *attempt) base(late bool) error {
	now, err := a.k.AttemptEntry(a.repo)
	if err != nil {
		return err
	}
	if late && a.startedBefore(now) {
		return a.giveUp()
	}
	a.written, a.based = now, true
	return nil
}

// reclaim deals with an entry that changed: of two deploys the one that started last wins, and our own entry stays away
// once destroy removed it. An earlier write of ours whose reply got lost is such a change too.
func (a *attempt) reclaim(next string) error {
	now, err := a.k.AttemptEntry(a.repo)
	if err != nil {
		return err
	}
	ours := kube.ParseAttempt(a.written).Started == a.record.Started // else destroy removed the one before us
	if now == "" && ours || a.startedBefore(now) {
		return a.giveUp()
	}
	a.written = now
	return a.k.RecordAttempt(a.repo, now, next)
}

// startedBefore says whether the entry is of a deploy that started after this one.
func (a *attempt) startedBefore(entry string) bool {
	return kube.ParseAttempt(entry).Started > a.record.Started
}

func (a *attempt) giveUp() error {
	a.lost = true
	return errOvertaken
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
		a.record.Reason = reasonOf(err, a.secrets)
	}
	if err := a.save(); err != nil {
		fmt.Fprintf(output, "note: the environment doesn't keep the result of this deploy: %v\n", err)
	}
}

// reasonOf says in one line why a deploy failed. Everybody in the environment can read it, so it has no output of
// commands and no values of variables.
func reasonOf(err error, secrets []string) string {
	if stop.Asked() {
		return "stopped before the end"
	}
	text := err.Error()
	var q kube.Quoted
	if errors.As(err, &q) {
		text = q.Summary
	}
	values := make([]string, len(secrets))
	for i, s := range secrets {
		values[i] = strings.TrimSpace(s) // a vault often keeps a line break behind a value
	}
	// The longest first: one value can be part of another.
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	for _, s := range values {
		if len(s) > 3 { // shorter is no secret, and would hit ordinary words
			text = strings.ReplaceAll(text, s, "***")
		}
	}
	return oneLine(text, reasonSize)
}

// oneLine makes s one line of at most size bytes once encoded.
func oneLine(s string, size int) string {
	s = strings.Map(func(r rune) rune { // a terminal would obey control characters
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	used, cut := 0, 0
	for i, r := range s {
		used += utf8.RuneLen(r)
		if r == '"' || r == '\\' {
			used++
		}
		if used <= size-len("…") {
			cut = i + utf8.RuneLen(r)
		}
	}
	if used > size {
		return s[:cut] + "…"
	}
	return s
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
	repos, err := k.Repos()
	if err != nil {
		return err
	}
	states := States(k, attempts)
	names := slices.Concat(slices.Collect(maps.Keys(repos)), slices.Collect(maps.Keys(attempts)))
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
			fmt.Fprintf(out, "%s: last deploy failed %s (%s): %s; the log is on the machine that deployed\n", name, a.Ended, what, a.Reason)
		case states[name] == "running":
			fmt.Fprintf(out, "%s: deploying since %s (%s)\n", name, a.Started, what)
		case states[name] == "unfinished":
			fmt.Fprintf(out, "%s: last deploy started %s (%s) and never ended; deploy again to finish it\n", name, a.Started, what)
		}
	}
	return nil
}
