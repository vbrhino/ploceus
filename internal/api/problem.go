package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Problem is an error that knows its status. reply gives the others theirs, 502 unless it knows better.
type Problem struct {
	Status int
	Text   string
}

func (p Problem) Error() string { return p.Text }

// tooMany is who got no turn for the lock of the people. The command line tries these again by itself.
var tooMany = Problem{http.StatusTooManyRequests, people.ErrBusy.Error()}

// unanswered is a change that ended by the limit on a call: no answer of the cluster.
var unanswered = Problem{http.StatusGatewayTimeout, "the cluster didn't answer in time; the change may have arrived, so look before you ask again"}

// isUnanswered says whether err is already the answer to such a change, which may say more.
func isUnanswered(err error) bool {
	var p Problem
	return errors.As(err, &p) && p.Status == unanswered.Status
}

// inTime says whether no call of err ended by its limit.
func inTime(err error) bool { return !kube.TimedOut(err) && !isUnanswered(err) }

// notAnswered tells the output what the cluster was asked, which who asked for the change doesn't hear.
func notAnswered(err error) error {
	fmt.Fprintln(os.Stderr, "a change wasn't answered in time:", err)
	return unanswered
}

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		status := http.StatusBadGateway
		var p Problem
		var gone kube.Deleting
		var noPod kube.NoPod
		switch {
		case errors.As(err, &p):
			status = p.Status
		case errors.As(err, &gone):
			status = http.StatusConflict
		case errors.As(err, &noPod): // an answer of the cluster, not a failure to reach it: the page stops asking
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
