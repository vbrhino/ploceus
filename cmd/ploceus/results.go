package main

// What a run leaves on this machine: a folder for each run with its log, and its reports. And the object that --json
// gives of a run.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/offload"
)

// runReport is what --json gives of a run. It is filled where the lines for stderr are made.
type runReport struct {
	ID          string    `json:"id,omitempty"`
	Environment string    `json:"environment"`
	State       string    `json:"state"`
	Exit        int       `json:"exit"`
	Reason      string    `json:"reason"`
	Seconds     *int64    `json:"seconds,omitempty"`
	Tests       *runTests `json:"tests,omitempty"`
	Reports     string    `json:"reports,omitempty"`
	Log         string    `json:"log,omitempty"`
}

type runTests struct {
	Ran      int          `json:"ran"`
	Failed   int          `json:"failed"`
	Skipped  int          `json:"skipped"`
	Failures []runFailure `json:"failures"`
	Remarks  []string     `json:"remarks"`
}

type runFailure struct {
	Suite string `json:"suite"`
	Name  string `json:"name"`
	Why   string `json:"why"`
}

// say prints the line that tells how a run stands, and keeps it.
func (r *runReport) say(errs io.Writer, state, line string) {
	fmt.Fprintln(errs, line)
	r.State, r.Reason = state, line
}

// launchFailed keeps that a Job may be there after a start that failed.
func (r *runReport) launchFailed(err error) {
	if errors.As(err, new(offload.Left)) {
		r.State = offload.RunGoesOn
	}
}

func (r *runReport) took(d time.Duration) {
	seconds := int64(d.Round(time.Second) / time.Second)
	r.Seconds = &seconds
}

// print writes the object when --json asked for it, with every text fit to show; those of the tests are so already.
// err is what ploceus ends with.
func (r *runReport) print(asked bool, out io.Writer, err error) {
	if !asked {
		return
	}
	var code exitCode
	switch {
	case errors.As(err, &code):
		r.Exit = int(code)
	case err != nil:
		r.Exit = 1
	}
	r.State = cmp.Or(r.State, offload.RunUnknown)
	for _, text := range []*string{&r.ID, &r.Environment, &r.Reason, &r.Reports, &r.Log} {
		*text = shown(*text)
	}
	e := json.NewEncoder(out)
	e.SetEscapeHTML(false)
	_ = e.Encode(r) // an stdout that takes nothing leaves nobody to tell
}

// keptRuns is how many folders of runs stay for an environment, that of the new run among them.
const keptRuns = 5

const (
	logName     = "log"
	reportsName = "reports"
)

// outFolder is the folder of --out as a full path, empty without the flag. It may not be there, and its parent must.
func outFolder(patterns []string, o execOptions) (string, error) {
	if !o.Given["out"] {
		return "", nil
	}
	if o.Out == "" {
		return "", errors.New("--out needs a value")
	}
	if len(patterns) == 0 {
		return "", errors.New("--out takes the reports of a run: name them with --report or exec.reports")
	}
	return newOutFolder(o.Out)
}

// newOutFolder is out as a full path of a folder that isn't there, in one that is.
func newOutFolder(out string) (string, error) {
	if out == "" {
		return "", errors.New("--out needs a value")
	}
	folder, err := filepath.Abs(out)
	if err != nil {
		return "", fmt.Errorf("--out: %w", err)
	}
	switch _, err := os.Lstat(folder); {
	case err == nil:
		return "", fmt.Errorf("--out: %s is there already: no reports are written over it", folder)
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("--out: %w", err)
	}
	info, err := os.Stat(filepath.Dir(folder))
	if err != nil {
		return "", fmt.Errorf("--out: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("--out: %s isn't a folder", filepath.Dir(folder))
	}
	return folder, nil
}

// runFolder is the folder of one run. Its log is locked while this process may write in the folder.
type runFolder struct {
	dir  string
	say  func(string)
	mu   sync.Mutex
	log  *os.File // nil when it couldn't be made, is another's, and after close
	busy bool     // another process writes in the folder
	made bool
	bad  bool
}

// newRunFolder takes the folder of a run, after the older ones of the environment went. A log that is there is written
// anew, unless another process writes it. What fails is said and stops nothing.
func newRunFolder(env, id string, say func(string)) *runFolder {
	parent := filepath.Join(config.Home(), "runs", env)
	if abs, err := filepath.Abs(parent); err == nil {
		parent = abs
	}
	r := &runFolder{dir: filepath.Join(parent, id), say: say}
	pruneRuns(parent, id)
	if err := r.create(); err != nil {
		r.cantWrite(err)
	}
	return r
}

func (r *runFolder) create() error {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(r.dir, logName), os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	// The lock first: only its holder may empty the log.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			r.busy = true
			return nil
		}
		return err
	}
	if err := f.Truncate(0); err != nil {
		_ = f.Close()
		return err
	}
	r.log, r.made = f, true
	return nil
}

