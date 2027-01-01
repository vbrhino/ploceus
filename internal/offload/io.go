package offload

// What the container "io" does: hold the pod, and answer what is asked in it
// with kubectl exec. Out is written by the command of the developer too, so
// nothing there is followed, waited on or believed for longer than the own clock
// says.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

var (
	aliveStale = time.Minute
	ioIdle     = 10 * time.Minute // before the start, without a new chunk or question
	ioTotal    = 3 * time.Hour    // before the runner shows itself
	ioAfter    = 30 * time.Minute // after the end, for who doesn't say done
	ioStop     = 10 * time.Second // after TERM, once the run is over, for who doesn't say done
)

const (
	askedName = "asked" // its time is the last sign of life of who asks
	keptName  = "kept.json"
	doneName  = "done"
	lockName  = "lock"
	maxEnd    = 64 << 10
)

// ErrNoEnd says that the run didn't end yet.
var ErrNoEnd = errors.New("the run didn't end")

var errGivenUp = errors.New("this run waits for its source no longer")

func (f Folders) ctl(name string) string { return filepath.Join(f.Ctl, name) }

func exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}

// Hold returns when the pod of a run isn't needed any more.
func (f Folders) Hold() error {
	stops := make(chan os.Signal, 8)
	signal.Notify(stops, syscall.SIGTERM)
	defer signal.Stop(stops)
	out, err := os.OpenRoot(f.Out)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	start := time.Now()
	lastSign, asked := start, time.Time{}
	var ended, silent time.Time // since when end.json is there, or the runner gone
	var runner pulse
	stopped := false
	for {
		select {
		case <-stops:
			stopped = true
		default:
		}
		if info, err := os.Lstat(f.ctl(askedName)); err == nil && !info.ModTime().Equal(asked) {
			asked, lastSign = info.ModTime(), time.Now()
		}
		started := exists(f.ctl(manifestName))
		if ended.IsZero() {
			if _, end := readEnd(out); end != nil {
				ended = time.Now()
			}
		}
		// A runner that shows itself again, after a machine that stood still,
		// isn't gone.
		switch gone := started && runner.stale(out); {
		case !gone:
			silent = time.Time{}
		case silent.IsZero():
			silent = time.Now()
		}
		over := ended
		if over.IsZero() {
			over = silent
		}
		if stopped {
			if f.afterTerm(started, over) {
				return nil
			}
			time.Sleep(look)
			continue
		}
		switch {
		case !over.IsZero():
			if exists(f.ctl(doneName)) || time.Since(over) >= ioAfter {
				return nil
			}
		case !started:
			if time.Since(lastSign) >= ioIdle || time.Since(start) >= ioTotal {
				if given, err := f.giveUp(); given || err != nil {
					return err
				}
			}
		case runner.since.IsZero() && time.Since(start) >= ioTotal:
			return nil
		}
		if waitTerm(stops) {
			stopped = true
		}
	}
}

// afterTerm is whether io may end after it was told to stop.
func (f Folders) afterTerm(started bool, over time.Time) bool {
	if !started {
		return true
	}
	return !over.IsZero() && (exists(f.ctl(doneName)) || time.Since(over) >= ioStop)
}

// waitTerm looks again at once when TERM arrives.
func waitTerm(stops <-chan os.Signal) bool {
	timer := time.NewTimer(look)
	defer timer.Stop()
	select {
	case <-stops:
		return true
	case <-timer.C:
		return false
	}
}

// giveUp tells the runner that no source comes, unless it came meanwhile.
func (f Folders) giveUp() (given bool, err error) {
	err = f.locked(func() error {
		if exists(f.ctl(manifestName)) {
			return nil
		}
		given = true
		return keep(f.Ctl, endedName, nil)
	})
	return given, err
}

