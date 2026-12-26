package address

import (
	"slices"
	"strings"
)

// admin names the ClusterRole that people have in their environments, when it can send a Service elsewhere or make a
// route that no rule on hosts holds.
func (l *look) admin() {
	var role struct {
		Rules []struct{ APIGroups, Resources, Verbs []string }
	}
	if err := l.k.Get(&role, "clusterrole", "admin"); err != nil {
		l.missed("the ClusterRole admin", err)
		return
	}
	has := func(list []string, wanted ...string) bool {
		return slices.ContainsFunc(list, func(s string) bool { return s == "*" || slices.Contains(wanted, s) })
	}
	targets := append([]struct{ group, resource string }{{"", "endpoints"}, {"discovery.k8s.io", "endpointslices"}}, routeKinds...)
	var written []string
	for _, t := range targets {
		for _, r := range role.Rules {
			if has(r.APIGroups, t.group) && has(r.Resources, t.resource) && has(r.Verbs, "create", "update", "patch") {
				written = add(written, t.resource)
			}
		}
	}
	if len(written) > 0 {
		l.name("ClusterRole", meta{Name: "admin"}, []string{"may write " + strings.Join(written, ", ")},
			"take that out of the ClusterRole that gives it, one with the label rbac.authorization.k8s.io/aggregate-to-admin or aggregate-to-edit; a change of admin or edit itself is undone")
	}
}
