package mcp

import (
	"errors"

	"github.com/vbrhino/ploceus/internal/explain"
)

const (
	maxExplained = 12_000 // bytes of JSON, about 4000 tokens
	logsRead     = 3      // containers that crashed
)

type inExplain struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload,omitempty" doc:"only this one, and what it depends on"`
}

type explainAnswer struct {
	Problems []problem `json:"problems" doc:"the first is the most likely cause of the others"`
	More     int       `json:"more" doc:"problems left out; ask for one workload"`
}

type problem struct {
	Cause  string  `json:"cause" enum:"missing_infra,no_room,no_node,refused,image,config,job_failed,crash,disk,not_ready,deploy_failed,queued,asleep"`
	Of     string  `json:"of" doc:"the workload, or the repository for missing_infra and deploy_failed"`
	Do     string  `json:"do"`
	Detail outside `json:"detail,omitempty"`
	Log    outside `json:"log,omitempty" doc:"the telling lines of the container that crashed"`
}

// words names, for the advice, the tools that an agent has here.
var words = explain.Words{Logs: "the tool logs", Status: "status"}

func explained(in inExplain) (explainAnswer, error) {
	k, err := open(in.Namespace)
	if err != nil {
		return explainAnswer{}, err
	}
	all, err := explain.Find(k, in.Workload, words, logsRead)
	var none explain.Unknown
	if errors.As(err, &none) {
		return explainAnswer{}, refusal(none.Error() + "; status lists them")
	}
	if err != nil {
		return explainAnswer{}, err
	}
	problems := make([]problem, 0, len(all))
	for _, p := range all {
		// short is for the texts that can grow: the list of workloads behind one problem that sleeps, and what the
		// cluster says about one that doesn't run.
		problems = append(problems, problem{Cause: p.Cause, Of: string(short(p.Of)), Do: p.Do, Detail: short(p.Detail), Log: outside(p.Log)})
	}
	return fit(explainAnswer{Problems: problems}, maxExplained), nil
}

// fit cuts from the end: the logs first, then whole problems. The first problem keeps its log the longest.
func fit(a explainAnswer, most int) explainAnswer {
	for i := len(a.Problems) - 1; len(encode(a)) > most; {
		switch {
		case i >= 0 && (i > 0 || len(a.Problems) == 1):
			a.Problems[i].Log = ""
			i--
		case len(a.Problems) > 1:
			a.Problems = a.Problems[:len(a.Problems)-1]
			a.More++
		default:
			return a
		}
	}
	return a
}
