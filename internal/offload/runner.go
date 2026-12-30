package offload

// The pod of a run has two containers that share folders. In "io" the chunks of
// the source come in and the output goes out; in "run", an image that Ploceus
// doesn't know, Run is process 1: it builds the folder and runs the command.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Folders are the folders that the two containers of a run share. "io" writes in
// Chunks and Ctl, "run" in Work and Out.
type Folders struct{ Chunks, Ctl, Work, Out string }

// InPod are the folders as the pod of a run mounts them.
var InPod = Folders{Chunks: "/chunks", Ctl: "/ctl", Work: "/work", Out: "/out"}

// The times of a run and the limit of its log. Variables, so that a test can lower them.
var (
	look       = 200 * time.Millisecond // between two looks for what another process writes
	aliveEvery = 5 * time.Second
	stopGrace  = 30 * time.Second // from TERM to KILL, when the command was asked to stop
	leftGrace  = 5 * time.Second  // and for what is left of its group after it ended
	drainGrace = time.Second      // for output still on its way when the group is gone
	logLimit   = int64(200 << 20)
	// above ioTotal, for when "io" is gone and can't say that no source comes
	sourceWait = 3*time.Hour + 10*time.Minute
)

const (
	manifestName = "manifest.json"
	endedName    = "ended"
	aliveName    = "alive"
	endName      = "end.json"
	logName      = "log"
)

// Why a run ended.
const (
	Ended    = "ended"
	TimedOut = "timeout"
	Stopped  = "stopped"
	Failed   = "failed" // the folder wasn't built or the command not started
)

const failedExit = 125

