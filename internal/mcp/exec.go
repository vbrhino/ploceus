package mcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/offload"
)

const (
	execsAtOnce = 4
	// A follow has no time limit and goes on after its server.
	followsAtOnce = 8
	mostRead      = 1 << 20 // bytes of the object, and of the start of stderr, which has the id of the run
)

// execution is a ploceus exec, or an exec follow, in a process of its own. Unlike a deploy it goes on when this server
// ends: it gets no pipe, and a session of its own. stdout and stderr go to a file each, which the process writes at
// the offset that they share with this server, so they are only read with ReadAt.
type execution struct {
	dir, ns     string
	run         string // the id in the cluster of a follow; of an exec the process says it
	at          time.Time
	out, errs   *os.File
	process     *os.Process
	ended       chan struct{}
	exit        *os.ProcessState // set before ended is closed, read only after it
	interrupted bool             // guarded by server.mu
	told        bool             // its end was in an answer; guarded by server.mu
}

func (e *execution) follows() bool { return e.run != "" }

type inExec struct {
	Dir       string   `json:"dir" doc:"absolute path of the checkout"`
	Namespace string   `json:"namespace"`
	Command   []string `json:"command" doc:"the words of the command, at least one; for a shell: sh, -c and the line"`
	Image     string   `json:"image,omitempty" doc:"the image that the command runs in; without it exec.image of ploceus.yaml"`
	Memory    string   `json:"memory,omitempty" doc:"such as 4Gi"`
	CPU       string   `json:"cpu,omitempty" doc:"such as 2"`
	Timeout   string   `json:"timeout,omitempty" doc:"such as 30m or 2h"`
	Reports   []string `json:"reports,omitempty" doc:"patterns of the files to bring back, such as **/target/surefire-reports"`
	Cache     []string `json:"cache,omitempty" doc:"folders that stay for the next run, written out in full, such as /root/.m2/repository"`
	Fresh     bool     `json:"fresh,omitempty" doc:"start with an empty volume; the caches of this repository in the environment go, and the logs of its ended runs"`
	Wake      bool     `json:"wake,omitempty" doc:"wake a sleeping environment first"`
}

type execStarted struct {
	ID    string `json:"id"`
	State string `json:"state" enum:"starting"`
}

type inExecFollow struct {
	ID        string `json:"id" doc:"of exec, or of a run from status"`
	Namespace string `json:"namespace,omitempty" doc:"needed for an id from status"`
	Wait      *int   `json:"wait,omitempty" doc:"seconds, 0 to 45; default 20"`
}

type execAnswer struct {
	State  string                      `json:"state" enum:"starting,running,succeeded,failed,timed_out,out_of_memory,stopped,unknown,not_started,goes_on"`
	Run    string                      `json:"run,omitempty" doc:"the id of the run in the cluster, once it is known"`
	Output outside                     `json:"output" doc:"the last part of what ploceus said; not the log of the command"`
	Result *offload.RunReport[outside] `json:"result,omitempty" doc:"how it ended"`
	// Partial is set at an end only.
	Partial bool   `json:"partial,omitempty" doc:"another ploceus on this machine holds the run, so the result can lack tests, reports and log; call again with the same id to get them"`
	Cut     string `json:"cut,omitempty" doc:"what was left out to keep the answer small, such as 12 failures and 3 remarks left out; reports has every failure"`
}

var endStates = []string{offload.RunSucceeded, offload.RunFailed, offload.RunTimedOut, offload.RunOutOfMemory,
	offload.RunStopped, offload.RunUnknown, offload.RunNotStarted, offload.RunGoesOn}

