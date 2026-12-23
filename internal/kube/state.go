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
}

func (k Cluster) Repos() (map[string]Repo, error) {
	var cm struct{ Data map[string]string }
	if err := k.Get(&cm, "configmap", ReposState); err != nil {
		return nil, err
	}
	all := map[string]Repo{}
	for name, raw := range cm.Data {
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
}

func (k Cluster) Infra() (map[string]Needs, Applied, error) {
	var cm struct{ Data map[string]string }
	var current Applied
	consumers := map[string]Needs{}
	if err := k.Get(&cm, "configmap", InfraState); err != nil {
		return nil, current, err
	}
	for key, raw := range cm.Data {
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
