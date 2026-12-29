package deploy

import (
	"encoding/json"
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

// Destroy removes what the repo's deploys applied, then the infra nobody else needs. Volumes stay.
func Destroy(out io.Writer, name, ns string) error { return destroy(out, name, ns, nil) }

// destroy is Destroy. seen, when set, is the ID of the deploy that was on record when the removal was asked for: one that
// waited removes nothing of a later deploy.
func destroy(out io.Writer, name, ns string, seen *string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if k.ByLogin() {
		defer stop.Gently()() // Ctrl-C has to leave no file with a key behind
	}
	k, key, err := withToolboxKey(k, "")
	if err != nil {
		return err
	}
	defer key.close()
	if _, err := registryCA(); err != nil { // the infra goes last, with Helm, which would refuse when the rest is gone
		return fmt.Errorf("nothing was removed: %w", err)
	}
	// Before anything: the API server lets a delete through, and would refuse only the record of it.
	switch closed, err := k.Closed(); {
	case err != nil:
		return fmt.Errorf("nothing was removed: %w", err)
	case closed:
		return errors.New(kube.ClosedWhy(ns))
	}
	lists, err := k.Leftovers() // before the record: a name on its way from the one to the other must not be missed
	if err != nil {
		return fmt.Errorf("nothing was removed: %w", repairable(err, name))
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
	list := lists[name]
	if !runs && entry == "" && len(list) == 0 {
		return fmt.Errorf("%q is not deployed in %s", name, ns)
	}
	if seen != nil {
		if err := unchanged(k, name, entry, *seen); err != nil {
			return err
		}
	}
	warnCutOff(out, name, entry)
	if err := removeApplied(k, out, name, record.Resources, list, seen); err != nil {
		return err
	}
	if err := k.RecordRepo(name, nil); err != nil {
		return err
	}
	if len(list) > 0 { // names that were added meanwhile stay
		if _, err := k.ChangeLeftovers(name, nil, list); err != nil {
			return err
		}
	}
	vars, err := variables(k)
	if err != nil {
		return err
	}
	if p, ok := output.(*printer); ok { // in a pod, where the log is kept
		p.hide(slices.Collect(maps.Values(vars)))
	}
	vars["PLOCEUS_NAMESPACE"] = ns
	used := k.Touch()
	var gone kube.Deleting
	if errors.As(used, &gone) { // no infra is installed there any more
		return used
	}
	if err := errors.Join(used, applyInfra(k, name, nil, vars, unnoted)); err != nil {
		return err
	}
	if err := k.RecordTimes(name, nil); err != nil {
		return err
	}
	return forget(k, name, entry) // last, so that a destroy that stopped halfway can be repeated
}

// warnCutOff says when a deploy never wrote its end: it was cut off or still runs, and its commands may go on unseen.
func warnCutOff(out io.Writer, name, entry string) {
	if entry != "" && kube.ParseAttempt(entry).Ended == "" {
		fmt.Fprintf(out, "%s: its deploy never wrote its end and may still be going on; what it makes after this isn't known. Deploy again and remove it to be sure\n", name)
	}
}

// liveObject is as much of a live one as a removal decides on. The rest, which can be a Secret, is never read or printed.
type liveObject struct {
	APIVersion, Kind string
	Metadata         struct {
		Name                string
		Labels, Annotations map[string]string
	}
}

// name is the one kubectl prints, however the record spelled it.
func (o liveObject) name() string {
	kind := strings.ToLower(o.Kind)
	if group, _, grouped := strings.Cut(o.APIVersion, "/"); grouped {
		kind += "." + group
	}
	return kind + "/" + o.Metadata.Name
}

// removeApplied deletes the live objects that the record and the list name, apart from those somebody else still uses.
func removeApplied(k kube.Cluster, out io.Writer, repo string, record, list []string, seen *string) error {
	if slices.Contains(list, kube.MoreLeftovers) {
		fmt.Fprintln(out, "note: more was applied than the environment keeps names of; what isn't named here stays")
	}
	names := slices.Concat(record, list)
	names = slices.DeleteFunc(names, func(r string) bool { return r == kube.MoreLeftovers })
	slices.Sort(names)
	names = slices.Compact(names)
	live, err := living(k, names)
	if err != nil {
		return err
	}
	if seen != nil { // again, as reading took a while; also with nothing live, the record of a later deploy stays
		entry, err := k.AttemptEntry(repo)
		if err != nil {
			return fmt.Errorf("nothing was removed: %w", err)
		}
		if err := unchanged(k, repo, entry, *seen); err != nil {
			return err
		}
	}
	if len(live) == 0 {
		return nil
	}
	// Right before the delete, in one call: a name on its way from a list to a record must not be missed.
	state, err := k.State()
	if err = errors.Join(err, state.Unreadable); err != nil {
		return fmt.Errorf("what the other repositories applied isn't known, so nothing was removed: %w", repairable(err, repo))
	}
	mine, kept := sortOut(live, ofOthers(repo, state.Repos, state.Leftovers))
	for _, line := range kept {
		fmt.Fprintln(out, "kept", line)
	}
	return remove(k, out, mine)
}

// ofOthers gives the names that another repository has on its record or list. A removal leaves those.
func ofOthers(repo string, records map[string]kube.Repo, lists map[string][]string) map[string]bool {
	others := map[string]bool{}
	for other, r := range records {
		if other != repo {
			for _, name := range r.Resources {
				others[name] = true
			}
		}
	}
	for other, listed := range lists {
		if other != repo {
			for _, name := range listed {
				others[name] = true
			}
		}
	}
	return others
}

// repairable adds to an error of a list that can't be read what to do about it, for the removal of this repository.
func repairable(err error, repo string) error {
	var list kube.ListError
	if !errors.As(err, &list) {
		return err
	}
	// The list of another repository is what keeps its objects: without it, they are not known to be shared.
	advice := ": without the key, this removal can delete what that repository applied too"
	if list.Repo == repo {
		advice = ", or take the key away, and then what it named stays"
	}
	return fmt.Errorf("%w; put a JSON list of names at that key of the ConfigMap%s", err, advice)
}

// sortOut divides the live objects into those to delete and those to keep, with the reason.
func sortOut(live []liveObject, others map[string]bool) (mine, kept []string) {
	for _, o := range live {
		name := o.name()
		switch {
		case strings.HasPrefix(name, "persistentvolumeclaim/"):
			kept = append(kept, name)
		case others[name]:
			kept = append(kept, name+" (also applied by another repo)")
		case o.Metadata.Annotations["meta.helm.sh/release-name"] == kube.InfraRelease:
			kept = append(kept, name+" (part of the infra)")
		case strings.HasPrefix(name, "service/") && o.Metadata.Labels[kube.AliasLabel] == "true":
			kept = append(kept, name+" (points at the shared infra)")
		default:
			mine = append(mine, name)
		}
	}
	return mine, kept
}

// A developer can write the record and the list. kubectl would take "-f=<file>" from them and print what is in the file.
func checkNames(resources []string) error {
	for _, r := range resources {
		if !resourceName.MatchString(r) {
			return fmt.Errorf("the record of the environment lists %q, which names no resource; nothing was removed", r)
		}
	}
	return nil
}

// living reads the objects with these names; one that is gone is not in the answer.
func living(k kube.Cluster, names []string) ([]liveObject, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if stopAsked() {
		return nil, stop.ErrStopped
	}
	if err := checkNames(names); err != nil {
		return nil, err
	}
	bounded, done := untilStopped(k)
	defer done()
	text, err := bounded.Run(nil, append([]string{"get", "-o", "json", "--ignore-not-found"}, names...)...)
	if err != nil {
		return nil, fmt.Errorf("nothing was removed: %w", err)
	}
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var answer struct { // one object, or a List of them
		liveObject
		Items []liveObject
	}
	if err := json.Unmarshal([]byte(text), &answer); err != nil { // the answer stays out of the error
		return nil, errors.New("kubectl get answered something else than objects; nothing was removed")
	}
	if answer.Kind == "List" {
		return answer.Items, nil
	}
	return []liveObject{answer.liveObject}, nil
}

// remove deletes what the deploy applied, and says what kubectl said, also when the delete is cut off.
func remove(k kube.Cluster, out io.Writer, resources []string) error {
	if len(resources) == 0 {
		return nil
	}
	if stopAsked() {
		return stop.ErrStopped
	}
	if err := checkNames(resources); err != nil {
		return err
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
