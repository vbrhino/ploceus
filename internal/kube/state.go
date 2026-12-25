package kube

import (
	"encoding/json"
	"fmt"
)

const ReposState = "ploceus-repos"

// Repo remembers one deployed repo: where it came from and what it applied.
type Repo struct {
	Commit    string   `json:"commit"`
	Ref       string   `json:"ref"`
	At        string   `json:"at"`
	Created   string   `json:"created"`
	Manifest  string   `json:"manifest"`
	Resources []string `json:"resources"`
	// What the last image of every entry under build was made from. Only who may change the environment can write it.
	Builds map[string]Build `json:"builds,omitempty"`
}

type Build struct {
	Source string `json:"source"` // empty when nobody knows what is in the image
	Digest string `json:"digest"`
	At     string `json:"at"`
}

func (k Cluster) Repos() (map[string]Repo, error) {
	var cm struct{ Data map[string]string }
	if err := k.Get(&cm, "configmap", ReposState); err != nil {
		return nil, err
	}
	return readRepos(cm.Data)
}

func readRepos(data map[string]string) (map[string]Repo, error) {
	all := map[string]Repo{}
	for name, raw := range data {
		var r Repo
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, fmt.Errorf("%s/%s: %w", ReposState, name, err)
		}
		all[name] = r
	}
	return all, nil
}

// RecordRepo stores a repo, or removes it when record is nil.
func (k Cluster) RecordRepo(name string, record *Repo) error {
	var value any
	if record != nil {
		raw, err := json.Marshal(record)
		if err != nil {
			return err
		}
		value = string(raw)
	}
	patch, err := json.Marshal(map[string]any{"data": map[string]any{name: value}})
	if err != nil {
		return err
	}
	_, err = k.Run(nil, "patch", "configmap", ReposState, "--type=merge", "-p", string(patch))
	return err
}

const (
	InfraState = "ploceus-infra"
	InfraKey   = "_applied"
	InfraLock  = "ploceus-infra-lock"
)

// Needs is what one repo declares in ploceus.yaml under infra. No version means: the latest release.
type Needs struct {
	Version string   `json:"version,omitempty"`
	Needs   []string `json:"needs"`
	Own     []string `json:"own,omitempty"` // private copies of components that also run centrally
}

type Applied struct {
	Chart      string   `json:"chart"`
	Version    string   `json:"version"`
	Components []string `json:"components"`
	Shared     []string `json:"shared,omitempty"` // used here, running centrally
	// Component -> the infra workloads to wait for, those of what it requires included. Null when not read yet, empty when a
	// rollout didn't finish.
	Workloads map[string][]string `json:"workloads"`
	// The environment was cleaned up since the last deploy of infra: the history of its Helm release is of before.
	Cleaned bool `json:"cleaned,omitempty"`
}

func (k Cluster) Infra() (map[string]Needs, Applied, error) {
	var cm struct{ Data map[string]string }
	if err := k.Get(&cm, "configmap", InfraState); err != nil {
		return nil, Applied{}, err
	}
	return readInfra(cm.Data)
}

func readInfra(data map[string]string) (map[string]Needs, Applied, error) {
	var current Applied
	consumers := map[string]Needs{}
	for key, raw := range data {
		var n Needs
		var err error
		if key == InfraKey {
			err = json.Unmarshal([]byte(raw), &current)
		} else if err = json.Unmarshal([]byte(raw), &n); err == nil {
			consumers[key] = n
		}
		if err != nil {
			return nil, current, fmt.Errorf("%s/%s: %w", InfraState, key, err)
		}
	}
	return consumers, current, nil
}

// State is what a deploy decides on, read with one call.
type State struct {
	Repos     map[string]Repo
	Consumers map[string]Needs // nil, as Applied is empty, when the record of the infra can't be read
	Applied   Applied
	InfraBusy bool // somebody holds the lock on infra
	Workloads []Workload
	// What every repository applied and its record doesn't name. Unreadable says why that isn't known; no deploy stops for it.
	Leftovers  map[string][]string
	Unreadable error
}

func (k Cluster) State() (State, error) {
	var l struct{ Items []json.RawMessage }
	var s State
	if err := k.Get(&l, "configmaps,deployments,statefulsets"); err != nil {
		return s, err
	}
	data := map[string]map[string]string{}
	for _, raw := range l.Items {
		var o struct {
			Kind     string
			Metadata struct{ Name string }
			Data     map[string]string
		}
		if err := json.Unmarshal(raw, &o); err != nil {
			return s, err
		}
		if o.Kind == "ConfigMap" {
			data[o.Metadata.Name] = o.Data
			continue
		}
		var w Workload
		if err := json.Unmarshal(raw, &w); err != nil {
			return s, err
		}
		s.Workloads = append(s.Workloads, w)
	}
	repos, found := data[ReposState] // empty is fine, missing is not
	if !found {
		return s, fmt.Errorf("the environment has no ConfigMap %s", ReposState)
	}
	var err error
	if s.Repos, err = readRepos(repos); err != nil {
		return s, err
	}
	_, s.InfraBusy = data[InfraLock]
	s.Leftovers, s.Unreadable = ReadLeftovers(data[LeftoversState])
	// A repository without infra deploys also when this record is broken; whoever needs it reads it again and says why.
	if infra, found := data[InfraState]; found {
		consumers, applied, err := readInfra(infra)
		if err == nil {
			s.Consumers, s.Applied = consumers, applied
		}
	}
	return s, nil
}

func (k Cluster) RecordInfra(repo string, mine *Needs, state Applied) error {
	data := map[string]any{repo: nil}
	if mine != nil {
		raw, err := json.Marshal(mine)
		if err != nil {
			return err
		}
		data[repo] = string(raw)
	}
	return k.PatchInfra(state, data)
}

// PatchInfra stores what runs, along with other keys of ploceus-infra.
func (k Cluster) PatchInfra(state Applied, data map[string]any) error {
	stateJSON, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	data[InfraKey] = string(stateJSON)
	patch, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return err
	}
	_, err = k.Run(nil, "patch", "configmap", InfraState, "--type=merge", "-p", string(patch))
	return err
}
