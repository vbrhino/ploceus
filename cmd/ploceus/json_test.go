package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/offload"
)

// theObject decodes stdout, which holds one object and nothing else, and checks its exit code.
func theObject(t *testing.T, stdout string, code int) (r runReport) {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(stdout))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		t.Fatalf("stdout %q: %v", stdout, err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("more than one object: %q", stdout)
	}
	if r.Exit != code {
		t.Errorf("exit %d in the object, ploceus ends with %d", r.Exit, code)
	}
	return r
}

var jsonRun = []string{"exec", "-n", execNS, "--image", "maven:3", "--json", "--", "make"}

// jsonRepo is a repository and a cluster whose run ends as end says.
func jsonRepo(t *testing.T, end offload.End, before func(args string) string) *kubetest.Cluster {
	t.Helper()
	execHome(t)
	t.Chdir(execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"}))
	return execCluster(t, newExecPod(t, "built\n", &end), "", before)
}

func dispatchJSON(t *testing.T, args ...string) (runReport, string) {
	t.Helper()
	stdout, stderr, err := execDispatch(t, args...)
	return theObject(t, stdout, exitCodeOf(t, err)), stderr
}

// jsonEnd is a way for a run to end, and what the object says of it.
type jsonEnd struct {
	end           offload.End
	args          []string
	refused       bool
	state, reason string
	exit          int
	ran           bool
}

var jsonAt = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

var jsonTimed = offload.End{Why: offload.Ended, Start: jsonAt, End: jsonAt.Add(192 * time.Second)}

// check runs one end and gives its object.
func (c jsonEnd) check(t *testing.T) runReport {
	t.Helper()
	jsonRepo(t, c.end, func(args string) string {
		if c.refused && strings.Contains(args, "create") {
			return "Error from server (Forbidden): no Jobs here"
		}
		return ""
	})
	r, stderr := dispatchJSON(t, c.args...)
	if c.refused {
		c.reason = r.Reason
		if !strings.Contains(c.reason, "Forbidden") {
			t.Errorf("reason %q; stderr:\n%s", c.reason, stderr)
		}
	}
	if r.State != c.state || r.Exit != c.exit || r.Reason != c.reason || (r.ID != "") != c.ran {
		t.Errorf("%+v; stderr:\n%s", r, stderr)
	}
	if c.ran && (r.Log == "" || r.Environment != execNS) {
		t.Errorf("log %q in %q", r.Log, r.Environment)
	}
	return r
}

// Catches: stdout being more or less than one object, and a state, an exit code or a reason that isn't that of the end.
func TestJSONTellsHowARunEnded(t *testing.T) {
	failed := jsonTimed
	failed.Exit = 1
	t.Run("succeeded", func(t *testing.T) {
		r := jsonEnd{end: jsonTimed, args: jsonRun, state: "succeeded", ran: true}.check(t)
		if r.Seconds == nil || *r.Seconds != 192 || r.Tests != nil || r.Reports != "" {
			t.Errorf("%+v", r)
		}
	})
	t.Run("failed, with --quiet too", func(t *testing.T) {
		jsonEnd{end: failed, args: append([]string{"exec", "--quiet"}, jsonRun[1:]...), state: "failed", exit: 1, ran: true,
			reason: "the command ended with exit code 1"}.check(t)
	})
}

// Catches: a run at its time limit told as a failed one, or with a time that nobody knows.
func TestJSONTellsARunThatTimedOut(t *testing.T) {
	r := jsonEnd{end: offload.End{Why: offload.TimedOut, Exit: 143}, args: jsonRun, state: "timed_out", exit: 124, ran: true,
		reason: "the command was stopped after 1h, its time limit: --timeout gives it more"}.check(t)
	if r.Seconds != nil {
		t.Errorf("seconds %d of a run without times", *r.Seconds)
	}
}

// Catches: a run that never started giving no object, or two.
func TestJSONTellsWhyNoRunStarted(t *testing.T) {
	for name, c := range map[string]jsonEnd{
		"no image": {args: []string{"exec", "-n", execNS, "--json", "--", "make"},
			reason: "name the image that the command runs in: --image maven:3-eclipse-temurin-21, or exec.image in ploceus.yaml"},
		"no environment": {args: []string{"exec", "--image", "maven:3", "--json", "--", "make"}, reason: "which environment? add -n <ns>"},
		"a wrong id": {args: []string{"exec", "follow", "nope", "-n", execNS, "--json"},
			reason: `"nope" is no run id: it is 8 characters of 0-9 and a-f`},
		"a refused start": {args: jsonRun, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			c.end, c.state, c.exit = jsonTimed, "not_started", 125
			c.check(t)
		})
	}
}

