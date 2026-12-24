package kube

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// DeploysState holds the last deploy of every repository, failed ones too. It is not part of ReposState: that says what
// runs, and every key in it counts as a deployed repository.
const DeploysState = "ploceus-deploys"

const silentFor = 2 * time.Minute // four missed beats of a deploy that still runs

// Attempt is one deploy. Its times are those of the cluster.
type Attempt struct {
	ID      string `json:"id,omitempty"` // tells deploys apart: the times have whole seconds
	Commit  string `json:"commit"`
	Ref     string `json:"ref"` // empty is the working copy
	Started string `json:"started"`
	Seen    string `json:"seen"` // renewed while it runs
	Ended   string `json:"ended,omitempty"`
	Applied bool   `json:"applied,omitempty"` // its commands succeeded, so what ReposState says is this deploy
	Reason  string `json:"reason,omitempty"`  // why it failed, in one line
	Infra   bool   `json:"infra,omitempty"`   // it failed while it prepared the infra, so nothing of this repository says so
	Job     string `json:"job,omitempty"`     // the Job that runs it; empty for a laptop
	Pod     string `json:"pod,omitempty"`     // the pod of the Job that took it up; another one does not
	Step    string `json:"step,omitempty"`    // StepInfra while Helm changes the release of the infra
	Rolled  string `json:"rolled,omitempty"`  // when Helm was last done with it
}

// StepInfra is the step of a deploy that must not be cut off.
const StepInfra = "infra"

// State is done, failed, running, or unfinished: no end was written and nobody renews it.
func (a Attempt) State(now time.Time) string {
	seen, err := time.Parse(time.RFC3339, a.Seen)
	switch {
	case a.Ended != "" && a.Reason != "":
		return "failed"
	case a.Ended != "":
		return "done"
	case err == nil && now.Sub(seen).Abs() < silentFor:
		return "running"
	}
	return "unfinished"
}

// ReadAttempts skips what it can't read.
func ReadAttempts(data map[string]string) map[string]Attempt {
	all := map[string]Attempt{}
	for repo, raw := range data {
		var a Attempt
		if json.Unmarshal([]byte(raw), &a) == nil {
			all[repo] = a
		}
	}
	return all
}

// ParseAttempt gives an empty one for an entry it can't read.
func ParseAttempt(raw string) Attempt {
	var a Attempt
	if json.Unmarshal([]byte(raw), &a) != nil {
		return Attempt{}
	}
	return a
}

type deploys struct {
	Metadata struct{ ResourceVersion string }
	Data     map[string]string
}

// deploys is empty, without a version, until the first deploy made the ConfigMap.
func (k Cluster) deploys() (deploys, error) {
	var cm deploys
	err := k.Get(&cm, "configmap", DeploysState)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return deploys{}, nil
	}
	return cm, err
}

func (k Cluster) Attempts() (map[string]Attempt, error) {
	cm, err := k.deploys()
	return ReadAttempts(cm.Data), err
}

// AttemptEntry is the entry of a repository as it is stored, empty when there is none.
func (k Cluster) AttemptEntry(repo string) (string, error) {
	cm, err := k.deploys()
	return cm.Data[repo], err
}

// RecordAttempt replaces was by next. It gives ErrChanged when the entry isn't was any more. Neighbours never get in
// each other's way.
func (k Cluster) RecordAttempt(repo, was, next string) error {
	return k.confirmed(repo, was, k.patchAttempts("json", []map[string]string{
		{"op": "test", "path": "/data/" + repo, "value": was}, {"op": "replace", "path": "/data/" + repo, "value": next}}))
}

// ForgetAttempt removes the entry only while it still is was.
func (k Cluster) ForgetAttempt(repo, was string) error {
	if was == "" {
		return nil
	}
	return k.confirmed(repo, was, k.patchAttempts("json", []map[string]string{
		{"op": "test", "path": "/data/" + repo, "value": was}, {"op": "remove", "path": "/data/" + repo}}))
}

// confirmed tells a changed entry from another failure, which only reading can do. A write whose reply got lost
// changed it too.
func (k Cluster) confirmed(repo, was string, failed error) error {
	if failed == nil {
		return nil
	}
	if now, err := k.AttemptEntry(repo); err == nil && now != was {
		return ErrChanged
	}
	return failed
}

// StartAttempt writes the entry of a deploy that begins, unless another one of the repository runs: then it gives that
// one. The write carries the version of the ConfigMap that was read, so of two that begin together one wins.
func (k Cluster) StartAttempt(repo, entry string, now time.Time) (running *Attempt, err error) {
	id := ParseAttempt(entry).ID
	var failed error
	for range 10 { // a neighbour's write gets in between
		cm, err := k.deploys()
		if err != nil {
			return nil, err
		}
		held := ParseAttempt(cm.Data[repo])
		switch {
		case held.ID == id: // the write arrived, only its reply didn't
			return nil, nil
		case failed != nil && !strings.Contains(failed.Error(), "Conflict"):
			return nil, failed
		case held.State(now) == "running":
			return &held, nil
		case cm.Metadata.ResourceVersion == "":
			_, err := k.Run(nil, "create", "configmap", DeploysState)
			if err != nil && !strings.Contains(err.Error(), "already exists") { // a neighbour may be first
				return nil, err
			}
		default:
			failed = k.patchAttempts("merge", map[string]any{
				"metadata": map[string]string{"resourceVersion": cm.Metadata.ResourceVersion}, "data": map[string]string{repo: entry}})
			if failed == nil {
				return nil, nil
			}
		}
	}
	return nil, errors.New("the record of the deploys changes all the time; try again")
}

func (k Cluster) patchAttempts(how string, change any) error {
	raw, err := json.Marshal(change)
	if err != nil {
		return err
	}
	_, err = k.Run(nil, "patch", "configmap", DeploysState, "--type="+how, "-p", string(raw))
	return err
}
