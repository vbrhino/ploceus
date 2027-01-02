// Package compare says what differs between two environments. It only reads, and no value of a variable leaves it.
package compare

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/config"
)

// Result holds only what differs or can't be read, and counts the rest. A and B are the names of the environments.
type Result struct {
	A, B          string
	Repos         []Repo
	SameRepos     int
	ReposUnread   []string // the environments of which the repositories can't be read
	Infra         Infra
	Alone         []Alone // their variables aren't compared
	Variables     []Variable
	SameVariables int
}

// Repo is a repository that differs, or of which the commit doesn't say what runs.
type Repo struct {
	Name string
	A, B Side
}

// Side is a repository in one environment.
type Side struct {
	Deployed    bool
	Commit, Ref string
	Last        string // of the last deploy: not ready, half removed, failed, running, unfinished or unreadable; empty when it ended well and all of it is still on record
	Unread      bool   // its record can't be read
}

// Infra is empty when it is the same.
type Infra struct {
	VersionA, VersionB string // only when they differ
	OnlyA, OnlyB       []string
	SharedA, SharedB   []string // run centrally in this one only
	Unread             []string // the environments of which the infra can't be read
}

func (i Infra) Same() bool {
	return i.VersionA == i.VersionB && len(i.OnlyA)+len(i.OnlyB)+len(i.SharedA)+len(i.SharedB)+len(i.Unread) == 0
}

// Alone is a workload, or a container of one that is in both, that only one environment has.
type Alone struct {
	Workload, Container string // Container is empty for a whole workload
	In                  string
}

// Variable is one that isn't known to be the same. It has no value.
type Variable struct {
	Workload, Container, Name string
	Says                      string // "differs", "only in <environment>" or "can't be read in <environment>"
	Why                       string // why it can't be read
}

// Differs says whether there is anything to tell.
func (r Result) Differs() bool {
	return len(r.Repos)+len(r.ReposUnread)+len(r.Alone)+len(r.Variables) > 0 || !r.Infra.Same()
}

// Of compares two environments that were read.
func Of(a, b Environment) Result {
	r := Result{A: a.Name, B: b.Name, Infra: infraOf(a, b)}
	r.repos(a, b)
	for _, w := range union(a.workloads, b.workloads) {
		mine, inA := a.workloads[w]
		other, inB := b.workloads[w]
		if !r.alone(w, "", inA, inB) {
			continue
		}
		for _, c := range union(mine, other) {
			x, inA := mine[c]
			y, inB := other[c]
			if r.alone(w, c, inA, inB) {
				r.variables(w, c, x, y)
			}
		}
	}
	return r
}

// alone notes what only one of the two has, and says whether both have it.
func (r *Result) alone(workload, container string, inA, inB bool) (both bool) {
	switch {
	case !inB:
		r.Alone = append(r.Alone, Alone{workload, container, r.A})
	case !inA:
		r.Alone = append(r.Alone, Alone{workload, container, r.B})
	}
	return inA && inB
}

func (r *Result) repos(a, b Environment) {
	for _, e := range []Environment{a, b} {
		if e.repos == nil {
			r.ReposUnread = append(r.ReposUnread, e.Name)
		}
	}
	if len(r.ReposUnread) > 0 {
		return
	}
	for _, name := range union(a.repos, b.repos) {
		x, y := a.repos[name], b.repos[name]
		// An unreadable record has no commit, and one of a working copy doesn't say what was changed there.
		if x.Commit != "" && x.Commit == y.Commit && x.Last+y.Last == "" && x.Ref != "" && y.Ref != "" {
			r.SameRepos++
			continue
		}
		r.Repos = append(r.Repos, Repo{name, x, y})
	}
}

func infraOf(a, b Environment) (i Infra) {
	for _, e := range []Environment{a, b} {
		if e.infra == nil {
			i.Unread = append(i.Unread, e.Name)
		}
	}
	if len(i.Unread) > 0 {
		return i
	}
	if a.infra.Version != b.infra.Version {
		i.VersionA, i.VersionB = a.infra.Version, b.infra.Version
	}
	// Components and Shared don't overlap: together they are what an environment uses.
	x, y := slices.Concat(a.infra.Components, a.infra.Shared), slices.Concat(b.infra.Components, b.infra.Shared)
	i.OnlyA, i.OnlyB = without(x, y), without(y, x)
	i.SharedA, i.SharedB = without(a.infra.Shared, b.infra.Shared), without(b.infra.Shared, a.infra.Shared)
	return i
}

func without(list, other []string) (rest []string) {
	for _, s := range slices.Sorted(slices.Values(list)) {
		if !slices.Contains(other, s) {
			rest = append(rest, s)
		}
	}
	return rest
}

func (r *Result) variables(workload, name string, a, b container) {
	add := func(variable, says, why string) {
		r.Variables = append(r.Variables, Variable{workload, name, variable, says, why})
	}
	for _, side := range []struct {
		in string
		c  container
	}{{r.A, a}, {r.B, b}} {
		for _, h := range side.c.hidden {
			add("all from "+h.source, "can't be read in "+side.in, h.why)
		}
	}
	for _, v := range union(a.set, b.set) {
		x, inA := a.get(v)
		y, inB := b.get(v)
		switch {
		case x.why != "" || y.why != "":
			if x.why != "" {
				add(v, "can't be read in "+r.A, x.why)
			}
			if y.why != "" {
				add(v, "can't be read in "+r.B, y.why)
			}
		case !inB:
			add(v, "only in "+r.A, "")
		case !inA:
			add(v, "only in "+r.B, "")
		case !r.equal(x, y):
			add(v, "differs", "")
		default:
			r.SameVariables++
		}
	}
}

// equal: written the same, or the same but for the name of its own environment.
func (r *Result) equal(x, y value) bool {
	// What a field or resource refers to is no value: it is compared as written.
	return x == y || x.from == "" && y.from == "" && neutral(x.text, r.A) == neutral(y.text, r.B)
}

// get gives a variable of a container. One that isn't there can be in a source that couldn't be read.
func (c container) get(name string) (value, bool) {
	if v, ok := c.set[name]; ok {
		return v, true
	}
	for _, h := range c.hidden {
		if strings.HasPrefix(name, h.prefix) {
			return value{why: h.why}, true
		}
	}
	return value{}, false
}

func union[V any](a, b map[string]V) []string {
	all := slices.AppendSeq(slices.Collect(maps.Keys(a)), maps.Keys(b))
	slices.Sort(all)
	return slices.Compact(all)
}

var hostNames = regexp.MustCompile(`[A-Za-z0-9_.-]+`)

// neutral replaces the name of its own environment by a mark, where it is a whole part of a host name or path, or ends
// the first part of a generated host.
func neutral(text, ns string) string {
	const mark = "\x00"
	return hostNames.ReplaceAllStringFunc(text, func(host string) string {
		suffix := "-" + ns + "." + config.Domain
		if first, generated := strings.CutSuffix(host, suffix); generated && !strings.Contains(first, ".") {
			return first + "-" + mark + "." + config.Domain
		}
		parts := strings.Split(host, ".")
		for i := range parts {
			if parts[i] == ns {
				parts[i] = mark
			}
		}
		return strings.Join(parts, ".")
	})
}
