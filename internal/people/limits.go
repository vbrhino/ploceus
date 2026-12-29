package people

// Limits of a team: the entry "limits" of its object, which only a global admin writes.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/lifetime"
)

const (
	limitsEntry  = "limits"
	noLimitEntry = "no-limit" // beside it, as a version of before refuses a field that it doesn't know
)

// The names of the limits as the API has them. SleepAfter stands for both times where a team has none.
const (
	environments = "environments"
	memoryGi     = "memoryGi"
	sleepAfter   = "sleepAfter"
	deleteAfter  = "deleteAfter"
)

var noLimitNames = []string{environments, memoryGi, sleepAfter}

const maxEnvironments = 1000

// A container that names no limit of its own gets 4Gi (the LimitRange of an environment), and a quota below that would
// refuse the first one.
const minMemory, maxMemory = 4, 1000

// Limits are the most that a team can have. What is left out has no limit; in what is set on a team it follows the
// standard of the values of the chart.
type Limits struct {
	Environments *int `json:"environments,omitempty" doc:"the most environments that the team can have"`
	MemoryGi     *int `json:"memoryGi,omitempty" doc:"the most memory, in Gi, that the limits of all containers of one environment of the team come to"`
	// Without SleepAfter nothing is limited in time, as DeleteAfter is only set together with it.
	SleepAfter  string `json:"sleepAfter,omitempty" doc:"the longest that an environment of the team is without use before it sleeps"`
	DeleteAfter string `json:"deleteAfter,omitempty" doc:"the longest that one sleeps before it is deleted"`
	// Then the team gets nothing new, and keeps what it has.
	Unreadable bool `json:"unreadable,omitempty" doc:"a limit of the team or of the values of the chart can't be read: nothing new"`
	// Only for Unreadable: where the fault is, when it isn't in what was set on the team.
	Why        string   `json:"why,omitempty" doc:"with unreadable, when the fault is in the values of the chart: what to do"`
	FromValues []string `json:"fromValues,omitempty" doc:"the names of the limits that the values of the chart give"`
	NoLimit    []string `json:"noLimit,omitempty" doc:"the names of the limits that the team has none of on purpose: environments, memoryGi and sleepAfter, which stands for both times"`
}

// Remedy is what gets limits that can't be read right again.
func (l Limits) Remedy() string { return cmp.Or(l.Why, "a global admin sets them anew") }

// None says whether these say nothing: no value, and nothing that there is none of.
func (l Limits) None() bool {
	return !l.has(environments) && !l.has(memoryGi) && !l.has(sleepAfter) && len(l.NoLimit) == 0
}

// InWords says what limits of a team's own are. One that is left out is none of its own, which isn't "no limit": the
// values of the chart can give one.
func (l Limits) InWords() string {
	var set []string
	if l.Environments != nil {
		set = append(set, fmt.Sprintf("environments: %d", *l.Environments))
	}
	if l.MemoryGi != nil {
		set = append(set, fmt.Sprintf("memory: %dGi", *l.MemoryGi))
	}
	if l.SleepAfter != "" {
		set = append(set, "sleep after: "+l.SleepAfter)
	}
	if l.DeleteAfter != "" {
		set = append(set, "delete after: "+l.DeleteAfter)
	}
	for _, none := range []struct{ name, said string }{{environments, "environments"}, {memoryGi, "memory"}, {sleepAfter, "sleep after"}} {
		if slices.Contains(l.NoLimit, none.name) {
			set = append(set, none.said+": no limit")
		}
	}
	if l.Unreadable {
		set = append([]string{"can't be read"}, set...)
	}
	return cmp.Or(strings.Join(set, ", "), "none of its own")
}

// ownLimits are those that the entries of the team say, without the standard of the values.
func (t Team) ownLimits() Limits {
	var l Limits
	if raw, is := t.entries[limitsEntry]; is {
		var err error
		if l, err = parseLimits(raw); err != nil {
			l = Limits{Unreadable: true}
		}
	}
	l.NoLimit = noneOf(t.entries[noLimitEntry], l)
	return l
}

// same leaves Why out: it is the wording of a fault, not a limit.
func (l Limits) same(other Limits) bool {
	return l.Unreadable == other.Unreadable && l.SleepAfter == other.SleepAfter && l.DeleteAfter == other.DeleteAfter &&
		sameNumber(l.Environments, other.Environments) && sameNumber(l.MemoryGi, other.MemoryGi) &&
		sameNames(l.FromValues, other.FromValues) && sameNames(l.NoLimit, other.NoLimit)
}

