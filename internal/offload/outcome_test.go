package offload

import (
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/runs"
)

// Catches: a command that ended well shown as a failure, the state of the pod believed after the runner had already
// said how the command ended, a stop passed off as the command's own end, the time limit and the memory of the run
// left out or written as Go writes them, a code outside a byte or a Why nobody knows ending as a success, and a
// message from the pod over two lines or past its limit.
func TestARunEndsAsACodeAndASentence(t *testing.T) {
	const gone = "the run is gone, and nothing says how it ended"
	for name, c := range map[string]struct {
		end   *End
		state string
		s     Settings
		code  int
		line  string
	}{
		"the command ended well":                 {end: &End{Why: Ended, Exit: 0}, code: 0},
		"well, while the pod says out of memory": {end: &End{Why: Ended, Exit: 0}, state: runs.OutOfMemory, code: 0},
		"with 3, while the pod says out of memory": {
			end: &End{Why: Ended, Exit: 3}, state: runs.OutOfMemory, code: 3, line: "the command ended with exit code 3"},
		"the command ended with 3": {end: &End{Why: Ended, Exit: 3}, code: 3, line: "the command ended with exit code 3"},
		"the command was killed for memory while the runner lived": {
			end: &End{Why: Ended, Exit: 137}, code: 137,
			line: "the command ended with exit code 137; that is often a lack of memory, 4Gi here: --memory gives it more"},
		"and its memory is known": {
			end: &End{Why: Ended, Exit: 137}, s: Settings{Memory: "2Gi"}, code: 137,
			line: "the command ended with exit code 137; that is often a lack of memory, 2Gi here: --memory gives it more"},
		"over the time limit": {
			end: &End{Why: TimedOut, Exit: 143}, code: 124,
			line: "the command was stopped after 1h, its time limit: --timeout gives it more"},
		"over a time limit of its own": {
			end: &End{Why: TimedOut, Exit: 143}, s: Settings{Timeout: 90 * time.Minute}, code: 124,
			line: "the command was stopped after 1h30m, its time limit: --timeout gives it more"},
		"and one of seconds": {
			end: &End{Why: TimedOut, Exit: 143}, s: Settings{Timeout: 45 * time.Second}, code: 124,
			line: "the command was stopped after 45s, its time limit: --timeout gives it more"},
		"the runner was asked to stop": {end: &End{Why: Stopped, Exit: 143}, code: 143, line: "the run was stopped"},
		"and by Ctrl-C":                {end: &End{Why: Stopped, Exit: 130}, code: 130, line: "the run was stopped"},
		"a stop while the command ended well": {
			end: &End{Why: Stopped, Exit: 0}, code: 143, line: "the run was stopped"},
		"a stop after the command chose its own code": {
			end: &End{Why: Stopped, Exit: 3}, code: 143, line: "the run was stopped"},
		"the runner failed itself": {
			end: &End{Why: Failed, Exit: 125, Message: "the folder couldn't be built: no space left"}, code: 125,
			line: "the run failed: the folder couldn't be built: no space left"},
		"a failure of Ploceus with 0 is no success": {
			end: &End{Why: Failed, Exit: 0, Message: "the log couldn't be made"}, code: 125,
			line: "the run failed: the log couldn't be made"},
		"the message of the pod is one line": {
			end: &End{Why: Failed, Exit: 125, Message: "the command \x1b[31mblew up\nand left  two lines"}, code: 125,
			line: "the run failed: the command [31mblew up and left two lines"},
		"and at most 300 bytes": {
			end: &End{Why: Failed, Exit: 125, Message: strings.Repeat("x", 400)}, code: 125,
			line: "the run failed: " + strings.Repeat("x", 297) + "…"},
		"no end, out of memory":                  {state: runs.OutOfMemory, code: 137, line: "out of memory at 4Gi: --memory gives it more"},
		"no end, and its memory is known":        {state: runs.OutOfMemory, s: Settings{Memory: "512Mi"}, code: 137, line: "out of memory at 512Mi: --memory gives it more"},
		"no end, the pod is gone":                {state: runs.Lost, code: 125, line: gone},
		"no end, the pod says the command ended": {state: runs.Ended, code: 125, line: gone},
		"no end, still running":                  {state: runs.Running, code: 125, line: gone},
		"no end, nothing says how it stands":     {code: 125, line: gone},
		"an exit code that isn't one":            {end: &End{Why: Ended, Exit: 256}, code: 125, line: gone},
		"and a negative one":                     {end: &End{Why: Ended, Exit: -1}, code: 125, line: gone},
		"a Why nobody knows":                     {end: &End{Why: "exploded", Exit: 0}, code: 125, line: gone},
		"and no Why at all":                      {end: &End{Exit: 3}, code: 125, line: gone},
		"a stop with a code that isn't one":      {end: &End{Why: Stopped, Exit: 300}, code: 125, line: gone},
	} {
		code, line := Outcome(c.end, c.state, c.s)
		if code != c.code || line != c.line {
			t.Errorf("%s: got %d %q, want %d %q", name, code, line, c.code, c.line)
		}
	}
}
