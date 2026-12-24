package kube

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// LeftoversState holds for every repository what it applied and its record doesn't name: names as kubectl prints them.
// It is apart from ReposState, where every key counts as a deployed repository.
const LeftoversState = "ploceus-leftovers"

// MoreLeftovers stands in a list that had no room for all.
const MoreLeftovers = "..."

// LeftoversSize is the most that the list of one repository takes: the patch is one argument of kubectl.
const LeftoversSize = 32 << 10

// ListError is a list that can't be read. It has nothing of what the list holds.
type ListError struct{ Repo string }

func (e ListError) Error() string { return LeftoversState + "/" + e.Repo + " can't be read" }

func readList(repo, raw string) (names []string, err error) {
	if raw == "" {
		return nil, nil
	}
	if json.Unmarshal([]byte(raw), &names) != nil { // its error quotes what the list holds
		return nil, ListError{repo}
	}
	return names, nil
}

// ReadLeftovers reads every list, and fails on one it can't read: a removal that passed over it could take what is on it.
func ReadLeftovers(data map[string]string) (map[string][]string, error) {
	all := map[string][]string{}
	for repo, raw := range data {
		names, err := readList(repo, raw)
		if err != nil {
			return nil, err
		}
		all[repo] = names
	}
	return all, nil
}

type leftovers struct {
	Metadata struct{ ResourceVersion string }
	Data     map[string]string
}

// leftovers is empty, without a version, until the first name made the ConfigMap.
func (k Cluster) leftovers() (leftovers, error) {
	var cm leftovers
	err := k.Get(&cm, "configmap", LeftoversState)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return leftovers{}, nil
	}
	return cm, err
}

func (k Cluster) Leftovers() (map[string][]string, error) {
	cm, err := k.leftovers()
	if err != nil {
		return nil, err
	}
	return ReadLeftovers(cm.Data)
}

// ChangeLeftovers adds names to the list of a repository and takes others off. full says that not all had room.
func (k Cluster) ChangeLeftovers(repo string, add, remove []string) (full bool, err error) {
	var failed error
	for range 10 { // a neighbour's write gets in between
		cm, err := k.leftovers()
		if err != nil {
			return false, err
		}
		was, err := readList(repo, cm.Data[repo])
		if err != nil {
			return false, err // writing over it would drop what it holds
		}
		next, full := changed(was, add, remove)
		switch {
		case slices.Equal(was, next):
			return full, nil
		case failed != nil && !strings.Contains(failed.Error(), "Conflict"):
			return false, failed
		case cm.Metadata.ResourceVersion == "":
			_, err := k.Run(nil, "create", "configmap", LeftoversState)
			if err != nil && !strings.Contains(err.Error(), "already exists") { // a neighbour may be first
				return false, err
			}
		default:
			var value any // an empty list takes the key along
			if len(next) > 0 {
				raw, err := json.Marshal(next)
				if err != nil {
					return false, err
				}
				value = string(raw)
			}
			patch, err := json.Marshal(map[string]any{
				"metadata": map[string]string{"resourceVersion": cm.Metadata.ResourceVersion}, "data": map[string]any{repo: value}})
			if err != nil {
				return false, err
			}
			if _, failed = k.Run(nil, "patch", "configmap", LeftoversState, "--type=merge", "-p", string(patch)); failed == nil {
				return full, nil
			}
		}
	}
	return false, errors.New("the list of what isn't on record changes all the time; try again")
}

// changed gives the list with the names of add and without those of remove, as far as they have room.
func changed(was, add, remove []string) (next []string, full bool) {
	more := slices.Contains(was, MoreLeftovers) && !slices.Contains(remove, MoreLeftovers)
	size := len(`["` + MoreLeftovers + `"]`) // room for the mark stays free
	for _, name := range slices.Concat(was, add) {
		if name == MoreLeftovers || slices.Contains(remove, name) || slices.Contains(next, name) {
			continue
		}
		if size+len(name)+len(`"",`) > LeftoversSize {
			full, more = true, true
			continue
		}
		size += len(name) + len(`"",`)
		next = append(next, name)
	}
	if more {
		next = append(next, MoreLeftovers)
	}
	return next, full
}
