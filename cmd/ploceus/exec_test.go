package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/offload"
)

const execNS = "team"

// execHome keeps the settings and the folder of credentials out of a test.
func execHome(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
}

// execRepo makes a git repository with these files.
func execRepo(t *testing.T, name string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for p, text := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("git", "-C", dir, "init", "-q", "-b", "main")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	return dir
}

// execPod is "io" of a run in the fake cluster, with the real Folders of a pod.
type execPod struct {
	t     *testing.T
	f     offload.Folders
	log   string
	end   *offload.End
	logFn func(e kubetest.Exec, from int64) int
	// before runs ahead of every question, with its verb.
	before func(verb string)
	mu     sync.Mutex
	verbs  []string
	// reportFn answers "reports" in place of the pod.
	reportFn func(e kubetest.Exec, from int64) int
}

func newExecPod(t *testing.T, logText string, end *offload.End) *execPod {
	t.Helper()
	base := t.TempDir()
	f := offload.Folders{}
	for _, part := range []struct {
		name string
		to   *string
	}{{"chunks", &f.Chunks}, {"ctl", &f.Ctl}, {"work", &f.Work}, {"out", &f.Out}} {
		dir := filepath.Join(base, part.name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		*part.to = dir
	}
	return &execPod{t: t, f: f, log: logText, end: end}
}

// onLog answers "log" with fn from now on, also in a pod that is asked already.
func (p *execPod) onLog(fn func(e kubetest.Exec, from int64) int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.logFn = fn
}

// onReports is onLog for "reports".
func (p *execPod) onReports(fn func(e kubetest.Exec, from int64) int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reportFn = fn
}

func (p *execPod) answer(e kubetest.Exec) int {
	if e.Container != "io" || len(e.Args) < 3 || e.Args[0] != "ploceus" || e.Args[1] != "offload" {
		p.t.Errorf("asked %q in %q", e.Args, e.Container)
		return 1
	}
	p.mu.Lock()
	p.verbs = append(p.verbs, e.Args[2])
	logFn, reportFn := p.logFn, p.reportFn
	p.mu.Unlock()
	if p.before != nil {
		p.before(e.Args[2])
	}
	switch verb := e.Args[2]; verb {
	case "missing", "receive", "start":
		code := p.f.Answer(verb, e.In, e.Out, e.Err)
		if verb == "start" && code == 0 {
			p.finish()
		}
		return code
	case "log":
		from := int64(0)
		if len(e.Args) >= 5 && e.Args[3] == "--from" {
			from, _ = strconv.ParseInt(e.Args[4], 10, 64)
		}
		if logFn != nil {
			return logFn(e, from)
		}
		if err := p.f.Log(from, e.Out); err != nil {
			fmt.Fprintln(e.Err, err)
			return 1
		}
		return 0
	case "end":
		err := p.f.End(e.Out)
		if errors.Is(err, offload.ErrNoEnd) {
			return 3
		}
		if err != nil {
			fmt.Fprintln(e.Err, err)
			return 1
		}
		return 0
	case "reports":
		from, _ := strconv.ParseInt(e.Args[4], 10, 64)
		if reportFn != nil {
			return reportFn(e, from)
		}
		return p.f.AnswerReport(from, e.Out, e.Err)
	case "done":
		if err := p.f.Done(); err != nil {
			fmt.Fprintln(e.Err, err)
			return 1
		}
		return 0
	default:
		p.t.Errorf("asked %q", e.Args)
		return 1
	}
}

func (p *execPod) finish() {
	if p.log != "" {
		_ = os.WriteFile(filepath.Join(p.f.Out, "log"), []byte(p.log), 0o644)
	}
	if p.end != nil {
		end := *p.end
		if end.Log == 0 {
			end.Log = int64(len(p.log))
		}
		data, err := json.Marshal(end)
		if err != nil {
			p.t.Error(err)
			return
		}
		_ = os.WriteFile(filepath.Join(p.f.Out, "end.json"), data, 0o644)
	}
}

func (p *execPod) asked(verb string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, v := range p.verbs {
		if v == verb {
			n++
		}
	}
	return n
}

// execJobs are the Jobs of the fake environment.
func execJobs(t *testing.T) []map[string]any {
	t.Helper()
	var list struct{ Items []map[string]any }
	if err := (kube.Cluster{NS: execNS}).Get(&list, "jobs"); err != nil {
		t.Errorf("get jobs: %v", err)
		return nil
	}
	return list.Items
}

func releaseExecJobs(t *testing.T, c *kubetest.Cluster) {
	for _, j := range execJobs(t) {
		meta, _ := j["metadata"].(map[string]any)
		spec, _ := j["spec"].(map[string]any)
		suspend, _ := spec["suspend"].(bool)
		if !suspend {
			continue
		}
		name, _ := meta["name"].(string)
		k := kube.Cluster{NS: execNS}
		if _, err := k.Run(nil, "patch", "job", name, "--type=merge", "-p", `{"spec":{"suspend":false}}`); err != nil {
			t.Errorf("release %s: %v", name, err)
			continue
		}
		c.Pod(execNS, name, func(pod map[string]any) {
			pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{
				map[string]any{"name": "run", "state": map[string]any{"running": map[string]any{}}},
				map[string]any{"name": "io", "state": map[string]any{"running": map[string]any{}}},
			}}
		})
	}
}

// answers makes pod answer the kubectl exec of the runs of c.
func answers(t *testing.T, c *kubetest.Cluster, pod *execPod) {
	t.Helper()
	c.OnExec(func(e kubetest.Exec) int {
		code := pod.answer(e)
		if len(e.Args) >= 3 && e.Args[2] == "done" {
			for _, j := range execJobs(t) {
				name, _ := j["metadata"].(map[string]any)["name"].(string)
				c.Pod(execNS, name, func(pod map[string]any) {
					pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{
						map[string]any{"name": "run", "state": map[string]any{"terminated": map[string]any{"reason": "Completed", "exitCode": 0}}},
						map[string]any{"name": "io", "state": map[string]any{"running": map[string]any{}}},
					}}
				})
			}
		}
		return code
	})
}

// execCluster has an environment and a Ploceus that runs builds. before runs ahead of every call of kubectl.
func execCluster(t *testing.T, pod *execPod, workloads string, before func(args string) string) *kubetest.Cluster {
	t.Helper()
	c := kubetest.Fake(t)
	c.Environment(execNS, time.Hour, map[string]string{"last": kube.Now()})
	c.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1", "runs": "1"})
	if workloads != "" {
		c.Workloads(workloads)
	}
	if pod != nil {
		answers(t, c, pod)
	}
	c.Before(func(args string) string {
		if strings.Contains(args, "get -o json pods -l") {
			releaseExecJobs(t, c)
		}
		if before != nil {
			if err := before(args); err != "" {
				return err
			}
		}
		return ""
	})
	return c
}

// withStderr gives what was written to os.Stderr while do runs.
func withStderr(t *testing.T, do func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		raw, _ := io.ReadAll(r)
		done <- string(raw)
	}()
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	err = do()
	_ = w.Close()
	os.Stderr = old
	said := <-done
	_ = r.Close()
	return said, err
}

func execDispatch(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out strings.Builder
	stderr, err = withStderr(t, func() error { return dispatch(args, &out) })
	return out.String(), stderr, err
}

func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var code exitCode
	if !errors.As(err, &code) {
		t.Fatalf("not an exit code: %v", err)
	}
	return int(code)
}