func (s *server) exec(in inExec) (execStarted, error) {
	if !filepath.IsAbs(in.Dir) {
		return execStarted{}, refusal("dir must be an absolute path; catalog lists the checkouts")
	}
	// Else the start fails with an error that names the program of ploceus.
	if info, err := os.Stat(in.Dir); err != nil || !info.IsDir() {
		return execStarted{}, refusal(fmt.Sprintf("dir %s is no folder; catalog lists the checkouts", in.Dir))
	}
	if len(in.Command) == 0 {
		return execStarted{}, refusal("command needs at least one word")
	}
	if _, err := open(in.Namespace); err != nil {
		return execStarted{}, err
	}
	// Each value in one word with its flag, and the command after --, so that none is read as a flag.
	args := []string{"exec", "-n=" + in.Namespace, "--json"}
	for _, f := range [][2]string{{"image", in.Image}, {"memory", in.Memory}, {"cpu", in.CPU}, {"timeout", in.Timeout}} {
		if f[1] != "" {
			args = append(args, "--"+f[0]+"="+f[1])
		}
	}
	for _, pattern := range in.Reports {
		args = append(args, "--report="+pattern)
	}
	for _, path := range in.Cache {
		args = append(args, "--cache="+path)
	}
	if in.Fresh {
		args = append(args, "--fresh")
	}
	if in.Wake {
		args = append(args, "--wake")
	}
	args = append(append(args, "--"), in.Command...)
	dir := filepath.Clean(in.Dir)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.forget()
	busy := 0
	for id, e := range s.execs {
		if e.follows() || e.over() {
			continue
		}
		if busy++; e.dir == dir && e.ns == in.Namespace {
			return execStarted{}, refusal(fmt.Sprintf("run %s of this checkout still goes on in %s; follow or stop it first", id, e.ns))
		}
	}
	if busy >= execsAtOnce {
		return execStarted{}, refusal(fmt.Sprintf("%d runs started here go on already; follow or stop one first", busy))
	}
	cmd := exec.Command(s.exe, args...)
	cmd.Dir = dir
	id, _, err := s.launch(cmd, &execution{dir: dir, ns: in.Namespace})
	return execStarted{id, "starting"}, err
}

// launch starts the process of e and keeps e under an id of this server. s.mu is held.
func (s *server) launch(cmd *exec.Cmd, e *execution) (string, *execution, error) {
	var files [2]*os.File
	for i := range files {
		f, err := os.CreateTemp("", "ploceus-mcp-")
		if err != nil {
			return "", nil, err
		}
		_ = os.Remove(f.Name())
		files[i] = f
	}
	e.out, e.errs = files[0], files[1]
	cmd.Stdout, cmd.Stderr = e.out, e.errs
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // neither Ctrl-C for the client nor the end of its terminal
	cmd.Env = childEnv()
	if err := cmd.Start(); err != nil {
		_, _ = e.out.Close(), e.errs.Close()
		return "", nil, err
	}
	e.at, e.process, e.ended = time.Now(), cmd.Process, make(chan struct{})
	go func() { _ = cmd.Wait(); e.exit = cmd.ProcessState; close(e.ended) }()
	id := strings.ToLower(rand.Text()[:10]) // longer than the id of a run, so never taken for one
	s.execs[id] = e
	return id, e, nil
}

// childEnv is the environment of this server with full paths, as exec runs in the folder of the checkout, and with
// the word to exec that an agent starts its run.
func childEnv() []string {
	env := append(os.Environ(), "PLOCEUS_AGENT=1") // the last one counts
	for name, path := range map[string]string{"PLOCEUS_HOME": config.Home(), "PLOCEUS_CONFIG": os.Getenv("PLOCEUS_CONFIG")} {
		if full, err := filepath.Abs(path); err == nil && path != "" {
			env = append(env, name+"="+full) // the last one counts
		}
	}
	return env
}

// forget drops what ended and was started more than keptFor ago. s.mu is held.
func (s *server) forget() {
	for id, e := range s.execs {
		if e.over() && time.Since(e.at) > keptFor {
			_, _ = e.out.Close(), e.errs.Close()
			delete(s.execs, id)
		}
	}
}

func (e *execution) over() bool {
	select {
	case <-e.ended:
		return true
	default:
		return false
	}
}

