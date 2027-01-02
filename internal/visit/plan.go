package visit

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/wake"
)

// reading is what plan reads of a snapshot: a workload's sleep, wait, start, readiness, what it replaces or what
// stands in, the labels of its pods and since when it wakes, and an environment's name, whether it is closed and whether
// it is going. Two readings differ when one of those changed; another resourceVersion, another order or another note
// doesn't count. Starting that has lasted longer than a start reads as slow, by the time alone.
type reading struct {
	environments []environmentReading
	workloads    []workloadReading
}

type environmentReading struct {
	name          string
	closed, going bool
}

type workloadReading struct {
	namespace, kind, name               string
	replicas                            int
	asleep, queued, waking, ready, slow bool
	replaced, stands, wakingAt          string
	labels                              map[string]string
}

// readSnapshot turns a snapshot into what plan reads of it at that time.
func readSnapshot(now time.Time, snap wake.Snapshot) reading {
	var r reading
	for _, n := range snap.Environments {
		r.environments = append(r.environments, environmentReading{n.Metadata.Name, n.Closed(), n.Metadata.DeletionTimestamp != nil})
	}
	slices.SortFunc(r.environments, func(a, b environmentReading) int { return strings.Compare(a.name, b.name) })
	for _, w := range snap.Workloads {
		at, err := time.Parse(time.RFC3339, w.Metadata.Annotations[kube.WakingKey])
		slow := w.Waking() && w.Replicas() > 0 && (err != nil || now.Sub(at) > wake.StuckAfter)
		r.workloads = append(r.workloads, workloadReading{
			namespace: w.Metadata.Namespace, kind: w.Kind, name: w.Metadata.Name, replicas: w.Replicas(),
			asleep: w.Asleep(), queued: w.Queued(), waking: w.Waking(), ready: wake.IsReady(w), slow: slow,
			replaced: w.ReplacedBy(), stands: w.Stands(), labels: maps.Clone(w.Spec.Template.Metadata.Labels),
			wakingAt: w.Metadata.Annotations[kube.WakingKey],
		})
	}
	slices.SortFunc(r.workloads, func(a, b workloadReading) int {
		return strings.Compare(a.namespace+"/"+a.kind+"/"+a.name, b.namespace+"/"+b.kind+"/"+b.name)
	})
	return r
}

// differs says whether what plan reads changed between two readings. It has no side effects.
func differs(before, after reading) bool { return !reflect.DeepEqual(before, after) }

// Environment is an environment and the record of its use, which says whether it is claimed for deletion.
type Environment struct {
	kube.Namespace
	Record map[string]string
	// recordUnread says that the record couldn't be read. Only the claim is in doubt: the door is still decided from
	// what was read, so a closed or ready environment loses it and a sleeping one keeps it.
	recordUnread bool
}

func (e Environment) sure() bool { return !e.recordUnread }

func (e Environment) going(now time.Time) bool {
	return e.Metadata.DeletionTimestamp != nil || e.sure() && kube.Claim(e.Record, now)
}

// Ingress is the part of one that says which hosts it names and which Services are behind them.
type Ingress struct {
	Metadata struct {
		Name, Namespace, ResourceVersion string
		DeletionTimestamp                *string
		Labels, Annotations              map[string]string
	}
	Spec struct{ Rules []Rule }
}

// Rule is one host of an Ingress and its paths.
type Rule struct {
	Host string `json:"host,omitempty"`
	HTTP *HTTP  `json:"http,omitempty"`
}

// HTTP is the paths of a rule.
type HTTP struct {
	Paths []Path `json:"paths"`
}

// Path is one path of a rule and the Service it sends to.
type Path struct {
	Path     *string `json:"path,omitempty"`
	PathType string  `json:"pathType,omitempty"`
	Backend  struct {
		Service *ServiceRef `json:"service,omitempty"`
	} `json:"backend"`
}

// ServiceRef is the Service of a backend and its port.
type ServiceRef struct {
	Name string `json:"name,omitempty"`
	Port *Port  `json:"port,omitempty"`
}

// Port is the port of a backend Service.
type Port struct {
	Number int    `json:"number,omitempty"`
	Name   string `json:"name,omitempty"`
}

// Service is the part of one that says which pods it sends to.
type Service struct {
	Metadata struct{ Name, Namespace string }
	Spec     struct{ Selector map[string]string }
}