func jobRun(t *testing.T, job map[string]any) map[string]any {
	t.Helper()
	spec := job["spec"].(map[string]any)
	tmpl := spec["template"].(map[string]any)
	pod := tmpl["spec"].(map[string]any)
	for _, c := range pod["containers"].([]any) {
		run := c.(map[string]any)
		if run["name"] == kube.RunContainer {
			return run
		}
	}
	t.Fatalf("no %s container in %v", kube.RunContainer, pod)
	return nil
}

func jobLimits(run map[string]any) map[string]any {
	return run["resources"].(map[string]any)["limits"].(map[string]any)
}

func jobArg(t *testing.T, job map[string]any) (repo string, args []string) {
	t.Helper()
	meta := job["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	repo, _ = annotations[kube.RunRepoKey].(string)
	spec := job["spec"].(map[string]any)
	tmpl := spec["template"].(map[string]any)
	pod := tmpl["spec"].(map[string]any)
	containers := pod["containers"].([]any)
	run := containers[0].(map[string]any)
	for _, a := range run["args"].([]any) {
		args = append(args, a.(string))
	}
	return repo, args
}

// Catches: the exit code of the build becoming the 1 of an error of Ploceus.
func TestExecKeepsTheExitCodeOfTheBuildThroughDispatch(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	pod := newExecPod(t, "build failed\n", &offload.End{Why: offload.Ended, Exit: 3})
	execCluster(t, pod, "", nil)
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "make", "test")
	if got := exitCodeOf(t, err); got != 3 {
		t.Fatalf("exit code %d, want 3; stderr:\n%s", got, stderr)
	}
	if stdout != "build failed\n" {
		t.Errorf("stdout %q", stdout)
	}
	if !strings.Contains(stderr, "the command ended with exit code 3\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: a word of Ploceus on stdout, or the log changed on its way there.
func TestExecWritesTheLogToStdoutAndNothingElse(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	logText := "first \x1b[31m line\r\nsecond line, no newline"
	pod := newExecPod(t, logText, &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", nil)
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "true")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	if stdout != logText {
		t.Errorf("stdout %q, want %q", stdout, logText)
	}
	if !strings.Contains(stderr, "sends ") {
		t.Errorf("stderr has no word of what was sent:\n%s", stderr)
	}
	runLine := regexp.MustCompile(`(?m)^run [0-9a-z]+ in team$`)
	if !runLine.MatchString(stderr) {
		t.Errorf("stderr has no run line:\n%s", stderr)
	}
	for _, line := range strings.Split(strings.TrimSuffix(stderr, "\n"), "\n") {
		if strings.Contains(line, "first ") || strings.Contains(line, "second line") {
			t.Errorf("the log reached stderr: %q", line)
		}
	}
}

// Catches: the folder read after the Job was made.
func TestExecReadsTheFolderBeforeItMakesAnything(t *testing.T) {
	execHome(t)
	c := execCluster(t, nil, "", nil)
	t.Chdir(t.TempDir())
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "true")
	if got := exitCodeOf(t, err); got != 125 {
		t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "error: ") || !strings.Contains(stderr, "git repository") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if writes := c.Writes(); len(writes) != 0 {
		t.Errorf("something was made before the folder was read: %v", writes)
	}
}

const asleepWorkloads = `{"items":[{"kind":"Deployment","metadata":{"name":"web","namespace":"team","resourceVersion":"1","annotations":{"ploceus.dev/replicas":"1"}},"spec":{"replicas":0}}]}`
const awakeWorkloads = `{"items":[{"kind":"Deployment","metadata":{"name":"web","namespace":"team","resourceVersion":"2"},"spec":{"replicas":1},"status":{"readyReplicas":1}}]}`

// Catches: a sleeping environment woken without being asked, or not woken when asked.
func TestExecWakesAnAsleepEnvironmentOnlyWhenAsked(t *testing.T) {
	for _, wake := range []bool{false, true} {
		t.Run(fmt.Sprintf("wake %v", wake), func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			var c *kubetest.Cluster
			c = execCluster(t, pod, asleepWorkloads, func(args string) string {
				if strings.Contains(args, "patch Deployment") {
					c.Workloads(awakeWorkloads)
				}
				return ""
			})
			args := []string{"exec", "-n", execNS, "--image", "maven:3"}
			if wake {
				args = append(args, "--wake")
			}
			args = append(args, "--", "true")
			_, stderr, err := execDispatch(t, args...)
			if got := exitCodeOf(t, err); got != 0 {
				t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
			}
			woken := false
			for _, call := range c.Calls() {
				if strings.Contains(call, "patch Deployment") {
					woken = true
				}
			}
			if wake {
				if !woken || !strings.Contains(stderr, "waking team first\n") {
					t.Errorf("woken %v, stderr:\n%s\ncalls:\n%s", woken, stderr, strings.Join(c.Calls(), "\n"))
				}
			} else {
				if woken {
					t.Errorf("woken without being asked: %v", c.Calls())
				}
				if !strings.Contains(stderr, "this environment sleeps, so its services don't answer; --wake wakes it first\n") {
					t.Errorf("stderr:\n%s", stderr)
				}
			}
		})
	}
}

// Catches: a signal while Asleep or Wake waits for the cluster being turned into an error or a long wait.
func TestExecStopsBeforeLaunchOnTheFirstSignal(t *testing.T) {
	for _, c := range []struct {
		name string
		nth  int
	}{
		{"asleep", 1},
		{"wake", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			sigs := make(chan os.Signal, 4)
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
			defer releaseNow()
			calls := 0
			var enteredOnce sync.Once
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			execCluster(t, pod, asleepWorkloads, func(args string) string {
				if strings.Contains(args, "get -o json deployments,statefulsets") {
					calls++
					if calls == c.nth {
						enteredOnce.Do(func() { close(entered) })
						<-release
					}
				}
				return ""
			})
			var out, errs strings.Builder
			done := make(chan error, 1)
			go func() {
				done <- execCommand(context.Background(), &out, &errs, execOptions{NS: execNS, Image: "maven:3",
					Given: map[string]bool{"image": true}, Wake: true, Command: []string{"true"}, signals: sigs})
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("the get never began")
			}
			sigs <- os.Interrupt
			select {
			case err := <-done:
				if got := exitCodeOf(t, err); got != 130 {
					t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("the signal before Launch waited")
			}
			releaseNow()
			if strings.Contains(errs.String(), "error:") {
				t.Errorf("stderr:\n%s", errs.String())
			}
			if c.nth == 1 && strings.Contains(errs.String(), "can't tell whether") {
				t.Errorf("stderr:\n%s", errs.String())
			}
			if jobs := execJobs(t); len(jobs) != 0 {
				t.Errorf("jobs made: %d", len(jobs))
			}
		})
	}
}

