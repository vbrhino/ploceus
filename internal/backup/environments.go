package backup

// The environments there are, what is deployed in them, and the version of the shared infra. None of this is written by
// a restore: what runs in an environment and what its volumes hold aren't in the file, and an empty environment of the
// same name would look restored.

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
)

type environment struct {
	Closed       bool                `json:"closed,omitempty"`
	DeleteAfter  string              `json:"deleteAfter,omitempty"`
	Keep         bool                `json:"keep,omitempty"`
	Owner        owner               `json:"owner"`
	Repositories map[string]deployed `json:"repositories,omitempty"`
	SleepAfter   string              `json:"sleepAfter,omitempty"`
	Team         string              `json:"team,omitempty"`
}

// owner is whom the environment belongs to. Only Name is what the Namespace says; the rest is of the list of people.
type owner struct {
	Name     string `json:"name"`
	Number   string `json:"number,omitempty"`
	Provider string `json:"provider,omitempty"`
}

type deployed struct {
	Commit string `json:"commit,omitempty"`
	// Ref is empty for a deploy of a working copy: then Commit is only what it was based on, not what runs.
	Ref string `json:"ref,omitempty"`
}

type sharedInfra struct {
	Version string `json:"version"`
}

// commitOfGit is a commit as git writes one: 40 digits, or 64 for a repository of SHA-256.
var commitOfGit = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// oddInRef are characters that no ref has as it is typed to deploy. The colon keeps an address out, with the password
// that can be in it. ~ and ^ aren't here: HEAD~1 and main^ can be deployed.
const oddInRef = `:?*\[`

// People of an environment write its record, and a file larger than mostBytes can't be put back. So an environment has a
// limit on the records that are read of it, far above what one holds, and on those that are named one by one.
const (
	mostRecords = people.MostRepositories
	mostNamed   = 5
)

// readEnvironments gives every environment that isn't being taken away, with what is deployed in it, and what of it is
// left out and why.
func readEnvironments(k kube.Cluster, d people.Directory) (map[string]environment, []string, error) {
	names, err := k.Environments()
	if err != nil {
		return nil, nil, err
	}
	// One call for the record of every environment: asking in each one would take the right to look into all of them.
	var records struct {
		Items []struct {
			Metadata struct{ Namespace string }
			Data     map[string]string
		}
	}
	what := []string{"configmaps", "--all-namespaces", "--field-selector", "metadata.name=" + kube.ReposState}
	if err := k.In("").Get(&records, what...); err != nil {
		return nil, nil, err
	}
	here := map[string]kube.Namespace{}
	for _, n := range names {
		if n.Metadata.DeletionTimestamp == nil { // one that is going is no environment to make again
			here[n.Metadata.Name] = n
		}
	}
	of := map[string]map[string]string{} // the record of every environment that has one
	for _, r := range records.Items {
		if _, is := here[r.Metadata.Namespace]; is { // of another namespace it says nothing of an environment
			of[r.Metadata.Namespace] = r.Data
		}
	}
	var missing []string
	envs := map[string]environment{}
	for _, name := range slices.Sorted(maps.Keys(here)) {
		e, lost := oneEnvironment(name, here[name], d)
		missing = append(missing, lost...)
		e.Repositories, lost = oneRepositories(name, of[name])
		missing = append(missing, lost...)
		envs[name] = e
	}
	return envs, missing, nil
}

