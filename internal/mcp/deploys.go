package mcp

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	deploysAtOnce = 4
	longestWait   = 45 // seconds; many clients give up on a call after a minute
	usualWait     = 20
	keptFor       = 24 * time.Hour // counted from its start
)

// run is a deploy in a process of its own. It holds the reading end of a pipe as stdin, and ends after its step when
// the pipe closes: by cancel, or by the end of this server, however that comes. It writes to a file, because a pipe
// without a reader would kill it before it has cleaned up.
type run struct {
	dir, ns string
	at      time.Time
	output  *os.File
	hold    io.Closer
	ended   chan struct{} // closed after err is set
	err     error
	stopped bool // guarded by server.mu
}

type inDeploy struct {
	Dir       string `json:"dir" doc:"absolute path of the checkout"`
	Namespace string `json:"namespace"`
	Ref       string `json:"ref,omitempty" doc:"branch or commit; HEAD is the last commit. Without it the files as they are now, committed or not"`
}

type inFollow struct {
	ID    string `json:"id"`
	After int    `json:"after,omitempty" doc:"next of the previous answer"`
	Wait  *int   `json:"wait,omitempty" doc:"seconds, 0 to 45; default 20"`
}

type inCancel struct {
	ID string `json:"id"`
}

type startedAnswer struct {
	ID    string `json:"id"`
	State string `json:"state" enum:"running,stopping,done,failed,cancelled"`
}

type followAnswer struct {
	State   string  `json:"state" enum:"running,stopping,done,failed,cancelled"`
	Output  outside `json:"output"`
	Skipped int     `json:"skipped" doc:"bytes left out before output"`
	Next    int     `json:"next" doc:"give this as after"`
}

func (s *server) deploy(in inDeploy) (startedAnswer, error) {
	if !filepath.IsAbs(in.Dir) {
		return startedAnswer{}, refusal("dir must be an absolute path; catalog lists the checkouts")
	}
	if err := kube.OnlyHere("deploy"); err != nil { // the process below would say it only to follow
		return startedAnswer{}, refusal(err.Error())
	}
	if _, err := open(in.Namespace); err != nil {
		return startedAnswer{}, err
	}
	args := []string{"deploy", filepath.Clean(in.Dir), "-n", in.Namespace, "--until-eof"}
	if in.Ref != "" {
		args = append(args, "--ref="+in.Ref)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	busy := 0
	for id, r := range s.runs {
		if r.over() {
			if time.Since(r.at) > keptFor {
				r.output.Close()
				delete(s.runs, id)
			}
			continue
		}
		if busy++; r.dir == filepath.Clean(in.Dir) && r.ns == in.Namespace {
			return startedAnswer{}, refusal(fmt.Sprintf("deploy %s of this checkout still runs in %s; follow or cancel it first", id, r.ns))
		}
	}
	if busy >= deploysAtOnce {
		return startedAnswer{}, refusal(fmt.Sprintf("%d deploys run already; follow or cancel one first", busy))
	}
	r, err := start(exec.Command(s.exe, args...))
	if err != nil {
		return startedAnswer{}, err
	}
	r.dir, r.ns = filepath.Clean(in.Dir), in.Namespace
	id := strings.ToLower(rand.Text()[:10])
	s.runs[id] = r
	return startedAnswer{id, "running"}, nil
}

func start(cmd *exec.Cmd) (*run, error) {
	output, err := os.CreateTemp("", "ploceus-mcp-")
	if err != nil {
		return nil, err
	}
	_ = os.Remove(output.Name()) // the open file stays usable, and nothing is left behind
	hold, err := cmd.StdinPipe()
	if err != nil {
		output.Close()
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // Ctrl-C for the client is not for docker in the middle of a step
	if err := cmd.Start(); err != nil {
		output.Close()
		return nil, err
	}
	r := &run{at: time.Now(), output: output, hold: hold, ended: make(chan struct{})}
	go func() { r.err = cmd.Wait(); close(r.ended) }()
	return r, nil
}

func (r *run) over() bool {
	select {
	case <-r.ended:
		return true
	default:
		return false
	}
}

func (s *server) find(id string) (*run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runs[id]; r != nil {
		return r, nil
	}
	return nil, refusal(fmt.Sprintf("this server doesn't know deploy %q; a deploy ends with the server that started it. status shows what runs", id))
}

func (s *server) state(r *run) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !r.over() && r.stopped:
		return "stopping"
	case !r.over():
		return "running"
	case r.err == nil:
		return "done"
	case r.stopped:
		return "cancelled"
	}
	return "failed"
}

func (s *server) follow(ctx context.Context, in inFollow) (followAnswer, error) {
	r, err := s.find(in.ID)
	if err != nil {
		return followAnswer{}, err
	}
	s.await(ctx, r.ended, in.Wait)
	state := s.state(r) // before the output is read, so that an end never comes without its last lines
	info, err := r.output.Stat()
	if err != nil {
		return followAnswer{}, err
	}
	size := int(info.Size())
	from := min(max(in.After, 0), size)
	raw := make([]byte, min(size-from, maxText))
	if _, err := r.output.ReadAt(raw, int64(size-len(raw))); err != nil && err != io.EOF {
		return followAnswer{}, err
	}
	text := string(raw)
	if len(raw) < size-from {
		text = tail(text, maxText-1) // starts at a line
	}
	return followAnswer{State: state, Output: outside(text), Skipped: size - from - len(text), Next: size}, nil
}

// await waits until ended closes, for at most the seconds that were asked for.
func (s *server) await(ctx context.Context, ended <-chan struct{}, asked *int) {
	select {
	case <-ended:
	case <-ctx.Done():
	case <-s.left: // the server ends when its calls have, and only then do its deploys stop
	case <-time.After(waitFor(asked)):
	}
}

func waitFor(asked *int) time.Duration {
	wait := usualWait
	if asked != nil {
		wait = min(max(*asked, 0), longestWait)
	}
	return time.Duration(wait) * time.Second
}

func (s *server) cancel(in inCancel) (startedAnswer, error) {
	r, err := s.find(in.ID)
	if err != nil {
		return startedAnswer{}, err
	}
	s.mu.Lock()
	if !r.over() {
		r.stopped = true
	}
	s.mu.Unlock()
	_ = r.hold.Close()
	return startedAnswer{in.ID, s.state(r)}, nil
}
