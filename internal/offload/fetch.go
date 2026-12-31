package offload

// Fetching the reports of a run after its end: the archive comes from the pod
// in pieces, is kept beside the folder that will hold the reports, checked
// against end.json, and only then unpacked.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The limits of a fetch, as variables so that a test can lower them.
var (
	fetchGiveUp = 5 * time.Minute  // without a byte of the reports
	fetchLimit  = int64(200 << 20) // of one archive
)

const fetchHead = 4 << 10

var errTooManyBytes = errors.New("the reports are more than their size")

// fetchReports says why no reports came when there are none, or fetches them and says what came. again says that they
// didn't come for a reason of this machine or of the line, so asking the pod once more can bring them. With silent,
// nothing is said of an end without reports.
func fetchReports(t talk, end *End, folder string, silent bool, say func(string)) (again bool) {
	if end.Reports == nil {
		switch {
		case silent:
		case end.Why == Stopped:
			say("no reports: the run was stopped")
		default:
			say("no reports came back")
		}
		return false
	}
	if err := fetchInto(t, end.Reports, folder, say); err != nil {
		if t.ctx.Err() != nil {
			say("no reports came: the fetching was ended")
			return false
		}
		say("the reports couldn't be fetched: " + quiet(err.Error()))
		return mayComeAgain(err)
	}
	return false
}

// thereAlready is the error for a folder of the reports that isn't made, as something has its name.
type thereAlready string

func (t thereAlready) Error() string {
	return fmt.Sprintf("the folder %s is there already: no reports are written over it", string(t))
}

// mayComeAgain tells a failure of the line, or of this machine, from an archive that is wrong.
func mayComeAgain(err error) bool {
	var file *fs.PathError
	var link *os.LinkError
	return errors.As(err, new(broken)) || errors.As(err, new(thereAlready)) || errors.As(err, &file) || errors.As(err, &link)
}

// fetchInto fills folder, which appears when it is whole. Everything after its parent goes by one name in that parent: a path with
// "link/.." in it would else be one folder to look at and another to remove.
func fetchInto(t talk, r *Reports, folder string, say func(string)) error {
	switch {
	case r.Size < 0:
		return fmt.Errorf("the reports have a size of %d", r.Size)
	case r.Size > fetchLimit:
		return fmt.Errorf("the reports are %d bytes, more than %d", r.Size, fetchLimit)
	}
	folder = filepath.Clean(folder)
	parent, base := filepath.Dir(folder), filepath.Base(folder)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	parentRoot, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer func() { _ = parentRoot.Close() }()
	there := thereAlready(folder)
	if _, err := parentRoot.Lstat(base); err == nil {
		return there
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	archive, err := os.CreateTemp(parent, "."+base+"-*")
	if err != nil {
		return err
	}
	name := archive.Name()
	defer func() {
		_ = archive.Close()
		_ = os.Remove(name)
	}()
	if err := archive.Chmod(0o600); err != nil {
		return err
	}

	if err := downloadReports(t, archive, r, say); err != nil {
		return err
	}
	if err := t.ctx.Err(); err != nil {
		return err
	}

	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, checkContext{r: archive, ctx: t.ctx}); err != nil {
		if cerr := t.ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), r.Sum) {
		return errors.New("the reports don't match their sum")
	}

	if err := t.ctx.Err(); err != nil {
		return err
	}
	got, err := unpackInto(t.ctx, parentRoot, base, archive, there)
	if err != nil {
		return err
	}
	if got.Files == 0 {
		say("reports: no file matched")
		return nil
	}
	line := fmt.Sprintf("reports: %d files in %s", got.Files, folder)
	if skipped := got.Skipped + r.Skipped; skipped > 0 {
		line += fmt.Sprintf(", %d left out", skipped)
	}
	if r.Incomplete {
		line += ", incomplete: over the limit of 100 MiB or 10,000 files"
	}
	say(line)
	return nil
}

// unpack is Unpack. A variable, so that a test can end a process or fail in the middle of it.
var unpack = Unpack

