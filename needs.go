package main

import (
	"maps"
	"slices"

	"sigs.k8s.io/yaml"
)

// infraUse tells which infra a repository or a service waits for: names as in resourceName. Nil means that this isn't
// clear, and then it is all infra of the environment.
type infraUse struct {
	repos     map[string]repoRecord
	consumers map[string]needs
	workloads map[string][]string
}

// readInfraUse fails only when it can't read which repositories are deployed.
func readInfraUse(k kube) (infraUse, error) {
	repos, err := k.repos()
	if err != nil {
		return infraUse{}, err
	}
	consumers, current, err := k.infra()
	if err != nil {
		return infraUse{repos: repos}, nil //nolint:nilerr // unclear, so services wait for all infra
	}
	return infraUse{repos, consumers, current.Workloads}, nil
}

func (u infraUse) of(components, live []string) []string {
	mapped := map[string]bool{}
	for _, list := range u.workloads {
		for _, name := range list {
			mapped[name] = true
		}
	}
	if components == nil || slices.ContainsFunc(live, func(name string) bool { return !mapped[name] }) {
		return nil
	}
	found := []string{}
	for _, name := range components {
		list, known := u.workloads[name]
		if !known {
			return nil
		}
		found = append(found, list...)
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// ofRepo goes by the manifest of the last deploy. A deploy that stopped halfway leaves other needs in the infra record;
// then it isn't clear which version runs.
func (u infraUse) ofRepo(repo string, live []string) []string {
	var m struct {
		Infra needs `json:"infra"`
	}
	if yaml.Unmarshal([]byte(u.repos[repo].Manifest), &m) != nil || !slices.Equal(m.Infra.Needs, u.consumers[repo].Needs) {
		return nil
	}
	return u.of(m.Infra.Needs, live)
}

func (u infraUse) ofService(w workload, live []string) []string {
	var owners []string
	for _, repo := range slices.Sorted(maps.Keys(u.repos)) {
		if partOf(w, u.repos[repo].Resources) {
			owners = append(owners, repo)
		}
	}
	if len(owners) != 1 {
		return nil
	}
	return u.ofRepo(owners[0], live)
}

// partOf says whether these resources include the workload, or the one it stands in for.
func partOf(w workload, resources []string) bool {
	return slices.Contains(resources, resourceName(w.Kind, w.Metadata.Name)) || standsForOne(w, resources)
}

// among says whether this infra is in what infraUse found.
func among(w workload, needed []string) bool {
	return needed == nil || slices.Contains(needed, resourceName(w.Kind, w.Metadata.Name))
}

func infraNames(all []workload) (names []string) {
	for _, w := range all {
		if w.infra() {
			names = append(names, resourceName(w.Kind, w.Metadata.Name))
		}
	}
	return names
}

func everything(all []workload) []workload { return all }

func queuedInfra(all []workload) []workload {
	return slices.DeleteFunc(all, func(w workload) bool { return !w.infra() || !w.queued() })
}

// ofWake picks what "wake <repo>" waits for.
func (u infraUse) ofWake(repo string) func([]workload) []workload {
	return func(all []workload) []workload {
		needed := u.ofRepo(repo, infraNames(all))
		return slices.DeleteFunc(all, func(w workload) bool {
			if w.infra() {
				return !among(w, needed)
			}
			return !partOf(w, u.repos[repo].Resources)
		})
	}
}

// ofDeploy picks what a deploy waits for before it builds: the infra that the new manifest needs. Its own services only
// have to leave the queue, because one that keeps crashing may be what this deploy repairs.
func (u infraUse) ofDeploy(repo string, infra *needs) func([]workload) []workload {
	return func(all []workload) []workload {
		var needed []string
		if infra != nil {
			needed = u.of(infra.Needs, infraNames(all))
		}
		return slices.DeleteFunc(all, func(w workload) bool {
			if w.infra() {
				return !among(w, needed)
			}
			return !w.queued() || !partOf(w, u.repos[repo].Resources)
		})
	}
}