// Catches: an unreadable sleep state that stops the run.
func TestExecRunsWhenItCantTellWhetherTheEnvironmentSleeps(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", func(args string) string {
		if strings.Contains(args, "get -o json deployments,statefulsets") {
			return "Unable to connect to the server"
		}
		return ""
	})
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "true")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "can't tell whether the environment sleeps:") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: an error of Ploceus that gives 1, a missing flag that is no 125, a broken config that gives 1, a word
// before -- that is ignored, and a launch error that doesn't say what to do.
func TestExecErrorsAre125AndGiveAdvice(t *testing.T) {
	for name, row := range map[string]struct {
		args   []string
		config string
		says   []string
		none   []string
	}{
		"no image": {
			args: []string{"exec", "-n", execNS, "--", "true"},
			says: []string{"error: name the image that the command runs in: --image maven:3-eclipse-temurin-21, or exec.image in ploceus.yaml"},
		},
		"no command": {
			args: []string{"exec", "-n", execNS, "--image", "maven:3"},
			says: []string{"error: ploceus exec needs a command after --"},
		},
		"no environment": {
			args: []string{"exec", "--image", "maven:3", "--", "true"},
			says: []string{"error: which environment? add -n <ns>"},
		},
		"broken config": {
			args:   []string{"exec", "-n", execNS, "--image", "maven:3", "--", "true"},
			config: "repos: [",
			says:   []string{"error: "},
		},
		"bad memory": {
			args: []string{"exec", "-n", execNS, "--image", "maven:3", "--memory", "1", "--", "true"},
			says: []string{"error: ", "memory", "start it again"},
		},
		"bad timeout": {
			args: []string{"exec", "-n", execNS, "--image", "maven:3", "--timeout", "soon", "--", "true"},
			says: []string{"error: "},
		},
		"flag before the command": {
			args: []string{"-n", execNS, "exec", "--memroy", "1", "--", "true"},
			says: []string{"error: "},
		},
		"word before the command": {
			args: []string{"exec", "web", "-n", execNS, "--image", "maven:3", "--", "true"},
			says: []string{"error: ", "web"},
		},
		"report": {
			args: []string{"exec", "-n", execNS, "--image", "maven:3", "--report", "x", "--", "true"},
			says: []string{"error: ", "report"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			execHome(t)
			if row.config != "" {
				if err := os.WriteFile(os.Getenv("PLOCEUS_CONFIG"), []byte(row.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			cluster := execCluster(t, pod, "", nil)
			_, stderr, err := execDispatch(t, row.args...)
			if got := exitCodeOf(t, err); got != 125 {
				t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
			}
			for _, want := range row.says {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr)
				}
			}
			for _, not := range row.none {
				if strings.Contains(stderr, not) {
					t.Errorf("stderr has %q:\n%s", not, stderr)
				}
			}
			if writes := cluster.Writes(); len(writes) != 0 {
				t.Errorf("something was made: %v", writes)
			}
		})
	}
}

func TestExecLaunchErrorThatNamesAStepIsNotGivenAnother(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	c := execCluster(t, nil, "", nil)
	c.Change(execNS, "", func(o *kubetest.Object) { o.Labels[kube.ClosedLabel] = "true" })
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "true")
	if got := exitCodeOf(t, err); got != 125 {
		t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "is closed") || strings.Contains(stderr, "start it again") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

type brokenWriter struct{ err error }

func (w brokenWriter) Write([]byte) (int, error) { return 0, w.err }

// lockedBuffer is a writer that a test can read while another goroutine writes to it.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// blockingWriter holds the first write until its release is closed.
type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	b       strings.Builder
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *blockingWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// Catches: an error of Follow that doesn't name the run or where to see how it stands.
func TestExecFollowErrorNamesTheRunAndStatus(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	pod := newExecPod(t, "output\n", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", nil)
	var out brokenWriter = brokenWriter{err: errors.New("disk full")}
	stderr, err := withStderr(t, func() error {
		return dispatch([]string{"exec", "-n", execNS, "--image", "maven:3", "--", "true"}, out)
	})
	if got := exitCodeOf(t, err); got != 125 {
		t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
	}
	if !regexp.MustCompile(`error: run [0-9a-z]+: `).MatchString(stderr) ||
		!strings.Contains(stderr, "ploceus status shows how it stands") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: the name read from the folder while ploceus.yaml has one, a broken section stopping a run, and Dir not
// relative to the root with "/".
func TestExecSettingsNameAndDir(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		repo  string
	}{
		"name in the file": {
			files: map[string]string{"ploceus.yaml": "name: file-name\ndeploy: [echo]\n", "a.txt": "a"},
			repo:  "file-name",
		},
		"broken section": {
			files: map[string]string{"ploceus.yaml": "name: kept\nbuild: hello\ndeploy: [echo]\n", "a.txt": "a"},
			repo:  "kept",
		},
		"no name": {
			files: map[string]string{"ploceus.yaml": "deploy: [echo]\n", "a.txt": "a"},
			repo:  "folder-name",
		},
	} {
		t.Run(name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "folder-name", c.files)
			if err := os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(filepath.Join(dir, "sub", "deep"))
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			execCluster(t, pod, "", nil)
			_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "true")
			if got := exitCodeOf(t, err); got != 0 {
				t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
			}
			jobs := execJobs(t)
			if len(jobs) != 1 {
				t.Fatalf("%d jobs", len(jobs))
			}
			repo, args := jobArg(t, jobs[0])
			if repo != c.repo {
				t.Errorf("repo %q, want %q", repo, c.repo)
			}
			if !strings.Contains(strings.Join(args, " "), "--dir=sub/deep") {
				t.Errorf("args %q", args)
			}
		})
	}
}

// Catches: the exec section of ploceus.yaml not read for the Job that is made.
func TestExecReadsTheExecSection(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{
		"ploceus.yaml": "name: shop\nexec: {image: file/image:1, memory: 1Gi, cpu: 500m, timeout: 2h}\ndeploy: [echo]\n",
		"a.txt":        "a",
	})
	t.Chdir(dir)
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", nil)
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--", "true")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	jobs := execJobs(t)
	if len(jobs) != 1 {
		t.Fatalf("%d jobs", len(jobs))
	}
	run := jobRun(t, jobs[0])
	if run["image"] != "file/image:1" {
		t.Errorf("image %v, want file/image:1", run["image"])
	}
	limits := jobLimits(run)
	if limits["memory"] != "1Gi" || limits["cpu"] != "500m" {
		t.Errorf("limits %v, want memory 1Gi and cpu 500m", limits)
	}
	_, args := jobArg(t, jobs[0])
	if !strings.Contains(strings.Join(args, " "), "--timeout=2h0m0s") {
		t.Errorf("args %q, want timeout 2h", args)
	}
}

// Catches: a given flag replacing every setting of the section, none of it, or another setting than its own.
func TestExecFlagReplacesOnlyItsSetting(t *testing.T) {
	for _, c := range []struct {
		name                        string
		flag, value                 string
		image, memory, cpu, timeout string
	}{
		{"image", "--image", "other/image:2", "other/image:2", "1Gi", "500m", "2h0m0s"},
		{"memory", "--memory", "2Gi", "file/image:1", "2Gi", "500m", "2h0m0s"},
		{"cpu", "--cpu", "3", "file/image:1", "1Gi", "3", "2h0m0s"},
		{"timeout", "--timeout", "3h", "file/image:1", "1Gi", "500m", "3h0m0s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{
				"ploceus.yaml": "name: shop\nexec: {image: file/image:1, memory: 1Gi, cpu: 500m, timeout: 2h}\ndeploy: [echo]\n",
				"a.txt":        "a",
			})
			t.Chdir(dir)
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			execCluster(t, pod, "", nil)
			_, stderr, err := execDispatch(t, "exec", "-n", execNS, c.flag, c.value, "--", "true")
			if got := exitCodeOf(t, err); got != 0 {
				t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
			}
			jobs := execJobs(t)
			if len(jobs) != 1 {
				t.Fatalf("%d jobs", len(jobs))
			}
			run := jobRun(t, jobs[0])
			if run["image"] != c.image {
				t.Errorf("image %v, want %s", run["image"], c.image)
			}
			limits := jobLimits(run)
			if limits["memory"] != c.memory || limits["cpu"] != c.cpu {
				t.Errorf("limits %v, want memory %s and cpu %s", limits, c.memory, c.cpu)
			}
			_, args := jobArg(t, jobs[0])
			if !strings.Contains(strings.Join(args, " "), "--timeout="+c.timeout) {
				t.Errorf("args %q, want timeout %s", args, c.timeout)
			}
		})
	}
}

