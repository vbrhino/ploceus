package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

// inPod is the Tools of a pod: the programs themselves are there.
type inPod struct {
	buildctl, certs string // the program that asks the builder, and the folder with the certificate it shows
}

// Command gets an environment made from nothing, as a container of docker does: of this process only PATH and HOME.
func (inPod) Command(k kube.Cluster, files, vars map[string]string, command ...string) *exec.Cmd {
	args := slices.Clone(command[1:])
	for i, a := range args {
		if here, ok := files[a]; ok {
			args[i] = here
		}
	}
	cmd := exec.Command(command[0], args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "KUBECONFIG=" + k.Config}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second // what it started can hold its output open
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		value := vars[name]
		if name == helmLogin { // it names one of the files
			value = files[value]
		}
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	return cmd
}

func (p inPod) Build(k kube.Cluster, b Build, out io.Writer) (digest string, err error) {
	meta, err := os.CreateTemp("", "build-*.json")
	if err != nil {
		return "", err
	}
	defer os.Remove(meta.Name())
	meta.Close()
	args := []string{"--addr", builder,
		"--tlscacert", filepath.Join(p.certs, "ca.pem"), "--tlscert", filepath.Join(p.certs, "cert.pem"), "--tlskey", filepath.Join(p.certs, "key.pem"),
		"build", "--frontend", "dockerfile.v0",
		"--local", "context=" + b.Context, "--local", "dockerfile=" + filepath.Dir(b.Dockerfile), "--opt", "filename=" + filepath.Base(b.Dockerfile),
		"--output", "type=image,name=" + registry + "/" + b.Repo + ":dev,push=true",
		"--metadata-file", meta.Name(), "--progress", "plain"}
	if b.Target != "" {
		args = append(args, "--opt", "target="+b.Target)
	}
	for _, a := range b.Args {
		if strings.Contains(a, "=") { // one without a value would be taken from a laptop, and a pod has none to give
			args = append(args, "--opt", "build-arg:"+a)
		}
	}
	args = append(args, "--opt", "build-arg:BUILDKIT_CACHE_MOUNT_NS="+k.NS) // as on a laptop
	cmd := exec.Command(p.buildctl, args...)
	if login := loginFile(); login != "" {
		cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+filepath.Dir(login)) // where buildctl reads its config.json
	}
	stdout, stderr := piped(out), piped(out)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr, cmd.WaitDelay = &syscall.SysProcAttr{Setpgid: true}, time.Second
	err = run(cmd)
	stdout.Close()
	stderr.Close()
	if err != nil {
		return "", err
	}
	return digestOf(meta.Name())
}

func (inPod) Has(image string) (has, asked bool, err error) {
	login, err := curlLogin()
	if err != nil {
		return false, true, err
	}
	ca, err := registryCA()
	if err != nil {
		return false, true, err
	}
	cmd := exec.Command("curl", "-sI", "-m", "5", "-o", "/dev/null", "-w", "%{http_code}", "-H", "Accept: "+manifestTypes, "-K", "-", image)
	cmd.Stdin = strings.NewReader(curlCA(ca) + login)
	code, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && slices.Contains(certificateCodes, exit.ExitCode()) {
		return false, true, untrusted()
	}
	if string(code) == "401" {
		return false, true, loginRefused(login != "")
	}
	return err == nil && string(code) == "200", true, nil
}

// asInPod makes this process deploy as a pod does, and print to out. The function it returns puts all back.
func asInPod(out io.Writer) (*printer, func()) {
	wasTools, wasOutput, wasScratch := tools, output, scratch
	p := newPrinter(out, printLimit)
	tools, output, scratch = inPod{config.Env("PLOCEUS_BUILDCTL", "buildctl"), config.Env("PLOCEUS_BUILDER_CERTS", "/builder")}, p, os.TempDir
	return p, func() {
		p.flush()
		tools, output, scratch = wasTools, wasOutput, wasScratch
	}
}

