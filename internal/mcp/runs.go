package mcp

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

type runEntry struct {
	ID         string  `json:"id" doc:"give it to logs, exec_follow or exec_stop"`
	State      string  `json:"state" enum:"queued,starting,running,ended,out of memory,lost"`
	Exit       *int    `json:"exit,omitempty" doc:"the exit code of the command; left out as long as it has none"`
	Repository outside `json:"repository" doc:"empty when its Job doesn't say"`
	Command    outside `json:"command" doc:"empty when its Job doesn't say"`
	By         outside `json:"by" doc:"who started it, not checked; empty when its Job doesn't say"`
	Agent      bool    `json:"agent,omitempty" doc:"started through a coding agent, not checked"`
	Started    string  `json:"started" doc:"when the command began; empty when that isn't known"`
	Ended      string  `json:"ended" doc:"when the command ended; empty while it goes on, or when that isn't known"`
	Why        outside `json:"why" doc:"why it waits; empty when it doesn't"`
}

type inRun struct {
	Namespace string `json:"namespace" doc:"name of the environment"`
	Run       string `json:"run" doc:"the id of a run from status, or that of exec"`
}

type stopAnswer struct {
	Said string `json:"said"`
}

var runID = regexp.MustCompile(fmt.Sprintf("^[0-9a-f]{%d}$", kube.RunIDLength))

func runEntries(list []runs.Run) []runEntry {
	entries := []runEntry{}
	for _, r := range list {
		entries = append(entries, runEntry{r.ID, r.State, r.Exit, short(r.Repo), short(r.Command), short(r.By), r.Agent, r.Started, r.Ended, short(r.Why)})
	}
	return entries
}

func stopRun(in inRun) (stopAnswer, error) {
	none := refusal(fmt.Sprintf("no run %q here; status lists them", in.Run))
	if !runID.MatchString(in.Run) {
		return stopAnswer{}, none
	}
	k, err := open(in.Namespace)
	if err != nil {
		return stopAnswer{}, err
	}
	said, err := runs.Stop(k, in.Run)
	if errors.Is(err, runs.ErrNone) {
		err = none
	}
	return stopAnswer{said}, err
}