// jsonCommand runs execCommand and decodes what it printed.
func jsonCommand(t *testing.T, ctx context.Context, sigs chan os.Signal) (runReport, string) {
	t.Helper()
	o := execOpts(sigs)
	o.JSON = true
	var out, errs lockedBuffer
	done := make(chan error, 1)
	go func() { done <- execCommand(ctx, &out, &errs, o) }()
	select {
	case err := <-done:
		return theObject(t, out.String(), exitCodeOf(t, err)), errs.String()
	case <-time.After(20 * time.Second):
		t.Fatalf("goes on; stderr:\n%s", errs.String())
		return runReport{}, ""
	}
}

// Catches: a run that signals stopped or left told as one that ended by itself, or not told.
func TestJSONTellsAStoppedRun(t *testing.T) {
	for name, c := range map[string]struct {
		signals       int
		state, reason string
	}{
		"one signal":  {1, "stopped", "the run was stopped"},
		"two signals": {2, "goes_on", " may go on in team"},
	} {
		t.Run(name, func(t *testing.T) {
			execHome(t)
			t.Chdir(execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n", "a.txt": "a"}))
			sigs := make(chan os.Signal, 4)
			deleted := make(chan struct{})
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended})
			pod.logFn = func(e kubetest.Exec, _ int64) int {
				select {
				case <-deleted:
					return 1
				default:
				}
				sigs <- os.Interrupt
				if !waitClosed(deleted) {
					return 1
				}
				if c.signals == 2 {
					sigs <- os.Interrupt
					select {
					case <-e.Gone:
					case <-time.After(20 * time.Second):
					}
					return 1
				}
				return 0
			}
			cluster := execCluster(t, pod, "", nil)
			cluster.After(func(args string) string {
				if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
					select {
					case <-deleted:
					default:
						close(deleted)
					}
				}
				return ""
			})
			r, stderr := jsonCommand(t, context.Background(), sigs)
			if r.State != c.state || r.Exit != 130 || !strings.HasSuffix(r.Reason, c.reason) || r.ID == "" {
				t.Errorf("%+v; stderr:\n%s", r, stderr)
			}
		})
	}
}

// Catches: a signal before there is a run giving no object.
func TestJSONTellsARunThatASignalKeptFromStarting(t *testing.T) {
	jsonRepo(t, offload.End{Why: offload.Ended}, nil)
	sigs := make(chan os.Signal, 4)
	sigs <- os.Interrupt
	r, stderr := jsonCommand(t, context.Background(), sigs)
	if r.State != "not_started" || r.Exit != 130 || r.Reason != stoppedEarly || r.ID != "" {
		t.Errorf("%+v; stderr:\n%s", r, stderr)
	}
}

// Catches: a run killed for memory told as a failed one. No end comes from it, only what the pod says.
func TestJSONTellsARunOutOfMemory(t *testing.T) {
	s := detached(t)
	s.letGo(t, 137, "OOMKilled")
	stdout, stderr, code := s.follow(t, "--json")
	r := theObject(t, stdout, code)
	if r.State != "out_of_memory" || code != 137 || !strings.HasPrefix(r.Reason, "out of memory at ") {
		t.Errorf("%+v; stderr:\n%s", r, stderr)
	}
}

// Catches: the log of the command on stdout beside the object.
func TestJSONKeepsTheLogOffStdout(t *testing.T) {
	const log = `{"state":"of the build"}` + "\n"
	reportsRun(t, "", log, func(p *execPod) { p.end.Exit, p.end.Reports = 0, nil })
	r, stderr := dispatchJSON(t, jsonRun...)
	if r.State != "succeeded" || fileText(t, r.Log) != log {
		t.Errorf("%+v; stderr:\n%s", r, stderr)
	}
}