// jobLimit stops a deploy in a pod by itself: at the deadline of the Job Kubernetes removes the pod and its log.
// Fetching, which comes before it, takes ten minutes at most.
var jobLimit = 45 * time.Minute // tests shorten it

// Pod says which pod of which Job this is.
type Pod struct{ Job, Name string }

// PrepareJob is Prepare in the pod of a Job: everything before the deploy commands. The entry of the deploy is that of
// the Job, and stays open for ApplyJob. A failure closes it. Nothing outside s.Dir is read or built.
func PrepareJob(out io.Writer, s Source, k kube.Cluster, pod Pod) (p Prepared, err error) {
	defer stop.Gently()()
	printed, restore := asInPod(out)
	defer restore()
	watch = &stopwatch{begun: time.Now()}
	defer endWithin(jobLimit)()
	defer func() { err = whichStop(err) }()
	a, err := resume(k, s.Name, pod.Job, pod.Name, s.Commit)
	if err != nil {
		return p, err
	}
	m, err := loadInside(s.Dir, s.Name)
	if err != nil {
		a.end(err)
		return p, err
	}
	defer func() { _ = m.src.root.Close() }()
	p, _, err = m.prepare(k, s, a)
	if err != nil {
		a.end(err)
		return p, printed.hideIn(err)
	}
	a.quiet()
	p.Begun, p.Steps, p.At = watch.begun, watch.names, watch.at
	return p, nil
}

// ApplyJob is Apply in the pod of a Job: the deploy commands, the record and the wait, then the end of the entry.
func ApplyJob(out io.Writer, s Source, k kube.Cluster, pod Pod, p Prepared) (err error) {
	defer stop.Gently()()
	printed, restore := asInPod(out)
	defer restore()
	watch = &stopwatch{begun: p.Begun, names: slices.Clone(p.Steps), at: slices.Clone(p.At)}
	left := jobLimit - time.Since(p.Begun)
	defer endWithin(left)()
	defer func() { err = whichStop(err) }()
	a, err := resume(k, s.Name, pod.Job, pod.Name, "")
	if err != nil {
		return err
	}
	m, err := loadInside(s.Dir, s.Name)
	if err != nil {
		a.end(err)
		return err
	}
	defer func() { _ = m.src.root.Close() }()
	took, before, err := timed(a, func() error {
		vars, err := m.variables(k, p.Commit, a)
		if err != nil {
			return err
		}
		maps.Copy(vars, p.Vars)
		return m.apply(k, vars, a, p)
	})
	if err != nil {
		return printed.hideIn(err)
	}
	step("Done")
	printTimes(output, took, before)
	return nil
}

// DestroyJob is Destroy in the pod of a Job. It claims no entry: Destroy keeps the one there is until its last step.
// The Job may have waited, so it removes nothing when a deploy came after the one with the ID seen. Why it failed goes to
// why as well, in one line without output of commands, for the page to show.
func DestroyJob(out, why io.Writer, name, ns, seen string) (err error) {
	defer stop.Gently()()
	printed, restore := asInPod(out)
	defer restore()
	watch = &stopwatch{begun: time.Now()}
	defer endWithin(jobLimit)()
	defer func() {
		if err != nil {
			_, _ = io.WriteString(why, reasonOf(err, printed.values))
			err = whichStop(err)
		}
	}()
	if err := destroy(printed, name, ns, &seen); err != nil {
		return printed.hideIn(err)
	}
	return nil
}

// limited are the commands of a Job that go on, so that its limit and a cancel can end them: asking to stop only takes
// effect between two steps.
var limited struct {
	sync.Mutex
	job      bool // this process is a container of a Job
	over     bool // the limit came
	late     bool // and somebody had cancelled before that
	commands []*exec.Cmd
}

// After a cancel a command that goes on gets a moment, then a signal, then no choice. Tests shorten both.
var termAfter, killAfter = 10 * time.Second, 10 * time.Second

const askEvery = 100 * time.Millisecond

