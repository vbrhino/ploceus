package main

import (
	"errors"
	"os"
	"os/exec"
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

func runJob(name, uid, command, by string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{
			"name": name, "uid": uid, "creationTimestamp": "2030-01-01T10:00:00Z",
			"labels": map[string]any{kube.RunLabel: "shop"},
			"annotations": map[string]any{
				kube.RunCommandKey: command, kube.RunByKey: by, kube.RunRepoKey: "shop",
			},
		},
		"spec": map[string]any{"suspend": true},
	}
}

func runsCluster(t *testing.T) *kubetest.Cluster {
	t.Helper()
	execHome(t)
	c := kubetest.Fake(t)
	c.Environment("team", time.Hour, nil)
	return c
}

// Catches: list with a heading, or with something else than what showRuns prints for each run.
func TestExecListPrintsRunsWithoutTheHeading(t *testing.T) {
	c := runsCluster(t)
	c.Jobs("team", runJob("run-1", "abcd1234-1", "npm test", "sam"))

	out, stderr, err := execDispatch(t, "exec", "list", "-n", "team")
	if err != nil {
		t.Fatalf("%v; stderr:\n%s", err, stderr)
	}
	var want strings.Builder
	jobs, pods, err := readRuns(kube.Cluster{NS: "team"})
	if err != nil {
		t.Fatal(err)
	}
	if err := showRuns(&want, runs.From(jobs, pods, time.Now())); err != nil {
		t.Fatal(err)
	}
	expected := strings.TrimPrefix(want.String(), "Runs\n")
	if out != expected {
		t.Errorf("stdout %q, want %q", out, expected)
	}
	if strings.HasPrefix(out, "Runs\n") || !strings.Contains(out, "abcd1234") {
		t.Errorf("stdout %q", out)
	}
}

// Catches: list saying nothing when the environment has no runs.
func TestExecListSaysWhenThereAreNoRuns(t *testing.T) {
	runsCluster(t)
	out, stderr, err := execDispatch(t, "exec", "list", "-n", "team")
	if err != nil || stderr != "" {
		t.Fatalf("%v; stderr:\n%s", err, stderr)
	}
	if out != "no runs in team\n" {
		t.Errorf("stdout %q, want %q", out, "no runs in team\n")
	}
}

// Catches: list or stop using another environment than -n, or the calls of kubectl not naming it.
func TestExecListAndStopUseTheEnvironment(t *testing.T) {
	c := runsCluster(t)
	c.Environment("other", time.Hour, nil)
	c.Jobs("team", runJob("run-a", "abcd1234-1", "in team", "sam"))
	c.Jobs("other", runJob("run-b", "ffff0000-1", "in other", "kim"))

	out, _, err := execDispatch(t, "exec", "list", "-n", "team")
	if err != nil || !strings.Contains(out, "abcd1234") || strings.Contains(out, "ffff0000") {
		t.Errorf("stdout %q, err %v", out, err)
	}
	if out, _, err := execDispatch(t, "exec", "list", "-n", "other"); err != nil || !strings.Contains(out, "ffff0000") || strings.Contains(out, "abcd1234") {
		t.Errorf("stdout %q, err %v", out, err)
	}
	if calls := strings.Join(c.Calls(), "\n"); !strings.Contains(calls, "-n team get -o json jobs,pods -l "+kube.RunLabel) ||
		!strings.Contains(calls, "-n other get -o json jobs,pods -l "+kube.RunLabel) {
		t.Errorf("calls:\n%s", calls)
	}
}

// Catches: list or stop without -n not taking the environment of the checkout as exec does.
func TestExecRunsDefaultToTheEnvironmentOfTheCheckout(t *testing.T) {
	c := runsCluster(t)
	c.Environment("alpha", time.Hour, nil)
	c.Jobs("alpha", runJob("run-a", "abcd1234-1", "npm test", "sam"))
	repo := execRepo(t, "shop", map[string]string{"a.txt": "a"})
	t.Chdir(repo)
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "alpha.toolbox.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	out, _, err := execDispatch(t, "exec", "list")
	if err != nil || !strings.Contains(out, "abcd1234") {
		t.Errorf("list: %q, %v", out, err)
	}
	out, _, err = execDispatch(t, "exec", "stop", "abcd1234")
	if err != nil || out != "run abcd1234 is stopped before it started\n" {
		t.Errorf("stop: %q, %v", out, err)
	}
	if calls := strings.Join(c.Calls(), "\n"); !strings.Contains(calls, "-n alpha get -o json jobs -l "+kube.RunLabel) ||
		!strings.Contains(calls, "-n alpha delete --raw /apis/batch/v1/namespaces/alpha/jobs/") {
		t.Errorf("calls:\n%s", calls)
	}
}

