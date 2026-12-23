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
	entry, err := k.AttemptEntry(name)
	if err != nil {
		return err
	}
	record, runs := repos[name]
	if !runs && entry == "" {
		return fmt.Errorf("%q is not deployed in %s", name, ns)
	}
	if !runs && !kube.ParseAttempt(entry).Applied { // an applied one without a record is a removal that stopped halfway
		fmt.Fprintf(out, "no deployed version of %s is on record here; what its commands made before they failed stays\n", name)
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
	if err := errors.Join(k.Touch(), applyInfra(k, name, nil, vars)); err != nil {
		return err
	}
	if err := k.RecordTimes(name, nil); err != nil {
		return err
	}
	return forget(k, name, entry) // last, so that a destroy that stopped halfway can be repeated
}

// forget removes the entry that destroy found, also when its deploy renewed it since. One of a later deploy stays.
func forget(k kube.Cluster, name, entry string) (err error) {
	found := kube.ParseAttempt(entry)
	for range 5 {
		if err = k.ForgetAttempt(name, entry); !errors.Is(err, kube.ErrChanged) {
			return err
		}
		if entry, err = k.AttemptEntry(name); err != nil {
			return err
		}
		if now := kube.ParseAttempt(entry); now.ID != found.ID || now.Started != found.Started {
			return nil
		}
	}
	return kube.ErrChanged
}

func Restart(out io.Writer, name, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	return RestartIn(out, k, name)
}

// RestartIn restarts a workload with a cluster that the caller opened, and so with its time limit.
func RestartIn(out io.Writer, k kube.Cluster, name string) error {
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
	return fmt.Errorf("no workload %q in %s", name, k.NS)
}