// jsonTests runs a command that brings this report and gives the object and stdout.
func jsonTests(t *testing.T, report string) (runReport, string) {
	t.Helper()
	reportsRun(t, "", "", packs(t, 0, map[string]string{"r.xml": report}))
	stdout, _, err := execDispatch(t, append(execReports, "--json", "--", "make")...)
	r := theObject(t, stdout, exitCodeOf(t, err))
	if r.Tests == nil || !isFolder(r.Reports) {
		t.Fatalf("no tests, or reports %q: %s", r.Reports, stdout)
	}
	return r, stdout
}

// Catches: failed tests missing, or a list that is null.
func TestJSONNamesTheFailedTests(t *testing.T) {
	for name, c := range map[string]struct {
		report               string
		ran, failed, skipped int
		holds                string
	}{
		"failed and skipped": {shopTests, 4, 2, 1,
			`"failures":[{"suite":"ShopTest","name":"totals","why":"expected:<3> but was:<4>"},{"suite":"ShopTest","name":"pays","why":"boom"}],"remarks":[]`},
		"a remark only": {"<testsuite><testcase", 0, 0, 0, `"failures":[],"remarks":["r.xml: the XML is broken"]`},
	} {
		t.Run(name, func(t *testing.T) {
			r, stdout := jsonTests(t, c.report)
			if got := r.Tests; got.Ran != c.ran || got.Failed != c.failed || got.Skipped != c.skipped || !strings.Contains(stdout, c.holds) {
				t.Errorf("stdout %s", stdout)
			}
		})
	}
}

// Catches: failed tests past the limit left uncounted.
func TestJSONCountsTheFailedTestsItDoesntName(t *testing.T) {
	r, stdout := jsonTests(t, "<testsuite>"+strings.Repeat(`<testcase classname="A" name="b"><failure/></testcase>`, 22)+"</testsuite>")
	if r.Tests.Failed != 22 || len(r.Tests.Failures) != 20 {
		t.Errorf("stdout %s", stdout)
	}
}

// Catches: follow giving no object, or one that says more than is known.
func TestJSONOfAFollow(t *testing.T) {
	for name, c := range map[string]struct {
		change        func(t *testing.T, s started)
		state, reason string
		exit          int
	}{
		"let go, with an exit code": {func(t *testing.T, s started) { s.letGo(t, 5, "Error") }, "failed",
			"the command ended with exit code 5", 5},
		"let go, without one": {func(t *testing.T, s started) {
			s.c.Pod(execNS, s.job, func(pod map[string]any) { pod["status"] = map[string]any{"phase": "Failed"} })
		}, "unknown", "nothing says how it ended", 125},
	} {
		t.Run(name, func(t *testing.T) {
			s := detached(t)
			c.change(t, s)
			stdout, stderr, code := s.follow(t, "--json")
			r := theObject(t, stdout, code)
			if r.State != c.state || r.Exit != c.exit || !strings.HasSuffix(r.Reason, c.reason) || r.ID != s.id {
				t.Errorf("%+v; stderr:\n%s", r, stderr)
			}
		})
	}
}

// Catches: a follow that takes the log from the pod giving no object.
func TestJSONOfAFollowOfARunThatHoldsItsLog(t *testing.T) {
	s := detached(t)
	stdout, stderr, code := s.follow(t, "--json")
	r := theObject(t, stdout, code)
	if r.State != "failed" || r.Exit != 3 || r.Reason != "the command ended with exit code 3" || r.ID != s.id || r.Log == "" {
		t.Errorf("%+v; stderr:\n%s", r, stderr)
	}
}

// Catches: follow of a run that isn't there giving no object.
func TestJSONOfAFollowWithoutARun(t *testing.T) {
	jsonRepo(t, offload.End{Why: offload.Ended}, nil)
	r, stderr := dispatchJSON(t, "exec", "follow", "abcd1234", "-n", execNS, "--json")
	if r.State != "unknown" || r.Exit != 125 || r.ID != "abcd1234" ||
		r.Reason != "there is no run abcd1234 in team; ploceus exec list shows them" {
		t.Errorf("%+v; stderr:\n%s", r, stderr)
	}
}

// Catches: a signal to a follow giving no object, or one that says the run ended.
func TestJSONOfAFollowThatASignalEnds(t *testing.T) {
	s := detached(t)
	sigs := make(chan os.Signal, 1)
	s.pod.onLog(func(e kubetest.Exec, _ int64) int {
		sigs <- syscall.SIGINT
		<-e.Gone
		return 1
	})
	var out, errs lockedBuffer
	err := followCommand(context.Background(), &out, &errs, followOptions{NS: execNS, ID: s.id, JSON: true, signals: sigs})
	r := theObject(t, out.String(), exitCodeOf(t, err))
	if r.State != "goes_on" || r.Exit != 130 || !strings.HasPrefix(r.Reason, "run "+s.id+" goes on in team") {
		t.Errorf("%+v; stderr:\n%s", r, errs.String())
	}
}

