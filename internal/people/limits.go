package people

// Limits of a team: the entry "limits" of its object, which only a global admin writes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const limitsEntry = "limits"

const maxEnvironments = 1000

// Limits are the most that a team can have. Without a number there is no limit.
type Limits struct {
	Environments *int `json:"environments,omitempty" doc:"the most environments that the team can have"`
	// Then the team gets nothing new, and keeps what it has.
	Unreadable bool `json:"unreadable,omitempty" doc:"a limit was set and can't be read: nothing new, until a global admin sets it anew"`
}

func (l Limits) same(other Limits) bool {
	a, b := l.Environments, other.Environments
	return l.Unreadable == other.Unreadable && (a == nil) == (b == nil) && (a == nil || *a == *b)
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
		default:
			return Limits{}, fmt.Errorf("the limit %q isn't known", name)
		}
	}
	return l, nil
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
	if c.Limits.Environments == nil {
		if _, is := t.entries[limitsEntry]; !is {
			return nil, nil
		}
		w.Null = []string{limitsEntry}
		return []Write{w}, nil
	}
	entry, err := json.Marshal(map[string]any{"environments": c.Limits.Environments, "by": c.By, "at": now.UTC().Format(time.RFC3339)})
	if err != nil {
		return nil, err
	}
	if _, err := parseLimits(string(entry)); err != nil {
		return nil, Denial(err.Error())
	}
	w.Fields = map[string]string{limitsEntry: string(entry)}
	return []Write{w}, nil
}