// report is the object that an ended process gave, nil when there is none that can be read.
func (e *execution) report() *offload.RunReport[outside] {
	var r offload.RunReport[outside]
	if json.NewDecoder(io.NewSectionReader(e.out, 0, mostRead)).Decode(&r) != nil || !slices.Contains(endStates, r.State) {
		return nil
	}
	return &r
}

// state is how the run of an ended process stands. s.mu is held.
func (e *execution) state() string {
	if r := e.report(); r != nil {
		return r.State
	}
	// An exec that the interrupt of execStop reaches before it listens dies of it, and has made nothing by then.
	if !e.follows() && e.interrupted && e.exit != nil {
		if status, ok := e.exit.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGINT {
			return offload.RunNotStarted
		}
	}
	return offload.RunUnknown
}

// cluster is the id of the run in the cluster, empty as long as it isn't known. The last line counts: the names of
// files that stay behind are printed before it, as they are.
func (e *execution) cluster() string {
	if e.follows() {
		return e.run
	}
	if e.over() {
		if r := e.report(); r != nil && runID.MatchString(r.ID) {
			return r.ID
		}
	}
	said, _ := io.ReadAll(io.NewSectionReader(e.errs, 0, mostRead))
	lines := regexp.MustCompile(`(?m)^run ([0-9a-f]{8}) in `+regexp.QuoteMeta(e.ns)+"\n").FindAllSubmatch(said, -1)
	if len(lines) == 0 {
		return ""
	}
	return string(lines[len(lines)-1][1])
}

// lost says that a process ended without knowing how the run did, so that another follow may learn it.
func (e *execution) lost() bool {
	if !e.over() {
		return false
	}
	r := e.report()
	return r == nil || r.State == offload.RunUnknown || r.State == offload.RunGoesOn
}

// keptNothing says that a follow ended while another process held the folder of the run, and so without its tests.
func (e *execution) keptNothing() bool {
	if !e.follows() || !e.over() {
		return false
	}
	said, _ := io.ReadAll(io.NewSectionReader(e.errs, 0, mostRead))
	return strings.Contains("\n"+string(said), "\n"+offload.KeptNothing(e.run)+"\n")
}

// execution finds the process of an id of exec or of a run, and starts a follow of a run that none here has.
func (s *server) execution(id, ns string) (*execution, error) {
	s.mu.Lock()
	s.forget()
	e := s.execs[id]
	s.mu.Unlock()
	if e != nil && !e.follows() {
		if ns != "" && ns != e.ns {
			return nil, refusal(fmt.Sprintf("run %s is in %s", id, e.ns))
		}
		return e, nil
	}
	if !runID.MatchString(id) {
		return nil, refusal(fmt.Sprintf("this server doesn't know run %q; status lists the runs of an environment", id))
	}
	if ns == "" {
		return nil, refusal("an id from status needs its namespace")
	}
	if _, err := open(ns); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var follow *execution
	for key, e := range s.execs {
		switch {
		case e.ns != ns || e.cluster() != id:
		case !e.follows():
			if !e.lost() {
				return e, nil
			}
		case e.told && (e.lost() || e.keptNothing()): // not before its end was given to somebody
			delete(s.execs, key)
		default:
			follow = e
		}
	}
	if follow != nil {
		return follow, nil
	}
	going := 0
	for _, e := range s.execs {
		if e.follows() && !e.over() {
			going++
		}
	}
	if going >= followsAtOnce {
		return nil, refusal(fmt.Sprintf("%d follows go on already; wait until one has ended", going))
	}
	_, e, err := s.launch(exec.Command(s.exe, "exec", "follow", id, "-n="+ns, "--json"), &execution{ns: ns, run: id})
	return e, err
}

