package wake

import (
	"maps"
	"slices"

	"github.com/vbrhino/ploceus/internal/kube"
	"sigs.k8s.io/yaml"
)

// InfraUse tells which infra a repository or a service waits for: names as in kube.ResourceName. Nil means that this isn't
// clear, and then it is all infra of the environment.
type InfraUse struct {
	repos     map[string]kube.Repo
	consumers map[string]kube.Needs
	workloads map[string][]string
}

// ReadInfraUse fails only when it can't read which repositories are deployed.
func ReadInfraUse(k kube.Cluster) (InfraUse, error) {
	repos, err := k.Repos()
	if err != nil {
		return InfraUse{}, err
	}
	consumers, current, err := k.Infra()
	if err != nil {
		return InfraUse{repos: repos}, nil //nolint:nilerr // unclear, so services wait for all infra
	}
	return InfraUse{repos, consumers, current.Workloads}, nil
}

func (u InfraUse) of(components, live []string) []string {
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
func (u InfraUse) ofRepo(repo string, live []string) []string {
	var m struct {
		Infra kube.Needs `json:"infra"`
	}
	if yaml.Unmarshal([]byte(u.repos[repo].Manifest), &m) != nil || !slices.Equal(m.Infra.Needs, u.consumers[repo].Needs) {
		return nil
	}
	return u.of(m.Infra.Needs, live)
}

func (u InfraUse) ofService(w kube.Workload, live []string) []string {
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

// Waits tells which of the infra deployments and statefulsets a service needs, all of them when that isn't clear.
func (u InfraUse) Waits(service kube.Workload, infra []string) func(kube.Workload) bool {
	needed := u.ofService(service, infra)
	return func(w kube.Workload) bool { return among(w, needed) }
}

// partOf says whether these resources include the workload, or the one it stands in for.
func partOf(w kube.Workload, resources []string) bool {
	return slices.Contains(resources, kube.ResourceName(w.Kind, w.Metadata.Name)) || standsForOne(w, resources)
}

// among says whether this infra is in what InfraUse found.
func among(w kube.Workload, needed []string) bool {
	return needed == nil || slices.Contains(needed, kube.ResourceName(w.Kind, w.Metadata.Name))
}

func infraNames(all []kube.Workload) (names []string) {
	for _, w := range all {
		if w.Infra() {
			names = append(names, kube.ResourceName(w.Kind, w.Metadata.Name))
		}
	}
	return names
}

func Everything(all []kube.Workload) []kube.Workload { return all }

func QueuedInfra(all []kube.Workload) []kube.Workload {
	return slices.DeleteFunc(all, func(w kube.Workload) bool { return !w.Infra() || !w.Queued() })
}

// OfWake picks what "wake <repo>" waits for.
func (u InfraUse) OfWake(repo string) func([]kube.Workload) []kube.Workload {
	return func(all []kube.Workload) []kube.Workload {
		needed := u.ofRepo(repo, infraNames(all))
		return slices.DeleteFunc(all, func(w kube.Workload) bool {
			if w.Infra() {
				return !among(w, needed)
			}
			return !partOf(w, u.repos[repo].Resources)
		})
	}
}

// OfDeploy picks what a deploy waits for before it builds: the infra that the new manifest needs. Its own services only
// have to leave the queue, because one that keeps crashing may be what this deploy repairs.
func (u InfraUse) OfDeploy(repo string, infra *kube.Needs) func([]kube.Workload) []kube.Workload {
	return func(all []kube.Workload) []kube.Workload {
		var needed []string
		if infra != nil {
			needed = u.of(infra.Needs, infraNames(all))
		}
		return slices.DeleteFunc(all, func(w kube.Workload) bool {
			if w.Infra() {
				return !among(w, needed)
			}
			return !w.Queued() || !partOf(w, u.repos[repo].Resources)
		})
	}
}