// Catches: the section read from the folder below the root instead of the root.
func TestExecReadsTheSectionFromTheRoot(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{
		"ploceus.yaml": "name: shop\nexec: {image: file/image:1, memory: 1Gi, cpu: 500m, timeout: 2h}\ndeploy: [echo]\n",
		"a.txt":        "a",
	})
	if err := os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(dir, "sub", "deep"))
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", nil)
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--", "true")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	jobs := execJobs(t)
	if len(jobs) != 1 {
		t.Fatalf("%d jobs", len(jobs))
	}
	run := jobRun(t, jobs[0])
	if run["image"] != "file/image:1" {
		t.Errorf("image %v, want file/image:1", run["image"])
	}
	limits := jobLimits(run)
	if limits["memory"] != "1Gi" || limits["cpu"] != "500m" {
		t.Errorf("limits %v, want memory 1Gi and cpu 500m", limits)
	}
}

// Catches: a wrong exec section passed over, also when flags replace every setting.
func TestExecWrongSectionStopsEvenWithAllFlags(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{
		"ploceus.yaml": "name: shop\nexec: {imagee: x, caches: y}\ndeploy: [echo]\n",
		"a.txt":        "a",
	})
	t.Chdir(dir)
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	cluster := execCluster(t, pod, "", nil)
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--memory", "2Gi", "--cpu", "1",
		"--timeout", "5m", "--", "true")
	if got := exitCodeOf(t, err); got != 125 {
		t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
	}
	for _, want := range []string{"error: ", "exec.caches is not supported", "exec.imagee is not supported"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if writes := cluster.Writes(); len(writes) != 0 {
		t.Errorf("something was made: %v", writes)
	}
}

// Catches: no image in the file or as a flag giving another sentence than both places, and an empty image flag falling
// back to the file.
func TestExecNoImageNamesBothPlaces(t *testing.T) {
	const want = "error: name the image that the command runs in: --image maven:3-eclipse-temurin-21, or exec.image in ploceus.yaml"
	for name, c := range map[string]struct {
		file string
		args []string
	}{
		"section without image": {
			file: "name: shop\nexec: {memory: 2Gi}\ndeploy: [echo]\n",
			args: []string{"exec", "-n", execNS, "--", "true"},
		},
		"empty image flag": {
			file: "name: shop\nexec: {image: file/image:1}\ndeploy: [echo]\n",
			args: []string{"exec", "-n", execNS, "--image", "", "--", "true"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": c.file, "a.txt": "a"})
			t.Chdir(dir)
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			cluster := execCluster(t, pod, "", nil)
			_, stderr, err := execDispatch(t, c.args...)
			if got := exitCodeOf(t, err); got != 125 {
				t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
			}
			if !strings.Contains(stderr, want+"\n") {
				t.Errorf("stderr:\n%s", stderr)
			}
			if writes := cluster.Writes(); len(writes) != 0 {
				t.Errorf("something was made: %v", writes)
			}
		})
	}
}

// Catches: an empty memory or cpu flag taken for one that was not given.
func TestExecEmptyLimitFlagIsRefused(t *testing.T) {
	for _, flagName := range []string{"--memory", "--cpu"} {
		t.Run(flagName, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{
				"ploceus.yaml": "name: shop\nexec: {image: file/image:1, memory: 1Gi, cpu: 500m}\ndeploy: [echo]\n",
				"a.txt":        "a",
			})
			t.Chdir(dir)
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			cluster := execCluster(t, pod, "", nil)
			_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", flagName, "", "--", "true")
			if got := exitCodeOf(t, err); got != 125 {
				t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
			}
			if !strings.Contains(stderr, flagName) {
				t.Errorf("stderr lacks %q:\n%s", flagName, stderr)
			}
			if writes := cluster.Writes(); len(writes) != 0 {
				t.Errorf("something was made: %v", writes)
			}
		})
	}
}

// Catches: --timeout 0 replacing the timeout of the section with the default 1h instead of being refused.
func TestExecZeroTimeoutFlagIsRefused(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{
		"ploceus.yaml": "name: shop\nexec: {image: file/image:1, timeout: 2h}\ndeploy: [echo]\n",
		"a.txt":        "a",
	})
	t.Chdir(dir)
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	cluster := execCluster(t, pod, "", nil)
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--timeout", "0", "--", "true")
	if got := exitCodeOf(t, err); got != 125 {
		t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "--timeout") || !strings.Contains(stderr, "more than 0") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if writes := cluster.Writes(); len(writes) != 0 {
		t.Errorf("something was made: %v", writes)
	}
}

// Catches: what stays behind left out or printed past 20, a path named twice, and an include that does nothing.
func TestExecNamesWhatStaysBehind(t *testing.T) {
	execHome(t)
	files := map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"}
	for i := 1; i <= 25; i++ {
		files[fmt.Sprintf(".env.%02d", i)] = "secret"
	}
	dir := execRepo(t, "shop", files)
	t.Chdir(dir)
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", nil)
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "true")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "not sent:\n  .env.01: looks like a secret\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if strings.Count(stderr, ": looks like a secret") != 20 || !strings.Contains(stderr, "  and 5 more\n") || strings.Contains(stderr, ".env.21") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: an include that doesn't let a secret go along.
func TestExecIncludesWhatThePersonNamed(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a", ".env": "secret"})
	t.Chdir(dir)
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", nil)
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--include", ".env", "--", "true")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	if strings.Contains(stderr, "not sent:") {
		t.Errorf("stderr:\n%s", stderr)
	}
	n := 0
	if err := filepath.WalkDir(pod.f.Chunks, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return err
	}); err != nil || n != 3 {
		t.Errorf("chunks: %d, %v", n, err)
	}
}

// Catches: what stays behind named only after the Job was made.
func TestExecNamesWhatStaysBehindBeforeTheFirstWrite(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", ".env": "secret"})
	t.Chdir(dir)
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	var errs lockedBuffer
	var checked atomic.Bool
	execCluster(t, pod, "", func(args string) string {
		if !strings.Contains(args, "get -o json") && !strings.Contains(args, "--dry-run") && checked.CompareAndSwap(false, true) {
			if said := errs.String(); !strings.Contains(said, "not sent:\n  .env: looks like a secret\n") {
				t.Errorf("what stays behind wasn't named before the first write %q: %q", args, said)
			}
		}
		return ""
	})
	var out strings.Builder
	if err := execCommand(context.Background(), &out, &errs, execOptions{NS: execNS, Image: "maven:3", Given: map[string]bool{"image": true}, Command: []string{"true"}}); err != nil {
		t.Fatalf("err %v; stderr:\n%s", err, errs.String())
	}
	if !checked.Load() {
		t.Error("nothing wrote to the cluster")
	}
}

