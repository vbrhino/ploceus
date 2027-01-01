package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/offload"
)

// started is what the fake of exec writes of itself when it starts.
type started struct {
	Args               []string
	Dir                string
	OwnGroup, HasInput bool
	Home, Config       string
	Agent              string
}

// fakeExec says what the file "said" holds, and on an interrupt notes it. Once the file "go" is there, it prints the
// file "object" and notes that it got that far. Once the file "die" is there, it dies of an interrupt of its own.
func fakeExec() {
	kubetest.EndsWithin(2 * time.Minute)
	interrupts := make(chan os.Signal, 4)
	signal.Notify(interrupts, os.Interrupt)
	home := os.Getenv("PLOCEUS_HOME")
	dir, _ := os.Getwd()
	input, err := os.Stdin.Stat()
	said, _ := os.ReadFile(filepath.Join(home, "said"))
	_, _ = os.Stderr.Write(said)
	note := filepath.Join(home, fmt.Sprint("note-", os.Getpid()))
	_ = os.WriteFile(note, []byte(mustJSON(started{os.Args[1:], dir, syscall.Getpgrp() == os.Getpid(), err != nil || input.Mode()&os.ModeCharDevice == 0,
		home, os.Getenv("PLOCEUS_CONFIG"), os.Getenv("PLOCEUS_AGENT")})), 0o600)
	_ = os.Rename(note, filepath.Join(home, fmt.Sprint("exec-", os.Getpid())))
	for until := time.Now().Add(2 * time.Minute); time.Now().Before(until); {
		select {
		case <-interrupts:
			f, _ := os.OpenFile(filepath.Join(home, "interrupted"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			_, _ = f.WriteString("x")
			_ = f.Close()
		case <-time.After(5 * time.Millisecond):
		}
		if _, err := os.Stat(filepath.Join(home, "die")); err == nil {
			signal.Reset(os.Interrupt)
			_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
			time.Sleep(time.Minute)
		}
		if _, err := os.Stat(filepath.Join(home, "go")); err == nil {
			object, _ := os.ReadFile(filepath.Join(home, "object"))
			_, _ = os.Stdout.Write(object)
			fmt.Fprintln(os.Stderr, "the end")
			_ = os.WriteFile(filepath.Join(home, fmt.Sprint("after-", os.Getpid())), nil, 0o600)
			os.Exit(0)
		}
	}
	os.Exit(2)
}

// noted are the fakes of exec that started.
func noted(t *testing.T) (all []started) {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(os.Getenv("PLOCEUS_HOME"), "exec-*"))
	for _, name := range found {
		var s started
		raw, err := os.ReadFile(name)
		if err == nil {
			err = json.Unmarshal(raw, &s)
		}
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, s)
	}
	return all
}

func startedIn(t *testing.T, n int) []started {
	t.Helper()
	kubetest.Eventually(t, fmt.Sprint(n, " processes"), func() bool { return len(noted(t)) >= n })
	return noted(t)
}

func shop(more string) string {
	return `{"dir":` + mustJSON(filepath.Join(os.Getenv("PLOCEUS_HOME"), "shop")) + `,"namespace":"alpha","command":["make"]` + more + `}`
}

func execShop(c *client) string {
	c.t.Helper()
	return data[execStarted](c, "exec", shop("")).ID
}

func refused(t *testing.T, c *client, name, arguments, why string) {
	t.Helper()
	if r := c.call(name, arguments); !r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, why) {
		t.Errorf("%s %s: %+v", name, arguments, r)
	}
}

const succeeded = `{"id":"abcd1234","environment":"alpha","state":"succeeded","exit":0,"reason":""}`

