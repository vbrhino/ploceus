package deploy

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
)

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

// Destroy removes what the repo's last deploy applied, then the infra nobody else needs. Volumes stay.
func Destroy(out io.Writer, name, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	repos, err := k.Repos()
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
		text, err := k.Run(nil, append([]string{"delete", "--ignore-not-found"}, mine...)...)
		fmt.Fprint(out, text)
		if err != nil {
			return err
		}
	}
	if err := k.RecordRepo(name, nil); err != nil {
		return err
	}
	vars, err := variables(k)
	if err != nil {
		return err
	}
	vars["PLOCEUS_NAMESPACE"] = ns
	return errors.Join(k.Touch(), applyInfra(k, name, nil, vars))
}

func Restart(out io.Writer, name, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	all, err := k.Workloads()
	if err != nil {
		return err
	}
	for _, w := range all {
		if w.Metadata.Name == name {
			text, err := k.Run(nil, "rollout", "restart", strings.ToLower(w.Kind)+"/"+name)
			fmt.Fprint(out, text)
			return errors.Join(err, k.Touch())
		}
	}
	return fmt.Errorf("no workload %q in %s", name, ns)
}