// Catches: a path that came to stay behind while the source was sent not named.
func TestExecNamesWhatStaysBehindAfterTheSend(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	var c *kubetest.Cluster
	changed := false
	c = execCluster(t, pod, "", func(args string) string {
		if !changed && strings.Contains(args, "get -o json pods -l") {
			changed = true
			_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("another content"), 0o600)
			_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("secret"), 0o600)
		}
		return ""
	})
	_ = c
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "true")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "not sent:\n  .env: looks like a secret\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: an end message lost, also when the command itself ended well, and shown twice when the run failed.
func TestExecDoesNotLoseTheMessageOfAnEnd(t *testing.T) {
	const msg = "the log couldn't be written: no space"
	for name, c := range map[string]struct {
		end  *offload.End
		code int
		line string
	}{
		"ended well": {end: &offload.End{Why: offload.Ended, Exit: 0, Message: msg}, code: 0, line: msg},
		"failed":     {end: &offload.End{Why: offload.Failed, Exit: 125, Message: msg}, code: 125, line: "the run failed: " + msg},
	} {
		t.Run(name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			pod := newExecPod(t, "ok\n", c.end)
			execCluster(t, pod, "", nil)
			_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "true")
			if got := exitCodeOf(t, err); got != c.code {
				t.Fatalf("exit code %d, want %d; stderr:\n%s", got, c.code, stderr)
			}
			if strings.Count(stderr, msg) != 1 || !strings.Contains(stderr, c.line+"\n") {
				t.Errorf("stderr:\n%s", stderr)
			}
		})
	}
}

func execOpts(sigs chan os.Signal) execOptions {
	return execOptions{NS: execNS, Image: "maven:3", Given: map[string]bool{"image": true}, Command: []string{"true"}, signals: sigs}
}

func podDeletes(c *kubetest.Cluster) (out []string) {
	for _, call := range c.Calls() {
		if strings.Contains(call, "delete --raw") && strings.Contains(call, "/pods/") {
			out = append(out, call)
		}
	}
	return out
}

// waitClosed waits for a channel that a cluster hook or a pod closes.
func waitClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(3 * time.Second):
		return false
	}
}

// Catches: a signal to the process group of ploceus reaching the kubectl of the log or of a read of the follow, and a
// signal that runExec doesn't listen to.
func TestExecStopsTheRunOnASignalToItsProcessGroup(t *testing.T) {
	for _, c := range []struct {
		name string
		sig  syscall.Signal
		code int
	}{
		{"interrupt", syscall.SIGINT, 130},
		{"terminate", syscall.SIGTERM, 143},
	} {
		for _, during := range []struct {
			name       string
			followRead bool
		}{
			{"log", false},
			{"follow read", true},
		} {
			t.Run(c.name+"/"+during.name, func(t *testing.T) {
				execHome(t)
				dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
				t.Chdir(dir)
				deleted := make(chan struct{})
				var deletedOnce sync.Once
				logStarted := make(chan struct{})
				var startedOnce sync.Once
				logGone := make(chan struct{})
				var goneOnce sync.Once
				followRead := make(chan struct{})
				releaseRead := make(chan struct{})
				var releaseOnce sync.Once
				release := func() { releaseOnce.Do(func() { close(releaseRead) }) }
				defer release()
				var readOnce sync.Once
				var following atomic.Bool
				var end *offload.End
				if !during.followRead {
					end = &offload.End{Why: offload.Ended, Exit: 0}
				}
				pod := newExecPod(t, "", end)
				if during.followRead {
					pod.logFn = func(e kubetest.Exec, from int64) int {
						following.Store(true)
						return 0
					}
				} else {
					pod.logFn = func(e kubetest.Exec, from int64) int {
						startedOnce.Do(func() { close(logStarted) })
						go func() { <-e.Gone; goneOnce.Do(func() { close(logGone) }) }()
						<-e.Gone
						return 1
					}
				}
				c2 := execCluster(t, pod, "", func(args string) string {
					if during.followRead && following.Load() && strings.Contains(args, "get -o json jobs -l") {
						readOnce.Do(func() {
							close(followRead)
							<-releaseRead
						})
					}
					return ""
				})
				c2.After(func(args string) string {
					if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
						deletedOnce.Do(func() { close(deleted) })
					}
					return ""
				})
				if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "team.yaml"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				fakeKubectl, err := exec.LookPath("kubectl")
				if err != nil {
					t.Fatal(err)
				}
				bin := t.TempDir()
				wrapper := "#!/bin/sh\ncase \"$*\" in\n  *\"config view\"*) printf https://127.0.0.1:1; exit 0;;\nesac\nexec '" +
					strings.ReplaceAll(fakeKubectl, "'", `'\''`) + "' \"$@\"\n"
				if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(wrapper), 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				cmd := exec.Command(os.Args[0], "-test.run=^TestExecAsMain$", "--", "exec", "-n", execNS, "--image", "maven:3", "--", "true")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "AS_MAIN=1", "EXEC_STOP_LIMIT=2s", "GOMAXPROCS=1")
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				var out, errs lockedBuffer
				cmd.Stdout, cmd.Stderr = &out, &errs
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				waited := make(chan error, 1)
				go func() { waited <- cmd.Wait() }()
				ended := make(chan struct{})
				t.Cleanup(func() {
					select {
					case <-ended:
					default:
						_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
					}
				})
				runLine := regexp.MustCompile(`(?m)^run ([0-9a-z]+) in team$`)
				var id string
				deadline := time.Now().Add(10 * time.Second)
				for {
					if m := runLine.FindStringSubmatch(errs.String()); m != nil {
						id = m[1]
						break
					}
					select {
					case err := <-waited:
						close(ended)
						t.Fatalf("exec ended before a run: %v; stderr:\n%s", err, errs.String())
					default:
					}
					if time.Now().After(deadline) {
						t.Fatalf("no run line; stderr:\n%s", errs.String())
					}
					time.Sleep(10 * time.Millisecond)
				}
				if during.followRead {
					select {
					case <-followRead:
					case <-time.After(10 * time.Second):
						t.Fatalf("no follow read; stderr:\n%s", errs.String())
					}
				} else {
					select {
					case <-logStarted:
					case <-time.After(10 * time.Second):
						t.Fatalf("no log call; stderr:\n%s", errs.String())
					}
				}
				if err := syscall.Kill(-cmd.Process.Pid, c.sig); err != nil {
					t.Fatal(err)
				}
				release()
				var waitErr error
				select {
				case waitErr = <-waited:
					close(ended)
				case <-time.After(15 * time.Second):
					_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
					t.Fatalf("exec didn't end; stderr:\n%s", errs.String())
				}
				code := 0
				if waitErr != nil {
					var exit *exec.ExitError
					if !errors.As(waitErr, &exit) {
						t.Fatalf("wait: %v", waitErr)
					}
					code = exit.ExitCode()
				}
				stderr := errs.String()
				if code != c.code {
					t.Fatalf("exit code %d, want %d; stderr:\n%s", code, c.code, stderr)
				}
				if !strings.Contains(stderr, "stops run "+id+";") {
					t.Errorf("stderr lacks the stop line:\n%s", stderr)
				}
				if strings.Contains(stderr, "the line is down") {
					t.Errorf("stderr has the line down:\n%s", stderr)
				}
				if dels := podDeletes(c2); len(dels) != 1 || !strings.Contains(dels[0], "/namespaces/team/pods/") {
					t.Errorf("pod deletions %v", dels)
				}
				select {
				case <-deleted:
				case <-time.After(3 * time.Second):
					t.Error("the pod of the run was not deleted")
				}
				if !during.followRead {
					select {
					case <-logGone:
					case <-time.After(3 * time.Second):
						t.Fatal("the kubectl of the log is left after exec ended")
					}
				}
			})
		}
	}
}