// unpackInto unpacks the archive into a new folder beside base in parent, and gives it that name when it is whole.
// After an error, also the end of ctx, that folder is gone, and so it is when no file matched. there is the error for a
// base that came meanwhile.
func unpackInto(ctx context.Context, parent *os.Root, base string, archive *os.File, there error) (got Unpacked, err error) {
	temp, err := os.MkdirTemp(parent.Name(), "."+base+"-*")
	if err != nil {
		return got, err
	}
	temp = filepath.Base(temp)
	whole := false
	defer func() {
		if cerr := ctx.Err(); cerr != nil && !whole {
			err = cerr
		}
		if !whole {
			err = errors.Join(err, parent.RemoveAll(temp))
		}
	}()
	if err := parent.Chmod(temp, 0o755); err != nil {
		return got, err
	}
	root, err := parent.OpenRoot(temp)
	if err != nil {
		return got, err
	}
	defer func() { _ = root.Close() }()
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return got, err
	}
	got, err = unpack(checkContext{r: archive, ctx: ctx}, root)
	if err != nil || got.Files == 0 {
		return got, err
	}
	if err := ctx.Err(); err != nil {
		return got, err
	}
	// A rename would take the place of an empty folder.
	if _, err := parent.Lstat(base); err == nil {
		return got, there
	} else if !errors.Is(err, fs.ErrNotExist) {
		return got, err
	}
	if err := parent.Rename(temp, base); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return got, there
		}
		return got, err
	}
	whole = true
	return got, nil
}

type checkContext struct {
	r   io.Reader
	ctx context.Context
}

func (c checkContext) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// downloadReports writes exactly r.Size bytes of the archive into dst, asking again after a break from the byte
// that came.
func downloadReports(t talk, dst *os.File, r *Reports, say func(string)) error {
	var have int64
	tries := 0
	told := false
	last := time.Now()
	var cut error // of the last call
	gaveUp := func() error {
		return fmt.Errorf("no reports came for %s after %d of %d bytes: %w", fetchGiveUp, have, r.Size, cut)
	}
	for {
		if err := t.ctx.Err(); err != nil {
			return err
		}
		rem := fetchGiveUp - time.Since(last)
		if rem <= 0 {
			return gaveUp()
		}
		quiet := min(quietLimit, rem)
		n, err := fetchOnce(t, dst, have, r.Size, quiet)
		if cerr := t.ctx.Err(); cerr != nil {
			return cerr
		}
		have += n
		if err != nil && !errors.As(err, new(broken)) {
			return err
		}
		if n > 0 {
			last = time.Now()
			tries, told = 0, false
		}
		if err == nil {
			if have == r.Size {
				return nil
			}
			// An end with 0 says nothing by itself: a cut can do it too, also before the first byte.
			err = broken(fmt.Sprintf("kubectl exec reports stopped at %d of %d bytes", have, r.Size))
		}
		cut = err
		if aerr := t.alive(); aerr != nil && !errors.As(aerr, new(broken)) {
			if cerr := t.ctx.Err(); cerr != nil {
				return cerr
			}
			return aerr
		}
		if cerr := t.ctx.Err(); cerr != nil {
			return cerr
		}
		if time.Since(last) >= fetchGiveUp {
			return gaveUp()
		}
		if !told {
			told = true
			say("the line is down, tries again")
		}
		wait := time.Duration(0)
		if len(sendWaits) > 0 {
			wait = sendWaits[min(tries, len(sendWaits)-1)]
		}
		tries++
		if rem := fetchGiveUp - time.Since(last); wait > rem {
			wait = max(rem, 0)
		}
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-t.ctx.Done():
				timer.Stop()
				return t.ctx.Err()
			case <-timer.C:
			}
		}
	}
}