// oneEnvironment is an environment as the Namespace says it is, and as the list of people knows who it belongs to. A
// person label that nobody has is no fault: the name stays, and a restore of it asks again who it is of.
func oneEnvironment(name string, n kube.Namespace, d people.Directory) (environment, []string) {
	var missing []string
	e := environment{
		Closed: n.Closed(),
		Keep:   n.Metadata.Labels[kube.KeepLabel] == "true",
		Team:   n.Metadata.Labels[kube.TeamLabel],
		Owner:  owner{Name: n.Metadata.Labels[kube.OwnerLabel]},
	}
	if p, is := d.People[n.Metadata.Labels[kube.PersonLabel]]; is {
		e.Owner.Number, e.Owner.Provider = p.Subject, p.Issuer
	}
	if !exact(e.Owner.Name) {
		e.Owner.Name = ""
		missing = append(missing, oddName(name, "the name of its owner"))
	}
	if !exact(e.Team) {
		e.Team = ""
		missing = append(missing, oddName(name, "the name of its team"))
	}
	sleepAfter, deleteAfter := lifetime.OwnTimes(n)
	if sleepAfter != "" {
		if _, err := lifetime.DefaultPolicy.Given(sleepAfter, ""); err != nil {
			missing = append(missing, fmt.Sprintf("environment %s: its own sleep-after can't be read", name))
		} else {
			e.SleepAfter = sleepAfter
		}
	}
	if deleteAfter != "" {
		if _, err := lifetime.DefaultPolicy.Given("", deleteAfter); err != nil {
			missing = append(missing, fmt.Sprintf("environment %s: its own delete-after can't be read", name))
		} else {
			e.DeleteAfter = deleteAfter
		}
	}
	return e, missing
}

// oddName says that a name of an environment holds something the file can't keep. The character itself is not named.
func oddName(where, what string) string {
	return fmt.Sprintf("environment %s: %s holds a character that the file can't keep", where, what)
}

// oneRepositories reads every record of the environment on its own, so that one that can't be read costs only itself.
// The ConfigMap is one that people of the environment can write, so nothing in it is trusted, and only these two texts
// of it are kept: the rest can hold anything, a manifest of values included.
func oneRepositories(where string, data map[string]string) (map[string]deployed, []string) {
	if len(data) > mostRecords {
		return nil, []string{fmt.Sprintf("environment %s: it has more than %d records of repositories, and none is in the file",
			where, mostRecords)}
	}
	var missing []string
	unread := 0
	all := map[string]deployed{}
	for _, name := range slices.Sorted(maps.Keys(data)) {
		var record struct {
			Commit string `json:"commit"`
			Ref    string `json:"ref"`
		}
		bad := json.Unmarshal([]byte(data[name]), &record) != nil ||
			!kube.NamePattern.MatchString(name) ||
			record.Commit != "" && !commitOfGit.MatchString(record.Commit) ||
			len(record.Ref) > 200 || !exact(record.Ref) || strings.ContainsAny(record.Ref, oddInRef) ||
			strings.ContainsFunc(record.Ref, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
		if bad { // neither the value nor what json.Unmarshal says goes in the file: it can hold anything
			if unread++; unread <= mostNamed {
				missing = append(missing,
					fmt.Sprintf("environment %s: the record of repository %q can't be read", where, name))
			}
			continue
		}
		all[name] = deployed{Commit: record.Commit, Ref: record.Ref}
	}
	if unread > mostNamed {
		missing = append(missing,
			fmt.Sprintf("environment %s: and %d more records can't be read", where, unread-mostNamed))
	}
	return all, missing
}

// noSharedVersion is what a backup names when which version of the shared infra was installed isn't to be trusted.
const noSharedVersion = "the version of the shared infra can't be read"

// readShared gives the version of the shared infra, and what is left out of it.
func readShared(k kube.Cluster) (*sharedInfra, []string, error) {
	version, unread, err := sharedVersion(k)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case unread: // which version it is can't be said without printing what the record holds
		return nil, []string{noSharedVersion}, nil
	case version == "": // nothing is installed
		return nil, nil, nil
	case !usableVersion(version):
		return nil, []string{noSharedVersion}, nil
	}
	return &sharedInfra{Version: version}, nil, nil
}

// usableVersion says whether a version of the shared infra is one this version can install.
func usableVersion(version string) bool { return deploy.CheckVersion(version) == nil }

// sharedVersion is the version of the shared infra here. unread says that its record can't be read, which is no error
// of the cluster but nothing to go by either.
func sharedVersion(k kube.Cluster) (version string, unread bool, err error) {
	version, _, err = deploy.SharedRecord(k)
	if errors.Is(err, deploy.ErrSharedRecord) {
		return "", true, nil
	}
	return version, false, err
}