// TestExecAsMain is ploceus exec in a process of its own, with the stop limit a process test needs.
func TestExecAsMain(t *testing.T) {
	if os.Getenv("AS_MAIN") == "" {
		return
	}
	kubetest.EndsWithin(2 * time.Minute)
	if s := os.Getenv("EXEC_STOP_LIMIT"); s != "" {
		if d, err := time.ParseDuration(s); err == nil {
			stopLimit = d
		}
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	os.Args = append([]string{"ploceus"}, args...)
	main()
}

// Catches: Ctrl-C or TERM taking the Job away after the command started, or not stopping its pod.
func TestExecStopsTheRunOnTheFirstSignal(t *testing.T) {
	oldStop := stopLimit
	stopLimit = 3 * time.Second
	t.Cleanup(func() { stopLimit = oldStop })
	for _, c := range []struct {
		name string
		sig  os.Signal
		code int
	}{
		{"interrupt", os.Interrupt, 130},
		{"terminate", syscall.SIGTERM, 143},
	} {
		t.Run(c.name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			sigs := make(chan os.Signal, 4)
			deleted := make(chan struct{})
			var first atomic.Bool
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			pod.logFn = func(e kubetest.Exec, from int64) int {
				if first.CompareAndSwap(false, true) {
					sigs <- c.sig
					if waitClosed(deleted) {
						return 0
					}
				}
				return 1
			}
			c2 := execCluster(t, pod, "", nil)
			c2.After(func(args string) string {
				if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
					select {
					case <-deleted:
					default:
						close(deleted)
					}
				}
				return ""
			})
			var out, errs strings.Builder
			err := execCommand(context.Background(), &out, &errs, execOpts(sigs))
			stderr := errs.String()
			if got := exitCodeOf(t, err); got != c.code {
				t.Fatalf("exit code %d, want %d; stderr:\n%s", got, c.code, stderr)
			}
			if !regexp.MustCompile(`(?m)^run [0-9a-z]+ in team$`).MatchString(stderr) {
				t.Errorf("stderr lacks the run line:\n%s", stderr)
			}
			if !regexp.MustCompile(`(?m)^stops run [0-9a-z]+; once more leaves it running$`).MatchString(stderr) {
				t.Errorf("stderr lacks what was done:\n%s", stderr)
			}
			if strings.Contains(stderr, "goes on in team") {
				t.Errorf("stderr says the run goes on:\n%s", stderr)
			}
			dels := podDeletes(c2)
			if len(dels) != 1 || !strings.Contains(dels[0], "/namespaces/team/pods/") {
				t.Errorf("pod deletions %v, calls:\n%s", dels, strings.Join(c2.Calls(), "\n"))
			}
			if jobs := execJobs(t); len(jobs) != 1 {
				t.Errorf("jobs left: %d, calls:\n%s", len(jobs), strings.Join(c2.Calls(), "\n"))
			}
		})
	}
}

// Catches: a stop before the command runs leaving its Job behind.
func TestExecTakesTheJobAwayWhenStoppedBeforeTheCommandRuns(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	ctx, cancel := context.WithCancelCause(context.Background())
	created := false
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	c := execCluster(t, pod, "", func(args string) string {
		if !created && strings.Contains(args, "get -o json pods -l") {
			created = true
			cancel(errors.New("terminated signal received"))
		}
		return ""
	})
	_ = c
	var out, errs strings.Builder
	err := execCommand(ctx, &out, &errs, execOptions{NS: execNS, Image: "maven:3", Given: map[string]bool{"image": true}, Command: []string{"true"}})
	if got := exitCodeOf(t, err); got != 143 {
		t.Fatalf("exit code %d, want 143; stderr:\n%s", got, errs.String())
	}
	if strings.Contains(errs.String(), "goes on") {
		t.Errorf("the run was said to go on:\n%s", errs.String())
	}
	if jobs := execJobs(t); len(jobs) != 0 {
		t.Errorf("the Job stayed: %v", jobs)
	}
}

// Catches: a stop before the command runs that drops why its Job couldn't be taken away.
func TestExecNamesAJobThatCouldntBeTakenAwayWhenStoppedBeforeTheCommandRuns(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	created := false
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", func(args string) string {
		if !created && strings.Contains(args, "get -o json pods -l") {
			created = true
			cancel(context.Canceled)
		}
		if strings.Contains(args, "delete --raw") {
			return "Unable to connect to the server"
		}
		return ""
	})
	var out, errs strings.Builder
	err := execCommand(ctx, &out, &errs, execOptions{NS: execNS, Image: "maven:3", Given: map[string]bool{"image": true}, Command: []string{"true"}})
	if got := exitCodeOf(t, err); got != 130 {
		t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
	}
	if !strings.Contains(errs.String(), "couldn't be taken away") || !strings.Contains(errs.String(), "may go on") {
		t.Errorf("stderr:\n%s", errs.String())
	}
	if jobs := execJobs(t); len(jobs) != 1 {
		t.Errorf("%d jobs left:", len(jobs))
	}
}

// Catches: a Job that may be left after a lost answer not being named when the context ended.
func TestExecNamesAJobThatMayGoOnFromALostCreate(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	c := execCluster(t, pod, "", func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			cancel()
		}
		if strings.Contains(args, "get -o json job ") {
			return "Unable to connect to the server"
		}
		return ""
	})
	c.After(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			return "the answer got lost"
		}
		return ""
	})
	var out, errs strings.Builder
	err := execCommand(ctx, &out, &errs, execOptions{NS: execNS, Image: "maven:3", Given: map[string]bool{"image": true}, Command: []string{"true"}})
	if got := exitCodeOf(t, err); got != 130 {
		t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
	}
	if !strings.Contains(errs.String(), "whether Job ") || !strings.Contains(errs.String(), "so it may go on") {
		t.Errorf("stderr:\n%s", errs.String())
	}
	if jobs := execJobs(t); len(jobs) != 1 {
		t.Errorf("%d jobs left, want 1", len(jobs))
	}
}

// Catches: the kubectl that deletes ending with the context that the signal ended.
func TestExecStopUsesItsOwnContext(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 4)
	var once sync.Once
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	pod.logFn = func(e kubetest.Exec, from int64) int {
		once.Do(func() {
			sigs <- os.Interrupt
			cancel()
		})
		select {
		case <-e.Gone:
		case <-time.After(3 * time.Second):
		}
		return 1
	}
	c := execCluster(t, pod, "", nil)
	var out, errs strings.Builder
	err := execCommand(ctx, &out, &errs, execOpts(sigs))
	if got := exitCodeOf(t, err); got != 130 {
		t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
	}
	if ctx.Err() == nil {
		t.Error("the context wasn't over")
	}
	if dels := podDeletes(c); len(dels) != 1 {
		t.Errorf("pod deletions %v, calls:\n%s", dels, strings.Join(c.Calls(), "\n"))
	}
	if strings.Contains(errs.String(), "couldn't be stopped") {
		t.Errorf("stderr:\n%s", errs.String())
	}
}

// Catches: what the command says while it stops being lost.
func TestExecKeepsWhatTheCommandSaysWhileItStops(t *testing.T) {
	oldStop := stopLimit
	stopLimit = 3 * time.Second
	t.Cleanup(func() { stopLimit = oldStop })
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	sigs := make(chan os.Signal, 4)
	deleted := make(chan struct{})
	var first atomic.Bool
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	pod.logFn = func(e kubetest.Exec, from int64) int {
		if first.CompareAndSwap(false, true) {
			sigs <- os.Interrupt
			if waitClosed(deleted) {
				fmt.Fprint(e.Out, "still saying\n")
				return 0
			}
		}
		return 1
	}
	c := execCluster(t, pod, "", nil)
	c.After(func(args string) string {
		if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
			select {
			case <-deleted:
			default:
				close(deleted)
			}
		}
		return ""
	})
	var out, errs strings.Builder
	err := execCommand(context.Background(), &out, &errs, execOpts(sigs))
	if got := exitCodeOf(t, err); got != 130 {
		t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
	}
	if out.String() != "still saying\n" {
		t.Errorf("stdout %q", out.String())
	}
}

