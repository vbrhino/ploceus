package offload

// What the runner says of the tests of a run, as the termination message of its container. Kubernetes keeps that in
// the status of the pod, so the server needs nothing else to show it.

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/runs"
)

// messageSize is the most that Kubernetes keeps of a termination message; it cuts off what is over.
const messageSize = 4096

// summaryFileSize is the largest report that counts for the summary. The decoder holds a text or an element as a
// whole, in the memory of the run, which can be as little as 128Mi: a larger file could get the run killed for it,
// after its command ended.
const summaryFileSize = 1 << 20

// summaryTime is how long reading and writing the summary may take. A variable, so that a test can lower it.
var summaryTime = 10 * time.Second

// beforeSummary lets a test hold the reading of the tests.
var beforeSummary = func() {}

// tellTests writes the summary of the tests in the files that were packed. It is a courtesy: nothing of the run
// depends on it, and a stop or summaryTime ends it. With partial, files were left out of the archive.
func tellTests(f Folders, packed []string, partial bool, stops <-chan os.Signal) {
	select {
	case <-stops:
		return
	default:
	}
	abort, done := make(chan struct{}), make(chan error, 1)
	defer close(abort)
	go func() {
		beforeSummary()
		data := summary(packedTests(f.Work, packed, abort), partial)
		select {
		case <-abort:
			return
		default:
		}
		if data == nil {
			done <- nil
			return
		}
		done <- os.WriteFile(f.Termination, data, 0o644)
	}()
	select {
	case err := <-done:
		if err != nil {
			fmt.Fprintln(os.Stderr, "ploceus: the summary of the tests couldn't be written:", err)
		}
	case <-stops:
	case <-time.After(summaryTime):
	}
}

// packedTests is Tests of the packed files alone, of each at most summaryFileSize. What isn't read gives a remark.
func packedTests(work string, packed []string, abort <-chan struct{}) Results {
	var r Results
	root, err := os.OpenRoot(work)
	if err != nil {
		return r
	}
	defer func() { _ = root.Close() }()
	reports := slices.DeleteFunc(slices.Clone(packed), func(p string) bool { return !strings.HasSuffix(p, ".xml") })
	slices.Sort(reports)
	for _, p := range reports[:min(len(reports), maxReports)] {
		select {
		case <-abort:
			return r
		default:
		}
		r.read(root, p, summaryFileSize)
	}
	if len(reports) > maxReports {
		r.remark(reports[maxReports], "this one and what follows isn't read")
	}
	return r
}

// summary is the message about these results, within messageSize: the last failures are left out until it fits,
// while "failed" still counts them. Nil when no test was read.
func summary(r Results, partial bool) []byte {
	if r.Total == 0 {
		return nil
	}
	tests := runs.Tests{Ran: r.Total, Failed: len(r.Failed) + r.More, Skipped: r.Skipped, Partial: partial || len(r.Remarks) > 0, Failures: []runs.FailedTest{}}
	for _, f := range r.Failed {
		tests.Failures = append(tests.Failures, runs.FailedTest{Suite: f.Suite, Name: f.Name, Why: f.Why})
	}
	for {
		data, err := json.Marshal(runs.Message{Tests: &tests})
		if err != nil {
			return nil
		}
		if len(data) <= messageSize {
			return data
		}
		tests.Failures = tests.Failures[:len(tests.Failures)-1]
	}
}
