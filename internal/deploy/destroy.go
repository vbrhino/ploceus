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
	"github.com/vbrhino/ploceus/internal/stop"
)

// resource is the name of one as kubectl prints it, such as "deployment.apps/shop".
const resource = `[a-z][a-z0-9.-]*/[a-z0-9][a-z0-9.-]*`

var (
	appliedLine  = regexp.MustCompile(`(?m)^(` + resource + `) (?:created|configured|unchanged|serverside-applied)\s*$`)
	resourceName = regexp.MustCompile(`^` + resource + `$`)
)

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
func Destroy(out io.Writer, name, ns string) error { return destroy(out, name, ns, nil) }

// destroy is Destroy. seen, when set, is the ID of the deploy that was on record when the removal was asked for: one that
// waited removes nothing of a later deploy.
func destroy(out io.Writer, name, ns string, seen *string) error {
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
	if seen != nil {
		if err := unchanged(k, name, entry, *seen); err != nil {
			return err
		}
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
	if err := remove(k, out, mine); err != nil {
		return err
	}
	if err := k.RecordRepo(name, nil); err != nil {
		return err
	}
	vars, err := variables(k)
	if err != nil {
		return err
	}
	if p, ok := output.(*printer); ok { // in a pod, where the log is kept
		p.hide(slices.Collect(maps.Values(vars)))
	}
	vars["PLOCEUS_NAMESPACE"] = ns
	if err := errors.Join(k.Touch(), applyInfra(k, name, nil, vars, unnoted)); err != nil {
		return err
	}
	if err := k.RecordTimes(name, nil); err != nil {
		return err
	}
	return forget(k, name, entry) // last, so that a destroy that stopped halfway can be repeated
}

// remove deletes what the deploy applied, and says what kubectl said, also when the delete is cut off.
func remove(k kube.Cluster, out io.Writer, resources []string) error {
	if len(resources) == 0 {
		return nil
	}
	if stopAsked() {
		return stop.ErrStopped
	}
	// A developer can write the record. kubectl would take "-f=<file>" from it and print what is in the file.
	for _, r := range resources {
		if !resourceName.MatchString(r) {
			return fmt.Errorf("the record of the environment lists %q, which names no resource; nothing was removed", r)
		}
	}
	bounded, done := untilStopped(k) // a finalizer can hold a delete for ever
	defer done()
	text, err := bounded.Run(nil, append([]string{"delete", "--ignore-not-found"}, resources...)...)
	fmt.Fprint(out, text)
	if err != nil && bounded.Context != nil && bounded.Context.Err() != nil {
		return fmt.Errorf("%w; a finalizer can hold a delete for ever, kubectl get -o yaml shows them", err)
	}
	return err
}

// unchanged looks at the entry right before something is removed.
func unchanged(k kube.Cluster, name, entry, seen string) error {
	now, err := k.Time()
	if err != nil {
		return err
	}
	switch a := kube.ParseAttempt(entry); {
	case entry != "" && a.State(now) == "running":
		return fmt.Errorf("%s is being deployed in %s since %s; nothing was removed: remove it again after that if it is still wanted", name, k.NS, a.Started)
	case a.ID != seen:
		return fmt.Errorf("%s was deployed or removed in %s after this removal was asked for; nothing was removed: remove it again if that is still wanted", name, k.NS)
	}
	return nil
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