// locked keeps apart what decides by the manifest being there or not: missing,
// start and giving up.
func (f Folders) locked(do func() error) error {
	file, err := os.OpenFile(f.ctl(lockName), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer file.Close() // which unlocks
	if err := errors.Join(file.Chmod(0o644), syscall.Flock(int(file.Fd()), syscall.LOCK_EX)); err != nil {
		return err
	}
	if exists(f.ctl(endedName)) {
		return errGivenUp
	}
	return do()
}

// sign keeps that somebody still asks.
func (f Folders) sign() error { return touch(f.ctl(askedName)) }

// Missing keeps the manifest that it reads for Start, and writes the hashes of
// the chunks that are lacking, one a line.
func (f Folders) Missing(manifest io.Reader, hashes io.Writer) error {
	if err := f.sign(); err != nil {
		return err
	}
	m, err := ReadManifest(manifest)
	if err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	err = f.locked(func() error {
		started, err := os.ReadFile(f.ctl(manifestName))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return keep(f.Ctl, keptName, data)
		case err == nil && !bytes.Equal(started, data):
			return errors.New("the run has started with another manifest")
		}
		return err
	})
	if err != nil {
		return err
	}
	missing, err := Missing(f.Chunks, m)
	if err != nil {
		return err
	}
	for _, h := range missing {
		if _, err := fmt.Fprintln(hashes, h); err != nil {
			return err
		}
	}
	return nil
}

// Refused is the exit code of a question that "io" says no to. Any other end of kubectl exec says nothing of the run.
const Refused = 9

// wholeLine ends the answer of a question, so that a cut one never looks whole.
const wholeLine = "whole"

// Answer does what kubectl exec asks with a source — missing, receive or start — and gives the exit code of it.
func (f Folders) Answer(verb string, in io.Reader, out, errs io.Writer) int {
	var err error
	switch verb {
	case "missing":
		err = f.Missing(in, out)
	case "receive":
		err = f.Receive(in)
	case "start":
		err = f.Start()
	default:
		fmt.Fprintf(errs, "no question %q\n", verb)
		return 1
	}
	if err == nil {
		if _, err = fmt.Fprintln(out, wholeLine); err == nil {
			return 0
		}
		return 1
	}
	fmt.Fprintln(errs, kube.OneLine(err.Error(), whyLimit))
	// What didn't arrive whole is the line, not a no.
	if errors.Is(err, errCut) || errors.Is(err, io.ErrUnexpectedEOF) {
		return 1
	}
	return Refused
}

// Receive keeps the chunks of a batch, which comes compressed with gzip. A slow one counts as a sign of life for
// as long as it comes.
func (f Folders) Receive(batch io.Reader) error {
	if err := f.sign(); err != nil {
		return err
	}
	z, err := gzip.NewReader(signing{batch, f})
	if err != nil {
		return fmt.Errorf("%w: %w", errCut, err)
	}
	z.Multistream(false)
	if err := Receive(f.Chunks, z); err != nil {
		return noRoomForSent(err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(z, 1)) // up to the end, so that nothing is left on the way
	return nil
}

// noRoomForSent adds to a full volume what a person can do about it.
func noRoomForSent(err error) error {
	if full(err) {
		return fmt.Errorf("no room is left for what is sent: send fewer files, or start again with --fresh, which costs only this repository its caches, and with --cache-size for a larger volume: %w", err)
	}
	return err
}

type signing struct {
	r io.Reader
	f Folders
}

func (s signing) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		// Not joined when it goes well: a wrapped end is no end to gzip.
		if signed := s.f.sign(); signed != nil {
			err = errors.Join(signed, err)
		}
	}
	return n, err
}

// Start gives the runner the manifest that Missing kept, once every chunk of it
// is there. A second one changes nothing.
func (f Folders) Start() error {
	if err := f.sign(); err != nil {
		return err
	}
	return f.locked(func() error {
		if exists(f.ctl(manifestName)) {
			return nil
		}
		data, err := os.ReadFile(f.ctl(keptName))
		if errors.Is(err, fs.ErrNotExist) {
			return errors.New("no manifest yet: ask what is missing first")
		}
		if err != nil {
			return err
		}
		m, err := ReadManifest(bytes.NewReader(data))
		if err != nil {
			return err
		}
		missing, err := Missing(f.Chunks, m)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			return fmt.Errorf("%d chunks are missing", len(missing))
		}
		return keep(f.Ctl, manifestName, data)
	})
}

// Done says that nothing more is asked of the pod.
func (f Folders) Done() error {
	return errors.Join(f.sign(), touch(f.ctl(doneName)))
}