// Catches: a flag of a run accepted by list or stop, or refused without its name.
func TestExecListAndStopRefuseTheFlagsOfARun(t *testing.T) {
	for _, verb := range []string{"list", "stop"} {
		for _, flag := range []struct {
			name, value string
		}{
			{"--image", "maven:3"}, {"--memory", "4Gi"}, {"--cpu", "2"},
			{"--timeout", "1h"}, {"--cache", "/root/.m2"}, {"--include", ".env"}, {"--wake", ""}, {"--quiet", ""},
		} {
			t.Run(verb+" "+flag.name, func(t *testing.T) {
				c := runsCluster(t)
				args := []string{"exec", verb, "-n", "team"}
				if verb == "stop" {
					args = append(args, "abcd1234")
				}
				args = append(args, flag.name)
				if flag.value != "" {
					args = append(args, flag.value)
				}
				_, _, err := execDispatch(t, args...)
				if err == nil || !strings.Contains(err.Error(), flag.name) {
					t.Errorf("err %v, want the name of %s", err, flag.name)
				}
				var code exitCode
				if errors.As(err, &code) {
					t.Errorf("exit code %d, want an error like the other commands", int(code))
				}
				if calls := c.Calls(); len(calls) != 0 {
					t.Errorf("kubectl called: %v", calls)
				}
			})
		}
	}
}

// Catches: extra words taken by list or stop, or a malformed id reaching the cluster.
func TestExecListAndStopRefuseBadWordsAndIds(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a word after list":   {[]string{"exec", "list", "extra", "-n", "team"}, "no more words"},
		"nothing after stop":  {[]string{"exec", "stop", "-n", "team"}, "one id"},
		"two ids":             {[]string{"exec", "stop", "abcd1234", "ffff0000", "-n", "team"}, "one id"},
		"short id":            {[]string{"exec", "stop", "abcd123", "-n", "team"}, "8 characters"},
		"long id":             {[]string{"exec", "stop", "abcd12345", "-n", "team"}, "8 characters"},
		"uppercase id":        {[]string{"exec", "stop", "ABCD1234", "-n", "team"}, "8 characters"},
		"other character":     {[]string{"exec", "stop", "abcd123g", "-n", "team"}, "8 characters"},
		"list with a command": {[]string{"exec", "list", "--", "x", "-n", "team"}, "before --"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := runsCluster(t)
			_, stderr, err := execDispatch(t, tc.args...)
			if name == "list with a command" {
				if got := exitCodeOf(t, err); got != 125 || !strings.Contains(stderr, tc.want) {
					t.Errorf("exit code %d, stderr %q, want 125 and %q", got, stderr, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %v, want %q", err, tc.want)
			}
			if calls := fake.Calls(); len(calls) != 0 {
				t.Errorf("kubectl called: %v", calls)
			}
		})
	}
}

// Catches: a wrong flag before -- ending with 1, which reads as the code of the command.
func TestExecListAndStopWithACommandAreRuns(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"exec", "list", "--bogus", "--", "x"}, 125},
		{[]string{"exec", "stop", "--timeout", "x", "--", "mvn"}, 125},
	} {
		runsCluster(t)
		if _, stderr, err := execDispatch(t, tc.args...); exitCodeOf(t, err) != tc.code {
			t.Errorf("%v: %v, want %d; stderr:\n%s", tc.args, err, tc.code, stderr)
		}
	}
	runsCluster(t)
	if _, _, err := execDispatch(t, "exec", "list", "--bogus"); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("without --: %v, want the error itself", err)
	}
}

