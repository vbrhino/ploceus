package backup

// What of a file isn't about a person: the times, the catalog and the Secrets that it names; and the lines about the
// limits and repositories of teams. What is here wins, and nothing is taken away.

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
)

var keyPattern = regexp.MustCompile(`^[-._a-zA-Z0-9]{1,253}$`)

// keyName says whether this can be a key of a ConfigMap; by one that can't, the whole patch is refused.
func keyName(name string) bool {
	return keyPattern.MatchString(name) && name != "." && !strings.HasPrefix(name, "..")
}

// things is what would happen to them: the lines that say it, and what is written.
type things struct {
	back, withheld, stays, refused, deleted, missing []string
	untold                                           int // environments of which it can't be told whether the times delete them

	policy  lifetime.StoredPolicy
	times   map[string]string
	catalog catalog.Stored
	entries map[string]string
}

// taking checks every --take: each names a thing that the file has.
func (f *backupFile) taking(take []string) (map[string]bool, error) {
	taken := map[string]bool{}
	for _, word := range take {
		kind, name, _ := strings.Cut(word, "/")
		var has bool
		switch kind {
		case "time":
			_, has = f.Times[name]
		case "catalog":
			_, has = f.Catalog[name]
		case "limits":
			l := f.Teams[name].Limits
			has = l != nil && !l.None()
		case "repositories":
			has = f.Teams[name].Repositories != ""
		default:
			return nil, fmt.Errorf("--take %q: it takes time/<name>, limits/<team>, repositories/<team> or catalog/<entry>", word)
		}
		if !has {
			return nil, fmt.Errorf("--take %q: the file doesn't have it", word)
		}
		taken[word] = true
	}
	return taken, nil
}

func lookThings(k kube.Cluster, f file, same bool, take map[string]bool) (things, error) {
	t := things{times: map[string]string{}, entries: map[string]string{}}
	if err := t.lookTimes(k, f.Times, take); err != nil {
		return t, err
	}
	return t, t.lookCatalog(k, f.Catalog, same, take)
}

// offer decides about a thing that isn't so here, and says whether it is written: when it asks for --take, only with it.
// here is empty for one that isn't there.
func (t *things) offer(thing, here, file string, asks, taken bool) bool {
	text := thing + ": " + file
	if here != "" {
		text = thing + "; here: " + here + "; the file: " + file
	}
	if asks && !taken {
		t.withheld = append(t.withheld, text)
		return false
	}
	t.back = append(t.back, text)
	return true
}

// keep is a thing that stays as it is here whatever is asked, so --take of it is refused. here and file are empty where
// they can't be read.
func (t *things) keep(thing, here, file, why string, taken bool) {
	if taken {
		t.refused = append(t.refused, "--take "+thing+": "+why)
		return
	}
	sides := ""
	if here != "" {
		sides += "; here: " + here
	}
	if file != "" {
		sides += "; the file: " + file
	}
	if sides == "" {
		t.stays = append(t.stays, thing+": "+why)
		return
	}
	t.stays = append(t.stays, thing+sides+"; "+why)
}

func (t *things) lookTimes(k kube.Cluster, times map[string]string, take map[string]bool) (err error) {
	if t.policy, err = lifetime.FetchPolicy(k); err != nil {
		return err
	}
	repair := t.policy.Unreadable()
	for _, name := range slices.Sorted(maps.Keys(times)) {
		thing, text := "time/"+name, times[name]
		to, err := lifetime.Time(name, text)
		if err != nil {
			t.keep(kube.OneLine(thing, 300), t.holds(name), "", "the time of the file can't be used, or isn't known to this version", take[thing])
			continue
		}
		here, is := t.policy.InObject(name)
		held, unread := lifetime.Time(name, here)
		if is && unread == nil && held == to {
			continue
		}
		if value, given := t.policy.InValues(name); given {
			if of, err := lifetime.Time(name, value); err != nil || of != to {
				t.keep(thing, t.holds(name), text, "given by the values of the chart", take[thing])
			}
			continue
		}
		// By a policy that can't be read nothing is deleted, and putting back mustn't start that unasked.
		if repair != "" {
			t.keep(thing, t.holds(name), text, "no time is written while the policy can't be read: "+repair, take[thing])
			continue
		}
		if is { // one that can't be read made the policy unreadable
			here = kube.OneLine(here, 40)
		}
		if t.offer(thing, here, text, is, take[thing]) {
			t.times[name] = text
		}
	}
	if len(t.times) == 0 {
		return nil
	}
	return t.wouldDelete(k)
}

// holds is the time that holds here, as it is written; empty when there is none that can be read.
func (t *things) holds(name string) string {
	text, is := t.policy.InValues(name)
	if !is {
		text, is = t.policy.InObject(name)
	}
	if _, err := lifetime.Time(name, text); !is || err != nil {
		return ""
	}
	return text
}