// Catches: a value or a word of the command read as a flag, a start outside the checkout, and a process that Ctrl-C for
// the client reaches or that reads what the client sends.
func TestExecGivesEachValueAsOneWord(t *testing.T) {
	cluster(t)
	c := connect(t, false)
	dir := filepath.Join(os.Getenv("PLOCEUS_HOME"), "shop")
	a := data[execStarted](c, "exec", `{"dir":`+mustJSON(dir)+`,"namespace":"alpha","command":["--wake","a b","--","--json"],`+
		`"image":"--include=.env","memory":"--detach","cpu":"2","timeout":"5m","reports":["--out=x","**/r"],"cache":["--quiet","/a b"],"fresh":true,"wake":true}`)
	if a.State != "starting" || len(a.ID) == 8 {
		t.Errorf("%+v", a)
	}
	got := startedIn(t, 1)[0]
	want := []string{"exec", "-n=alpha", "--json", "--image=--include=.env", "--memory=--detach", "--cpu=2", "--timeout=5m",
		"--report=--out=x", "--report=**/r", "--cache=--quiet", "--cache=/a b", "--fresh", "--wake", "--", "--wake", "a b", "--", "--json"}
	if !slices.Equal(got.Args, want) {
		t.Errorf("%q", got.Args)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if at, _ := filepath.EvalSymlinks(got.Dir); at != real || !got.OwnGroup || got.HasInput {
		t.Errorf("%+v", got)
	}
}

// Catches: a run that the end of the server stops, however it ends: its client leaves, or a signal reaches its group.
func TestARunGoesOnWhenItsServerIsGone(t *testing.T) {
	for name, end := range map[string]func(server *exec.Cmd, in io.Closer){
		"its client leaves": func(_ *exec.Cmd, in io.Closer) { _ = in.Close() },
		"its group is killed": func(server *exec.Cmd, _ io.Closer) {
			_ = syscall.Kill(-server.Process.Pid, syscall.SIGKILL)
		},
	} {
		t.Run(name, func(t *testing.T) {
			cluster(t)
			server := exec.Command(os.Args[0], "serve")
			server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			in, err := server.StdinPipe()
			out, wrong := server.StdoutPipe()
			if err != nil || wrong != nil {
				t.Fatal(err, wrong)
			}
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"exec","arguments":%s}}`+"\n", shop(""))
			if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			startedIn(t, 1)
			end(server, in)
			_ = server.Wait()
			allow(t)
			kubetest.Eventually(t, "the run goes to its end", func() bool {
				found, _ := filepath.Glob(filepath.Join(os.Getenv("PLOCEUS_HOME"), "after-*"))
				return len(found) == 1
			})
		})
	}
}

// Catches: the end of a follow that kept nothing given for ever, so that the failed tests can't be had, and an answer
// that doesn't say that more is to be had.
func TestAFollowThatKeptNothingIsTakenUpAgain(t *testing.T) {
	cluster(t)
	allow(t)
	put(t, "said", offload.KeptNothing("abcd1234")+"\n")
	put(t, "object", `{"id":"abcd1234","environment":"alpha","state":"failed","exit":3,"reason":""}`)
	c := connect(t, false)
	ask := `{"id":"abcd1234","namespace":"alpha","wait":45}`
	if a := data[execAnswer](c, "exec_follow", ask); a.State != "failed" || !a.Partial {
		t.Errorf("%+v", a)
	}
	put(t, "said", "")
	put(t, "object", `{"id":"abcd1234","environment":"alpha","state":"failed","exit":3,"reason":"","tests":`+
		`{"ran":1,"failed":1,"skipped":0,"failures":[],"remarks":[]}}`)
	for range 2 {
		if a := data[execAnswer](c, "exec_follow", ask); a.Partial || a.Result == nil || a.Result.Tests == nil {
			t.Errorf("%+v", a)
		}
	}
	if n := len(noted(t)); n != 2 {
		t.Errorf("%d processes", n)
	}
}

// Catches: include taken, which sends a file that looks like a secret; a start of what can't go; a second run of a
// checkout, and more at once than four, also counting those that ended.
func TestExecRefusesBeforeAnythingStarts(t *testing.T) {
	cluster(t)
	put(t, "object", succeeded)
	c := connect(t, false)
	refused(t, c, "exec", shop(`,"include":[".env"]`), `unknown field \"include\"`)
	refused(t, c, "exec", `{"dir":"shop","namespace":"alpha","command":["make"]}`, "dir must be an absolute path")
	refused(t, c, "exec", `{"dir":"/tmp","namespace":"alpha","command":[]}`, "at least one word")
	refused(t, c, "exec", `{"dir":"/tmp","namespace":"nobody","command":["make"]}`, `no credentials for \"nobody\"`)
	file := filepath.Join(os.Getenv("PLOCEUS_HOME"), "shop", "ploceus.yaml")
	for _, dir := range []string{"/no/such/dir", file} {
		refused(t, c, "exec", `{"dir":`+mustJSON(dir)+`,"namespace":"alpha","command":["make"]}`, "is no folder; catalog lists")
	}
	if n := len(noted(t)); n != 0 {
		t.Fatalf("%d started", n)
	}
	first := execShop(c)
	refused(t, c, "exec", shop(""), "run "+first+" of this checkout still goes on in alpha")
	another := func() string {
		return `{"dir":` + mustJSON(t.TempDir()) + `,"namespace":"alpha","command":["make"]}`
	}
	for range execsAtOnce - 1 {
		data[execStarted](c, "exec", another())
	}
	refused(t, c, "exec", another(), "4 runs started here go on already")
	allow(t)
	data[execAnswer](c, "exec_follow", `{"id":"`+first+`","wait":45}`)
	execShop(c)
}

// Catches: a run that isn't taken for one while it goes on, its id not found, or read from a file name that stays
// behind; and an end without its result.
func TestExecFollowTellsHowARunStands(t *testing.T) {
	cluster(t)
	put(t, "object", `{"id":"beef5678","environment":"alpha","state":"failed","exit":3,"reason":"the command ended with exit code 3","seconds":2}`)
	c := connect(t, false)
	id := execShop(c)
	startedIn(t, 1)
	a := data[execAnswer](c, "exec_follow", `{"id":"`+id+`","wait":0}`)
	if a.State != "starting" || a.Run != "" || a.Result != nil {
		t.Errorf("%+v", a)
	}
	put(t, "said", "not sent:\nrun abcd1234 in alpha\nrun beef5678 in alpha\n")
	other := data[execStarted](c, "exec", `{"dir":`+mustJSON(t.TempDir())+`,"namespace":"alpha","command":["make"]}`).ID
	startedIn(t, 2)
	a = data[execAnswer](c, "exec_follow", `{"id":"`+other+`","wait":0}`)
	if a.State != "running" || a.Run != "beef5678" || !strings.Contains(string(a.Output), "not sent:") || a.Result != nil {
		t.Errorf("%+v", a)
	}
	// By its id in the cluster it is the same process.
	if b := data[execAnswer](c, "exec_follow", `{"id":"beef5678","namespace":"alpha","wait":0}`); b.State != "running" || len(noted(t)) != 2 {
		t.Errorf("%+v, %d processes", b, len(noted(t)))
	}
	allow(t)
	a = data[execAnswer](c, "exec_follow", `{"id":"`+other+`","wait":45}`)
	if a.State != "failed" || a.Run != "beef5678" || a.Result == nil || a.Result.Exit != 3 || *a.Result.Seconds != 2 ||
		!strings.HasSuffix(string(a.Output), "the end\n") {
		t.Errorf("%+v", a)
	}
}

// Catches: a text from the pod without a mark.
func TestExecFollowMarksWhatThePodSays(t *testing.T) {
	cluster(t)
	allow(t)
	put(t, "said", "said-marker\n")
	put(t, "object", `{"id":"abcd1234","environment":"alpha","state":"failed","exit":1,"reason":"reason-marker","tests":`+
		`{"ran":1,"failed":1,"skipped":0,"failures":[{"suite":"suite-marker","name":"name-marker","why":"why-marker"}],"remarks":["remark-marker"]}}`)
	c := connect(t, false)
	r := c.call("exec_follow", `{"id":"`+execShop(c)+`","wait":45}`)
	marked, rest := parts(r.Result.StructuredContent)
	for _, marker := range []string{"said-marker", "reason-marker", "suite-marker", "name-marker", "why-marker", "remark-marker"} {
		if !strings.Contains(marked, marker) || strings.Contains(rest, marker) {
			t.Errorf("%s: %s", marker, r.Result.Content[0].Text)
		}
	}
}

// Catches: a run from an earlier session that can't be followed, one process for each call, and a follow that lost the
// run given again for ever.
func TestExecFollowTakesUpARunFromStatus(t *testing.T) {
	cluster(t)
	put(t, "object", `{"id":"abcd1234","environment":"alpha","state":"goes_on","exit":125,"reason":"the line is down"}`)
	c := connect(t, false)
	refused(t, c, "exec_follow", `{"id":"abcd1234"}`, "needs its namespace")
	refused(t, c, "exec_follow", `{"id":"abcdefghij","namespace":"alpha"}`, "doesn't know run")
	ask := `{"id":"abcd1234","namespace":"alpha","wait":0}`
	for range 2 {
		if a := data[execAnswer](c, "exec_follow", ask); a.State != "running" || a.Run != "abcd1234" {
			t.Errorf("%+v", a)
		}
	}
	got := startedIn(t, 1)
	if len(got) != 1 || !slices.Equal(got[0].Args, []string{"exec", "follow", "abcd1234", "-n=alpha", "--json"}) || !got[0].OwnGroup {
		t.Fatalf("%+v", got)
	}
	allow(t)
	// Its end is given although it came between two calls, and by the process that was there.
	kubetest.Eventually(t, "the end of the follow", func() bool { return data[execAnswer](c, "exec_follow", ask).State == "goes_on" })
	if n := len(noted(t)); n != 1 {
		t.Errorf("%d processes", n)
	}
	data[execAnswer](c, "exec_follow", ask)
	startedIn(t, 2)
}

// Catches: half an object, or none, told as an end that is known.
func TestARunWithoutAnObjectIsUnknown(t *testing.T) {
	for _, object := range []string{"", `{"id":"abcd1234","state":"succee`, `{}`, `{"state":"fine"}`} {
		cluster(t)
		allow(t)
		put(t, "object", object)
		c := connect(t, false)
		a := data[execAnswer](c, "exec_follow", `{"id":"`+execShop(c)+`","wait":45}`)
		if a.State != "unknown" || a.Result != nil || a.Output != "the end\n" {
			t.Errorf("%q: %+v", object, a)
		}
	}
}

// Catches: a start that can't be cancelled, and a second interrupt, which makes exec leave the run behind.
func TestExecStopCancelsTheStart(t *testing.T) {
	cluster(t)
	put(t, "object", `{"environment":"alpha","state":"not_started","exit":130,"reason":"stopped before the run started"}`)
	c := connect(t, false)
	id := execShop(c)
	startedIn(t, 1) // its handler is there
	interrupted := func() string {
		b, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "interrupted"))
		return string(b)
	}
	stop := `{"namespace":"alpha","run":"` + id + `"}`
	if a := data[stopAnswer](c, "exec_stop", stop); !strings.Contains(a.Said, "cancelled") {
		t.Errorf("%+v", a)
	}
	kubetest.Eventually(t, "the interrupt", func() bool { return interrupted() == "x" })
	data[stopAnswer](c, "exec_stop", stop)
	time.Sleep(100 * time.Millisecond) // for a second one that shouldn't come
	allow(t)
	if a := data[execAnswer](c, "exec_follow", `{"id":"`+id+`","wait":45}`); a.State != "not_started" || interrupted() != "x" {
		t.Errorf("%s, interrupts %q", a.State, interrupted())
	}
	if a := data[stopAnswer](c, "exec_stop", stop); !strings.Contains(a.Said, "before there was a run") {
		t.Errorf("%+v", a)
	}
}

