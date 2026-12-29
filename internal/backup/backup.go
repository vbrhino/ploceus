// Package backup is one plain file with what people decided about an installation, and putting it back. It reads no
// value of a Secret: putting back lists their names.
package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
	"sigs.k8s.io/yaml"
)

// version is that of the form of the file. A new field doesn't raise it, only a change that an older version would read
// wrongly.
const version = 1

const (
	platformNS = "ploceus-system"
	buildsNS   = "ploceus-builds" // where the Secrets of repositories are
)

const head = `# What people decided in Ploceus. It names people; and who changes it decides who gets in where it is put back.
# Not in it: values of Secrets, sessions, what the values of the chart set, the audit log, who waits or was refused,
# variables and data of environments, and whom they are shared with. Environments are only to read: a restore makes none.
`

// foot is the last line: YAML that is cut off can still be read, so without it the file is not whole.
const foot = "# end of the backup\n"

type file struct {
	Backup       header                     `json:"backup"`
	Catalog      map[string]string          `json:"catalog"`
	Environments map[string]environment     `json:"environments,omitempty"`
	People       []people.KeptPerson        `json:"people"`
	Secrets      []string                   `json:"secrets"`
	SharedInfra  *sharedInfra               `json:"sharedInfra,omitempty"`
	Teams        map[string]people.KeptTeam `json:"teams"`
	Times        map[string]string          `json:"times"`
}

type header struct {
	// List is the UID of the namespace of the people: it tells one list of people from another.
	List    string   `json:"list"`
	Made    string   `json:"made"`
	Ploceus string   `json:"ploceus"`
	Version int      `json:"version"`
	Missing []string `json:"missing,omitempty"`
}

// Make reads everything and gives the whole file, with what couldn't be put in it. build is the version of this program.
func Make(k kube.Cluster, build string) (text []byte, missing []string, err error) {
	list, err := listUID(k)
	if err != nil {
		return nil, nil, err
	}
	d, err := people.Read(k)
	if err != nil {
		return nil, nil, err
	}
	f := file{Backup: header{List: list, Ploceus: build, Version: version}, Secrets: []string{}}
	var lost []string
	f.People, f.Teams, f.Backup.Missing = d.Kept()
	if f.People == nil {
		f.People = []people.KeptPerson{}
	}
	for i, p := range f.People {
		if !exact(p.Name) { // only to read, so the person stays
			f.People[i].Name = ""
			f.Backup.Missing = append(f.Backup.Missing, fmt.Sprintf("configmap person-%s in %s: its login holds a character that the file can't keep",
				people.Key(p.Provider, p.Number), people.Namespace))
		}
	}
	if f.Catalog, f.Secrets, lost, err = readCatalog(k); err != nil {
		return nil, nil, err
	}
	f.Backup.Missing = append(f.Backup.Missing, lost...)
	if f.Times, lost, err = readTimes(k); err != nil {
		return nil, nil, err
	}
	f.Backup.Missing = append(f.Backup.Missing, lost...)
	if f.Environments, lost, err = readEnvironments(k, d); err != nil {
		return nil, nil, err
	}
	f.Backup.Missing = append(f.Backup.Missing, lost...)
	if f.SharedInfra, lost, err = readShared(k); err != nil {
		return nil, nil, err
	}
	f.Backup.Missing = append(f.Backup.Missing, lost...)
	f.Backup.Made = k.TimeOrLocal().UTC().Format(time.RFC3339)
	body, err := marshal(f)
	if err != nil {
		return nil, nil, err
	}
	return slices.Concat([]byte(head), body, []byte(foot)), f.Backup.Missing, nil
}

// listUID tells one list of people from another.
func listUID(k kube.Cluster) (string, error) {
	var list kube.Namespace
	if err := k.In("").Get(&list, "namespace", people.Namespace); err != nil {
		return "", err
	}
	if list.Metadata.UID == "" {
		return "", errors.New("namespace " + people.Namespace + " has no UID")
	}
	return list.Metadata.UID, nil
}

