package people

// The standard limits: what the values of the chart give every team that decides nothing itself. Only the chart writes
// them, and they are merged here, so that everybody who asks what a team may have gets what holds.

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
)

// The keys in the ConfigMap of the values.
const (
	environmentsKey = "team-environments"
	memoryKey       = "team-memory-gi"
	sleepKey        = "team-sleep-after"
	deleteKey       = "team-delete-after"
)

const unanswered = "the standard limits in the values of the chart can't be read from the cluster; try again"

// standard is what the values give, and what is wrong with it.
type standard struct {
	limits Limits
	wrong  map[string]string // by the name of the limit; sleepAfter stands for both times
	failed error             // the cluster gave no answer
}

func readStandard(k kube.Cluster) standard {
	data, err := lifetime.Defaults(k)
	if err != nil {
		return standard{failed: err}
	}
	return parseStandard(data)
}

// parseStandard judges each limit alone: a wrong one makes no other one wrong. The two times are one.
func parseStandard(data map[string]string) standard {
	s := standard{wrong: map[string]string{}}
	refuse := func(name, value string, err error) {
		s.wrong[name] = fmt.Sprintf("teamLimits.%s in the values of the chart: %v; correct it there and upgrade", value, err)
	}
	s.limits.Environments = s.number(data, environmentsKey, environments, refuse)
	s.limits.MemoryGi = s.number(data, memoryKey, memoryGi, refuse)
	sleep, hasSleep := data[sleepKey]
	asleep, hasAsleep := data[deleteKey]
	if !hasSleep && !hasAsleep {
		return s
	}
	wrong, err := sleepAfter, error(nil)
	if hasSleep {
		err = checkPeriod(sleep, nil)
	}
	if err == nil && hasAsleep {
		wrong, err = deleteAfter, checkPeriod(sleep, &asleep)
	}
	if err != nil {
		refuse(sleepAfter, wrong, err)
		return s
	}
	s.limits.SleepAfter, s.limits.DeleteAfter = sleep, asleep
	return s
}

// checkPeriod is lifetime.CheckMost, which takes an empty text for no limit: here one that is there was given.
func checkPeriod(sleep string, asleep *string) error {
	if asleep == nil {
		if _, err := lifetime.ParsePeriod(sleep); err != nil {
			return err
		}
		return lifetime.CheckMost(sleep, "")
	}
	if _, err := lifetime.ParsePeriod(*asleep); err != nil {
		return err
	}
	return lifetime.CheckMost(sleep, *asleep)
}

func (s standard) number(data map[string]string, key, name string, refuse func(string, string, error)) *int {
	text, given := data[key]
	if !given {
		return nil
	}
	n, err := strconv.Atoi(text)
	if err == nil {
		err = checkNumber(name, n)
	}
	if err != nil {
		refuse(name, name, numberRule(name))
		return nil
	}
	return &n
}

// follow gives own the limit of this name from the standard, when the team decides nothing about it.
func (s standard) follow(own *Limits, name string) {
	if own.has(name) || slices.Contains(own.NoLimit, name) {
		return
	}
	why := s.wrong[name]
	if s.failed != nil {
		why = unanswered
	}
	if why != "" {
		if !own.Unreadable {
			own.Unreadable, own.Why = true, why
		}
		return
	}
	if !s.limits.has(name) {
		return
	}
	switch name {
	case environments:
		own.Environments = s.limits.Environments
		own.FromValues = append(own.FromValues, environments)
	case memoryGi:
		own.MemoryGi = s.limits.MemoryGi
		own.FromValues = append(own.FromValues, memoryGi)
	default:
		own.SleepAfter, own.DeleteAfter = s.limits.SleepAfter, s.limits.DeleteAfter
		own.FromValues = append(own.FromValues, sleepAfter)
		if s.limits.DeleteAfter != "" {
			own.FromValues = append(own.FromValues, deleteAfter)
		}
	}
}

// hold merges the standard into every team. A team whose own limits can't be read stays as it is.
func (d *Directory) hold(s standard) {
	d.Standard = s.limits
	if s.failed != nil {
		d.unanswered = fmt.Sprintf("the standard limits can't be read, so teams that follow them get nothing new: %v", s.failed)
		d.Problems = append(d.Problems, d.unanswered)
	}
	for _, name := range noLimitNames {
		if why := s.wrong[name]; why != "" {
			d.Problems = append(d.Problems, why)
		}
	}
	for team, t := range d.Teams {
		if t.Limits.Unreadable {
			continue
		}
		for _, name := range noLimitNames {
			s.follow(&t.Limits, name)
		}
		d.Teams[team] = t
	}
}
