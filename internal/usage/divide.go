package usage

import (
	"cmp"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
)

// seen is what was read of the cluster. What couldn't be read has its error.
type seen struct {
	envs       []kube.Namespace
	nodes      []node
	nodesErr   error
	nodeUse    []metric
	nodeUseErr error
	podUse     []metric
	podUseErr  error
	values     map[string]string // of ploceus-defaults
	valuesErr  error
	jobs       []jobs.State
	jobsErr    error
	volumes    map[string]int64 // by environment; one that couldn't be read isn't in it
}

type node struct {
	Metadata struct{ Name string }
	Spec     struct{ Unschedulable bool }
	Status   struct {
		Allocatable map[string]string
		Conditions  []struct{ Type, Status string }
	}
}

// metric is the use of a node, or of a pod by its containers.
type metric struct {
	Metadata   struct{ Name, Namespace string }
	Usage      map[string]string
	Containers []struct{ Usage map[string]string }
}

// amount reads cpu and memory of each list and rounds their sum once, so that what is added up later stays exact.
func amount(lists ...map[string]string) ClusterAmount {
	var cpu, memory float64
	for _, l := range lists {
		cpu += kube.Quantity(l["cpu"])
		memory += kube.Quantity(l["memory"])
	}
	return ClusterAmount{int64(math.Round(cpu * 1000)), int64(math.Round(memory))}
}

const (
	buildsNS  = jobs.Namespace
	builderNS = "ploceus-system"
	maxGroups = 10
	maxLink   = 500
)