// Catches: exec alone no longer giving the error of a run without a command.
func TestExecAloneStillNeedsACommand(t *testing.T) {
	runsCluster(t)
	_, stderr, err := execDispatch(t, "exec", "-n", "team")
	if got := exitCodeOf(t, err); got != 125 {
		t.Fatalf("exit code %d, want 125; stderr:\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "ploceus exec needs a command after --") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: stopping a run not printing what runs.Stop says, or leaving its Job.
func TestExecStopStopsARun(t *testing.T) {
	c := runsCluster(t)
	c.Jobs("team", runJob("run-1", "abcd1234-1", "npm test", "sam"))
	out, stderr, err := execDispatch(t, "exec", "stop", "abcd1234", "-n", "team")
	if err != nil || stderr != "" {
		t.Fatalf("%v; stderr:\n%s", err, stderr)
	}
	if out != "run abcd1234 is stopped before it started\n" {
		t.Errorf("stdout %q", out)
	}
	var left struct{ Items []map[string]any }
	if err := (kube.Cluster{NS: "team"}).Get(&left, "jobs"); err != nil {
		t.Fatal(err)
	}
	if len(left.Items) != 0 {
		t.Errorf("Jobs left: %v", left.Items)
	}
}

// Catches: stop not saying where to look for the id, and stopping an ordinary Job by its UID.
func TestExecStopSaysWhenThereIsNoRun(t *testing.T) {
	ordinary := map[string]any{
		"metadata": map[string]any{
			"name": "seed", "uid": "abcd1234-ordinary", "creationTimestamp": "2030-01-01T10:00:00Z",
			"labels": map[string]any{"app": "shop"},
		},
		"spec": map[string]any{"suspend": true},
	}
	for name, jobs := range map[string][]map[string]any{
		"nothing there": nil,
		"ordinary Job":  {ordinary},
	} {
		t.Run(name, func(t *testing.T) {
			c := runsCluster(t)
			if len(jobs) > 0 {
				c.Jobs("team", jobs...)
			}
			out, _, err := execDispatch(t, "exec", "stop", "abcd1234", "-n", "team")
			want := "there is no run abcd1234 in team; ploceus exec list shows them"
			if err == nil || err.Error() != want || out != "" {
				t.Errorf("stdout %q, err %v, want %q", out, err, want)
			}
			var code exitCode
			if errors.As(err, &code) {
				t.Errorf("exit code %d, want an ordinary error", int(code))
			}
			if writes := c.Writes(); len(writes) != 0 {
				t.Errorf("writes: %v", writes)
			}
		})
	}
}

// Catches: a signal during stop hanging or ending unlike restart. SIGTERM is used because a shell starts background
// jobs with SIGINT ignored, and a process leaves an inherited ignored signal alone.
func TestExecStopEndsOnSignal(t *testing.T) {
	execHome(t)
	c := kubetest.Fake(t)
	c.Environment("team", time.Hour, nil)
	c.Jobs("team", runJob("run-1", "abcd1234-1", "npm test", "sam"))
	started := make(chan struct{})
	release := make(chan struct{})
	var once, releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	c.Before(func(args string) string {
		if strings.Contains(args, "get -o json jobs -l") {
			once.Do(func() { close(started) })
			<-release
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
	cmd := exec.Command(os.Args[0], "-test.run=^TestExecAsMain$", "--", "exec", "stop", "abcd1234", "-n", "team")
	cmd.Env = append(os.Environ(), "AS_MAIN=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("ended before the cluster was asked: %v\n%s", err, out.String())
	case <-time.After(5 * time.Second):
		t.Fatal("didn't ask the cluster")
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ProcessState == nil {
			t.Fatalf("ended on interrupt with %v: %s", err, out.String())
		}
		if status, ok := exit.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() {
			t.Errorf("ended without the signal %v: %s", err, out.String())
		}
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		t.Fatal("stop didn't end on interrupt")
	}
	releaseOnce.Do(func() { close(release) })
}

// Catches: a command word after -- taken as list, which lists runs instead of starting one.
func TestExecWithDashDashStartsARunCalledList(t *testing.T) {
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{
		"ploceus.yaml": "name: shop\nexec: {image: maven:3}\ndeploy: [echo]\n",
		"a.txt":        "a",
	})
	t.Chdir(dir)
	pod := newExecPod(t, "listed\n", &offload.End{Why: offload.Ended, Exit: 0})
	execCluster(t, pod, "", nil)
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--", "list")
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d, want 0; stderr:\n%s", got, stderr)
	}
	if stdout != "listed\n" {
		t.Errorf("stdout %q", stdout)
	}
	jobs := execJobs(t)
	if len(jobs) != 1 {
		t.Fatalf("%d Jobs, want 1", len(jobs))
	}
	_, args := jobArg(t, jobs[0])
	if len(args) == 0 || args[len(args)-1] != "list" {
		t.Errorf("command args %q, want list", args)
	}
}

// Catches: help not naming the two new commands.
func TestHelpNamesExecListAndStop(t *testing.T) {
	for _, line := range []string{"exec list", "exec stop"} {
		if !strings.Contains(usage, line) {
			t.Errorf("usage has no %q", line)
		}
	}
}