// Prepare puts this program into dir as "ploceus", for the container of an image that hasn't got it: whole or not at
// all.
func Prepare(dir string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	from, err := os.Open(self)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.CreateTemp(dir, ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(to.Name()) // gone already after the rename
	_, err = io.Copy(to, from)
	if err := errors.Join(err, to.Chmod(0o755), to.Close()); err != nil {
		return err
	}
	return os.Rename(to.Name(), filepath.Join(dir, "ploceus"))
}

// Command is what a run runs.
type Command struct {
	Args    []string
	Dir     string        // relative to the folder of the source
	Timeout time.Duration // none when 0
}

// End is how a run ended, as end.json holds it.
type End struct {
	Exit    int       `json:"exit"`
	Why     string    `json:"why"`
	Message string    `json:"message,omitempty"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Log     int64     `json:"log"` // the length of the log
}

// Run waits for the manifest, builds the folder, runs the command in it and
// writes how that ended. It reaps every child of its process and takes its TERM
// and INT, so it is for a process that does nothing else. The error says that
// end.json couldn't be written, or the log not made.
func Run(f Folders, c Command, stdout io.Writer) (End, error) {
	stops := make(chan os.Signal, 8)
	signal.Notify(stops, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stops)
	children := make(chan os.Signal, 1)
	signal.Notify(children, syscall.SIGCHLD)
	defer signal.Stop(children)
	// Unhandled, a write to a closed stdout ends the process. Not ignored: the
	// command would inherit that.
	pipes := make(chan os.Signal, 1)
	signal.Notify(pipes, syscall.SIGPIPE)
	defer signal.Stop(pipes)

	end := End{Why: Ended, Start: time.Now()}
	stopAlive := keepAlive(filepath.Join(f.Out, aliveName))
	defer stopAlive()
	log, err := createLog(f.Out)
	if err != nil {
		return end.failed("the log couldn't be made: %v", err), err
	}
	defer log.file.Close()

	built := make(chan error, 1)
	go func() { built <- build(f) }()
	select {
	case sig := <-stops:
		end.Why, end.Exit = Stopped, 128+int(sig.(syscall.Signal))
	case err := <-built:
		switch {
		case errors.Is(err, errNoSource):
			end = end.failed("%v", err)
		case err != nil:
			end = end.failed("the folder couldn't be built: %v", err)
		default:
			end = execute(f, c, end, io.MultiWriter(log, ignoring{stdout}), stops, children)
		}
	}
	stopAlive()
	end.End, end.Log = time.Now(), log.size
	if log.err != nil && end.Message == "" {
		end.Message = fmt.Sprintf("the log couldn't be written: %v", log.err)
	}
	data, err := json.Marshal(end)
	if err == nil {
		// The command can have put anything in its place, such as a folder.
		err = errors.Join(os.RemoveAll(filepath.Join(f.Out, endName)), keep(f.Out, endName, data))
	}
	return end, err
}

func (e End) failed(format string, args ...any) End {
	e.Why, e.Exit, e.Message = Failed, failedExit, fmt.Sprintf(format, args...)
	return e
}

var errNoSource = errors.New("the source never came")

// build waits for the manifest and builds the folder.
func build(f Folders) error {
	for began := time.Now(); ; {
		data, err := os.Open(filepath.Join(f.Ctl, manifestName))
		if err == nil {
			defer data.Close()
			m, err := ReadManifest(data)
			if err != nil {
				return err
			}
			root, err := os.OpenRoot(f.Work)
			if err != nil {
				return err
			}
			defer func() { _ = root.Close() }()
			return Assemble(f.Chunks, m, root)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if exists(filepath.Join(f.Ctl, endedName)) || time.Since(began) >= sourceWait {
			return errNoSource
		}
		time.Sleep(look)
	}
}

// execute runs the command in a process group of its own until nothing of that
// group is left.
func execute(f Folders, c Command, end End, output io.Writer, stops, children <-chan os.Signal) End {
	dir, err := folderOf(f.Work, c.Dir)
	if err != nil {
		return end.failed("%v", err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		return end.failed("the command %q couldn't be started: %v", c.Args[0], err)
	}
	defer r.Close()
	cmd := exec.Command(c.Args[0], c.Args[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	end.Start = time.Now()
	err = cmd.Start()
	w.Close()
	if err != nil {
		return end.failed("the command %q couldn't be started: %v", c.Args[0], err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release() // wait is the one that waits

	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(output, r)
	}()
	status, why := wait(pid, c.Timeout, stops, children)
	end.Why, end.Exit = why, status.ExitStatus()
	if status.Signaled() {
		end.Exit = 128 + int(status.Signal())
	}
	// A process that left the group can hold the output open for ever.
	_ = r.SetReadDeadline(time.Now().Add(drainGrace))
	<-copied
	return end
}

func folderOf(work, dir string) (string, error) {
	if dir == "" {
		return work, nil
	}
	if !filepath.IsLocal(dir) {
		return "", fmt.Errorf("the folder %q isn't inside the source", dir)
	}
	root, err := os.OpenRoot(work)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if info, err := root.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("there is no folder %q in the source", dir)
	}
	return filepath.Join(work, dir), nil
}

// wait gives the status of the command when it and its group are gone. It is the
// only one that waits for children, those that lost their parent too.
func wait(pid int, timeout time.Duration, stops, children <-chan os.Signal) (status syscall.WaitStatus, why string) {
	why = Ended
	var limit, kill <-chan time.Time
	if timeout > 0 {
		limit = time.After(timeout)
	}
	tick := time.NewTicker(look)
	defer tick.Stop()
	signalGroup := func(sig syscall.Signal) { _ = syscall.Kill(-pid, sig) }
	exited, killed := false, false
	for {
		for {
			var s syscall.WaitStatus
			got, err := syscall.Wait4(-1, &s, syscall.WNOHANG, nil)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if got <= 0 {
				break
			}
			if got == pid && !exited {
				exited, status, limit = true, s, nil
				signalGroup(syscall.SIGTERM)
				kill = time.After(leftGrace)
			}
		}
		if exited && (killed || errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH)) {
			return status, why
		}
		select {
		case sig := <-stops:
			if !exited {
				if why == Ended {
					why = Stopped
				}
				limit = nil // the stop has its own time to KILL
				signalGroup(sig.(syscall.Signal))
				if kill == nil {
					kill = time.After(stopGrace)
				}
			}
		case <-limit:
			why = TimedOut
			signalGroup(syscall.SIGTERM)
			kill = time.After(stopGrace)
		case <-kill:
			signalGroup(syscall.SIGKILL)
			// Once the command ended, what KILL doesn't end at once isn't waited for.
			killed, kill = exited, nil
		case <-children:
		case <-tick.C:
		}
	}
}

// keepAlive touches the file until the returned function is called.
func keepAlive(name string) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	touchAlive := func() {
		// Touching follows a link, and the command can have put one there.
		if info, err := os.Lstat(name); err == nil && !info.Mode().IsRegular() {
			_ = os.RemoveAll(name)
		}
		_ = touch(name) // the next one tries again
	}
	touchAlive()
	go func() {
		defer close(stopped)
		every := time.NewTicker(aliveEvery)
		defer every.Stop()
		for {
			select {
			case <-done:
				return
			case <-every.C:
				touchAlive()
			}
		}
	}()
	return sync.OnceFunc(func() { close(done); <-stopped })
}

// touch sets the time of a file to now, and makes it when it isn't there.
func touch(name string) error {
	now := time.Now()
	err := os.Chtimes(name, now, now)
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(f.Chmod(0o644), f.Close())
}

// keep writes a file that another container reads: whole or not at all, and
// with 0644 whatever the umask.
func keep(dir, name string, content []byte) error {
	f, err := os.CreateTemp(dir, ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // gone already after the rename
	_, err = f.Write(content)
	if err := errors.Join(err, f.Chmod(0o644), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// logFile is the output of a command on disk, which stops at logLimit. Its
// writes never fail, so that the command is never blocked.
type logFile struct {
	file *os.File
	size int64
	full bool
	err  error
}

func createLog(out string) (*logFile, error) {
	name := filepath.Join(out, logName)
	if err := os.RemoveAll(name); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return nil, err
	}
	return &logFile{file: f}, nil
}

func (l *logFile) Write(p []byte) (int, error) {
	if l.full {
		return len(p), nil
	}
	part := p[:min(int64(len(p)), logLimit-l.size)]
	l.add(part)
	if len(part) < len(p) && !l.full {
		l.add(fmt.Appendf(nil, "\n[ploceus: the log stops here, at %d bytes]\n", logLimit))
		l.full = true
	}
	return len(p), nil
}

func (l *logFile) add(p []byte) {
	n, err := l.file.Write(p)
	l.size += int64(n)
	if err != nil {
		l.full, l.err = true, err
	}
}

// ignoring is a writer whose failures stop nothing.
type ignoring struct{ io.Writer }

func (w ignoring) Write(p []byte) (int, error) {
	_, _ = w.Writer.Write(p)
	return len(p), nil
}