// Catches: waiting for ever for a command that doesn't stop.
func TestExecEndsAfterStopLimit(t *testing.T) {
	old := stopLimit
	stopLimit = 80 * time.Millisecond
	t.Cleanup(func() { stopLimit = old })
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	sigs := make(chan os.Signal, 4)
	var once sync.Once
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	pod.logFn = func(e kubetest.Exec, from int64) int {
		once.Do(func() { sigs <- os.Interrupt })
		select {
		case <-e.Gone:
		case <-time.After(3 * time.Second):
		}
		return 1
	}
	execCluster(t, pod, "", nil)
	var out, errs strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- execCommand(context.Background(), &out, &errs, execOpts(sigs))
	}()
	select {
	case err := <-done:
		if got := exitCodeOf(t, err); got != 130 {
			t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("exec waited past the lowered stop limit")
	}
}

// Catches: the end of the stop limit saying nothing while runs.Stop hasn't returned.
func TestExecSaysARunMayGoOnWhenStopDoesNotReturnInTime(t *testing.T) {
	for _, c := range []struct {
		name    string
		keepLog bool
	}{
		{"the log goes on", true},
		{"the end came first", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := stopLimit
			stopLimit = 300 * time.Millisecond
			t.Cleanup(func() { stopLimit = old })
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			sigs := make(chan os.Signal, 4)
			release := make(chan struct{})
			defer close(release)
			var once sync.Once
			pod := newExecPod(t, "out\n", &offload.End{Why: offload.Ended, Exit: 0})
			var hold chan struct{}
			if c.keepLog {
				hold = make(chan struct{})
				defer close(hold)
			}
			pod.logFn = func(e kubetest.Exec, from int64) int {
				once.Do(func() { sigs <- os.Interrupt })
				if c.keepLog {
					<-hold
					return 1
				}
				if err := pod.f.Log(from, e.Out); err != nil {
					return 1
				}
				return 0
			}
			execCluster(t, pod, "", func(args string) string {
				if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
					<-release
				}
				return ""
			})
			var out lockedBuffer
			var errs lockedBuffer
			done := make(chan error, 1)
			go func() {
				done <- execCommand(context.Background(), &out, &errs, execOpts(sigs))
			}()
			select {
			case err := <-done:
				if got := exitCodeOf(t, err); got != 130 {
					t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
				}
			case <-time.After(3 * time.Second):
				t.Fatal("exec waited past the lowered stop limit")
			}
			stderr := errs.String()
			m := regexp.MustCompile(`stops run ([0-9a-z]+);`).FindStringSubmatch(stderr)
			if len(m) < 2 {
				t.Fatalf("stderr lacks the stop line:\n%s", stderr)
			}
			want := fmt.Sprintf("run %s may go on in team\n", m[1])
			if strings.Count(stderr, want) != 1 {
				t.Errorf("stderr lacks %q once:\n%s", want, stderr)
			}
			if strings.Contains(stderr, "couldn't be stopped") {
				t.Errorf("stderr:\n%s", stderr)
			}
		})
	}
}

// Catches: ending while the log writer blocks waiting for the write under way.
func TestExecEndsWhenTheLogWriterBlocks(t *testing.T) {
	for _, c := range []struct {
		name   string
		stop   time.Duration
		second bool
	}{
		{"second signal", 10 * time.Second, true},
		{"stop limit", 150 * time.Millisecond, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := stopLimit
			stopLimit = c.stop
			t.Cleanup(func() { stopLimit = old })
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			sigs := make(chan os.Signal, 4)
			deleted := make(chan struct{})
			var deletedOnce sync.Once
			pod := newExecPod(t, "line\n", &offload.End{Why: offload.Ended, Exit: 0})
			pod.logFn = func(e kubetest.Exec, from int64) int {
				fmt.Fprint(e.Out, "line\n")
				return 1
			}
			execCluster(t, pod, "", func(args string) string {
				if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
					deletedOnce.Do(func() { close(deleted) })
				}
				return ""
			})
			w := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
			defer close(w.release)
			var errs lockedBuffer
			done := make(chan error, 1)
			go func() {
				done <- execCommand(context.Background(), w, &errs, execOpts(sigs))
			}()
			select {
			case <-w.started:
			case <-time.After(3 * time.Second):
				t.Fatal("the log never wrote")
			}
			sigs <- os.Interrupt
			if c.second {
				select {
				case <-deleted:
				case <-time.After(3 * time.Second):
					t.Fatal("the stop never deleted the pod")
				}
				sigs <- os.Interrupt
			}
			select {
			case err := <-done:
				if got := exitCodeOf(t, err); got != 130 {
					t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("exec waited for the blocked log write")
			}
			if c.second && !regexp.MustCompile(`(?m)^run [0-9a-z]+ may go on in team$`).MatchString(errs.String()) {
				t.Errorf("stderr:\n%s", errs.String())
			}
		})
	}
}

// Catches: the second signal waiting for the run to end.
func TestExecSecondSignalEndsAtOnce(t *testing.T) {
	for _, c := range []struct {
		name string
		sig  os.Signal
		code int
	}{
		{"interrupt", os.Interrupt, 130},
		{"terminate", syscall.SIGTERM, 143},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := stopLimit
			stopLimit = 40 * time.Second
			t.Cleanup(func() { stopLimit = old })
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			sigs := make(chan os.Signal, 4)
			deleted := make(chan struct{})
			var first atomic.Bool
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			pod.logFn = func(e kubetest.Exec, from int64) int {
				if first.CompareAndSwap(false, true) {
					sigs <- c.sig
					if !waitClosed(deleted) {
						return 1
					}
					sigs <- c.sig
				}
				select {
				case <-e.Gone:
				case <-time.After(30 * time.Second):
				}
				return 1
			}
			c2 := execCluster(t, pod, "", nil)
			c2.After(func(args string) string {
				if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
					select {
					case <-deleted:
					default:
						close(deleted)
					}
				}
				return ""
			})
			var out, errs strings.Builder
			done := make(chan error, 1)
			go func() {
				done <- execCommand(context.Background(), &out, &errs, execOpts(sigs))
			}()
			select {
			case err := <-done:
				if got := exitCodeOf(t, err); got != c.code {
					t.Fatalf("exit code %d, want %d; stderr:\n%s", got, c.code, errs.String())
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the second signal waited")
			}
			if !regexp.MustCompile(`(?m)^run [0-9a-z]+ may go on in team$`).MatchString(errs.String()) {
				t.Errorf("stderr:\n%s", errs.String())
			}
		})
	}
}