// limitIn calls reached after d, unless stopped first. Tests replace it, to say themselves when the limit comes.
var limitIn = func(d time.Duration, reached func()) (stop func()) {
	timer := time.AfterFunc(d, reached)
	return func() { timer.Stop() }
}

func endWithin(d time.Duration) (done func()) {
	limited.Lock()
	limited.job = true
	limited.Unlock()
	stopTimer := limitIn(d, func() {
		limited.Lock()
		defer limited.Unlock()
		limited.over, limited.late = true, stopAsked() // which of the two came first
		askToStop()
		for _, cmd := range limited.commands {
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) // its own group: what it started ends too
			}
		}
	})
	return func() {
		stopTimer()
		limited.Lock()
		defer limited.Unlock()
		limited.job, limited.over, limited.late, limited.commands = false, false, false, nil
	}
}

func inJob() bool {
	limited.Lock()
	defer limited.Unlock()
	return limited.job
}

func tookTooLong() bool {
	limited.Lock()
	defer limited.Unlock()
	return limited.over && !limited.late
}

// afterStop waits until somebody asked to stop, and then for d. It is false when ended is closed before that.
func afterStop(ended <-chan struct{}, d time.Duration) bool {
	for !stopAsked() {
		select {
		case <-ended:
			return false
		case <-time.After(askEvery):
		}
	}
	select {
	case <-ended:
		return false
	case <-time.After(d):
		return true
	}
}

// untilStopped is k with calls that a cancel and the limit of a Job end, and k itself outside a Job.
func untilStopped(k kube.Cluster) (kube.Cluster, func()) {
	if !inJob() {
		return k, func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	var watching sync.WaitGroup
	watching.Go(func() {
		if afterStop(ended, termAfter) {
			cancel()
		}
	})
	k.Context = ctx
	return k, func() {
		close(ended)
		watching.Wait()
		cancel()
	}
}

func errTooLong() error { return fmt.Errorf("it took longer than %d minutes", int(jobLimit.Minutes())) }

var errCancelled = errors.New("cancelled, or its pod is being removed")

// whichStop says in front of the error of a Job what stopped it, as the error itself seldom does.
func whichStop(err error) error {
	switch {
	case err == nil:
		return nil
	case tookTooLong():
		return fmt.Errorf("%w; %w", errTooLong(), err)
	case stopAsked():
		return fmt.Errorf("%w; %w", errCancelled, err)
	}
	return err
}

// run is cmd.Run for a command that a cancel and the limit of a Job can end.
func run(cmd *exec.Cmd) error {
	pid, err := begun(cmd)
	if err != nil || pid == 0 {
		return err
	}
	if !inJob() {
		return cmd.Wait()
	}
	ended := make(chan struct{})
	var watching sync.WaitGroup
	watching.Go(func() {
		if !afterStop(ended, termAfter) {
			return
		}
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-ended:
		case <-time.After(killAfter):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	err = cmd.Wait()
	close(ended)
	watching.Wait()
	if stopAsked() {
		_ = syscall.Kill(-pid, syscall.SIGKILL) // what it started and left behind
		if err != nil {
			return stop.ErrStopped
		}
	}
	return err
}

// runToEnd is run for helm while it changes a release: cut off halfway it keeps the next deploy out, so a cancel waits
// for it and only the limit ends it.
func runToEnd(cmd *exec.Cmd) error {
	pid, err := begun(cmd)
	if err != nil || pid == 0 {
		return err
	}
	return cmd.Wait()
}

// begun starts a command that has a group of its own, and runs any other to its end: then pid is 0. In a Job nothing
// starts once it was asked to stop.
func begun(cmd *exec.Cmd) (pid int, err error) {
	if cmd.SysProcAttr == nil {
		return 0, cmd.Run()
	}
	limited.Lock()
	defer limited.Unlock()
	if limited.over || limited.job && stopAsked() {
		return 0, stop.ErrStopped
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	limited.commands = append(limited.commands, cmd)
	return cmd.Process.Pid, nil
}
