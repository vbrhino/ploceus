package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/offload"
	"github.com/vbrhino/ploceus/internal/runs"
)

const followLog = "compiles\ntests fail\n"

// takenAway is what follow says of a pod that is gone, when nothing proves a stop.
const takenAway = "was taken away, by ploceus exec stop or by the start of another run of the repository"

// started is a run that exec --detach left.
type started struct {
	c         *kubetest.Cluster
	pod       *execPod
	id        string
	job, name string // of the Job and of its pod
}

// detached starts a run with reports that ends with 3, and leaves it.
func detached(t *testing.T, change ...func(*execPod)) started {
	t.Helper()
	var s started
	s.c = reportsRun(t, "exec: {reports: [target]}\n", followLog, append(change, func(p *execPod) { s.pod = p })...)
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--detach", "--", "make")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	job := execJobs(t)[0]
	meta := job["metadata"].(map[string]any)
	uid := meta["uid"].(string)
	s.id, s.job = runs.ID(uid), meta["name"].(string)
	if stdout != s.id+"\n" {
		t.Fatalf("stdout %q isn't the id %s alone", stdout, s.id)
	}
	if want := "ploceus exec follow " + s.id + " -n " + execNS + "\n"; !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
	// The ids of the fake are too short for follow, which takes those of a cluster.
	meta["uid"], s.id = "abcd1234-0000", "abcd1234"
	s.c.Pod(execNS, s.job, func(pod map[string]any) {
		pod["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{"kind": "Job", "name": s.job, "uid": meta["uid"]}}
	})
	s.c.Jobs(execNS, job)
	var pods struct{ Items []kube.Pod }
	if err := (kube.Cluster{NS: execNS}).Get(&pods, "pods"); err != nil {
		t.Fatal(err)
	}
	s.name = pods.Items[0].Metadata.Name
	return s
}

func (s started) folder() string {
	return filepath.Join(os.Getenv("PLOCEUS_HOME"), "runs", execNS, s.id)
}

func (s started) follow(t *testing.T, more ...string) (stdout, stderr string, code int) {
	t.Helper()
	stdout, stderr, err := execDispatch(t, append([]string{"exec", "follow", s.id, "-n", execNS}, more...)...)
	return stdout, stderr, exitCodeOf(t, err)
}

// letGo makes the pod one that holds nothing any more, its command ended as said.
func (s started) letGo(t *testing.T, exit int, reason string) {
	t.Helper()
	s.c.Pod(execNS, s.job, func(pod map[string]any) {
		pod["status"] = map[string]any{"phase": "Succeeded", "containerStatuses": []any{
			map[string]any{"name": "run", "state": map[string]any{"terminated": map[string]any{"exitCode": exit, "reason": reason}}},
			map[string]any{"name": "io", "state": map[string]any{"terminated": map[string]any{"exitCode": 0}}},
		}}
	})
	s.c.Log(execNS, s.name, kube.RunContainer, "what Kubernetes has\n")
}

// Catches: detach leaving a folder, saying done, or printing anything but the id; and the pod left without its log.
func TestDetachLeavesTheRunToAFollow(t *testing.T) {
	s := detached(t)
	if got := s.pod.asked("done") + s.pod.asked("log"); got != 0 {
		t.Errorf("asked %v", s.pod.verbs)
	}
	if folders := runFolders(t); len(folders) != 0 {
		t.Errorf("folders %v", folders)
	}
	stdout, stderr, code := s.follow(t)
	if code != 3 || stdout != followLog {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
	}
	log := filepath.Join(s.folder(), "log")
	if got := fileText(t, log); got != followLog {
		t.Errorf("log %q", got)
	}
	if got := fileText(t, filepath.Join(s.folder(), "reports", "r.xml")); got != "report" {
		t.Errorf("report %q", got)
	}
	if !strings.HasSuffix(stderr, "log: "+log+"\n") || !strings.Contains(stderr, "the command ended with exit code 3\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: the id given while the command has no source yet.
func TestDetachReturnsOnlyWhenTheSourceIsThere(t *testing.T) {
	holding, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	reportsRun(t, "", "", func(p *execPod) {
		p.before = func(verb string) {
			if verb == "receive" {
				once.Do(func() { close(holding); <-release })
			}
		}
	})
	var stdout, errs lockedBuffer
	o := execOpts(make(chan os.Signal, 1))
	o.Detach = true
	done := make(chan error, 1)
	go func() { done <- execCommand(context.Background(), &stdout, &errs, o) }()
	if !waitClosed(holding) {
		t.Fatalf("no chunk was sent; stderr:\n%s", errs.String())
	}
	if got := stdout.String(); got != "" {
		t.Errorf("stdout %q while the source comes", got)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil || stdout.String() != runs.ID(execJobs(t)[0]["metadata"].(map[string]any)["uid"].(string))+"\n" {
			t.Errorf("%v, stdout %q; stderr:\n%s", err, stdout.String(), errs.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("detach didn't return; stderr:\n%s", errs.String())
	}
}

// Catches: --out taken and then dropped, after a run was started.
func TestDetachTakesNoFolder(t *testing.T) {
	c := reportsRun(t, "", "")
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--report", "a", "--out", "new", "--detach", "--", "make")
	if got := exitCodeOf(t, err); got != 125 || !strings.Contains(stderr, "--detach fetches nothing") {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	if calls := c.Calls(); len(calls) != 0 {
		t.Errorf("asked %v", calls)
	}
}

// Catches: follow giving 0, or another code, for a command that failed.
func TestFollowGivesTheCodeOfTheRun(t *testing.T) {
	for name, c := range map[string]struct {
		end      *offload.End
		after    func(*testing.T, started) // what becomes of the run before it is followed
		code     int
		says     string
		stdout   string
		noFolder bool
	}{
		"failed while the pod holds": {code: 3, says: "exit code 3", stdout: followLog},
		"failed after it let go": {code: 3, says: "exit code 3", stdout: "what Kubernetes has\n", noFolder: true,
			after: func(t *testing.T, s started) { s.letGo(t, 3, "Error") }},
		"out of memory after it let go": {code: 137, says: "out of memory at 4Gi", stdout: "what Kubernetes has\n", noFolder: true,
			after: func(t *testing.T, s started) { s.letGo(t, 137, "OOMKilled") }},
		"the time limit": {end: &offload.End{Why: offload.TimedOut}, code: 124, says: "its time limit", stdout: followLog},
		"stopped while the pod holds": {end: &offload.End{Why: offload.Stopped, Exit: 143}, code: 143,
			says: "the run was stopped", stdout: followLog},
		"stopped": {code: 125, says: takenAway, noFolder: true, after: func(t *testing.T, s started) {
			if _, stderr, err := execDispatch(t, "exec", "stop", s.id, "-n", execNS); err != nil {
				t.Fatalf("%v; %s", err, stderr)
			}
		}},
		"stopped while its command goes on": {code: 125, says: "run abcd1234 was stopped\n", noFolder: true,
			stdout: "what Kubernetes has\n", after: func(_ *testing.T, s started) {
				s.c.Log(execNS, s.name, kube.RunContainer, "what Kubernetes has\n")
				s.c.Pod(execNS, s.job, func(pod map[string]any) {
					pod["metadata"].(map[string]any)["deletionTimestamp"] = kube.Now()
					pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{
						map[string]any{"name": "run", "state": map[string]any{"running": map[string]any{}}},
						map[string]any{"name": "io", "state": map[string]any{"running": map[string]any{}}},
					}}
				})
			}},
		"stopped, and its command ended with 0": {code: 125, says: takenAway, noFolder: true,
			stdout: "what Kubernetes has\n", after: func(t *testing.T, s started) {
				s.letGo(t, 0, "Completed")
				s.c.Pod(execNS, s.job, func(pod map[string]any) {
					pod["metadata"].(map[string]any)["deletionTimestamp"] = kube.Now()
				})
			}},
		"nothing recorded": {code: 125, says: "nothing says how it ended", stdout: "what Kubernetes has\n", noFolder: true,
			after: func(t *testing.T, s started) {
				s.letGo(t, 0, "")
				s.c.Pod(execNS, s.job, func(pod map[string]any) { pod["status"] = map[string]any{"phase": "Failed"} })
			}},
	} {
		t.Run(name, func(t *testing.T) {
			s := detached(t, func(p *execPod) {
				if c.end != nil {
					p.end = c.end
				}
			})
			if c.after != nil {
				c.after(t, s)
			}
			stdout, stderr, code := s.follow(t)
			if code != c.code || stdout != c.stdout && !strings.HasSuffix(stdout, " "+c.stdout) || !strings.Contains(stderr, c.says) {
				t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
			}
			if c.noFolder && len(runFolders(t)) != 0 {
				t.Errorf("folders %v", runFolders(t))
			}
			gone := "the reports of run " + s.id + " are gone"
			if let := c.noFolder && !strings.Contains(name, "stopped"); strings.Contains(stderr, gone) != let {
				t.Errorf("says that the reports are gone: %v; stderr:\n%s", !let, stderr)
			}
		})
	}
}

// Catches: an unknown id that is waited for, or taken for a stopped run.
func TestFollowSaysWhenThereIsNoRun(t *testing.T) {
	execHome(t)
	execCluster(t, nil, "", nil)
	_, stderr, err := execDispatch(t, "exec", "follow", "abcd1234", "-n", execNS)
	want := "error: there is no run abcd1234 in team; ploceus exec list shows them\n"
	if got := exitCodeOf(t, err); got != 125 || stderr != want {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
}

// Catches: a wrong id or a flag of a run asking the cluster.
func TestFollowRefusesBeforeTheCluster(t *testing.T) {
	execHome(t)
	c := execCluster(t, nil, "", nil)
	for _, args := range [][]string{
		{"../x"}, {"abcd123"}, {"ABCD1234"}, {}, {"abcd1234", "more"}, {"abcd1234", "--image", "maven:3"}, {"abcd1234", "--detach"},
	} {
		_, stderr, err := execDispatch(t, append([]string{"exec", "follow", "-n", execNS}, args...)...)
		if got := exitCodeOf(t, err); got != 125 || !strings.HasPrefix(stderr, "error: ") {
			t.Errorf("%v: exit code %d; stderr:\n%s", args, got, stderr)
		}
	}
	if calls := c.Calls(); len(calls) != 0 {
		t.Errorf("asked %v", calls)
	}
}

// Catches: a run that waits its turn taken for one that is over, the reason said at every look, and its stop not told.
func TestFollowWaitsWithARunInTheQueue(t *testing.T) {
	for name, stopped := range map[string]bool{"released": false, "stopped": true} {
		t.Run(name, func(t *testing.T) {
			execHome(t)
			pod := newExecPod(t, "", nil)
			c := execCluster(t, pod, "", nil)
			job := runJob("exec-shop-1", "abcd1234-1", "make", "sam")
			job["metadata"].(map[string]any)["annotations"].(map[string]any)[kube.MessageKey] = "no node has room"
			c.Jobs(execNS, job)
			looks := 0
			var released func()
			c.Before(func(args string) string {
				if strings.Contains(args, "get -o json jobs -l") {
					if looks++; looks == 3 {
						released()
					}
				}
				return ""
			})
			released = func() {
				k := kube.Cluster{NS: execNS}
				if stopped {
					if _, err := k.Run(nil, "delete", "--raw", "/apis/batch/v1/namespaces/team/jobs/exec-shop-1"); err != nil {
						t.Error(err)
					}
					return
				}
				releaseExecJobs(t, c)
				pod.log, pod.end = "done\n", &offload.End{Why: offload.Ended}
				pod.finish()
			}
			stdout, stderr, err := execDispatch(t, "exec", "follow", "abcd1234", "-n", execNS)
			code, out, says := 0, "done\n", "log: "
			if stopped {
				code, out, says = 125, "", "run abcd1234 was stopped\n"
			}
			if got := exitCodeOf(t, err); got != code || stdout != out || !strings.Contains(stderr, says) {
				t.Fatalf("exit code %d, stdout %q; stderr:\n%s", got, stdout, stderr)
			}
			if got := strings.Count(stderr, "waits its turn: no node has room\n"); got != 1 {
				t.Errorf("said %d times:\n%s", got, stderr)
			}
		})
	}
}

// Catches: a signal to a follow stopping the run, or the follow going on.
func TestFollowEndsAtASignalAndLeavesTheRun(t *testing.T) {
	for name, c := range map[string]struct {
		during string
		sig    syscall.Signal
		code   int
		says   string
	}{
		"while it runs":      {"log", syscall.SIGINT, 130, "goes on in team; ploceus exec stop "},
		"while it waits":     {"queue", syscall.SIGTERM, 143, "goes on in team; ploceus exec stop "},
		"while reports come": {"reports", syscall.SIGINT, 130, "fetches the reports again within 30 minutes"},
	} {
		t.Run(name, func(t *testing.T) {
			sigs := make(chan os.Signal, 1)
			hang := func(e kubetest.Exec, _ int64) int {
				sigs <- c.sig
				<-e.Gone
				return 1
			}
			s := detached(t)
			switch c.during {
			case "log":
				s.pod.onLog(hang)
			case "reports":
				s.pod.onReports(hang)
			case "queue":
				k := kube.Cluster{NS: execNS}
				if _, err := k.Run(nil, "patch", "job", s.job, "--type=merge", "-p", `{"spec":{"suspend":true}}`); err != nil {
					t.Fatal(err)
				}
				s.c.Pod(execNS, s.job, func(pod map[string]any) { pod["status"] = map[string]any{"phase": "Pending"} })
				var once sync.Once
				s.c.Before(func(args string) string {
					if strings.Contains(args, "get -o json jobs -l") {
						once.Do(func() { sigs <- c.sig })
					}
					return ""
				})
			}
			writes := len(changes(s.c))
			var errs lockedBuffer
			done := make(chan error, 1)
			go func() {
				done <- followCommand(context.Background(), io.Discard, &errs, followOptions{NS: execNS, ID: s.id, signals: sigs})
			}()
			select {
			case err := <-done:
				if got := exitCodeOf(t, err); got != c.code || !strings.Contains(errs.String(), c.says) {
					t.Errorf("exit code %d; stderr:\n%s", got, errs.String())
				}
			case <-time.After(15 * time.Second):
				t.Fatalf("follow goes on; stderr:\n%s", errs.String())
			}
			if made := changes(s.c)[writes:]; len(made) != 0 || s.pod.asked("done") != 0 {
				t.Errorf("wrote %v, asked %v", made, s.pod.verbs)
			}
		})
	}
}

// changes are the calls that delete or patch.
func changes(c *kubetest.Cluster) (made []string) {
	for _, call := range c.Calls() {
		if strings.Contains(call, "delete --raw") || strings.Contains(call, "patch ") {
			made = append(made, call)
		}
	}
	return made
}

// Catches: a run that ends without the runner's end during a follow taken for something else than it is, its log
// printed a second time, and a log that was cut passed off as whole.
func TestFollowOfARunThatEndsWithoutAnEnd(t *testing.T) {
	const part = "compiles\n"
	exited := func(s started, exit int, ioRuns bool) {
		s.c.Pod(execNS, s.job, func(pod map[string]any) {
			io := map[string]any{"terminated": map[string]any{"exitCode": 0}}
			phase := "Succeeded"
			if ioRuns {
				io, phase = map[string]any{"running": map[string]any{}}, "Running"
			}
			pod["status"] = map[string]any{"phase": phase, "containerStatuses": []any{
				map[string]any{"name": "run", "state": map[string]any{"terminated": map[string]any{"exitCode": exit, "reason": "Completed"}}},
				map[string]any{"name": "io", "state": io},
			}}
		})
	}
	remove := func(t *testing.T, path string) {
		if _, err := (kube.Cluster{NS: execNS}).Run(nil, "delete", "--raw", path); err != nil {
			t.Error(err)
		}
	}
	cut := "the log stops at 9 bytes and may be incomplete"
	for name, c := range map[string]struct {
		before func(started)             // the look of follow
		during func(*testing.T, started) // the log call, after its part
		broken bool                      // the log call
		code   int
		says   []string
		never  string
	}{
		"its pod is deleted": {broken: true, code: 125, says: []string{takenAway, cut}, never: "was stopped",
			during: func(t *testing.T, s started) { remove(t, "/api/v1/namespaces/team/pods/"+s.name) }},
		"its Job is over its own time": {broken: true, code: 125, says: []string{"nothing says how it ended", cut}, never: "taken away",
			during: func(t *testing.T, s started) {
				remove(t, "/api/v1/namespaces/team/pods/"+s.name)
				job := execJobs(t)[0]
				job["status"] = map[string]any{"failed": 1, "conditions": []any{
					map[string]any{"type": "Failed", "status": "True", "reason": "DeadlineExceeded"}}}
				s.c.Jobs(execNS, job)
			}},
		"its Job is deleted": {broken: true, code: 125, says: []string{"nothing says how it ended", cut}, never: "was stopped",
			during: func(t *testing.T, s started) { remove(t, "/apis/batch/v1/namespaces/team/jobs/"+s.job) }},
		"its runner is gone and the exit code is recorded": {code: 3, says: []string{"exit code 3", cut, "ploceus logs -n team abcd1234"},
			during: func(_ *testing.T, s started) { exited(s, 3, true) }},
		"its pod lets go halfway the log": {broken: true, code: 0, says: []string{cut},
			during: func(_ *testing.T, s started) { exited(s, 0, false) }},
		"the pod of its ended command is deleted": {broken: true, code: 0, says: []string{cut}, never: "was stopped",
			before: func(s started) { exited(s, 0, true) },
			during: func(t *testing.T, s started) { remove(t, "/api/v1/namespaces/team/pods/"+s.name) }},
		"the pod of its ended command is being deleted": {broken: true, code: 0, says: []string{cut}, never: "taken away",
			before: func(s started) { exited(s, 0, true) },
			during: func(_ *testing.T, s started) {
				s.c.Pod(execNS, s.job, func(pod map[string]any) {
					pod["metadata"].(map[string]any)["deletionTimestamp"] = kube.Now()
				})
			}},
	} {
		t.Run(name, func(t *testing.T) {
			s := detached(t, func(p *execPod) { p.end = nil })
			s.c.Log(execNS, s.name, kube.RunContainer, "what Kubernetes has\n")
			if c.before != nil {
				c.before(s)
			}
			var once sync.Once
			s.pod.onLog(func(e kubetest.Exec, from int64) int {
				once.Do(func() {
					_, _ = io.WriteString(e.Out, part)
					c.during(t, s)
				})
				if c.broken {
					return 1
				}
				return 0
			})
			stdout, stderr, code := s.follow(t)
			if code != c.code || stdout != part {
				t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
			}
			for _, says := range c.says {
				if !strings.Contains(stderr, says) {
					t.Errorf("stderr lacks %q:\n%s", says, stderr)
				}
			}
			if c.never != "" && strings.Contains(stderr, c.never) {
				t.Errorf("stderr says %q:\n%s", c.never, stderr)
			}
		})
	}
}

// Catches: a run whose pod another run of its repository took told as one that somebody stopped, also when the Job of
// that other run is gone.
func TestFollowDoesNotCallAReleasedRunStopped(t *testing.T) {
	for name, discarded := range map[string]bool{"the other run is there": false, "the other run was given up": true} {
		t.Run(name, func(t *testing.T) {
			s := detached(t)
			s.c.Pod(execNS, s.job, func(pod map[string]any) {
				pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{
					map[string]any{"name": "run", "state": map[string]any{"terminated": map[string]any{"exitCode": 0, "reason": "Completed"}}},
					map[string]any{"name": "io", "state": map[string]any{"running": map[string]any{}}},
				}}
			})
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if discarded {
				s.c.Before(func(args string) string {
					// The new run looks for its pod once that of the ended one is taken.
					if strings.Contains(args, "get -o json pods") && len(podDeletes(s.c)) > 0 {
						cancel(context.Canceled)
					}
					return ""
				})
			}
			o := execOpts(make(chan os.Signal, 1))
			o.Detach = true
			var errs lockedBuffer
			err := execCommand(ctx, io.Discard, &errs, o)
			code, jobs := 0, 2
			if discarded {
				code, jobs = 130, 1
			}
			if got := exitCodeOf(t, err); got != code || len(execJobs(t)) != jobs || len(podDeletes(s.c)) != 1 ||
				!strings.Contains(errs.String(), "stops run "+s.id+", whose command has ended") {
				t.Fatalf("exit code %d, %d Jobs, deleted %v; stderr:\n%s", got, len(execJobs(t)), podDeletes(s.c), errs.String())
			}
			_, stderr, code := s.follow(t)
			if code != 125 || !strings.Contains(stderr, takenAway) || strings.Contains(stderr, "was stopped") {
				t.Fatalf("exit code %d; stderr:\n%s", code, stderr)
			}
		})
	}
}

// Catches: a signal while the log of an ended command prints saying that the run goes on.
func TestASignalInTheLogOfAnEndedRunSaysThatItEnded(t *testing.T) {
	s := detached(t)
	s.c.Pod(execNS, s.job, func(pod map[string]any) {
		pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{
			map[string]any{"name": "run", "state": map[string]any{"terminated": map[string]any{"exitCode": 3, "reason": "Completed"}}},
			map[string]any{"name": "io", "state": map[string]any{"running": map[string]any{}}},
		}}
	})
	sigs := make(chan os.Signal, 1)
	s.pod.onLog(func(e kubetest.Exec, _ int64) int {
		sigs <- os.Interrupt
		<-e.Gone
		return 1
	})
	var errs lockedBuffer
	err := followCommand(context.Background(), io.Discard, &errs, followOptions{NS: execNS, ID: s.id, signals: sigs})
	want := "run abcd1234 has ended; ploceus exec follow abcd1234 -n team prints its log again\n"
	if got := exitCodeOf(t, err); got != 130 || !strings.Contains(errs.String(), want) || strings.Contains(errs.String(), "goes on in") {
		t.Errorf("exit code %d; stderr:\n%s", got, errs.String())
	}
}

// Catches: a signal after the end saying that a run goes on which has ended.
func TestASignalAfterTheEndSaysNothingOfARunThatGoesOn(t *testing.T) {
	s := detached(t)
	sigs := make(chan os.Signal, 1)
	release := make(chan struct{})
	defer close(release)
	var once sync.Once
	s.c.Before(func(args string) string {
		// The look after done, whether the run still counts.
		if s.pod.asked("done") > 0 && strings.Contains(args, "get -o json jobs -l") {
			once.Do(func() {
				sigs <- os.Interrupt
				<-release
			})
		}
		return ""
	})
	var errs lockedBuffer
	err := followCommand(context.Background(), io.Discard, &errs, followOptions{NS: execNS, ID: s.id, signals: sigs})
	if got := exitCodeOf(t, err); got != 130 || strings.Contains(errs.String(), "goes on in") {
		t.Errorf("exit code %d; stderr:\n%s", got, errs.String())
	}
}

// Catches: a follow taking the pod from who started the run, or a run of its own kept because an agent started it.
func TestFollowSaysDoneOnlyForItsOwnRun(t *testing.T) {
	for name, c := range map[string]struct {
		key, value string
		done       int
	}{
		"its own":                   {done: 1},
		"somebody else":             {kube.RunByKey, "somebody else", 0},
		"its own, through an agent": {kube.RunAgentKey, "true", 1},
	} {
		t.Run(name, func(t *testing.T) {
			s := detached(t)
			if c.key != "" {
				k := kube.Cluster{NS: execNS}
				patch := `{"metadata":{"annotations":{"` + c.key + `":"` + c.value + `"}}}`
				if _, err := k.Run(nil, "patch", "job", s.job, "--type=merge", "-p", patch); err != nil {
					t.Fatal(err)
				}
			}
			if _, stderr, code := s.follow(t); code != 3 {
				t.Fatalf("exit code %d; stderr:\n%s", code, stderr)
			}
			if got := s.pod.asked("done"); got != c.done {
				t.Errorf("done asked %d times, want %d", got, c.done)
			}
		})
	}
}

// Catches: an older log added to, and reports fetched over what is there.
func TestFollowWritesTheLogAnewAndKeepsTheReports(t *testing.T) {
	s := detached(t)
	mine := filepath.Join(s.folder(), "reports", "mine.txt")
	if err := os.MkdirAll(filepath.Dir(mine), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{mine: "mine", filepath.Join(s.folder(), "log"): "half of an older log, longer than the log of the run\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, stderr, code := s.follow(t)
	if code != 3 || !strings.Contains(stderr, "reports: in "+filepath.Dir(mine)+"\n") {
		t.Fatalf("exit code %d; stderr:\n%s", code, stderr)
	}
	if got := fileText(t, filepath.Join(s.folder(), "log")); got != followLog {
		t.Errorf("log %q", got)
	}
	if found, _ := filepath.Glob(filepath.Join(filepath.Dir(mine), "*")); len(found) != 1 || fileText(t, mine) != "mine" || s.pod.asked("reports") != 0 {
		t.Errorf("reports %v, asked %v", found, s.pod.verbs)
	}
}

// Catches: half of the reports of a killed fetch taken for them.
func TestFollowFetchesAfterAKilledFetch(t *testing.T) {
	s := detached(t)
	half := filepath.Join(s.folder(), ".reports-123", "half.xml")
	if err := os.MkdirAll(filepath.Dir(half), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(half, []byte("ha"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := s.follow(t); code != 3 {
		t.Fatalf("exit code %d; stderr:\n%s", code, stderr)
	}
	if got := fileText(t, filepath.Join(s.folder(), "reports", "r.xml")); got != "report" {
		t.Errorf("report %q", got)
	}
}

// Catches: a second follow writing in the folder of the first, or ending the pod under it.
func TestASecondFollowKeepsNothing(t *testing.T) {
	s := detached(t)
	half, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	calls := 0
	s.pod.onLog(func(e kubetest.Exec, from int64) int {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			_, _ = io.WriteString(e.Out, followLog[from:4])
			close(half)
			<-release
			return 0
		}
		_, _ = io.WriteString(e.Out, followLog[from:])
		return 0
	})
	var out, errs lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- followCommand(context.Background(), &out, &errs, followOptions{NS: execNS, ID: s.id, signals: make(chan os.Signal)})
	}()
	if !waitClosed(half) {
		t.Fatalf("no log; stderr:\n%s", errs.String())
	}
	log := filepath.Join(s.folder(), "log")
	for deadline := time.Now().Add(15 * time.Second); fileText(t, log) == "" && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	var second, secondErrs lockedBuffer
	err := followCommand(context.Background(), &second, &secondErrs, followOptions{NS: execNS, ID: s.id, signals: make(chan os.Signal)})
	if got := exitCodeOf(t, err); got != 3 || second.String() != followLog || !strings.Contains(secondErrs.String(), "this follow keeps nothing") {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", got, second.String(), secondErrs.String())
	}
	if got := fileText(t, log); got != followLog[:4] {
		t.Errorf("log %q", got)
	}
	if s.pod.asked("done")+s.pod.asked("reports") != 0 {
		t.Errorf("asked %v", s.pod.verbs)
	}
	close(release)
	select {
	case err = <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("the first goes on; stderr:\n%s", errs.String())
	}
	if got := exitCodeOf(t, err); got != 3 || fileText(t, log) != followLog {
		t.Errorf("exit code %d, log %q; stderr:\n%s", got, fileText(t, log), errs.String())
	}
}

// Catches: the folder of the run that is followed pruned as an old one, with its reports.
func TestTheFollowedRunIsNotPruned(t *testing.T) {
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	parent := filepath.Join(os.Getenv("PLOCEUS_HOME"), "runs", execNS)
	for i, id := range []string{"00000000", "00000001", "00000002", "00000003", "00000004"} {
		kept := filepath.Join(parent, id, "reports", "r.xml")
		if err := os.MkdirAll(filepath.Dir(kept), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{kept, filepath.Join(parent, id, "log")} {
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		at := time.Now().Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(filepath.Join(parent, id), at, at); err != nil {
			t.Fatal(err)
		}
	}
	r := newRunFolder(execNS, "00000000", func(line string) { t.Error(line) })
	defer r.close()
	if _, err := os.Stat(filepath.Join(parent, "00000000", "reports", "r.xml")); err != nil {
		t.Error(err)
	}
}

// Catches: a line that stays down not naming the command that takes the run up again.
func TestALineThatStaysDownNamesFollow(t *testing.T) {
	var errs strings.Builder
	sayFollowError(&errs, &runReport{}, offload.Started{ID: "abcd1234"}, "team", errors.Join(offload.ErrLineDown))
	if !strings.Contains(errs.String(), "ploceus exec follow abcd1234 -n team takes it up again") {
		t.Errorf("said %q", errs.String())
	}
}

const elsewhere = "the log isn't kept here: ploceus logs abcd1234 -n team prints its end\n"

// Catches: a quiet follow beside another one printing the log, or not saying that it keeps none.
func TestFollowQuietBesideAnotherKeepsNoLog(t *testing.T) {
	s := detached(t)
	other := newRunFolder(execNS, s.id, func(line string) { t.Error(line) })
	defer other.close()
	stdout, stderr, code := s.follow(t, "--quiet")
	if code != 3 || stdout != "" || !strings.HasSuffix(stderr, elsewhere) || strings.Count(stderr, elsewhere) != 1 {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
	}
}

// Catches: the log of Kubernetes printed by a quiet follow, or a log named that isn't there.
func TestFollowQuietAfterThePodLetGo(t *testing.T) {
	s := detached(t)
	s.letGo(t, 3, "Error")
	stdout, stderr, code := s.follow(t, "--quiet")
	if code != 3 || stdout != "" || !strings.Contains(stderr, elsewhere) || !strings.Contains(stderr, "exit code 3\n") {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
	}
}

// Catches: a log that is on this machine told as one that isn't, or an empty file named as the log.
func TestFollowQuietNamesTheLogThatIsHere(t *testing.T) {
	s := detached(t)
	if _, stderr, code := s.follow(t); code != 3 {
		t.Fatalf("exit code %d; stderr:\n%s", code, stderr)
	}
	s.letGo(t, 3, "Error")
	log := filepath.Join(s.folder(), "log")
	stdout, stderr, code := s.follow(t, "--quiet")
	if code != 3 || stdout != "" || !strings.Contains(stderr, "log: "+log+"\n") || strings.Contains(stderr, "ploceus logs") {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
	}
	if got := fileText(t, log); got != followLog {
		t.Errorf("log %q", got)
	}
	if err := os.Truncate(log, 0); err != nil {
		t.Fatal(err)
	}
	if _, stderr, _ = s.follow(t, "--quiet"); !strings.Contains(stderr, elsewhere) || strings.Contains(stderr, "log: ") {
		t.Errorf("with an empty file; stderr:\n%s", stderr)
	}
}

// Catches: the failed tests of reports that a follow fetched itself not named.
func TestFollowNamesTheTestsOfReportsThatItFetched(t *testing.T) {
	s := detached(t, packs(t, 3, map[string]string{"r.xml": shopTests}))
	_, stderr, code := s.follow(t)
	if code != 3 || !strings.Contains(stderr, shopSays+"the command ended with exit code 3\n") {
		t.Fatalf("exit code %d; stderr:\n%s", code, stderr)
	}
}

// Catches: a log promised that is gone.
func TestFollowQuietOfAPodTakenAwayPromisesNoLog(t *testing.T) {
	s := detached(t)
	if _, stderr, err := execDispatch(t, "exec", "stop", s.id, "-n", execNS); err != nil {
		t.Fatalf("%v; %s", err, stderr)
	}
	stdout, stderr, code := s.follow(t, "--quiet")
	if code != 125 || stdout != "" || !strings.Contains(stderr, takenAway) || strings.Contains(stderr, "ploceus logs") {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
	}
}

// followReportsThere follows a run whose reports are on this machine already.
func followReportsThere(t *testing.T, letGo bool) {
	t.Helper()
	s := detached(t)
	path := filepath.Join(s.folder(), "reports", "r.xml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(shopTests), 0o600); err != nil {
		t.Fatal(err)
	}
	if letGo {
		s.letGo(t, 3, "Error")
	}
	_, stderr, code := s.follow(t)
	if code != 3 || strings.Count(stderr, shopSays+"the command ended with exit code 3\n") != 1 {
		t.Fatalf("exit code %d; stderr:\n%s", code, stderr)
	}
}

// Catches: the failed tests of reports that are there from before not named while the pod holds the log.
func TestFollowNamesTheTestsOfReportsThatAreThere(t *testing.T) { followReportsThere(t, false) }

// Catches: the same after the pod let go.
func TestFollowNamesTheTestsOfReportsThatAreThereAfterThePodLetGo(t *testing.T) {
	followReportsThere(t, true)
}

// Catches: a quiet follow of a run that went well printing its log, or saying nothing of its end.
func TestFollowQuietSaysThatItWentWell(t *testing.T) {
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	s := detached(t, func(p *execPod) { p.end.Exit, p.end.Start, p.end.End = 0, at, at.Add(192*time.Second) })
	stdout, stderr, code := s.follow(t, "--quiet")
	log := filepath.Join(s.folder(), "log")
	if code != 0 || stdout != "" || !strings.HasSuffix(stderr, "run abcd1234 ended with exit code 0 after 3m12s\nlog: "+log+"\n") {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
	}
	if got := fileText(t, log); got != followLog {
		t.Errorf("log %q", got)
	}
}

// Catches: the same after the pod let go, where nothing says how long it took.
func TestFollowQuietSaysThatItWentWellAfterThePodLetGo(t *testing.T) {
	s := detached(t)
	s.letGo(t, 0, "Completed")
	stdout, stderr, code := s.follow(t, "--quiet")
	if code != 0 || stdout != "" || !strings.Contains(stderr, "run abcd1234 ended with exit code 0\n") {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", code, stdout, stderr)
	}
}

// Catches: --quiet taken with --detach, or anything asked of the cluster before it is refused.
func TestDetachTakesNoQuiet(t *testing.T) {
	c := reportsRun(t, "", "")
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--detach", "--quiet", "--", "make")
	if got := exitCodeOf(t, err); got != 125 || !strings.Contains(stderr, "--detach prints no log: give --quiet to ploceus exec follow") {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	if calls := c.Calls(); len(calls) != 0 {
		t.Errorf("asked %v", calls)
	}
}

// Catches: exec not reading that an agent starts it, or taking any value for that.
func TestExecMarksARunThatAnAgentStarts(t *testing.T) {
	for value, marked := range map[string]bool{"1": true, "": false, "0": false} {
		t.Run("PLOCEUS_AGENT="+value, func(t *testing.T) {
			t.Setenv("PLOCEUS_AGENT", value)
			s := detached(t)
			got, ok := execJobs(t)[0]["metadata"].(map[string]any)["annotations"].(map[string]any)[kube.RunAgentKey]
			if s.job == "" || ok != marked || marked && got != "true" {
				t.Errorf("marked %t with %v, want %t", ok, got, marked)
			}
		})
	}
}
