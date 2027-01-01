package offload

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/runs"
)

const (
	oneFails = `<testsuite name="s"><testcase name="passes"/><testcase name="breaks"><failure message="boom"/></testcase></testsuite>`
	oneSkips = `<testsuite name="s"><testcase name="left"><skipped/></testcase></testsuite>`
)

// told is the message of the run, as it is written.
func told(t *testing.T, f Folders) string {
	t.Helper()
	data, err := os.ReadFile(f.Termination)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// Catches: a run that says nothing of its failed test, that counts a file that the
// patterns don't take, or that writes a message without a test.
func TestARunSaysWhatTheTestsOfItsReportsAre(t *testing.T) {
	const said = `{"tests":{"ran":3,"failed":1,"skipped":1,"failures":[{"suite":"s","name":"breaks","why":"boom"}]}}`
	for name, c := range map[string]struct {
		patterns []string
		want     string
	}{
		"the reports":                     {[]string{"reports"}, said},
		"no patterns":                     {nil, ""},
		"a pattern that takes no test":    {[]string{"none/*.xml"}, ""},
		"a file without a testcase in it": {[]string{"empty.xml"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := ready(t)
			run(t, f, how{reports: c.patterns}, "reports", "1", "reports/a.xml", oneFails, "reports/b.xml", oneSkips,
				"other/c.xml", oneFails, "empty.xml", `<testsuite/>`).end(1, Ended)
			if got := told(t, f); got != c.want {
				t.Errorf("message = %q, want %q", got, c.want)
			}
			if _, err := os.Lstat(f.Termination); c.want == "" && !os.IsNotExist(err) {
				t.Errorf("a file was written: %v", err)
			}
		})
	}
}

// Catches: a message longer than Kubernetes keeps, which it would cut into no JSON.
func TestTheSummaryFitsInATerminationMessage(t *testing.T) {
	for name, long := range map[string]string{
		"plain":                    strings.Repeat("a", 200),
		"written longer than read": strings.Repeat("<&>", 66),
	} {
		t.Run(name, func(t *testing.T) {
			f := ready(t)
			var xml bytes.Buffer
			xml.WriteString("<testsuite>")
			for i := range 25 {
				var text bytes.Buffer
				for _, r := range long {
					fmt.Fprintf(&text, "&#%d;", r)
				}
				fmt.Fprintf(&xml, `<testcase classname="%s" name="%d %s"><failure message="%s"/></testcase>`, text.String(), i, text.String(), text.String())
			}
			xml.WriteString("</testsuite>")
			run(t, f, how{reports: []string{"r.xml"}}, "reports", "0", "r.xml", xml.String()).end(0, Ended)
			data := told(t, f)
			var m struct {
				Tests struct {
					Ran, Failed int
					Failures    []struct{ Name string }
				}
			}
			if err := json.Unmarshal([]byte(data), &m); err != nil {
				t.Fatalf("%v in %q", err, data)
			}
			kept := len(m.Tests.Failures)
			if len(data) > 4096 || m.Tests.Ran != 25 || m.Tests.Failed != 25 || kept == 0 || kept >= 20 || !strings.HasPrefix(m.Tests.Failures[0].Name, "0 ") {
				t.Errorf("%d bytes: %s", len(data), data)
			}
		})
	}
}

// Catches: a report so large that decoding it can take the memory of the run.
func TestTheSummaryPassesOverAReportThatCouldTakeTheMemoryOfTheRun(t *testing.T) {
	dir := t.TempDir()
	// A report of that many bytes, with one test that failed.
	report := func(size int) []byte {
		const head, tail = `<testsuite><testcase name="n"><failure message="`, `"/></testcase></testsuite>`
		return []byte(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)
	}
	write(t, dir, "fits.xml", report(1<<20), 0o644)
	write(t, dir, "over.xml", report(1<<20+1), 0o644)
	if got := packedTests(dir, []string{"fits.xml", "over.xml"}, nil); got.Total != 1 || len(got.Failed) != 1 {
		t.Errorf("%d tests, %d failed", got.Total, len(got.Failed))
	}
	// Catches: counts of a part of the reports that look like those of all.
	for _, c := range []struct {
		packed        []string
		left, partial bool
	}{{[]string{"fits.xml"}, false, false}, {[]string{"fits.xml", "over.xml"}, false, true}, {[]string{"fits.xml"}, true, true}} {
		var m runs.Message
		if err := json.Unmarshal(summary(packedTests(dir, c.packed, nil), c.left), &m); err != nil || m.Tests.Partial != c.partial {
			t.Errorf("%v, left out %v: %+v, %v", c.packed, c.left, m.Tests, err)
		}
	}
}

// Catches: a message that can't be written changing how the run ends.
func TestASummaryThatCannotBeWrittenLeavesTheRunAsItWas(t *testing.T) {
	f := ready(t)
	if err := os.Mkdir(f.Termination, 0o755); err != nil {
		t.Fatal(err)
	}
	r := run(t, f, how{reports: []string{"r.xml"}}, "reports", "3", "r.xml", oneFails)
	end := r.end(3, Ended)
	if end.Message != "" || end.Reports == nil {
		t.Errorf("end = %+v", end)
	}
	if got := r.stderr.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "the summary of the tests couldn't be written") {
		t.Errorf("the log of the runner: %q", got)
	}
}

// heldRun is a run whose reading of the tests waits for the file that is returned. A test that needs it to be
// held by then waits for hold+".held".
func heldRun(t *testing.T, limit time.Duration) (Folders, *runner, string) {
	t.Helper()
	f := ready(t)
	hold := filepath.Join(t.TempDir(), "go")
	r := run(t, f, how{reports: []string{"r.xml"}, summaryHold: hold, times: map[string]time.Duration{"summaryTime": limit}},
		"reports", "0", "r.xml", oneFails)
	return f, r, hold
}

// Catches: end.json written only after the tests are read, so that whoever follows waits for them.
func TestTheEndIsThereBeforeTheTestsAreRead(t *testing.T) {
	f, r, hold := heldRun(t, 5*time.Minute)
	eventually(t, "the reading of the tests", func() bool { return exists(hold + ".held") })
	if !exists(filepath.Join(f.Out, endName)) || told(t, f) != "" {
		t.Fatalf("end.json: %v, message %q", exists(filepath.Join(f.Out, endName)), told(t, f))
	}
	if err := touch(hold); err != nil {
		t.Fatal(err)
	}
	r.end(0, Ended)
	if !strings.Contains(told(t, f), `"failed":1`) {
		t.Errorf("message = %q", told(t, f))
	}
}

// Catches: a reading of the tests that a stop or its time limit doesn't end.
func TestAStopOrTheTimeLimitEndsTheReadingOfTheTests(t *testing.T) {
	for name, c := range map[string]struct {
		limit time.Duration
		stop  bool
	}{
		"a stop":         {5 * time.Minute, true},
		"the time limit": {200 * time.Millisecond, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, r, hold := heldRun(t, c.limit)
			if c.stop { // the time limit needs no moment: the file never comes, so only it can end the run
				eventually(t, "the reading of the tests", func() bool { return exists(hold + ".held") })
				if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			if end := r.end(0, Ended); end.Reports == nil {
				t.Error("no reports")
			}
			if got := told(t, f); got != "" {
				t.Errorf("message = %q", got)
			}
		})
	}
}