// Catches: a run that may be left, told as one that never was.
func TestExecStopAfterAnEndWithoutAnID(t *testing.T) {
	const left, none = "which may go on; status lists the runs of alpha", "it had ended before there was a run"
	for object, want := range map[string]string{
		`{"environment":"alpha","state":"goes_on","exit":125,"reason":""}`: left,
		`{"environment":"alpha","state":"unknown","exit":125,"reason":""}`: left,
		"": left,
		`{"environment":"alpha","state":"not_started","exit":125,"reason":""}`: none,
	} {
		cluster(t)
		allow(t)
		put(t, "object", object)
		c := connect(t, false)
		id := execShop(c)
		data[execAnswer](c, "exec_follow", `{"id":"`+id+`","wait":45}`)
		if a := data[stopAnswer](c, "exec_stop", `{"namespace":"alpha","run":"`+id+`"}`); !strings.Contains(a.Said, want) {
			t.Errorf("%q: %+v", object, a)
		}
	}
}

// Catches: an exec that the cancel killed before it listened, told as a run that may go on; and a death by an
// interrupt that nobody here sent, told as one that made nothing.
func TestAnInterruptBeforeExecListensStartsNothing(t *testing.T) {
	// A shell ignores the interrupt for a job in the background, and the stand-in would inherit that.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	t.Cleanup(func() { signal.Stop(interrupts) })
	for _, stopped := range []bool{true, false} {
		cluster(t)
		c := connect(t, false)
		id := execShop(c)
		startedIn(t, 1)
		stop := `{"namespace":"alpha","run":"` + id + `"}`
		want := "unknown"
		if stopped {
			want = "not_started"
			data[stopAnswer](c, "exec_stop", stop)
			kubetest.Eventually(t, "the interrupt", func() bool {
				_, err := os.Stat(filepath.Join(os.Getenv("PLOCEUS_HOME"), "interrupted"))
				return err == nil
			})
		}
		put(t, "die", "")
		if a := data[execAnswer](c, "exec_follow", `{"id":"`+id+`","wait":45}`); a.State != want || a.Result != nil {
			t.Errorf("stopped %t: %+v", stopped, a)
		}
		if a := data[stopAnswer](c, "exec_stop", stop); stopped != strings.Contains(a.Said, "before there was a run") {
			t.Errorf("stopped %t: %+v", stopped, a)
		}
	}
}