// plan is the hosts that sleep and need a door, and the state of each. It reads nothing and writes nothing.
func plan(envs []Environment, ingresses []Ingress, services []Service, workloads []kube.Workload, domain string, now time.Time) map[string]Host {
	byName := map[string]Environment{}
	for _, e := range envs {
		byName[e.Metadata.Name] = e
	}
	named := map[string]map[string]bool{}      // host -> every environment that names it, also in an Ingress that may not be used
	behind := map[string]map[string][]string{} // environment -> host -> the Services behind it
	for _, in := range ingresses {
		env, isEnv := byName[in.Metadata.Namespace]
		if !isEnv || in.Metadata.Namespace == system {
			continue
		}
		for _, rule := range in.Spec.Rules {
			if rule.Host == "" {
				continue
			}
			if named[rule.Host] == nil {
				named[rule.Host] = map[string]bool{}
			}
			named[rule.Host][env.Metadata.Name] = true
			if in.Metadata.DeletionTimestamp != nil || env.Closed() || env.going(now) || !own(rule.Host, env.Metadata.Name, domain) {
				continue
			}
			for _, name := range backends(rule) {
				if behind[env.Metadata.Name] == nil {
					behind[env.Metadata.Name] = map[string][]string{}
				}
				behind[env.Metadata.Name][rule.Host] = append(behind[env.Metadata.Name][rule.Host], name)
			}
		}
	}
	byService := map[string]Service{}
	for _, s := range services {
		byService[s.Metadata.Namespace+"/"+s.Metadata.Name] = s
	}
	hosts := map[string]Host{}
	for _, host := range slices.Sorted(maps.Keys(named)) {
		if len(named[host]) != 1 {
			continue
		}
		name := ""
		for namedBy := range named[host] {
			name = namedBy
		}
		if !own(host, name, domain) {
			continue
		}
		all := workloadsBehind(name, behind[name][host], byService, workloads)
		state, ok := stateOf(all, name, workloads, now)
		if ok {
			hosts[host] = Host{Environment: name, State: state}
		}
	}
	return hosts
}

// backends are the Services of the paths of a rule, each only once.
func backends(rule Rule) (names []string) {
	if rule.HTTP == nil {
		return nil
	}
	for _, p := range rule.HTTP.Paths {
		if p.Backend.Service == nil || p.Backend.Service.Name == "" || slices.Contains(names, p.Backend.Service.Name) {
			continue
		}
		names = append(names, p.Backend.Service.Name)
	}
	return names
}

// own says whether this is a host of that environment: one name before the domain.
func own(host, env, domain string) bool {
	if domain == "" {
		return false
	}
	name, ok := strings.CutSuffix(host, "-"+env+"."+domain)
	if !ok || name == "" {
		return false
	}
	for _, r := range name {
		if r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// workloadsBehind are the workloads that a Service of this host sends to.
func workloadsBehind(env string, names []string, services map[string]Service, workloads []kube.Workload) []kube.Workload {
	seen := map[string]bool{}
	var found []kube.Workload
	for _, name := range names {
		s, known := services[env+"/"+name]
		if !known || len(s.Spec.Selector) == 0 {
			continue
		}
		for _, w := range workloads {
			if w.Metadata.Namespace != env || seen[w.ID()] || !selected(w, s.Spec.Selector) {
				continue
			}
			seen[w.ID()] = true
			found = append(found, w)
		}
	}
	return found
}

// selected says whether every label of the selector is on the pod template of the workload.
func selected(w kube.Workload, selector map[string]string) bool {
	for key, value := range selector {
		if got, ok := w.Spec.Template.Metadata.Labels[key]; !ok || got != value {
			return false
		}
	}
	return true
}

// stateOf gives the state of a host, and whether it needs a door at all.
func stateOf(behind []kube.Workload, env string, workloads []kube.Workload, now time.Time) (string, bool) {
	if len(behind) == 0 {
		return "", false
	}
	names := map[string]bool{}
	for _, w := range behind {
		names[w.Metadata.Name] = true
		if w.ReplacedBy() != "" || w.Replicas() > 0 && wake.IsReady(w) || !sleeps(w) {
			return "", false
		}
	}
	for _, w := range workloads {
		if w.Metadata.Namespace == env && w.Stands() != "" && names[w.Stands()] {
			return "", false // a stand-in is there for one of them
		}
	}
	state, starting, allOld := Asleep, false, true
	for _, w := range behind {
		if w.Queued() {
			state = Queued
		}
		if w.Waking() && w.Replicas() > 0 {
			starting = true
			at := wakingAt(w)
			if at.IsZero() || now.Sub(at) <= wake.StuckAfter {
				allOld = false
			}
		}
	}
	switch {
	case !starting:
		return state, true
	case allOld:
		return Slow, true
	}
	return Starting, true
}

// sleeps says whether Ploceus put this workload to sleep, queued it, or is waking it. A workload that its owner
// scaled to zero, or one that runs and isn't on its way up, is no sleeping service.
func sleeps(w kube.Workload) bool {
	switch {
	case w.Asleep():
		return true
	case w.Waking() && w.Replicas() > 0:
		return !wake.IsReady(w)
	}
	return false
}

// wakingAt is since when a workload has been waking; the zero time when that can't be read.
func wakingAt(w kube.Workload) time.Time {
	at, err := time.Parse(time.RFC3339, w.Metadata.Annotations[kube.WakingKey])
	if err != nil {
		return time.Time{}
	}
	return at
}