// marshal refuses a file that wouldn't be read as what went into it: the library writes some characters so.
func marshal(f file) ([]byte, error) {
	var back file
	body, err := yaml.Marshal(f)
	if err == nil {
		err = yaml.UnmarshalStrict(body, &back)
	}
	// Compared as JSON, where a list or map that is empty and one that is left out are written alike.
	var in, out []byte
	if err == nil {
		in, err = json.Marshal(f)
	}
	if err == nil {
		out, err = json.Marshal(back)
	}
	if err != nil || !bytes.Equal(in, out) {
		return nil, errors.New("there is no backup: a text in the cluster holds a character that the file can't keep")
	}
	return body, nil
}

// exact says whether a text comes back from the file as it went in.
func exact(text string) bool {
	raw, err := yaml.Marshal(map[string]string{"text": text})
	var back map[string]string
	return err == nil && yaml.Unmarshal(raw, &back) == nil && back["text"] == text
}

// readCatalog gives the entries as their text, and the Secrets that they name.
func readCatalog(k kube.Cluster) (entries map[string]string, secrets, missing []string, err error) {
	cm, err := catalog.Fetch(k)
	if err != nil {
		return nil, nil, nil, err
	}
	entries, secrets = map[string]string{}, []string{}
	for _, name := range slices.Sorted(maps.Keys(cm.Data)) {
		text := cm.Data[name]
		e, why := readEntry(text)
		if why != "" {
			missing = append(missing, fmt.Sprintf("entry %q of configmap %s in %s is left out: %s", name, catalog.Name, platformNS, why))
			continue
		}
		entries[name] = text
		if e.Credential != "" {
			secrets = append(secrets, buildsNS+"/"+e.Credential)
		}
	}
	slices.Sort(secrets)
	return entries, slices.Compact(secrets), missing, nil
}

// readEntry reads an entry of the catalog, and says why one can't be in a file or come back from it. The errors of YAML
// and of an address quote what they read, so none is passed on.
func readEntry(text string) (e catalog.Entry, why string) {
	switch {
	case yaml.UnmarshalStrict([]byte(text), &e) != nil:
		why = "it can't be read"
	case holdsUser(text, e.Repository):
		why = "it holds an address with a user or password, or one that looks so or can't be read"
	// Either can be a key that was typed where it doesn't belong.
	case strings.ContainsAny(e.Repository, "?#"):
		why = "its address has a ? or #, which can hold a key"
	case e.Credential != "" && !catalog.CredentialName(e.Credential):
		why = "its credential isn't the name of a Secret: git- and then lowercase letters, digits and hyphens"
	case !exact(text):
		why = "it holds a character that the file can't keep"
	}
	return e, why
}

// userInText is an address with a user anywhere in the text, such as in a comment. A password can hold a /, and then
// looks like a port and a path with an @: that is left out too.
var userInText = regexp.MustCompile(`://([^/\s]*|[^/\s:]*:\S*)@`)

func holdsUser(text, address string) bool {
	if userInText.MatchString(text) {
		return true
	}
	u, err := url.Parse(address)
	// Without a host, what stands before an @ can be a user and password.
	return err != nil || u.User != nil || u.Host == "" && strings.Contains(address, "@")
}

// readTimes gives the times of the policy that were stored, not those that hold.
func readTimes(k kube.Cluster) (times map[string]string, missing []string, err error) {
	stored, err := lifetime.FetchPolicy(k)
	if err != nil {
		return nil, nil, err
	}
	times, unreadable, unknown := stored.Stored()
	for _, name := range unreadable {
		missing = append(missing, fmt.Sprintf("configmap ploceus-policy in %s: %s can't be read", platformNS, name))
	}
	for _, name := range unknown {
		missing = append(missing, fmt.Sprintf("configmap ploceus-policy in %s: key %q isn't known to this version", platformNS, name))
	}
	return times, missing, nil
}
