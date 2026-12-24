// Package catalog is the repositories that the server in the cluster lists: a ConfigMap that an admin writes, a key per
// repository.
package catalog

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/fetch"
	"github.com/vbrhino/ploceus/internal/kube"
	"sigs.k8s.io/yaml"
)

// Name is that of the ConfigMap, in ploceus-system.
const Name = "ploceus-catalog"

// Only a Secret made as a key of a repository: an entry can't name one that something else put beside them.
var credentialPattern = regexp.MustCompile(`^git-[a-z0-9]([a-z0-9-]{0,50}[a-z0-9])?$`)

// Entry is one repository.
type Entry struct {
	Name        string `json:"-"`
	Repository  string `json:"repository"`
	Branch      string `json:"branch,omitempty"`
	Credential  string `json:"credential,omitempty"` // a Secret in ploceus-builds; without one the repository is public
	Description string `json:"description,omitempty"`
	Insecure    bool   `json:"insecure,omitempty"` // the address may start with http://
	unreadable  bool
}

// Read gives the repositories by name; none when the ConfigMap isn't there.
func Read(k kube.Cluster) ([]Entry, error) {
	var cm struct{ Data map[string]string }
	if err := k.In("ploceus-system").Get(&cm, "configmap", Name); err != nil && !strings.Contains(err.Error(), "NotFound") {
		return nil, err
	}
	entries := []Entry{}
	for _, name := range slices.Sorted(maps.Keys(cm.Data)) {
		var e Entry
		if err := yaml.UnmarshalStrict([]byte(cm.Data[name]), &e); err != nil {
			e = Entry{unreadable: true}
		}
		e.Name = name
		entries = append(entries, e)
	}
	return entries, nil
}

// Problem says why the repository of an entry can't be fetched; nil when nothing is wrong with the entry.
func (e Entry) Problem() error {
	switch {
	case !kube.NamePattern.MatchString(e.Name):
		return errors.New("a name is lowercase letters, digits and hyphens, at most 40")
	case e.unreadable:
		return errors.New("the entry can't be read: it takes repository, branch, credential, description and insecure")
	case e.Credential != "" && !credentialPattern.MatchString(e.Credential):
		return errors.New("credential is the name of a Secret: git- and then lowercase letters, digits and hyphens")
	}
	if err := fetch.CheckAddress(e.Repository, e.Insecure); err != nil {
		return err
	}
	if e.Branch != "" {
		return fetch.CheckRef(e.Branch)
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
