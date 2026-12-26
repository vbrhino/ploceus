package people

// Limits of a team: the entry "limits" of its object, which only a global admin writes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/lifetime"
)

const limitsEntry = "limits"

const maxEnvironments = 1000

// Limits are the most that a team can have. What is left out has no limit.
type Limits struct {
	Environments *int `json:"environments,omitempty" doc:"the most environments that the team can have"`
	// Without SleepAfter nothing is limited in time, as DeleteAfter is only set together with it.
	SleepAfter  string `json:"sleepAfter,omitempty" doc:"the longest that an environment of the team is without use before it sleeps"`
	DeleteAfter string `json:"deleteAfter,omitempty" doc:"the longest that one sleeps before it is deleted"`
	// Then the team gets nothing new, and keeps what it has.
	Unreadable bool `json:"unreadable,omitempty" doc:"a limit was set and can't be read: nothing new, until a global admin sets it anew"`
}

func (l Limits) same(other Limits) bool {
	a, b := l.Environments, other.Environments
	return l.Unreadable == other.Unreadable && l.SleepAfter == other.SleepAfter && l.DeleteAfter == other.DeleteAfter &&
		(a == nil) == (b == nil) && (a == nil || *a == *b)
}

// Times are the longest times that the limits allow; zero where there is no limit.
func (l Limits) Times() (sleep, asleep time.Duration) {
	// Both are empty or were read by parseLimits: an error is one that isn't there.
	sleep, _ = lifetime.ParsePeriod(l.SleepAfter)
	asleep, _ = lifetime.ParsePeriod(l.DeleteAfter)
	return sleep, asleep
}

// Most says what the limits on time allow.
func (l Limits) Most() string {
	var most []string
	if sleep, asleep := l.Times(); sleep > 0 {
		most = append(most, "sleep after "+lifetime.Period(sleep))
		if asleep > 0 {
			most = append(most, "delete after "+lifetime.Period(asleep))
		}
	}
	return strings.Join(most, " and ")
}

// Above says why an environment with these times, or one that is kept, has more than the limits allow; empty when it
// doesn't. A time of zero is one that isn't known.
func (l Limits) Above(sleep, asleep time.Duration, kept bool) string {
	maxSleep, maxAsleep := l.Times()
	if kept && maxSleep > 0 {
		return "it is kept for ever, and its team allows " + l.Most() + " at most"
	}
	var above []string
	if !kept && maxSleep > 0 && sleep > maxSleep {
		above = append(above, fmt.Sprintf("it sleeps after %s, and its team allows %s at most", lifetime.Period(sleep), lifetime.Period(maxSleep)))
	}
	if !kept && maxAsleep > 0 && asleep > maxAsleep {
		above = append(above, fmt.Sprintf("it is deleted after %s asleep, and its team allows %s at most", lifetime.Period(asleep), lifetime.Period(maxAsleep)))
	}
	return strings.Join(above, "; ")
}

// parseLimits reads the entry, and checks what is written. What it doesn't know is refused, as is null: a limit was
// meant, so doubt never reads as no limit.
func parseLimits(raw string) (Limits, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil || fields == nil {
		return Limits{}, errors.New("the limits are no JSON object")
	}
	var l Limits
	for name, value := range fields {
		switch name {
		case "by", "at":
		case "environments":
			if err := json.Unmarshal(value, &l.Environments); err != nil || l.Environments == nil || *l.Environments < 0 || *l.Environments > maxEnvironments {
				return Limits{}, fmt.Errorf("a team can have 0 to %d environments", maxEnvironments)
			}
		case "sleepAfter", "deleteAfter":
			// null leaves a string as it is.
			var text string
			if err := json.Unmarshal(value, &text); err != nil || text == "" {
				return Limits{}, fmt.Errorf("the limit %q is no period", name)
			}
			if name == "sleepAfter" {
				l.SleepAfter = text
			} else {
				l.DeleteAfter = text
			}
		default:
			return Limits{}, fmt.Errorf("the limit %q isn't known", name)
		}
	}
	return l, lifetime.CheckMost(l.SleepAfter, l.DeleteAfter)
}

// Check says why these can't be set, by the function that reads them.
func (l Limits) Check() error {
	raw, err := json.Marshal(l)
	if err == nil {
		_, err = parseLimits(string(raw))
	}
	return err
}

// limitTeam replaces the limits of a team, when they are still those that who asks saw. Without any the entry goes.
func limitTeam(c TeamChange, t Team, now time.Time) ([]Write, error) {
	if !t.Limits.same(c.Shown) {
		return nil, Changed("the limits of team " + c.Team + " changed meanwhile; look at the list again")
	}
	w := teamWrite(c.Team, t)
	to := c.Limits
	if to.Environments == nil && to.SleepAfter == "" && to.DeleteAfter == "" {
		if _, is := t.entries[limitsEntry]; !is {
			return nil, nil
		}
		w.Null = []string{limitsEntry}
		return []Write{w}, nil
	}
	fields := map[string]any{"by": c.By, "at": now.UTC().Format(time.RFC3339)}
	if to.Environments != nil {
		fields["environments"] = *to.Environments
	}
	for name, text := range map[string]string{"sleepAfter": to.SleepAfter, "deleteAfter": to.DeleteAfter} {
		if text != "" {
			fields[name] = text
		}
	}
	entry, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	if _, err := parseLimits(string(entry)); err != nil {
		return nil, Denial(err.Error())
	}
	w.Fields = map[string]string{limitsEntry: string(entry)}
	return []Write{w}, nil
}
