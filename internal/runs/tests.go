package runs

import (
	"encoding/json"

	"github.com/vbrhino/ploceus/internal/kube"
)

// The limits of what comes out of the message of a run.
const (
	testText  = 200 // bytes of one text
	testShown = 20  // failed tests
)

// Message is the termination message that the runner of a run leaves.
type Message struct {
	Tests *Tests `json:"tests"`
}

// Tests is what the reports of a run say of its tests.
type Tests struct {
	Ran      int          `json:"ran" doc:"the tests that were read in the reports"`
	Failed   int          `json:"failed" doc:"how many of them failed, also those that failures leaves out"`
	Skipped  int          `json:"skipped" doc:"how many of them were skipped"`
	Partial  bool         `json:"partial,omitempty" doc:"true when not every report was packed or could be read, so more tests can have failed"`
	Failures []FailedTest `json:"failures" doc:"failed tests, at most 20"`
}

// FailedTest is a test that failed.
type FailedTest struct {
	Suite string `json:"suite" doc:"the suite or class of the test"`
	Name  string `json:"name" doc:"the name of the test"`
	Why   string `json:"why" doc:"the first line of what it says"`
}

// testsOf reads the message of the container of a run. The command runs in that container and can write anything
// there: what isn't of the form of the runner is nothing.
func testsOf(message string) *Tests {
	var m Message
	if json.Unmarshal([]byte(message), &m) != nil || m.Tests == nil {
		return nil
	}
	t := *m.Tests
	if t.Ran <= 0 || t.Skipped < 0 || t.Failed < len(t.Failures) {
		return nil
	}
	list := make([]FailedTest, min(len(t.Failures), testShown))
	for i := range list {
		f := t.Failures[i]
		list[i] = FailedTest{kube.OneLine(f.Suite, testText), kube.OneLine(f.Name, testText), kube.OneLine(f.Why, testText)}
	}
	t.Failures = list
	return &t
}