// Catches: follows without a limit, a limit that refuses a run that has its follow, and follows that take the place
// of a run of exec.
func TestFollowsHaveALimitOfTheirOwn(t *testing.T) {
	cluster(t)
	c := connect(t, false)
	ask := func(i int) string { return fmt.Sprintf(`{"id":"abcd000%d","namespace":"alpha","wait":0}`, i) }
	for i := range followsAtOnce {
		data[execAnswer](c, "exec_follow", ask(i))
	}
	refused(t, c, "exec_follow", ask(followsAtOnce), "8 follows go on already; wait until one has ended")
	data[execAnswer](c, "exec_follow", ask(0))
	execShop(c)
}

// Catches: a long text of the pod given whole.
func TestExecFollowShortensWhatThePodSays(t *testing.T) {
	cluster(t)
	allow(t)
	long := strings.Repeat("a", 400)
	put(t, "object", mustJSON(map[string]any{"environment": "alpha", "state": "failed", "exit": 1, "reason": long,
		"tests": map[string]any{"ran": 1, "failed": 1, "skipped": 0,
			"failures": []map[string]string{{"suite": long, "name": long, "why": long}}, "remarks": []string{long}}}))
	c := connect(t, false)
	r := data[struct {
		Result struct {
			Reason map[string]string
			Tests  struct {
				Failures []struct{ Suite, Name, Why map[string]string }
				Remarks  []map[string]string
			}
		}
	}](c, "exec_follow", `{"id":"`+execShop(c)+`","wait":45}`).Result
	if len(r.Tests.Failures) != 1 || len(r.Tests.Remarks) != 1 {
		t.Fatalf("%+v", r)
	}
	f := r.Tests.Failures[0]
	want := strings.Repeat("a", 300) + "..."
	for name, text := range map[string]map[string]string{"reason": r.Reason, "suite": f.Suite, "name": f.Name, "why": f.Why,
		"remark": r.Tests.Remarks[0]} {
		if text["outside_text"] != want {
			t.Errorf("%s: %d bytes", name, len(text["outside_text"]))
		}
	}
}