func sameNames(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// has says whether the limit of this name has a value here; either time counts for both.
func (l Limits) has(name string) bool {
	switch name {
	case environments:
		return l.Environments != nil
	case memoryGi:
		return l.MemoryGi != nil
	}
	return l.SleepAfter != "" || l.DeleteAfter != ""
}

// noneOf reads the entry of the limits that a team has none of. A name that isn't known is passed over, and a limit that
// has a value of its own wins.
func noneOf(text string, own Limits) []string {
	var names []string
	given := strings.Split(text, ",")
	for _, name := range noLimitNames {
		if slices.ContainsFunc(given, func(g string) bool { return strings.TrimSpace(g) == name }) && !own.has(name) {
			names = append(names, name)
		}
	}
	return names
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
		case environments, memoryGi:
			var n *int
			err := json.Unmarshal(value, &n)
			if err == nil && n != nil {
				err = checkNumber(name, *n)
			}
			if err != nil || n == nil {
				return Limits{}, numberRule(name)
			}
			if name == environments {
				l.Environments = n
			} else {
				l.MemoryGi = n
			}
		case sleepAfter, deleteAfter:
			// null leaves a string as it is.
			var text string
			if err := json.Unmarshal(value, &text); err != nil || text == "" {
				return Limits{}, fmt.Errorf("the limit %q is no period", name)
			}
			if name == sleepAfter {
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

// numberRule is what a number of this limit may be.
func numberRule(name string) error {
	if name == environments {
		return fmt.Errorf("a team can have 0 to %d environments", maxEnvironments)
	}
	return fmt.Errorf("an environment can have %d to %dGi of memory", minMemory, maxMemory)
}

func checkNumber(name string, n int) error {
	low, high := 0, maxEnvironments
	if name == memoryGi {
		low, high = minMemory, maxMemory
	}
	if n < low || n > high {
		return numberRule(name)
	}
	return nil
}

// Check says why these can't be set, by the function that reads them.
func (l Limits) Check() error {
	for _, name := range l.NoLimit {
		if !slices.Contains(noLimitNames, name) {
			return fmt.Errorf("noLimit takes %s, not %q", strings.Join(noLimitNames, ", "), name)
		}
		if !l.has(name) {
			continue
		}
		if name != sleepAfter {
			return fmt.Errorf("%s has a value and is in noLimit; give one of the two", name)
		}
		has, do := sleepAfter+" has", "give one of the two"
		switch {
		case l.SleepAfter == "": // deleteAfter alone is refused too
			has, do = deleteAfter+" has", "leave deleteAfter out, or give sleepAfter a time instead"
		case l.DeleteAfter != "":
			has = sleepAfter + " and " + deleteAfter + " have"
		}
		return fmt.Errorf("%s a value, and sleepAfter in noLimit, or none for it on the page, stands for both times; %s", has, do)
	}
	l.NoLimit, l.FromValues, l.Why = nil, nil, ""
	raw, err := json.Marshal(l)
	if err == nil {
		_, err = parseLimits(string(raw))
	}
	return err
}

// limitTeam replaces the limits of a team, when what holds is still what who asks saw. An entry that nothing is in goes.
func limitTeam(c TeamChange, t Team, now time.Time) ([]Write, error) {
	if !t.Limits.same(c.Shown) {
		return nil, Changed("the limits of team " + c.Team + " changed meanwhile; look at the list again")
	}
	to := c.Limits
	if err := to.Check(); err != nil {
		return nil, Denial(err.Error())
	}
	w := teamWrite(c.Team, t)
	w.Fields = map[string]string{}
	if to.has(environments) || to.has(memoryGi) || to.has(sleepAfter) {
		entry, err := entryOf(to, c.By, now)
		if err != nil {
			return nil, err
		}
		w.Fields[limitsEntry] = entry
	}
	if len(to.NoLimit) > 0 {
		w.Fields[noLimitEntry] = strings.Join(noneOf(strings.Join(to.NoLimit, ","), to), ",")
	}
	for _, name := range []string{limitsEntry, noLimitEntry} {
		if _, is := t.entries[name]; is && w.Fields[name] == "" {
			w.Null = append(w.Null, name)
		}
	}
	if len(w.Fields) == 0 && len(w.Null) == 0 {
		return nil, nil
	}
	return []Write{w}, nil
}

// entryOf is the entry "limits" with these values.
func entryOf(l Limits, by string, now time.Time) (string, error) {
	fields := map[string]any{"by": by, "at": now.UTC().Format(time.RFC3339)}
	if l.Environments != nil {
		fields[environments] = *l.Environments
	}
	if l.MemoryGi != nil {
		fields[memoryGi] = *l.MemoryGi
	}
	for name, text := range map[string]string{sleepAfter: l.SleepAfter, deleteAfter: l.DeleteAfter} {
		if text != "" {
			fields[name] = text
		}
	}
	entry, err := json.Marshal(fields)
	return string(entry), err
}