func (s *server) execFollow(ctx context.Context, in inExecFollow) (execAnswer, error) {
	e, err := s.execution(in.ID, in.Namespace)
	if err != nil {
		return execAnswer{}, err
	}
	s.await(ctx, e.ended, in.Wait)
	over := e.over() // before the files are read, so that an end never comes without its last lines
	a := execAnswer{State: "starting", Run: e.cluster()}
	if a.Run != "" {
		a.State = "running"
	}
	if over {
		s.mu.Lock()
		a.State = e.state()
		s.mu.Unlock()
		if a.Result = e.report(); a.Result != nil {
			shorten(a.Result)
		}
		a.Partial = e.keptNothing()
	}
	info, err := e.errs.Stat()
	if err != nil {
		return execAnswer{}, err
	}
	raw := make([]byte, min(info.Size(), maxText))
	if _, err := e.errs.ReadAt(raw, info.Size()-int64(len(raw))); err != nil && err != io.EOF {
		return execAnswer{}, err
	}
	text := string(raw)
	if int64(len(raw)) < info.Size() {
		text = tail(text, maxText-1) // starts at a line
	}
	a.Output = outside(text)
	if over {
		s.mu.Lock()
		e.told = true
		s.mu.Unlock()
	}
	return fitRun(a, maxAnswer), nil
}

// shorten cuts the texts of an object, as short does with every remark.
func shorten(r *offload.RunReport[outside]) {
	r.Reason = short(string(r.Reason))
	if t := r.Tests; t != nil {
		t.Failures = append([]offload.RunFailure[outside]{}, t.Failures...)
		for i, f := range t.Failures {
			t.Failures[i] = offload.RunFailure[outside]{Suite: short(string(f.Suite)), Name: short(string(f.Name)), Why: short(string(f.Why))}
		}
		remarks := []outside{}
		for _, m := range t.Remarks {
			remarks = append(remarks, short(string(m)))
		}
		t.Remarks = remarks
	}
}

// fitRun cuts until the answer is small enough to be given: the output first, which repeats the failed tests, then
// failures and remarks from the end. It says in cut how many of those are gone.
func fitRun(a execAnswer, most int) execAnswer {
	failures, remarks := 0, 0
	for len(encode(a)) > most {
		var t *offload.RunTests[outside]
		if a.Result != nil {
			t = a.Result.Tests
		}
		switch {
		case len(a.Output) > 1000:
			a.Output = outside(tail(string(a.Output), len(a.Output)/2))
			continue
		case t != nil && len(t.Remarks) > 0:
			t.Remarks = t.Remarks[:len(t.Remarks)-1]
			remarks++
		case t != nil && len(t.Failures) > 0:
			t.Failures = t.Failures[:len(t.Failures)-1]
			failures++
		default:
			return a
		}
		a.Cut = leftOut(failures, remarks, a.Result.Reports != "")
	}
	return a
}

func leftOut(failures, remarks int, reports bool) string {
	var what []string
	for _, c := range []struct {
		n    int
		word string
	}{{failures, "failure"}, {remarks, "remark"}} {
		if c.n == 1 {
			what = append(what, "1 "+c.word)
		} else if c.n > 1 {
			what = append(what, fmt.Sprintf("%d %ss", c.n, c.word))
		}
	}
	said := strings.Join(what, " and ") + " left out"
	if reports && failures > 0 { // a remark is about a report and in none
		said += "; reports has every failure"
	}
	return said
}

// execStop stops a run, or cancels the start of one of exec that isn't known yet.
func (s *server) execStop(in inRun) (stopAnswer, error) {
	s.mu.Lock()
	e := s.execs[in.Run]
	s.mu.Unlock()
	if e != nil && !e.follows() && e.ns == in.Namespace {
		over := e.over() // before the id is read, so that an end never hides one
		id := e.cluster()
		if id == "" {
			s.mu.Lock()
			defer s.mu.Unlock()
			if over {
				if state := e.state(); state == offload.RunUnknown || state == offload.RunGoesOn {
					return stopAnswer{"it ended without the id of its run, which may go on; status lists the runs of " + e.ns}, nil
				}
				return stopAnswer{"it had ended before there was a run"}, nil
			}
			// Once: a second interrupt makes exec leave the run behind.
			if !e.interrupted {
				e.interrupted = true
				_ = e.process.Signal(os.Interrupt)
			}
			return stopAnswer{"the start is being cancelled; exec_follow says how it ended"}, nil
		}
		in.Run = id
	}
	return stopRun(in)
}