// End writes end.json, or gives ErrNoEnd.
func (f Folders) End(w io.Writer) error {
	if err := f.sign(); err != nil {
		return err
	}
	out, err := os.OpenRoot(f.Out)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	data, end := readEnd(out)
	if end == nil {
		return ErrNoEnd
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}

// refusedForGood is an answer of the pod that stays the same however often it is asked.
type refusedForGood struct{ error }

// AnswerReport does what kubectl exec asks with "reports --from" and gives the exit code of it: 3 before the end,
// Refused when asking again changes nothing.
func (f Folders) AnswerReport(from int64, w, errs io.Writer) int {
	err := f.Report(from, w)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrNoEnd):
		return 3
	}
	fmt.Fprintln(errs, kube.OneLine(err.Error(), whyLimit))
	if errors.As(err, new(refusedForGood)) {
		return Refused
	}
	return 1
}

// Report writes the archive of the reports of a run from byte from up to the
// length that end.json says. It waits for nothing.
func (f Folders) Report(from int64, w io.Writer) error {
	if err := f.sign(); err != nil {
		return err
	}
	if from < 0 {
		return fmt.Errorf("the reports from byte %d", from)
	}
	out, err := os.OpenRoot(f.Out)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	_, end := readEnd(out)
	if end == nil {
		return ErrNoEnd
	}
	if end.Reports == nil {
		return refusedForGood{errors.New("this run has no reports")}
	}
	if from > end.Reports.Size {
		return refusedForGood{fmt.Errorf("the reports from byte %d, beyond their %d bytes", from, end.Reports.Size)}
	}
	info, err := lstat(out, reportsName)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return refusedForGood{errors.New("the archive of the reports is missing")}
	case err == nil && !info.Mode().IsRegular():
		return refusedForGood{fmt.Errorf("%q isn't a file", reportsName)}
	}
	file, err := openPlain(out, reportsName)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(w, io.NewSectionReader(file, from, end.Reports.Size-from))
	return err
}

// Log writes the log from a byte and follows it until the run ended and all of
// it is written, or the runner is gone.
func (f Folders) Log(from int64, w io.Writer) error {
	if from < 0 {
		return fmt.Errorf("a log from byte %d", from)
	}
	if err := f.sign(); err != nil {
		return err
	}
	out, err := os.OpenRoot(f.Out)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	var file *os.File
	defer func() {
		if file != nil {
			file.Close()
		}
	}()
	var runner pulse
	for {
		// Before reading: what was written before the end is all there then.
		_, end := readEnd(out)
		dead := end == nil && runner.stale(out)
		if file == nil {
			file, _ = openPlain(out, logName) // not there yet, or not a file
		}
		if file != nil {
			// A command that writes in the file itself doesn't keep this going.
			upTo := logLimit + 4<<10
			if end != nil {
				upTo = min(upTo, end.Log)
			}
			n, err := io.Copy(w, io.NewSectionReader(file, from, max(upTo-from, 0)))
			from += n
			if err != nil {
				return err
			}
		}
		if end != nil || dead {
			return nil
		}
		time.Sleep(look)
	}
}

// openPlain opens a file of Out, and nothing else than a file.
func openPlain(out *os.Root, name string) (*os.File, error) {
	info, err := lstat(out, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q isn't a file", name)
	}
	return open(out, name, info)
}

// readEnd gives end.json and what it says, or nil when there is none that can be
// read.
func readEnd(out *os.Root) ([]byte, *End) {
	f, err := openPlain(out, endName)
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxEnd+1))
	var end End
	if err != nil || len(data) > maxEnd || json.Unmarshal(data, &end) != nil || end.Why == "" {
		return nil, nil
	}
	return data, &end
}

// pulse is what was seen of the sign of life of the runner.
type pulse struct{ mtime, since time.Time }

// stale says that the runner showed itself and then didn't for aliveStale by the
// own clock. The time of its file says nothing: it can be anything, and is old
// at the first look after a machine that stood still. Before the first sight it
// isn't stale, as the image of the runner can still be on its way.
func (p *pulse) stale(out *os.Root) bool {
	info, err := out.Lstat(aliveName)
	if err == nil && info.Mode().IsRegular() && !info.ModTime().Equal(p.mtime) {
		p.mtime, p.since = info.ModTime(), time.Now()
	}
	return !p.since.IsZero() && time.Since(p.since) > aliveStale
}