// Catches: relative paths of the settings handed to a process that runs in another folder.
func TestExecGetsTheSettingsWithFullPaths(t *testing.T) {
	cluster(t)
	home := os.Getenv("PLOCEUS_HOME")
	t.Chdir(filepath.Dir(home))
	t.Setenv("PLOCEUS_HOME", filepath.Base(home))
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(filepath.Base(home), "config.yaml"))
	c := connect(t, false)
	data[execStarted](c, "exec", `{"dir":`+mustJSON(filepath.Join(home, "shop"))+`,"namespace":"alpha","command":["make"]}`)
	got := startedIn(t, 1)[0]
	// Not compared as text: the folder that the test is in can be behind a link.
	for path, want := range map[string]string{got.Home: home, got.Config: filepath.Join(home, "config.yaml")} {
		real, err := filepath.EvalSymlinks(filepath.Dir(path))
		wanted, wrong := filepath.EvalSymlinks(filepath.Dir(want))
		if !filepath.IsAbs(path) || err != nil || wrong != nil || real != wanted || filepath.Base(path) != filepath.Base(want) {
			t.Errorf("%q, want %q", path, want)
		}
	}
}

// Catches: exec not told that an agent starts it, also when the server was told otherwise.
func TestExecIsToldThatAnAgentStartsIt(t *testing.T) {
	cluster(t)
	t.Setenv("PLOCEUS_AGENT", "0")
	execShop(connect(t, false))
	if got := startedIn(t, 1)[0].Agent; got != "1" {
		t.Errorf("PLOCEUS_AGENT=%q", got)
	}
}