// Catches: a control character of the pod or of an error reaching whoever prints a field.
func TestJSONTextsAreFitToShow(t *testing.T) {
	t.Run("a message and a test name", func(t *testing.T) {
		report := `<testsuite><testcase classname="A" name="b&#x9b;c"><failure message="d&#x9b;e"/></testcase></testsuite>`
		reportsRun(t, "", "", packs(t, 0, map[string]string{"r.xml": report}), func(p *execPod) {
			p.end.Why, p.end.Message = offload.Failed, "no\x1b[31m folder"
		})
		stdout, stderr, err := execDispatch(t, append(execReports, "--json", "--", "make")...)
		r := theObject(t, stdout, exitCodeOf(t, err))
		if r.State != "failed" || r.Reason != "the run failed: no[31m folder" || r.Tests == nil ||
			r.Tests.Failures[0].Name != "bc" || r.Tests.Failures[0].Why != "de" {
			t.Errorf("%+v %+v; stderr:\n%s", r, r.Tests, stderr)
		}
	})
	t.Run("an error", func(t *testing.T) {
		jsonRepo(t, offload.End{Why: offload.Ended}, nil)
		there := filepath.Join(t.TempDir(), "out\x1b[31m")
		if err := os.Mkdir(there, 0o700); err != nil {
			t.Fatal(err)
		}
		r, _ := dispatchJSON(t, "exec", "follow", "abcd1234", "-n", execNS, "--out", there, "--json")
		if !strings.Contains(r.Reason, "out[31m is there already") || strings.ContainsRune(r.Reason, '\x1b') {
			t.Errorf("reason %q", r.Reason)
		}
	})
}

// Catches: the flag taken by a command that has no end of a run to tell.
func TestJSONIsRefusedWhereNoRunEnds(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		says string
	}{
		"detach": {[]string{"exec", "-n", execNS, "--image", "maven:3", "--detach", "--json", "--", "make"},
			"give --json to ploceus exec follow"},
		"list": {[]string{"exec", "list", "-n", execNS, "--json"}, "ploceus exec list takes no --json"},
		"stop": {[]string{"exec", "stop", "abcd1234", "-n", execNS, "--json"}, "ploceus exec stop takes no --json"},
	} {
		t.Run(name, func(t *testing.T) {
			jsonRepo(t, offload.End{Why: offload.Ended}, nil)
			stdout, stderr, err := execDispatch(t, c.args...)
			var code exitCode
			said := stderr
			if err != nil && !errors.As(err, &code) {
				said += err.Error()
			}
			if err == nil || !strings.Contains(said, c.says) || len(execJobs(t)) != 0 {
				t.Errorf("%v, stdout %q; stderr:\n%s", err, stdout, stderr)
			}
		})
	}
}

// Catches: a Job that may be left told as no run, after a signal and without one.
func TestJSONTellsAJobThatMayBeLeft(t *testing.T) {
	for name, c := range map[string]struct {
		signal bool
		exit   int
	}{"a lost answer": {false, 125}, "and the context ended": {true, 130}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cluster := jsonRepo(t, offload.End{Why: offload.Ended}, func(args string) string {
				if c.signal && strings.Contains(args, "create -f - -o json") {
					cancel()
				}
				if strings.Contains(args, "get -o json job ") {
					return "Unable to connect to the server"
				}
				return ""
			})
			cluster.After(func(args string) string {
				if strings.Contains(args, "create -f - -o json") {
					return "the answer got lost"
				}
				return ""
			})
			r, stderr := jsonCommand(t, ctx, make(chan os.Signal, 1))
			if r.State != "goes_on" || r.Exit != c.exit || !strings.Contains(r.Reason, "may go on") {
				t.Errorf("%+v; stderr:\n%s", r, stderr)
			}
		})
	}
}