// Catches: Stop failing, or the person not hearing it once in one line.
func TestExecStopFailureIsSaidOnce(t *testing.T) {
	oldStop := stopLimit
	stopLimit = 3 * time.Second
	t.Cleanup(func() { stopLimit = oldStop })
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	sigs := make(chan os.Signal, 4)
	failed := make(chan struct{})
	var first atomic.Bool
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	pod.logFn = func(e kubetest.Exec, from int64) int {
		if first.CompareAndSwap(false, true) {
			sigs <- os.Interrupt
			if waitClosed(failed) {
				return 0
			}
		}
		return 1
	}
	execCluster(t, pod, "", func(args string) string {
		if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
			select {
			case <-failed:
			default:
				close(failed)
			}
			return "Unable to connect\nto the server:\x1b[31m no"
		}
		return ""
	})
	var out, errs strings.Builder
	err := execCommand(context.Background(), &out, &errs, execOpts(sigs))
	if got := exitCodeOf(t, err); got != 130 {
		t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
	}
	stderr := errs.String()
	m := regexp.MustCompile(`stops run ([0-9a-z]+);`).FindStringSubmatch(stderr)
	if len(m) < 2 {
		t.Fatalf("stderr lacks the stop line:\n%s", stderr)
	}
	want := fmt.Sprintf("run %s couldn't be stopped (kubectl delete: Unable to connect to the server:[31m no) and goes on in team until its time limit\n", m[1])
	if strings.Count(stderr, want) != 1 || strings.Count(stderr, "couldn't be stopped") != 1 {
		t.Errorf("stderr:\n%s", stderr)
	}
	if strings.Contains(stderr, "\x1b") {
		t.Errorf("stderr has an escape:\n%s", stderr)
	}
}

// Catches: stopping touching another run in the same environment.
func TestExecStopsOnlyItsRunAmongTwo(t *testing.T) {
	oldStop := stopLimit
	stopLimit = 3 * time.Second
	t.Cleanup(func() { stopLimit = oldStop })
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	sigs := make(chan os.Signal, 4)
	deleted := make(chan struct{})
	var first atomic.Bool
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	pod.logFn = func(e kubetest.Exec, from int64) int {
		if first.CompareAndSwap(false, true) {
			sigs <- os.Interrupt
			if waitClosed(deleted) {
				return 0
			}
		}
		return 1
	}
	c := execCluster(t, pod, "", nil)
	other := addOtherRun(t, c)
	c.After(func(args string) string {
		if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
			select {
			case <-deleted:
			default:
				close(deleted)
			}
		}
		return ""
	})
	var out, errs strings.Builder
	err := execCommand(context.Background(), &out, &errs, execOpts(sigs))
	if got := exitCodeOf(t, err); got != 130 {
		t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
	}
	dels := podDeletes(c)
	if len(dels) != 1 || strings.Contains(dels[0], other) {
		t.Errorf("pod deletions %v, other pod %s", dels, other)
	}
	var pods struct{ Items []kube.Pod }
	if err := (kube.Cluster{NS: execNS}).Get(&pods, "pods"); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pods.Items {
		if p.Metadata.Name == other {
			found = true
		}
	}
	if !found {
		t.Errorf("the pod of the other run is gone; pods: %v", pods.Items)
	}
	if jobs := execJobs(t); len(jobs) != 2 {
		t.Errorf("jobs left: %d, want 2", len(jobs))
	}
}

func addOtherRun(t *testing.T, c *kubetest.Cluster) string {
	t.Helper()
	raw := fmt.Sprintf(`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"other","labels":{%q:"other"},"annotations":{%q:"other",%q:"bob"}},"spec":{"suspend":true,"template":{"metadata":{"labels":{%q:"other"}},"spec":{"containers":[{"name":"run","image":"x"}]}}}}`,
		kube.RunLabel, kube.RunRepoKey, kube.RunByKey, kube.RunLabel)
	k := kube.Cluster{NS: execNS}
	if _, err := k.Run([]byte(raw), "create", "-f", "-"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Run(nil, "patch", "job", "other", "--type=merge", "-p", `{"spec":{"suspend":false}}`); err != nil {
		t.Fatal(err)
	}
	c.Pod(execNS, "other", func(pod map[string]any) {
		pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{
			map[string]any{"name": "run", "state": map[string]any{"running": map[string]any{}}},
			map[string]any{"name": "io", "state": map[string]any{"running": map[string]any{}}},
		}}
	})
	var pods struct{ Items []kube.Pod }
	if err := k.Get(&pods, "pods"); err != nil {
		t.Fatal(err)
	}
	for _, p := range pods.Items {
		return p.Metadata.Name
	}
	t.Fatal("the other run has no pod")
	return ""
}

// Catches: a run that just ended with 0 giving 130, or losing the line of what ended.
func TestExecRunEndedAlreadyGivesItsOutcome(t *testing.T) {
	for _, c := range []struct {
		name string
		exit int
		line string
	}{
		{"zero", 0, ""},
		{"failed", 3, "the command ended with exit code 3\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			sigs := make(chan os.Signal, 4)
			var once sync.Once
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: c.exit})
			var cluster *kubetest.Cluster
			pod.logFn = func(e kubetest.Exec, from int64) int {
				once.Do(func() {
					job := e.Pod[:len(e.Pod)-6]
					cluster.Pod(execNS, job, func(p map[string]any) {
						p["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{
							map[string]any{"name": "run", "state": map[string]any{"terminated": map[string]any{"exitCode": c.exit, "reason": "Completed"}}},
							map[string]any{"name": "io", "state": map[string]any{"running": map[string]any{}}},
						}}
					})
					sigs <- os.Interrupt
				})
				return 0
			}
			cluster = execCluster(t, pod, "", nil)
			var out, errs strings.Builder
			err := execCommand(context.Background(), &out, &errs, execOpts(sigs))
			if got := exitCodeOf(t, err); got != c.exit {
				t.Fatalf("exit code %d, want %d; stderr:\n%s", got, c.exit, errs.String())
			}
			if (c.line != "" && !strings.Contains(errs.String(), c.line)) || (c.line == "" && strings.Contains(errs.String(), "ended with")) {
				t.Errorf("stderr:\n%s", errs.String())
			}
			if dels := podDeletes(cluster); len(dels) != 0 {
				t.Errorf("a pod was deleted: %v", dels)
			}
		})
	}
}

// Catches: a second signal before Launch came back waiting for it, or not saying what may be left.
func TestExecSecondSignalBeforeTheCommandRuns(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	sigs := make(chan os.Signal, 4)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	pods := 0
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", func(args string) string {
		if strings.Contains(args, "get -o json pods -l") {
			pods++
			if pods == 1 {
				sigs <- os.Interrupt
			}
		}
		if strings.Contains(args, "delete --raw") {
			select {
			case <-entered:
			default:
				close(entered)
			}
			<-release
		}
		return ""
	})
	var out, errs strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- execCommand(context.Background(), &out, &errs, execOpts(sigs))
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the start never got to taking its Job away")
	}
	sigs <- syscall.SIGTERM
	select {
	case err := <-done:
		if got := exitCodeOf(t, err); got != 130 {
			t.Fatalf("exit code %d, want 130; stderr:\n%s", got, errs.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the second signal before Launch came back waited")
	}
	if !strings.Contains(errs.String(), "a run may be left in team\n") {
		t.Errorf("stderr:\n%s", errs.String())
	}
	releaseNow()
}

// Catches: HUP stopping a run.
func TestExecLeavesTheRunOnHangup(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"})
	t.Chdir(dir)
	sigs := make(chan os.Signal, 4)
	var once sync.Once
	pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
	pod.logFn = func(e kubetest.Exec, from int64) int {
		once.Do(func() { sigs <- syscall.SIGHUP })
		return 0
	}
	c := execCluster(t, pod, "", nil)
	var out, errs strings.Builder
	err := execCommand(context.Background(), &out, &errs, execOpts(sigs))
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d, want 0; stderr:\n%s", got, errs.String())
	}
	if strings.Contains(errs.String(), "stops run") {
		t.Errorf("stderr:\n%s", errs.String())
	}
	if dels := podDeletes(c); len(dels) != 0 {
		t.Errorf("a pod was deleted: %v", dels)
	}
}
