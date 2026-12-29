// Package catalog is the repositories that the server in the cluster lists: a ConfigMap that an admin writes, a key per
// repository, and the public repositories of the organisations of the values or of those that a team chose.
package catalog

import (
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/fetch"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
	"sigs.k8s.io/yaml"
)

// Name is that of the ConfigMap, in ploceus-system.
const Name = "ploceus-catalog"

const namespace = "ploceus-system"

// Only a Secret made as a key of a repository: an entry can't name one that something else put beside them.
var credentialPattern = regexp.MustCompile(`^git-[a-z0-9]([a-z0-9-]{0,50}[a-z0-9])?$`)

// CredentialName says whether a text can be the credential of an entry.
func CredentialName(name string) bool { return credentialPattern.MatchString(name) }

// Entry is one repository.
type Entry struct {
	Name        string `json:"-"`
	Repository  string `json:"repository"`
	Branch      string `json:"branch,omitempty"`
	Credential  string `json:"credential,omitempty"` // a Secret in ploceus-builds; without one the repository is public
	Description string `json:"description,omitempty"`
	Insecure    bool   `json:"insecure,omitempty"` // the address may start with http://
	// Who deploys a repository can read its source: so none, until it names them.
	Teams      []string `json:"teams,omitempty"`
	unreadable bool
	address    string // of one that can't be read: it still takes its repository away from the organisations
	blocker    string // why a repository of an organisation can't be deployed
}

// Allows says whether an environment of this team may get the repository. One without a team never may.
func (e Entry) Allows(team string) bool {
	return team != "" && (slices.Contains(e.Teams, people.All) || slices.Contains(e.Teams, team))
}

// Stored is the ConfigMap as it was read: the text of every entry.
type Stored struct {
	Data    map[string]string
	Missing bool
	version string
}

// Fetch reads the ConfigMap; one that isn't there is no error.
func Fetch(k kube.Cluster) (Stored, error) {
	var cm struct {
		Metadata struct{ ResourceVersion string }
		Data     map[string]string
	}
	err := k.In(namespace).Get(&cm, "configmap", Name)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return Stored{Missing: true}, nil
	}
	return Stored{Data: cm.Data, version: cm.Metadata.ResourceVersion}, err
}

// Write sets these entries on the ConfigMap as it was read; kube.ErrChanged when somebody else wrote since.
func (s Stored) Write(k kube.Cluster, entries map[string]string) error {
	raw, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": s.version}, "data": entries})
	if err != nil {
		return err
	}
	// On stdin: Linux takes no argument over 128 KiB, and the entries can be larger.
	_, err = k.In(namespace).Run(raw, "patch", "configmap", Name, "--type=merge", "--patch-file=/dev/stdin")
	if err != nil && (strings.Contains(err.Error(), "(Conflict)") || strings.Contains(err.Error(), "(NotFound)")) {
		return kube.ErrChanged
	}
	return err
}

// Read gives the repositories by name; none when the ConfigMap isn't there.
func Read(k kube.Cluster) ([]Entry, error) {
	cm, err := Fetch(k)
	if err != nil {
		return nil, err
	}
	entries := []Entry{}
	for _, name := range slices.Sorted(maps.Keys(cm.Data)) {
		entries = append(entries, read(name, cm.Data[name]))
	}
	return entries, nil
}

// read is one key of the ConfigMap.
func read(name, text string) Entry {
	var e Entry
	if err := yaml.UnmarshalStrict([]byte(text), &e); err != nil {
		var lenient struct{ Repository string }
		_ = yaml.Unmarshal([]byte(text), &lenient)
		e = Entry{unreadable: true, address: lenient.Repository}
	}
	e.Name = name
	return e
}

// Problem says why the repository of an entry can't be fetched; nil when nothing is wrong with the entry.
func (e Entry) Problem() error {
	switch {
	case e.blocker != "":
		return errors.New(e.blocker)
	case !kube.NamePattern.MatchString(e.Name):
		return errors.New("a name is lowercase letters, digits and hyphens, at most 40")
	case e.unreadable:
		return errors.New("the entry can't be read: it takes repository, branch, credential, description, insecure and teams, a list")
	case e.Credential != "" && !CredentialName(e.Credential):
		return errors.New("credential is the name of a Secret: git- and then lowercase letters, digits and hyphens")
	}
	if err := fetch.CheckAddress(e.Repository, e.Insecure); err != nil {
		return err
	}
	// An address of a server alone is one that git can use, but it names no repository: such an entry holds every
	// organisation back without saying anything of itself.
	if _, ok := e.addressKey(); !ok {
		return errors.New("the address of the repository names a server but no repository")
	}
	if e.Branch != "" {
		if err := fetch.CheckRef(e.Branch); err != nil {
			return err
		}
	}
	return e.teamsProblem()
}

// teamsProblem never quotes a name: whoever sees the entry for a team of theirs doesn't hear of the others.
func (e Entry) teamsProblem() error {
	switch {
	case len(e.Teams) == 0:
		return errors.New("nobody can deploy it: add teams: [<team>], or teams: [all] for every team")
	case slices.ContainsFunc(e.Teams, func(team string) bool { return !people.TeamName(team) }):
		return errors.New("teams holds a text that can't be the name of a team")
	}
	return nil
}

// Link is the address of the repository, when it is one that a page may show: never one with a password in it.
func (e Entry) Link() string {
	if fetch.CheckAddress(e.Repository, e.Insecure) != nil {
		return ""
	}
	return e.Repository
}