func (r *runFolder) cantWrite(err error) {
	if !r.bad {
		r.bad = true
		r.say(fmt.Sprintf("the log can't be kept in %s: %v", r.dir, err))
	}
}

// reports is where the reports of the run come: out when it is named, empty without patterns.
func (r *runFolder) reports(patterns []string, out string) string {
	if len(patterns) == 0 {
		return ""
	}
	return cmp.Or(out, filepath.Join(r.dir, reportsName))
}

// alongside gives a writer that keeps in the log what out took.
func (r *runFolder) alongside(out io.Writer) io.Writer { return &logged{out: out, folder: r} }

type logged struct {
	out    io.Writer
	folder *runFolder
}

func (l *logged) Write(p []byte) (int, error) {
	n, err := l.out.Write(p)
	l.folder.keep(p[:max(n, 0)])
	return n, err
}

// keep isn't held up by a writer of the output that blocks: the lock is for the file alone.
func (r *runFolder) keep(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log == nil || r.bad {
		return
	}
	if _, err := r.log.Write(p); err != nil {
		r.cantWrite(err)
	}
}

func (r *runFolder) sayLog(errs io.Writer, report *runReport) {
	if r.made {
		report.Log = filepath.Join(r.dir, logName)
		fmt.Fprintf(errs, "log: %s\n", report.Log)
	}
}

// kept says whether the log of the run is on this machine.
func (r *runFolder) kept() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.made && !r.bad
}

func (r *runFolder) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log != nil {
		_ = r.log.Close()
		r.log = nil
	}
}

// sayTests says what the JUnit XML reports in the folder say, nothing when the folder isn't there or holds no test.
func sayTests(errs io.Writer, report *runReport, folder string) {
	if folder == "" {
		return
	}
	if isFolder(folder) {
		report.Reports = folder
	}
	say := func(indent, line string) { fmt.Fprintln(errs, indent+kube.OneLine(line, 700)) }
	root, err := os.OpenRoot(folder)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			why := "the folder can't be opened: " + err.Error()
			say("", "reports: "+why)
			report.Tests = &runTests{Failures: []runFailure{}, Remarks: []string{kube.OneLine(why, 700)}}
		}
		return
	}
	defer func() { _ = root.Close() }()
	res := offload.Tests(root)
	if res.Total > 0 || len(res.Remarks) > 0 {
		t := &runTests{Ran: res.Total, Failed: len(res.Failed) + res.More, Skipped: res.Skipped,
			Failures: []runFailure{}, Remarks: append([]string{}, res.Remarks...)}
		for _, f := range res.Failed {
			t.Failures = append(t.Failures, runFailure{f.Suite, f.Name, f.Why})
		}
		report.Tests = t
	}
	if res.Total > 0 {
		say("", fmt.Sprintf("tests: %d ran, %d failed, %d skipped", res.Total, len(res.Failed)+res.More, res.Skipped))
	}
	for _, f := range res.Failed {
		line := strings.TrimSpace(f.Suite + " " + f.Name)
		if f.Why != "" {
			line += ": " + f.Why
		}
		say("  ", line)
	}
	if res.More > 0 {
		say("  ", fmt.Sprintf("and %d more", res.More))
	}
	for _, remark := range res.Remarks {
		say("", "reports: "+remark)
	}
}

// pruneRuns removes the folders of older runs, so that with that of the run id keptRuns stay. Only real folders with
// the id of a run as name are counted. An error leaves the folder.
func pruneRuns(parent, id string) {
	root, err := os.OpenRoot(parent)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	var folders []fs.FileInfo
	for _, e := range entries {
		if info, err := root.Lstat(e.Name()); err == nil && info.IsDir() && validRunID(e.Name()) && e.Name() != id {
			folders = append(folders, info)
		}
	}
	slices.SortFunc(folders, func(a, b fs.FileInfo) int { return b.ModTime().Compare(a.ModTime()) })
	for _, f := range folders[min(keptRuns-1, len(folders)):] {
		removeRun(root, f.Name())
	}
}

// removeRun removes the folder of a run when it holds only what a run puts there and no process writes in it.
func removeRun(parent *os.Root, name string) {
	root, err := parent.OpenRoot(name)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	var parts []string // of reports whose fetching was killed
	for _, e := range entries {
		switch {
		case e.Name() == logName && e.Type().IsRegular():
			log, err := root.Open(logName)
			if err != nil {
				return
			}
			defer func() { _ = log.Close() }() // which unlocks
			if syscall.Flock(int(log.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
				return
			}
		case e.Name() == reportsName && e.IsDir():
		case strings.HasPrefix(e.Name(), "."+reportsName+"-") && (e.Type().IsRegular() || e.IsDir()):
			parts = append(parts, e.Name())
		default:
			return
		}
	}
	for _, part := range parts {
		if root.RemoveAll(part) != nil {
			return
		}
	}
	if root.RemoveAll(reportsName) != nil {
		return
	}
	if err := root.Remove(logName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	_ = parent.Remove(name)
}
