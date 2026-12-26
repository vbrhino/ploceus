package people

// Limits of a team: the entry "limits" of its object, which only a global admin writes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/lifetime"
)

const limitsEntry = "limits"

const maxEnvironments = 1000

// A container that names no limit of its own gets 4Gi (the LimitRange of an environment), and a quota below that would
// refuse the first one.
const minMemory, maxMemory = 4, 1000

// Limits are the most that a team can have. What is left out has no limit.
type Limits struct {
	Environments *int `json:"environments,omitempty" doc:"the most environments that the team can have"`
	MemoryGi     *int `json:"memoryGi,omitempty" doc:"the most memory, in Gi, that the limits of all containers of one environment of the team come to"`
	// Without SleepAfter nothing is limited in time, as DeleteAfter is only set together with it.
	SleepAfter  string `json:"sleepAfter,omitempty" doc:"the longest that an environment of the team is without use before it sleeps"`
	DeleteAfter string `json:"deleteAfter,omitempty" doc:"the longest that one sleeps before it is deleted"`
	// Then the team gets nothing new, and keeps what it has.
	Unreadable bool `json:"unreadable,omitempty" doc:"a limit was set and can't be read: nothing new, until a global admin sets it anew"`
}

func (l Limits) same(other Limits) bool {
	return l.Unreadable == other.Unreadable && l.SleepAfter == other.SleepAfter && l.DeleteAfter == other.DeleteAfter &&
		sameNumber(l.Environments, other.Environments) && sameNumber(l.MemoryGi, other.MemoryGi)
}

func sameNumber(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// AboveMemory says why an environment whose containers have limits of this many bytes together has more than the team
// allows; empty when it doesn't.
func (l Limits) AboveMemory(used float64) string {
	if l.MemoryGi == nil || used <= float64(*l.MemoryGi)*(1<<30) {
		return ""
	}
	return fmt.Sprintf("its containers have memory limits of %gGi together, and its team allows %dGi at most", Gi(used), *l.MemoryGi)
}

// Gi is an amount of bytes as it is shown, rounded up: a little more than a limit must not read as the limit.
func Gi(bytes float64) float64 { return math.Ceil(bytes/(1<<30)*10) / 10 }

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
		above = append(above, fmt.Sprintf("%s, and its team allows %s at most", after("it sleeps after %s", "it never sleeps by itself", sleep), lifetime.Period(maxSleep)))
	}
	if !kept && maxAsleep > 0 && asleep > maxAsleep {
		above = append(above, fmt.Sprintf("%s, and its team allows %s at most", after("it is deleted after %s asleep", "it is never deleted by itself", asleep), lifetime.Period(maxAsleep)))
	}
	return strings.Join(above, "; ")
}

// after says a time in a sentence that reads also when it is never.
func after(sentence, never string, d time.Duration) string {
	if text := lifetime.Period(d); text != "never" {
		return fmt.Sprintf(sentence, text)
	}
	return never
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
		case "memoryGi":
			if err := json.Unmarshal(value, &l.MemoryGi); err != nil || l.MemoryGi == nil || *l.MemoryGi < minMemory || *l.MemoryGi > maxMemory {
				return Limits{}, fmt.Errorf("an environment can have %d to %dGi of memory", minMemory, maxMemory)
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
	if to.same(Limits{}) {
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
	if to.MemoryGi != nil {
		fields["memoryGi"] = *to.MemoryGi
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