// wouldDelete tells what the times that are written delete soon, and the present ones don't.
func (t *things) wouldDelete(k kube.Cluster) error {
	next, err := t.policy.With(t.times)
	if err != nil {
		return err
	}
	present, err := t.policy.Policy()
	if err != nil {
		return err
	}
	proposed, err := next.Policy()
	if err != nil {
		return err
	}
	envs, err := k.Environments()
	if err != nil {
		return err
	}
	going, unknown, err := lifetime.WouldDelete(k, &present, proposed, envs)
	if err != nil {
		return err
	}
	for _, g := range going {
		if !g.Anyway {
			t.deleted = append(t.deleted, g.Name+" at "+g.At.UTC().Format(time.RFC3339))
		}
	}
	t.untold = unknown
	return nil
}

func (t *things) lookCatalog(k kube.Cluster, entries map[string]string, same bool, take map[string]bool) (err error) {
	if t.catalog, err = catalog.Fetch(k); err != nil {
		return err
	}
	secrets := map[string][]string{} // the entries that name each
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		thing, text := "catalog/"+name, entries[name]
		if !keyName(name) {
			t.keep("catalog/"+fmt.Sprintf("%q", kube.OneLine(name, 300)), "", "", "the entry of the file has a name that can't be a key of a ConfigMap", take[thing])
			continue
		}
		e, why := readEntry(text)
		if why != "" {
			t.keep(thing, "", "", "the entry of the file isn't taken: "+why, take[thing])
			continue
		}
		if e.Credential != "" {
			secrets[e.Credential] = append(secrets[e.Credential], name)
		}
		was, is := t.catalog.Data[name]
		if is && was == text {
			continue
		}
		file, here := describe(e), ""
		switch {
		case is:
			old, unread := readEntry(was)
			if unread != "" {
				here = "can't be read"
			} else if here = describe(old); sameRights(old, e) {
				file = "only the description or a comment differs"
			}
		case same:
			here = "not there"
		}
		// On the same list an entry that isn't here was removed, and putting it back gives source away.
		if t.offer(thing, here, file, is || same, take[thing]) {
			t.entries[name] = text
		}
	}
	if len(t.entries) > 0 && t.catalog.Missing {
		t.refused = append(t.refused, "configmap "+catalog.Name+" in "+platformNS+" isn't there: helm upgrade makes it")
	}
	return t.lookSecrets(k, secrets)
}

// sameRights says whether two entries give the same source to the same teams, with the same key: they differ in the
// description or a comment alone.
func sameRights(a, b catalog.Entry) bool {
	return a.Repository == b.Repository && a.Branch == b.Branch && a.Credential == b.Credential && a.Insecure == b.Insecure &&
		slices.Equal(a.Teams, b.Teams)
}

// describe is what of an entry says who gets which source, and where a key goes: nothing of it is cut. e is one that
// readEntry took.
func describe(e catalog.Entry) string {
	all := []string{line(e.Repository)}
	if e.Branch != "" {
		all = append(all, "branch "+line(e.Branch))
	}
	if e.Credential != "" {
		all = append(all, "credential "+e.Credential)
	}
	if e.Insecure {
		all = append(all, "insecure")
	}
	var teams []string
	for _, team := range e.Teams {
		if !people.TeamName(team) { // else "a b" reads as two teams
			team = fmt.Sprintf("%q", team)
		}
		teams = append(teams, team)
	}
	if len(teams) == 0 {
		return strings.Join(append(all, "no teams"), ", ")
	}
	return strings.Join(append(all, "teams "+strings.Join(teams, " ")), ", ")
}

// lookSecrets names the Secrets that aren't there. It asks for the table of their names, never for their content.
func (t *things) lookSecrets(k kube.Cluster, secrets map[string][]string) error {
	if len(secrets) == 0 {
		return nil
	}
	out, err := k.In(buildsNS).Run(nil, "get", "secrets", "--no-headers")
	if err != nil {
		return fmt.Errorf("the Secrets can't be listed, so nothing is written: %w", err)
	}
	there := map[string]bool{}
	for _, row := range strings.Split(out, "\n") {
		if columns := strings.Fields(row); len(columns) > 0 {
			there[columns[0]] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		if !there[name] {
			t.missing = append(t.missing, fmt.Sprintf("%s/%s, for %s", buildsNS, name, strings.Join(secrets[name], ", ")))
		}
	}
	return nil
}

// teams adds what the plan of the people says of limits and repositories.
func (t *things) teams(differences []people.Difference) {
	for _, d := range differences {
		switch {
		case d.Why != "":
			t.stays = append(t.stays, fmt.Sprintf("%s; here: %s; the file: %s; %s", d.Thing, d.Here, d.File, d.Why))
		default:
			t.offer(d.Thing, d.Here, d.File, true, d.Taken)
		}
	}
}

// write puts the times and then the catalog, source last. Each is one write of what was read: on a conflict nothing of
// it is written and nothing is tried again, as what was agreed to is of another state.
func (t *things) write(k kube.Cluster) error {
	written := func(name string, err error) error {
		if errors.Is(err, kube.ErrChanged) {
			return fmt.Errorf("%s changed meanwhile, so nothing of it is written; what came before it is. Run it again without --yes to see what holds", name)
		}
		return err
	}
	if len(t.times) > 0 {
		if err := written("ploceus-policy", t.policy.Write(k, t.times)); err != nil {
			return err
		}
	}
	if len(t.entries) > 0 {
		return written(catalog.Name, t.catalog.Write(k, t.entries))
	}
	return nil
}