// Catches: an end that is known told as a stop, because a signal came too.
func TestJSONKeepsTheEndOfARunThatASignalReached(t *testing.T) {
	for name, c := range map[string]struct {
		end   *offload.End
		state string
	}{
		"at its time limit":           {&offload.End{Why: offload.TimedOut, Exit: 143}, "timed_out"},
		"with another code":           {&offload.End{Why: offload.Ended, Exit: 5}, "failed"},
		"with 0, which no line tells": {&offload.End{Why: offload.Ended}, "stopped"},
		"with no end":                 {nil, "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			var errs strings.Builder
			report := &runReport{}
			st := &runStop{started: true, returned: true, first: &stoppedBy{code: 130}, errs: &errs, report: report}
			err := finishFollow(followResult{end: c.end}, st, offload.Settings{}, &errs, offload.Started{ID: "abcd1234"},
				context.Background(), "", false)
			if got := exitCodeOf(t, err); got != 130 || report.State != c.state {
				t.Errorf("exit code %d, %+v", got, report)
			}
			if c.state == "stopped" && report.Reason != "the run was stopped" ||
				c.state != "stopped" && !strings.Contains(errs.String(), report.Reason+"\n") {
				t.Errorf("reason %q; stderr:\n%s", report.Reason, errs.String())
			}
		})
	}
}

// timedShopRun makes the run end with 3 after 192 s, with failed tests in its reports.
func timedShopRun(t *testing.T) func(*execPod) {
	t.Helper()
	reports := packs(t, 3, map[string]string{"r.xml": shopTests})
	return func(p *execPod) {
		reports(p)
		p.end.Start, p.end.End = jsonAt, jsonAt.Add(192*time.Second)
	}
}

// ownless takes out of stderr what differs from one run to the next: its folder and its id.
func ownless(stderr, id string) string {
	return strings.ReplaceAll(strings.ReplaceAll(stderr, os.Getenv("PLOCEUS_HOME"), "HOME"), id, "ID")
}

// saysAsQuiet compares what stderr and the exit code are with --quiet and with --json. run makes a run of its own.
func saysAsQuiet(t *testing.T, run func(flag string) (stderr string, code int)) {
	t.Helper()
	quiet, quietCode := run("--quiet")
	asJSON, jsonCode := run("--json")
	for _, says := range []string{shopSays, "it took 3m12s\n", "log: HOME"} {
		if !strings.Contains(quiet, says) {
			t.Fatalf("stderr of --quiet lacks %q:\n%s", says, quiet)
		}
	}
	if asJSON != quiet || jsonCode != quietCode {
		t.Errorf("--json ends with %d and says:\n%s\n--quiet ends with %d and says:\n%s", jsonCode, asJSON, quietCode, quiet)
	}
}

// Catches: --json changing what exec says on stderr.
func TestJSONLeavesTheStderrOfExec(t *testing.T) {
	saysAsQuiet(t, func(flag string) (string, int) {
		reportsRun(t, "", "built\n", timedShopRun(t))
		_, stderr, err := execDispatch(t, append(execReports, flag, "--", "make")...)
		found := runLine.FindStringSubmatch(stderr)
		if found == nil {
			t.Fatalf("no run; stderr:\n%s", stderr)
		}
		return ownless(stderr, found[1]), exitCodeOf(t, err)
	})
}

// Catches: --json changing what follow says on stderr.
func TestJSONLeavesTheStderrOfAFollow(t *testing.T) {
	saysAsQuiet(t, func(flag string) (string, int) {
		s := detached(t, timedShopRun(t))
		_, stderr, code := s.follow(t, flag)
		return ownless(stderr, s.id), code
	})
}

// Catches: a log named that isn't on this machine.
func TestJSONLeavesOutALogThatIsntKept(t *testing.T) {
	reportsRun(t, "", "built\n")
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "runs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r, stderr := dispatchJSON(t, jsonRun...)
	if r.ID == "" || r.Log != "" || !strings.Contains(stderr, "the log isn't kept here") {
		t.Errorf("%+v; stderr:\n%s", r, stderr)
	}
}

// Catches: an object of flags that were read halfway, which can't say what was asked.
func TestAFlagThatCantBeReadGivesNoObject(t *testing.T) {
	jsonRepo(t, offload.End{Why: offload.Ended}, nil)
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--json", "--timeout", "soon", "--", "make")
	if got := exitCodeOf(t, err); got != 125 || stdout != "" || len(execJobs(t)) != 0 {
		t.Errorf("exit code %d, stdout %q; stderr:\n%s", got, stdout, stderr)
	}
}
