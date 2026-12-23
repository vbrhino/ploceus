package kube

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	// TimesState holds the last deploys of every repository. It is apart from DeploysState, which is written anew at every beat.
	TimesState = "ploceus-times"
	WakesKey   = "ploceus.dev/wakes" // the last wakes of a workload, as a list of Took

	keptTimes = 5
)

// Took says where the time of one deploy or wake went. The steps follow each other, so they add up to the whole.
type Took struct {
	At    string `json:"at"`
	Steps []Step `json:"steps"`
}

type Step struct {
	Name string `json:"name"`
	MS   int64  `json:"ms"`
}

func (t Took) Total() (ms int64) {
	for _, s := range t.Steps {
		ms += s.MS
	}
	return ms
}

// Remember puts the latest first and forgets the oldest, so that what is kept has a fixed limit.
func Remember(before []Took, latest Took) []Took {
	all := append([]Took{latest}, before...)
	return all[:min(len(all), keptTimes)]
}

// ReadTimes skips what it can't read.
func ReadTimes(data map[string]string) map[string][]Took {
	all := map[string][]Took{}
	for repo, raw := range data {
		if list := readTook(raw); len(list) > 0 {
			all[repo] = list
		}
	}
	return all
}

func readTook(raw string) []Took {
	var list []Took
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil
	}
	return slices.DeleteFunc(list, func(t Took) bool { return len(t.Steps) == 0 })
}

func (k Cluster) Times(repo string) ([]Took, error) {
	var cm struct{ Data map[string]string }
	err := k.Get(&cm, "configmap", TimesState)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return nil, nil // made by the first deploy
	}
	return ReadTimes(cm.Data)[repo], err
}

// RecordTimes stores the times of a repository, or removes them when there are none.
func (k Cluster) RecordTimes(repo string, list []Took) error {
	var value any
	if len(list) > 0 {
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		value = string(raw)
	}
	change, err := json.Marshal(map[string]any{"data": map[string]any{repo: value}})
	if err != nil {
		return err
	}
	write := func() error {
		_, err := k.Run(nil, "patch", "configmap", TimesState, "--type=merge", "-p", string(change))
		return err
	}
	err = write()
	if err == nil || !strings.Contains(err.Error(), "NotFound") {
		return err
	}
	if len(list) == 0 {
		return nil
	}
	_, _ = k.Run(nil, "create", "configmap", TimesState) // a neighbour may be first
	return write()
}

// Wakes are the last wakes of this workload.
func (w Workload) Wakes() []Took { return readTook(w.Metadata.Annotations[WakesKey]) }