var (
	builderPod = regexp.MustCompile(`^buildkit-[0-9]+$`)
	jobPod     = regexp.MustCompile(`^(.+)-[a-z0-9]{5}$`)
	namespace  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// The sentences about what is missing.
const (
	noNodes        = "the nodes can't be read"
	nodesRefused   = "the server may not read the nodes; a cluster admin upgrades the chart"
	metricsAbsent  = "this cluster has no metrics, so use isn't shown"
	metricsFailed  = "the metrics of the cluster didn't answer"
	metricsRefused = "the server may not read the metrics; a cluster admin upgrades the chart"
	noJobs         = "the builds can't be listed"
	noVolumes      = "the volumes of some environments can't be read"
	noValues       = "the groups and the link of the values of the chart can't be read"
	badGroup       = "group %d in clusterPage.groups of the values of the chart can't be used: "
	badLink        = "clusterPage.dashboard in the values of the chart is no web address"
)

// metrics says how the two questions about metrics went, with the sentence about them; the worse one counts.
func metrics(errs ...error) (state, problem string) {
	state = "ok"
	for _, err := range errs {
		switch {
		case err == nil:
		case strings.Contains(err.Error(), "could not find the requested resource") || strings.Contains(err.Error(), "NotFound"):
			if state == "ok" {
				state, problem = "absent", metricsAbsent
			}
		case kube.Forbidden(err):
			state, problem = "failed", metricsRefused
		case problem != metricsRefused:
			state, problem = "failed", metricsFailed
		}
	}
	return state, problem
}

type group struct {
	name       string
	namespaces []string
}

// groups reads the named groups of the values; problems says for each one that can't be used why, in its place.
func groups(values map[string]string) (found []group, problems []string) {
	for i := range maxGroups {
		key := "cluster-group-" + strconv.Itoa(i)
		name, named := values[key]
		list, listed := values[key+"-namespaces"]
		if !named && !listed {
			continue
		}
		g := group{name, strings.Split(list, ",")}
		if why := whyNot(g); why != "" {
			problems = append(problems, fmt.Sprintf(badGroup, i+1)+why)
			continue
		}
		found = append(found, g)
	}
	return found, problems
}

// whyNot says why a group can't be used, or empty when it can.
func whyNot(g group) string {
	switch {
	case g.name == "":
		return "it has no name"
	case utf8.RuneCountInString(g.name) > 40:
		return "its name is longer than 40 characters"
	case strings.ContainsFunc(g.name, unicode.IsControl):
		return "its name holds a control character"
	case len(g.namespaces) > 20:
		return "it names more than 20 namespaces"
	}
	for _, ns := range g.namespaces {
		if ns == "" {
			return "it names no namespace"
		}
		if strings.ContainsFunc(ns, unicode.IsControl) {
			return "the name of a namespace holds a control character"
		}
		if !namespace.MatchString(ns) {
			r := []rune(ns)
			if len(r) > 60 {
				r = r[:60]
			}
			return fmt.Sprintf("%q is no name of a namespace", string(r))
		}
	}
	return ""
}

// webAddress says whether the page may link to it: http or https with a host, and nothing that hides where it goes.
func webAddress(link string) bool {
	if utf8.RuneCountInString(link) > maxLink || strings.ContainsFunc(link, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}

// share is the use of some pods.
type share struct {
	pods int
	used ClusterAmount
}

func (s *share) add(a ClusterAmount) {
	s.pods++
	s.used.add(a)
}

// divide files the use of every pod under the first that fits: an environment, the builds, a named group, other.
func divide(s seen, now time.Time) ClusterUse {
	u := ClusterUse{At: now.UTC().Format(time.RFC3339), Problems: []string{}}
	problem := func(text string) {
		if text != "" && !slices.Contains(u.Problems, text) {
			u.Problems = append(u.Problems, text)
		}
	}
	switch {
	case kube.Forbidden(s.nodesErr):
		problem(nodesRefused)
	case s.nodesErr != nil:
		problem(noNodes)
	}
	state, said := metrics(s.nodeUseErr, s.podUseErr)
	u.Metrics = state
	problem(said)
	if s.jobsErr != nil {
		problem(noJobs)
	}
	if len(s.volumes) < len(s.envs) {
		problem(noVolumes)
	}
	var named []group
	if s.valuesErr != nil {
		problem(noValues)
	} else {
		var problems []string
		named, problems = groups(s.values)
		for _, text := range problems {
			problem(text)
		}
		switch link := s.values["cluster-dashboard"]; {
		case link == "":
		case webAddress(link):
			u.Dashboard = link
		default:
			problem(badLink)
		}
	}
	measured := s.nodesErr == nil && s.addNodes(&u)
	u.Groups = s.groupsOfPods(named, measured, u.Total)
	return u
}

// addNodes fills in the nodes and the total, and says whether every node is measured.
func (s seen) addNodes(u *ClusterUse) (every bool) {
	use := map[string]ClusterAmount{}
	if s.nodeUseErr == nil {
		for _, m := range s.nodeUse {
			use[m.Metadata.Name] = amount(m.Usage)
		}
	}
	total := &ClusterTotal{}
	u.Total, u.Nodes = total, []ClusterNode{}
	for _, n := range s.nodes {
		row := ClusterNode{Name: n.Metadata.Name, Cordoned: n.Spec.Unschedulable, Pressure: []string{}, ClusterAmount: amount(n.Status.Allocatable)}
		on := map[string]bool{}
		for _, c := range n.Status.Conditions {
			on[c.Type] = c.Status == "True"
		}
		row.Ready = on["Ready"]
		for _, p := range []struct{ condition, name string }{{"DiskPressure", "disk"}, {"MemoryPressure", "memory"}, {"PIDPressure", "pid"}} {
			if on[p.condition] {
				row.Pressure = append(row.Pressure, p.name)
			}
		}
		total.Capacity.add(row.ClusterAmount)
		if a, is := use[row.Name]; is {
			row.Used = &a
			if total.Used == nil {
				total.Used, total.UsedOf = &ClusterAmount{}, &ClusterAmount{}
			}
			total.Used.add(a)
			total.UsedOf.add(row.ClusterAmount)
		} else {
			total.Unmeasured++
		}
		u.Nodes = append(u.Nodes, row)
	}
	return len(s.nodes) > 0 && total.Unmeasured == 0
}

func (s seen) groupsOfPods(named []group, everyNode bool, total *ClusterTotal) []ClusterGroup {
	environments := map[string]*share{}
	for _, n := range s.envs {
		environments[n.Metadata.Name] = &share{}
	}
	jobPods := map[string]*share{} // by the name of the Job
	var builds, other share
	var builder *ClusterAmount
	ofNamed := make([]share, len(named))
	if s.podUseErr == nil {
		for _, p := range s.podUse {
			lists := make([]map[string]string, len(p.Containers))
			for i, c := range p.Containers {
				lists[i] = c.Usage
			}
			a, ns, name := amount(lists...), p.Metadata.Namespace, p.Metadata.Name
			isBuilder := ns == builderNS && builderPod.MatchString(name)
			i := slices.IndexFunc(named, func(g group) bool { return slices.Contains(g.namespaces, ns) })
			switch {
			case environments[ns] != nil:
				environments[ns].add(a)
			case ns == buildsNS || isBuilder:
				builds.add(a)
				if isBuilder {
					if builder == nil {
						builder = &ClusterAmount{}
					}
					builder.add(a)
				} else if m := jobPod.FindStringSubmatch(name); m != nil {
					if jobPods[m[1]] == nil {
						jobPods[m[1]] = &share{}
					}
					jobPods[m[1]].add(a)
				}
			case i >= 0:
				ofNamed[i].add(a)
			default:
				other.add(a)
			}
		}
	}

	// used is left out of a group, or an item, whose use of pods isn't known.
	used := func(sh *share) (*int, *ClusterAmount) {
		if s.podUseErr != nil || sh == nil {
			return nil, nil
		}
		return &sh.pods, &sh.used
	}

	envs := ClusterGroup{Kind: "environments", Items: []ClusterItem{}}
	var all share
	for _, n := range s.envs {
		sh := environments[n.Metadata.Name]
		all.pods += sh.pods
		all.used.add(sh.used)
		item := ClusterItem{Environment: n.Metadata.Name, Owner: n.Metadata.Labels[kube.OwnerLabel], Team: n.Metadata.Labels[kube.TeamLabel]}
		if size, is := s.volumes[n.Metadata.Name]; is {
			item.VolumeBytes = &size
		}
		item.Pods, item.Used = used(sh)
		envs.Items = append(envs.Items, item)
	}
	envs.Pods, envs.Used = used(&all)
	sortItems(envs.Items)

	build := ClusterGroup{Kind: "builds"}
	if s.jobsErr == nil {
		build.Items = []ClusterItem{}
		for _, j := range s.jobs {
			// A cancelled one that still runs finishes its step.
			if !j.Running || j.Waiting != "" {
				continue
			}
			item := ClusterItem{Job: j.ID, What: j.Kind, Repo: j.Repo, Environment: j.NS, By: j.By}
			item.Pods, item.Used = used(jobPods[j.ID])
			build.Items = append(build.Items, item)
		}
		sortItems(build.Items)
	}
	build.Pods, build.Used = used(&builds)
	if s.podUseErr == nil {
		build.Builder = builder
	}

	result := []ClusterGroup{envs, build}
	for i, g := range named {
		row := ClusterGroup{Kind: "group", Name: g.name}
		row.Pods, row.Used = used(&ofNamed[i])
		result = append(result, row)
	}
	rest := ClusterGroup{Kind: "other"}
	// What no pod accounts for, such as the system of the nodes, is in "other" too.
	if s.podUseErr == nil && everyNode {
		left := *total.Used
		known := []ClusterAmount{all.used, builds.used}
		for _, sh := range ofNamed {
			known = append(known, sh.used)
		}
		for _, a := range known {
			left.CPUMilli -= a.CPUMilli
			left.MemoryBytes -= a.MemoryBytes
		}
		other.used = ClusterAmount{max(left.CPUMilli, 0), max(left.MemoryBytes, 0)}
	}
	rest.Pods, rest.Used = used(&other)
	return append(result, rest)
}

// sortItems puts the largest first: by memory, then by CPU, then by name.
func sortItems(items []ClusterItem) {
	of := func(i ClusterItem) ClusterAmount {
		if i.Used == nil {
			return ClusterAmount{}
		}
		return *i.Used
	}
	slices.SortStableFunc(items, func(a, b ClusterItem) int {
		return cmp.Or(cmp.Compare(of(b).MemoryBytes, of(a).MemoryBytes), cmp.Compare(of(b).CPUMilli, of(a).CPUMilli),
			strings.Compare(cmp.Or(a.Job, a.Environment), cmp.Or(b.Job, b.Environment)))
	})
}