// Catches: the id of exec followed as if it were in another namespace.
func TestExecFollowRefusesAnotherNamespace(t *testing.T) {
	cluster(t)
	c := connect(t, false)
	id := execShop(c)
	refused(t, c, "exec_follow", `{"id":"`+id+`","namespace":"gamma","wait":0}`, "run "+id+" is in alpha")
}

// Catches: a known run that gets an interrupt instead of a stop, or isn't stopped by the id of exec.
func TestExecStopStopsTheRunOfExec(t *testing.T) {
	calls := cluster(t)
	put(t, "said", "run beef5678 in alpha\n")
	c := connect(t, false)
	id := execShop(c)
	startedIn(t, 1)
	refused(t, c, "exec_stop", `{"namespace":"gamma","run":"`+id+`"}`, "no run")
	if a := data[stopAnswer](c, "exec_stop", `{"namespace":"alpha","run":"`+id+`"}`); a.Said != "run beef5678 is stopped before it started" {
		t.Errorf("%+v", a)
	}
	if !strings.Contains(calls(), "run-3") {
		t.Errorf("not stopped: %s", calls())
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("PLOCEUS_HOME"), "interrupted")); err == nil {
		t.Error("interrupted")
	}
}

// Catches: a result that can't be read because the answer with it is too large, and failures and remarks that are gone
// without a word.
func TestALargeEndOfARunIsStillGiven(t *testing.T) {
	cluster(t)
	allow(t)
	long := strings.Repeat("\x01", 400)
	var failures []map[string]string
	var remarks []string
	for range 20 {
		failures = append(failures, map[string]string{"suite": long, "name": long, "why": long})
		remarks = append(remarks, long)
	}
	put(t, "said", strings.Repeat("a line of output\n", 3000))
	put(t, "object", mustJSON(map[string]any{"environment": "alpha", "state": "failed", "exit": 1, "reason": long,
		"reports": "/some/folder", "tests": map[string]any{"ran": 20, "failed": 20, "skipped": 0, "failures": failures, "remarks": remarks}}))
	c := connect(t, false)
	r := c.call("exec_follow", `{"id":"`+execShop(c)+`","wait":45}`)
	var a struct {
		State, Cut string
		Result     struct {
			Tests struct {
				Failed            int
				Failures, Remarks []any
			}
		}
	}
	if r.Result.IsError || json.Unmarshal([]byte(r.Result.Content[0].Text), &a) != nil {
		t.Fatalf("%+v", r)
	}
	if size := len(r.Result.Content[0].Text); a.State != "failed" || a.Result.Tests.Failed != 20 || size > maxAnswer {
		t.Errorf("%s, %d failed, %d bytes", a.State, a.Result.Tests.Failed, size)
	}
	var goneFailures, goneRemarks int
	_, err := fmt.Sscanf(a.Cut, "%d failures and %d remarks left out; reports has every failure", &goneFailures, &goneRemarks)
	if err != nil || goneFailures+len(a.Result.Tests.Failures) != 20 || goneRemarks+len(a.Result.Tests.Remarks) != 20 {
		t.Errorf("cut %q, %d failures and %d remarks there", a.Cut, len(a.Result.Tests.Failures), len(a.Result.Tests.Remarks))
	}
}

