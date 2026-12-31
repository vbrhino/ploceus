package offload

// How a run ended, for whoever started it: an exit code for the command line and a sentence for the person. What the
// runner wrote in end.json decides; what internal/runs says of the pod counts only when nothing came. Neither the
// cluster nor the clock is asked.

import (
	"cmp"
	"fmt"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/runs"
)

// The codes of a run that the command line ends with itself, as a shell gives them for what it had to stop: 124 over
// its time, 137 killed for memory. A stop has 130 or 143, as End doesn't hold the signal when the command chose a code
// of its own. failedExit is what the runner already has for a failure of Ploceus.
const (
	timeLimitCode = 124
	memoryCode    = 137
	interruptCode = 130
	stopCode      = 143
)

// messageLimit is the longest message of the runner that is passed on, in bytes.
const messageLimit = 300

// goneLine is what is left to say when neither the runner nor the pod says how the run ended.
const goneLine = "the run is gone, and nothing says how it ended"

// How a run stands for a script. Ending never gives the last two: only whoever starts or follows a run knows them.
const (
	RunSucceeded   = "succeeded"
	RunFailed      = "failed"
	RunTimedOut    = "timed_out"
	RunOutOfMemory = "out_of_memory"
	RunStopped     = "stopped"
	RunUnknown     = "unknown"
	RunNotStarted  = "not_started"
	RunGoesOn      = "goes_on"
)

// Outcome is how a run ended, as an exit code and a line to show. end is what the runner wrote, nil when nothing came;
// state is how the pod stands, which counts only without end. s holds the memory and the time limit of the run, and
// gives the standard ones when it says nothing.
func Outcome(end *End, state string, s Settings) (code int, line string) {
	code, line, _ = Ending(end, state, s)
	return code, line
}

// Ending is Outcome with the state of the run.
func Ending(end *End, state string, s Settings) (code int, line, how string) {
	if end == nil {
		if state == runs.OutOfMemory {
			return memoryCode, fmt.Sprintf("out of memory at %s: --memory gives it more", runMemory(s)), RunOutOfMemory
		}
		return failedExit, goneLine, RunUnknown
	}
	// end.json was written in the pod, which can have put anything in it.
	if end.Exit < 0 || end.Exit > 255 {
		return failedExit, goneLine, RunUnknown
	}
	switch end.Why {
	case TimedOut:
		return timeLimitCode, fmt.Sprintf("the command was stopped after %s, its time limit: --timeout gives it more", lifetime.Period(runLimit(s))), RunTimedOut
	case Stopped:
		if end.Exit == interruptCode {
			return interruptCode, "the run was stopped", RunStopped
		}
		return stopCode, "the run was stopped", RunStopped
	case Failed:
		return failedExit, "the run failed: " + kube.OneLine(end.Message, messageLimit), RunFailed
	case Ended: // the command of the run is what ended
		switch end.Exit {
		case 0:
			return 0, "", RunSucceeded
		case memoryCode:
			return memoryCode, fmt.Sprintf("the command ended with exit code %d; that is often a lack of memory, %s here: --memory gives it more", memoryCode, runMemory(s)), RunFailed
		}
		return end.Exit, fmt.Sprintf("the command ended with exit code %d", end.Exit), RunFailed
	default: // a Why nobody knows: as little to say as without end.json
		return failedExit, goneLine, RunUnknown
	}
}

// runMemory and runLimit are what the run was started with, the standard ones when it says nothing.
func runMemory(s Settings) string { return cmp.Or(s.Memory, defaultMemory) }

func runLimit(s Settings) time.Duration { return cmp.Or(s.Timeout, defaultTimeout) }
