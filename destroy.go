package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

const reposState = "ploceus-repos"

// repoRecord remembers one deployed repo: where it came from and what it applied.
type repoRecord struct {
	Commit    string   `json:"commit"`
	Ref       string   `json:"ref"`
	At        string   `json:"at"`
	Created   string   `json:"created"`
	Manifest  string   `json:"manifest"`
	Resources []string `json:"resources"`
}

var appliedLine = regexp.MustCompile(`(?m)^([a-z][a-z0-9.-]*/[a-z0-9][a-z0-9.-]*) (?:created|configured|unchanged|serverside-applied)\s*$`)

// appliedResources reads what kubectl reports, such as "deployment.apps/shop created".
func appliedResources(log string) []string {
	found := []string{}
	for _, m := range appliedLine.FindAllStringSubmatch(log, -1) {
		if !slices.Contains(found, m[1]) {
			found = append(found, m[1])
		}
	}
	return found
}

func (k kube) repos() (map[string]repoRecord, error) {
	var cm struct{ Data map[string]string }
	if err := k.get(&cm, "configmap", reposState); err != nil {
		return nil, err
	}
	all := map[string]repoRecord{}
	for name, raw := range cm.Data {
		var r repoRecord
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, fmt.Errorf("%s/%s: %w", reposState, name, err)
		}
		all[name] = r
	}
	return all, nil
}

// recordRepo stores a repo, or removes it when record is nil.
func (k kube) recordRepo(name string, record *repoRecord) error {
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
	_, err = k.run(nil, "patch", "configmap", reposState, "--type=merge", "-p", string(patch))
	return err
}

// destroy removes what the repo's last deploy applied, then the infra nobody else needs. Volumes stay.
func destroy(out io.Writer, name, ns string) error {
	k, err := developer(ns)
	if err != nil {
		return err
	}
	repos, err := k.repos()
	if err != nil {
		return err
	}
	record, ok := repos[name]
	if !ok {
		return fmt.Errorf("%q is not deployed in %s", name, ns)
	}
	var mine []string
	for _, r := range record.Resources {
		shared := slices.ContainsFunc(slices.Sorted(maps.Keys(repos)), func(other string) bool {
			return other != name && slices.Contains(repos[other].Resources, r)
		})
		switch {
		case strings.HasPrefix(r, "persistentvolumeclaim/"):
			fmt.Fprintln(out, "kept", r)
		case shared:
			fmt.Fprintln(out, "kept", r, "(also applied by another repo)")
		default:
			mine = append(mine, r)
		}
	}
	if len(mine) > 0 {
		text, err := k.run(nil, append([]string{"delete", "--ignore-not-found"}, mine...)...)
		fmt.Fprint(out, text)
		if err != nil {
			return err
		}
	}
	if err := k.recordRepo(name, nil); err != nil {
		return err
	}
	vars, err := variables(k)
	if err != nil {
		return err
	}
	vars["PLOCEUS_NAMESPACE"] = ns
	return errors.Join(k.touch(), applyInfra(k, name, nil, vars))
}

func restart(out io.Writer, name, ns string) error {
	k, err := developer(ns)
	if err != nil {
		return err
	}
	all, err := k.workloads()
	if err != nil {
		return err
	}
	for _, w := range all {
		if w.Metadata.Name == name {
			text, err := k.run(nil, "rollout", "restart", strings.ToLower(w.Kind)+"/"+name)
			fmt.Fprint(out, text)
			return errors.Join(err, k.touch())
		}
	}
	return fmt.Errorf("no workload %q in %s", name, ns)
}