// fetchOnce asks for the archive from from up to size. It returns how many bytes it wrote and nil when the call
// ended whole, a broken for a break that is tried again, or another error that ends the fetch.
func fetchOnce(t talk, dst *os.File, from, size int64, quietFor time.Duration) (int64, error) {
	callCtx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	wake := make(chan struct{}, 1)
	w := &fetchWriter{
		f: dst, left: size - from, quiet: &last, wake: wake,
		cancel: cancel, stop: make(chan struct{}), check: from == 0,
	}
	cmd := t.command(callCtx, "reports", []string{"--from", strconv.FormatInt(from, 10)}, false)
	errs := &capped{limit: saidLimit}
	cmd.Stderr, cmd.Stdout = errs, w
	if err := cmd.Start(); err != nil {
		return 0, broken("kubectl exec reports: " + quiet(errs.String()+" "+err.Error()))
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	kill := func() {
		cancel()
		_ = cmd.Process.Kill()
	}
	timer := time.NewTimer(quietFor)
	defer timer.Stop()
	var waitErr error
	timedOut := false
loop:
	for {
		select {
		case waitErr = <-done:
			cancel()
			break loop
		case <-w.stop:
			kill()
			select {
			case waitErr = <-done:
			case <-t.ctx.Done():
				return 0, t.ctx.Err()
			}
			break loop
		case <-wake:
			resetTimer(timer, quietFor)
		case <-timer.C:
			idle := time.Since(time.Unix(0, last.Load()))
			if idle < quietFor {
				timer.Reset(quietFor - idle)
				continue
			}
			kill()
			select {
			case waitErr = <-done:
			case <-t.ctx.Done():
				return 0, t.ctx.Err()
			}
			timedOut = true
			break loop
		case <-t.ctx.Done():
			kill()
			return 0, t.ctx.Err()
		}
	}
	if w.bad != nil {
		return w.got, w.bad
	}
	if w.overflow {
		return w.got, errTooManyBytes
	}
	if err := t.ctx.Err(); err != nil {
		return w.got, err
	}
	if timedOut {
		return w.got, broken(fmt.Sprintf("kubectl exec reports was quiet for %s", quietFor))
	}
	if w.check && w.got > 0 && notGzip(w.head) {
		return w.got, notArchive(w.head)
	}
	if waitErr != nil {
		said := errs.String()
		var exit *exec.ExitError
		if errors.As(waitErr, &exit) && exit.ExitCode() == Refused {
			return w.got, errors.New(quiet(firstLine(said)))
		}
		if w.got == 0 && (strings.Contains(said, "unknown command") || strings.Contains(said, "unknown flag") || strings.Contains(said, "flag provided but not defined")) {
			return 0, notArchive([]byte(said))
		}
		return w.got, broken("kubectl exec reports: " + quiet(said+" "+waitErr.Error()))
	}
	return w.got, nil
}

type fetchWriter struct {
	f        *os.File
	left     int64
	got      int64
	head     []byte
	bad      error
	overflow bool
	quiet    *atomic.Int64
	wake     chan<- struct{}
	cancel   context.CancelFunc
	stop     chan struct{}
	once     sync.Once
	check    bool
}

func (w *fetchWriter) fail() {
	w.cancel()
	w.once.Do(func() { close(w.stop) })
}

func (w *fetchWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		w.quiet.Store(time.Now().UnixNano())
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	if w.bad != nil {
		return 0, w.bad
	}
	if len(w.head) < fetchHead {
		w.head = append(w.head, p[:min(len(p), fetchHead-len(w.head))]...)
	}
	if w.check && notGzip(w.head) && (bytes.IndexByte(w.head, '\n') >= 0 || len(w.head) >= fetchHead) {
		w.bad = notArchive(w.head)
		w.fail()
		return 0, w.bad
	}
	if int64(len(p)) > w.left {
		n := int(w.left)
		if n > 0 {
			if _, err := w.write(p[:n]); err != nil {
				return 0, err
			}
		}
		w.overflow = true
		w.fail()
		return len(p), errTooManyBytes
	}
	return w.write(p)
}

func (w *fetchWriter) write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if n > 0 {
		w.got += int64(n)
		w.left -= int64(n)
	}
	if err != nil {
		w.bad = err
		w.fail()
	}
	return n, err
}

func notGzip(head []byte) bool {
	if len(head) == 0 {
		return false
	}
	if head[0] != 0x1f {
		return true
	}
	return len(head) >= 2 && head[1] != 0x8b
}

func notArchive(head []byte) error {
	text := firstLine(string(head))
	if text == "" {
		text = strings.TrimSpace(string(head))
	}
	return errors.New(quiet(text))
}
