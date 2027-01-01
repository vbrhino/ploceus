package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/offload"
)

// reportsRun is a repository and a cluster that brings reports back: the run ends with 3 and one file.
func reportsRun(t *testing.T, manifest, logText string, change ...func(*execPod)) *kubetest.Cluster {
	t.Helper()
	execHome(t)
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n" + manifest, "a.txt": "a"})
	t.Chdir(dir)
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	w := tar.NewWriter(z)
	if err := w.WriteHeader(&tar.Header{Name: "r.xml", Mode: 0o644, Size: 6, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("report")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(packed.Bytes())
	pod := newExecPod(t, logText, &offload.End{Why: offload.Ended, Exit: 3,
		Reports: &offload.Reports{Size: int64(packed.Len()), Sum: hex.EncodeToString(sum[:]), Files: 1}})
	if err := os.WriteFile(filepath.Join(pod.f.Out, "reports.tar.gz"), packed.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range change {
		f(pod)
	}
	c := execCluster(t, pod, "", nil)
	c.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1", "runs": "2"})
	return c
}

// runFolders are the folders of the runs of the environment of the tests.
func runFolders(t *testing.T) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(os.Getenv("PLOCEUS_HOME"), "runs", execNS, "*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func oneRunFolder(t *testing.T) string {
	t.Helper()
	found := runFolders(t)
	if len(found) != 1 {
		t.Fatalf("folders of runs: %v", found)
	}
	return found[0]
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Catches: reports that don't come to the folder of the run, or to that of --out, a log that goes along with them, or patterns
// of ploceus.yaml that bring nothing.
func TestExecBringsTheReportsBack(t *testing.T) {
	for name, c := range map[string]struct{ named, setting bool }{
		"the folder of the run":            {},
		"--out":                            {named: true},
		"the setting":                      {setting: true},
		"the setting, to the one of --out": {named: true, setting: true},
	} {
		t.Run(name, func(t *testing.T) {
			named := c.named
			manifest, args := "", []string{"exec", "-n", execNS, "--image", "maven:3", "--report", "target"}
			if c.setting {
				manifest, args = "exec: {reports: [target]}\n", args[:len(args)-2]
			}
			reportsRun(t, manifest, "built\n")
			out := filepath.Join(t.TempDir(), "new")
			if named {
				args = append(args, "--out", out)
			}
			_, stderr, err := execDispatch(t, append(args, "--", "make")...)
			if got := exitCodeOf(t, err); got != 3 {
				t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
			}
			folder := oneRunFolder(t)
			if !named {
				out = filepath.Join(folder, "reports")
			} else if _, err := os.Lstat(filepath.Join(folder, "reports")); !os.IsNotExist(err) {
				t.Errorf("reports in the folder of the run too: %v", err)
			}
			if got := fileText(t, filepath.Join(out, "r.xml")); got != "report" {
				t.Errorf("file %q", got)
			}
			log := filepath.Join(folder, "log")
			if got := fileText(t, log); got != "built\n" {
				t.Errorf("log %q", got)
			}
			if !strings.Contains(stderr, "reports: 1 files in "+out+"\n") || !strings.HasSuffix(stderr, "\nlog: "+log+"\n") {
				t.Errorf("stderr:\n%s", stderr)
			}
		})
	}
}

// Catches: a signal while the reports come that stops a run that is over, cuts the fetch at the time a command gets to
// stop, or says that the run may go on.
func TestExecSignalsWhileTheReportsCome(t *testing.T) {
	for name, c := range map[string]struct {
		stopped bool // a signal before, when the command had just ended
		hanging bool // a signal before, whose stop doesn't return
		signals int  // while the reports come
	}{
		"one leaves them coming":         {signals: 1},
		"two leave them":                 {signals: 2},
		"a fetch after a stop isn't cut": {stopped: true},
		"nor while the stop goes on":     {hanging: true},
		"one after a stop leaves them":   {stopped: true, signals: 1},
	} {
		t.Run(name, func(t *testing.T) {
			old := stopLimit
			stopLimit = 200 * time.Millisecond
			t.Cleanup(func() { stopLimit = old })
			sigs := make(chan os.Signal, 4)
			leaves := c.signals == 2 || c.stopped && c.signals == 1
			var pod *execPod
			var cluster *kubetest.Cluster
			cluster = reportsRun(t, "", "", func(p *execPod) {
				pod = p
				var once sync.Once
				if c.stopped {
					p.logFn = func(e kubetest.Exec, from int64) int {
						once.Do(func() {
							cluster.Pod(execNS, e.Pod[:len(e.Pod)-6], func(object map[string]any) {
								object["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{
									map[string]any{"name": "run", "state": map[string]any{"terminated": map[string]any{"exitCode": 3, "reason": "Completed"}}},
									map[string]any{"name": "io", "state": map[string]any{"running": map[string]any{}}},
								}}
							})
							sigs <- os.Interrupt
							time.Sleep(3 * stopLimit) // the log of a command that has ended comes after the limit too
						})
						return 0
					}
				}
				if c.hanging {
					p.logFn = func(e kubetest.Exec, from int64) int {
						once.Do(func() { sigs <- os.Interrupt })
						return 0
					}
				}
				p.reportFn = func(e kubetest.Exec, from int64) int {
					for range c.signals {
						sigs <- os.Interrupt
					}
					if leaves {
						<-e.Gone
						return 1
					}
					time.Sleep(3 * stopLimit)
					return pod.f.AnswerReport(from, e.Out, e.Err)
				}
			})
			release := make(chan struct{})
			defer close(release)
			if c.hanging {
				cluster.Before(func(args string) string {
					if strings.Contains(args, "delete --raw") {
						<-release
					}
					if strings.Contains(args, "get -o json pods -l") {
						releaseExecJobs(t, cluster)
					}
					return ""
				})
			}
			out := filepath.Join(t.TempDir(), "new")
			var stdout, errs lockedBuffer
			o := execOpts(sigs)
			o.Reports, o.Out = []string{"target"}, out
			o.Given["report"], o.Given["out"] = true, true
			done := make(chan error, 1)
			go func() { done <- execCommand(context.Background(), &stdout, &errs, o) }()
			var err error
			select {
			case err = <-done:
			case <-time.After(15 * time.Second): // well under the limit of a kubectl that hangs
				t.Fatalf("exec waits for the stop; stderr:\n%s", errs.String())
			}
			stderr := errs.String()
			code := 3
			if c.hanging {
				code = 130 // the stop never said that the command had ended
			}
			if got := exitCodeOf(t, err); got != code || !strings.Contains(stderr, "the command ended with exit code 3\n") {
				t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
			}
			if again := strings.Contains(stderr, "ploceus exec follow "); again != leaves {
				t.Errorf("names the follow command: %v; stderr:\n%s", again, stderr)
			}
			want := "reports: 1 files in " + out
			if leaves {
				want = "no reports came: the fetching was ended"
			}
			said := strings.Contains(stderr, "has ended; once more leaves its reports")
			if !strings.Contains(stderr, want) || said != (!c.stopped && c.signals > 0) || strings.Contains(stderr, "may go on") || strings.Contains(stderr, "goes on in") {
				t.Errorf("stderr:\n%s", stderr)
			}
			if strings.Contains(stderr, "stops run") != (c.stopped || c.hanging) || !c.hanging && len(podDeletes(cluster)) != 0 {
				t.Errorf("deleted %v; stderr:\n%s", podDeletes(cluster), stderr)
			}
		})
	}
}

// Catches: the flag adding to the setting.
func TestExecReportFlagReplacesTheSetting(t *testing.T) {
	c := reportsRun(t, "exec: {reports: [set]}\n", "")
	_, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--report", "a", "--report", "b", "--", "make")
	if got := exitCodeOf(t, err); got != 3 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	jobs, err := json.Marshal(execJobs(t))
	if err != nil || len(c.Writes()) == 0 {
		t.Fatal("no Job", err)
	}
	spec := string(jobs)
	for _, want := range []string{"--report=a", "--report=b"} {
		if !strings.Contains(spec, want) {
			t.Errorf("no %s in %s", want, spec)
		}
	}
	if strings.Contains(spec, "--report=set") {
		t.Errorf("the setting stays: %s", spec)
	}
}

// Catches: a folder of --out, or a pattern, that is refused only after something was asked of the cluster.
func TestExecRefusesReportsBeforeTheCluster(t *testing.T) {
	there := t.TempDir()
	dangling := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("nowhere", dangling); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, row := range map[string]struct {
		args []string
		says string
	}{
		"there already":     {[]string{"--report", "a", "--out", there}, "--out: " + there + " is there already"},
		"a link to nowhere": {[]string{"--report", "a", "--out", dangling}, "is there already"},
		"no parent":         {[]string{"--report", "a", "--out", filepath.Join(there, "no", "new")}, "--out: stat "},
		"parent is a file":  {[]string{"--report", "a", "--out", filepath.Join(file, "new")}, "--out: "},
		"no pattern":        {[]string{"--out", filepath.Join(there, "new")}, "--out takes the reports of a run: name them with --report or exec.reports"},
		"empty":             {[]string{"--report", "a", "--out", ""}, "--out needs a value"},
		"wrong pattern":     {[]string{"--report", "../x"}, `--report: "../x": a pattern with a .. part`},
	} {
		t.Run(name, func(t *testing.T) {
			c := reportsRun(t, "", "")
			args := append([]string{"exec", "-n", execNS, "--image", "maven:3"}, row.args...)
			_, stderr, err := execDispatch(t, append(args, "--", "make")...)
			if got := exitCodeOf(t, err); got != 125 || !strings.Contains(stderr, row.says) {
				t.Errorf("exit code %d; stderr:\n%s", got, stderr)
			}
			if calls := c.Calls(); len(calls) != 0 {
				t.Errorf("asked the cluster: %v", calls)
			}
		})
	}
}

// Catches: list or stop taking the flags of reports or of the volume.
func TestExecListAndStopTakeNoReportFlags(t *testing.T) {
	execHome(t)
	execCluster(t, nil, "", nil)
	for _, args := range [][]string{{"exec", "list", "--report", "a"}, {"exec", "stop", "0a0a0a0a", "--out", "x"},
		{"exec", "list", "--cache-size", "2Gi"}, {"exec", "--fresh", "list"}} {
		_, _, err := execDispatch(t, append(args, "-n", execNS)...)
		if err == nil || !strings.Contains(err.Error(), "takes no "+args[len(args)-2]) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// Catches: something said about reports when none were asked for, or a log that isn't what stdout got.
func TestExecKeepsTheLogByteForByte(t *testing.T) {
	logText := "\xff\xfe first\r\nsecond \x00 line, no newline"
	reportsRun(t, "", logText)
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "make")
	if got := exitCodeOf(t, err); got != 3 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	folder := oneRunFolder(t)
	log := filepath.Join(folder, "log")
	if got := fileText(t, log); got != stdout || got != logText {
		t.Errorf("log %q, stdout %q", got, stdout)
	}
	for path, want := range map[string]os.FileMode{folder: 0o700, log: 0o600} {
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v (%v)", path, info.Mode(), want, err)
		}
	}
	if strings.Contains(stderr, "reports") || !strings.HasSuffix(stderr, "\nlog: "+log+"\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: a log that lacks or repeats bytes when the line breaks and the log is taken up again.
func TestExecKeepsTheLogWholeOverABrokenLine(t *testing.T) {
	logText := "first line\nsecond line\n"
	calls := 0
	reportsRun(t, "", logText, func(pod *execPod) {
		pod.logFn = func(e kubetest.Exec, from int64) int {
			if calls++; calls == 1 {
				_, _ = io.WriteString(e.Out, logText[:7])
				fmt.Fprintln(e.Err, "error: connection reset")
				return 1
			}
			if err := pod.f.Log(from, e.Out); err != nil {
				fmt.Fprintln(e.Err, err)
				return 1
			}
			return 0
		}
	})
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "make")
	if got := exitCodeOf(t, err); got != 3 || calls < 2 {
		t.Fatalf("exit code %d, %d calls; stderr:\n%s", got, calls, stderr)
	}
	if got := fileText(t, filepath.Join(oneRunFolder(t), "log")); got != logText || stdout != logText {
		t.Errorf("log %q, stdout %q", got, stdout)
	}
}

// Catches: the folder of a run that goes on taken for one that is over.
func TestARunHoldsTheLockOfItsLog(t *testing.T) {
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	r := newRunFolder(execNS, "0a0a0a0a", func(line string) { t.Error(line) })
	defer r.close()
	f, err := os.Open(filepath.Join(r.dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lock := func() error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
	if err := lock(); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("while it runs: %v", err)
	}
	r.close()
	if err := lock(); err != nil {
		t.Errorf("after it: %v", err)
	}
}

// Catches: a log that can't be written ending the run, or changing its exit code.
func TestExecGoesOnWithoutALog(t *testing.T) {
	reportsRun(t, "", "built\n")
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "runs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--", "make")
	if got := exitCodeOf(t, err); got != 3 || stdout != "built\n" {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", got, stdout, stderr)
	}
	if strings.Count(stderr, "the log can't be kept in ") != 1 || strings.Contains(stderr, "\nlog: ") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: a write of the log that fails being said at every write, or taking the output along.
func TestLogThatCantBeWrittenIsSaidOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	readOnly, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	r := &runFolder{dir: "d", log: readOnly, say: func(line string) { said = append(said, line) }}
	defer r.close()
	var out bytes.Buffer
	w := r.alongside(&out)
	for range 2 {
		if n, err := w.Write([]byte("ab")); n != 2 || err != nil {
			t.Errorf("%d, %v", n, err)
		}
	}
	if out.String() != "abab" || len(said) != 1 {
		t.Errorf("out %q, said %q", out.String(), said)
	}
}

// Catches: the wrong folders removed: a new one, one with another name, a link, one with a file of somebody else, or
// one that another run writes in.
func TestOnlyOlderRunsGo(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PLOCEUS_HOME", home)
	parent := filepath.Join(home, "runs", execNS)
	now := time.Now()
	add := func(name string, age time.Duration, files ...string) {
		t.Helper()
		dir := filepath.Join(parent, name)
		for _, f := range append(files, "log") {
			path := filepath.Join(dir, f)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(dir, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 6 {
		add("0000000"+string(rune('1'+i)), time.Duration(10-i)*time.Minute, "reports/sub/r.xml")
	}
	add("notes", time.Hour)
	add("aaaaaaaa", time.Hour, "mine.txt")
	add("bbbbbbbb", time.Hour, "reports/r.xml")
	add("cccccccc", time.Hour, ".reports-123", ".reports-456/half.xml", "reports/r.xml") // of fetches that were killed
	held, err := os.Open(filepath.Join(parent, "bbbbbbbb", "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "log"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(parent, "dddddddd")); err != nil {
		t.Fatal(err)
	}

	r := newRunFolder(execNS, "eeeeeeee", func(line string) { t.Error(line) })
	defer r.close()

	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	want := []string{"00000003", "00000004", "00000005", "00000006", "aaaaaaaa", "bbbbbbbb", "dddddddd", "eeeeeeee", "notes"}
	if !slices.Equal(left, want) {
		t.Errorf("left %v, want %v", left, want)
	}
	for _, kept := range []string{filepath.Join(parent, "bbbbbbbb", "reports", "r.xml"), filepath.Join(parent, "aaaaaaaa", "log"), filepath.Join(elsewhere, "log")} {
		if _, err := os.Stat(kept); err != nil {
			t.Error(err)
		}
	}
}

// packs gives the run these files as its reports, and a command that ends with exit.
func packs(t *testing.T, exit int, files map[string]string) func(*execPod) {
	t.Helper()
	return func(p *execPod) {
		var packed bytes.Buffer
		z := gzip.NewWriter(&packed)
		w := tar.NewWriter(z)
		for name, text := range files {
			if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(text)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(text)); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(w.Close(), z.Close()); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(packed.Bytes())
		p.end.Exit = exit
		p.end.Reports = &offload.Reports{Size: int64(packed.Len()), Sum: hex.EncodeToString(sum[:]), Files: len(files)}
		if err := os.WriteFile(filepath.Join(p.f.Out, "reports.tar.gz"), packed.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	shopTests = `<testsuite name="ShopTest">` +
		`<testcase name="totals"><failure message="expected:&lt;3&gt; but was:&lt;4&gt;"/></testcase>` +
		`<testcase name="pays"><error message="boom"/></testcase>` +
		`<testcase name="ships"><skipped/></testcase><testcase name="opens"/></testsuite>`
	shopSays = "tests: 4 ran, 2 failed, 1 skipped\n  ShopTest totals: expected:<3> but was:<4>\n  ShopTest pays: boom\n"
)

var execReports = []string{"exec", "-n", execNS, "--image", "maven:3", "--report", "target"}

// Catches: the failed tests not named, named after the exit code, or on stdout.
func TestExecNamesTheFailedTests(t *testing.T) {
	reportsRun(t, "", "built\n", packs(t, 3, map[string]string{"r.xml": shopTests}))
	stdout, stderr, err := execDispatch(t, append(execReports, "--", "make")...)
	if got := exitCodeOf(t, err); got != 3 || stdout != "built\n" {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", got, stdout, stderr)
	}
	if !strings.Contains(stderr, shopSays+"the command ended with exit code 3\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: failed tests past the limit left uncounted and unmentioned.
func TestExecCountsTheFailedTestsItDoesntName(t *testing.T) {
	many := "<testsuite>" + strings.Repeat(`<testcase classname="A" name="b"><failure/></testcase>`, 22) + "</testsuite>"
	reportsRun(t, "", "", packs(t, 0, map[string]string{"r.xml": many}))
	_, stderr, err := execDispatch(t, append(execReports, "--", "make")...)
	if got := exitCodeOf(t, err); got != 0 || !strings.Contains(stderr, "tests: 22 ran, 22 failed, 0 skipped\n  A b\n") ||
		!strings.Contains(stderr, "  A b\n  and 2 more\n") {
		t.Errorf("exit code %d; stderr:\n%s", got, stderr)
	}
}

// endsWithZero runs a command that ends with 0 and brings these files, and gives its stderr.
func endsWithZero(t *testing.T, files map[string]string) string {
	t.Helper()
	reportsRun(t, "", "", packs(t, 0, files))
	_, stderr, err := execDispatch(t, append(execReports, "--", "make")...)
	if got := exitCodeOf(t, err); got != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
	}
	return stderr
}

// Catches: a failed test changing the exit code.
func TestAFailedTestLeavesTheExitCode(t *testing.T) {
	if stderr := endsWithZero(t, map[string]string{"r.xml": shopTests}); !strings.Contains(stderr, shopSays) {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: a broken report changing the exit code, or passed over in silence.
func TestABrokenReportLeavesTheExitCode(t *testing.T) {
	stderr := endsWithZero(t, map[string]string{"r.xml": "<testsuite><testcase"})
	if !strings.Contains(stderr, "reports: r.xml: the XML is broken\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: a line about tests for reports that hold none.
func TestExecSaysNothingOfTestsThatArentThere(t *testing.T) {
	if stderr := endsWithZero(t, map[string]string{"a.txt": "text"}); strings.Contains(stderr, "tests:") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

var runLine = regexp.MustCompile(`(?m)^run ([0-9a-z]+) in team$`)

const quietLog = "compiles\r\n\x1b[31mtests\nno newline"

// quiet runs a command of that log with --quiet, ending with exit between these times.
func quiet(t *testing.T, exit int, start, end time.Time) (id, stderr string) {
	t.Helper()
	reportsRun(t, "", quietLog, func(p *execPod) { p.end.Exit, p.end.Reports, p.end.Start, p.end.End = exit, nil, start, end })
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--quiet", "--", "make")
	found := runLine.FindStringSubmatch(stderr)
	if got := exitCodeOf(t, err); got != exit || stdout != "" || found == nil {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", got, stdout, stderr)
	}
	return found[1], stderr
}

// quietEnds is quiet for a run that took 3m12s, and checks how its stderr ends and what its log holds.
func quietEnds(t *testing.T, exit int, says func(id string) string) {
	t.Helper()
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	id, stderr := quiet(t, exit, at, at.Add(192*time.Second))
	log := filepath.Join(oneRunFolder(t), "log")
	if !strings.HasSuffix(stderr, says(id)+"log: "+log+"\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if got := fileText(t, log); got != quietLog {
		t.Errorf("log %q", got)
	}
}

// Catches: --quiet printing the log or losing bytes of it, and a good end that says nothing.
func TestExecQuietSaysThatItWentWell(t *testing.T) {
	quietEnds(t, 0, func(id string) string { return "run " + id + " ended with exit code 0 after 3m12s\n" })
}

// Catches: a quiet run that failed without its time.
func TestExecQuietSaysHowLongAFailedRunTook(t *testing.T) {
	quietEnds(t, 3, func(string) string { return "the command ended with exit code 3\nit took 3m12s\n" })
}

// Catches: a time that the pod made up being told.
func TestExecQuietLeavesOutAnEndBeforeItsStart(t *testing.T) {
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	id, stderr := quiet(t, 0, at, at.Add(-time.Second))
	if !strings.Contains(stderr, "run "+id+" ended with exit code 0\nlog: ") || strings.Contains(stderr, "it took") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// Catches: a time longer than any run, or one of which half is missing, being told.
func TestQuietEndTellsNoTimeThatCantBe(t *testing.T) {
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, end := range map[string]offload.End{
		"an end before it began": {Start: at, End: at.Add(-time.Second)},
		"longer than any run":    {Start: at, End: at.Add(7 * time.Hour)},
		"no start":               {End: at},
		"no end":                 {Start: at},
	} {
		var errs strings.Builder
		sayQuietEnd(&errs, "abcd1234", &end, 3)
		sayQuietEnd(&errs, "abcd1234", &end, 0)
		if got := errs.String(); got != "run abcd1234 ended with exit code 0\n" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Catches: no time told of a run that was stopped at the longest limit, which ends a little after it.
func TestARunStoppedAtTheLongestLimitTellsItsTime(t *testing.T) {
	at := time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)
	var errs strings.Builder
	sayQuietEnd(&errs, "abcd1234", &offload.End{Start: at, End: at.Add(6*time.Hour + 30*time.Second)}, 124)
	if errs.String() != "it took 6h0m30s\n" {
		t.Errorf("%q", errs.String())
	}
}

// Catches: a quiet run without a log here that doesn't say where it is.
func TestExecQuietSaysThatTheLogIsntKept(t *testing.T) {
	reportsRun(t, "", "built\n")
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "runs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := execDispatch(t, "exec", "-n", execNS, "--image", "maven:3", "--quiet", "--", "make")
	if got := exitCodeOf(t, err); got != 3 || stdout != "" {
		t.Fatalf("exit code %d, stdout %q; stderr:\n%s", got, stdout, stderr)
	}
	id := runLine.FindStringSubmatch(stderr)
	if id == nil || !strings.HasSuffix(stderr, "the log isn't kept here: ploceus logs "+id[1]+" -n team prints its end\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
}
