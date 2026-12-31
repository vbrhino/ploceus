package main

// What a run leaves on this machine: a folder for each run with its log, and its reports.

import (
	"cmp"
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

	"github.com/vbrhino/ploceus/internal/config"
)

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
	folder, err := filepath.Abs(o.Out)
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
	log  *os.File // nil when it couldn't be made, and after close
	made bool
	bad  bool
}

// newRunFolder makes the folder of a run, after the older ones of the environment went. What fails is said and stops
// nothing.
func newRunFolder(env, id string, say func(string)) *runFolder {
	parent := filepath.Join(config.Home(), "runs", env)
	if abs, err := filepath.Abs(parent); err == nil {
		parent = abs
	}
	r := &runFolder{dir: filepath.Join(parent, id), say: say}
	pruneRuns(parent)
	if err := r.create(); err != nil {
		r.cantWrite(err)
	}
	return r
}

func (r *runFolder) create() error {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(r.dir, logName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	r.log, r.made = f, true
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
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

func (r *runFolder) sayLog(errs io.Writer) {
	if r.made {
		fmt.Fprintf(errs, "log: %s\n", filepath.Join(r.dir, logName))
	}
}

func (r *runFolder) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log != nil {
		_ = r.log.Close()
		r.log = nil
	}
}

// pruneRuns removes the folders of older runs, so that with the one to come keptRuns stay. Only real folders with the
// id of a run as name are counted. An error leaves the folder.
func pruneRuns(parent string) {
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
		if info, err := root.Lstat(e.Name()); err == nil && info.IsDir() && validRunID(e.Name()) {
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
	var parts []string // of an archive whose fetching was killed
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
		case strings.HasPrefix(e.Name(), "."+reportsName+"-") && e.Type().IsRegular():
			parts = append(parts, e.Name())
		default:
			return
		}
	}
	for _, part := range parts {
		if root.Remove(part) != nil {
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