// Catches: a cut that isn't within the limit with its own words, wrong words for one, and a folder of reports that
// the answer doesn't have.
func TestWhatWasCutIsSaid(t *testing.T) {
	answer := func() execAnswer {
		return execAnswer{State: "failed", Result: &offload.RunReport[outside]{State: "failed", Tests: &offload.RunTests[outside]{
			Failures: []offload.RunFailure[outside]{{Why: outside(strings.Repeat("w", 200))}}, Remarks: []outside{}}}}
	}
	whole := len(encode(answer()))
	if a := fitRun(answer(), whole); a.Cut != "" || strings.Contains(string(encode(a)), `"cut"`) {
		t.Errorf("nothing to cut: %q", a.Cut)
	}
	a := fitRun(answer(), whole-1)
	if a.Cut != "1 failure left out" || len(encode(a)) > whole-1 {
		t.Errorf("%q, %d bytes", a.Cut, len(encode(a)))
	}
	// The remark alone would be enough, but not with the words that say it is gone.
	withRemark := answer()
	withRemark.Result.Tests.Remarks = []outside{"r"}
	if a := fitRun(withRemark, whole+1); len(encode(a)) > whole+1 || a.Cut != "1 failure and 1 remark left out" {
		t.Errorf("%q, %d bytes", a.Cut, len(encode(a)))
	}
	// The reports hold no remarks.
	onlyRemark := answer()
	onlyRemark.Result.Reports = "/reports"
	room := len(encode(onlyRemark)) + 100
	onlyRemark.Result.Tests.Remarks = []outside{outside(strings.Repeat("r", 200))}
	if a := fitRun(onlyRemark, room); a.Cut != "1 remark left out" {
		t.Errorf("%q", a.Cut)
	}
}

// Catches: a call that waits longer than a client does, and an asked time that is lost.
func TestAWaitIsAtMost45Seconds(t *testing.T) {
	for asked, want := range map[int]time.Duration{-1: 0, 7: 7 * time.Second, 45: 45 * time.Second, 90: 45 * time.Second} {
		if got := waitFor(&asked); got != want {
			t.Errorf("%d: %s", asked, got)
		}
	}
	if got := waitFor(nil); got != 20*time.Second {
		t.Errorf("none: %s", got)
	}
}

// Catches: an ended run kept for ever, and one that still goes on forgotten.
func TestOldRunsAreForgotten(t *testing.T) {
	old := time.Now().Add(-keptFor - time.Minute)
	entry := func(at time.Time, ended bool) *execution {
		e := &execution{at: at, ended: make(chan struct{})}
		e.out, _ = os.CreateTemp(t.TempDir(), "")
		e.errs, _ = os.CreateTemp(t.TempDir(), "")
		if ended {
			close(e.ended)
		}
		return e
	}
	s := &server{execs: map[string]*execution{"old": entry(old, true), "going": entry(old, false), "new": entry(time.Now(), true)}}
	s.forget()
	if len(s.execs) != 2 || s.execs["old"] != nil {
		t.Errorf("%v", s.execs)
	}
}

// Catches: a follow of its own for each call for the same run. The count of processes can't show that: a second one
// may not have said anything yet.
func TestTheSameRunIsFollowedByOneProcess(t *testing.T) {
	cluster(t)
	s, err := newServer(false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, e := range s.execs {
			_ = e.process.Kill()
			<-e.ended
		}
	})
	first, err := s.execution("abcd1234", "alpha")
	again, wrong := s.execution("abcd1234", "alpha")
	if err != nil || wrong != nil {
		t.Fatal(err, wrong)
	}
	if first != again || len(s.execs) != 1 {
		t.Errorf("%d processes", len(s.execs))
	}
}
