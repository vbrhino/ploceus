package kube

import (
	"testing"
	"time"
)

// Catches: a killed deploy that runs for ever, and a wrong or unknown clock that makes it run.
func TestAttemptIsRunningOnlyWhileItIsRenewed(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		a    Attempt
		now  time.Time
		want string
	}{
		"renewed":          {Attempt{Seen: "2030-01-01T11:58:01.000Z"}, now, "running"},
		"silent":           {Attempt{Seen: "2030-01-01T11:58:00.000Z"}, now, "unfinished"},
		"in the future":    {Attempt{Seen: "2030-01-01T13:00:00.000Z"}, now, "unfinished"},
		"unreadable":       {Attempt{Seen: "<b>"}, now, "unfinished"},
		"time unknown":     {Attempt{Seen: "2030-01-01T11:59:59.000Z"}, time.Time{}, "unfinished"},
		"done":             {Attempt{Seen: "2030-01-01T11:59:59.000Z", Ended: "2030-01-01T11:59:59.000Z"}, now, "done"},
		"failed a year on": {Attempt{Ended: "2029-01-01T11:59:59.000Z", Reason: "x"}, now, "failed"},
	} {
		if got := c.a.State(c.now); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}
