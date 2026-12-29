package backup

// Reading a file that may have been edited by hand, or written by a later version.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/people"
	goyaml "go.yaml.in/yaml/v2"
	"sigs.k8s.io/yaml"
)

// mostBytes is far more than a file of a large installation.
const mostBytes = 8 << 20

// The fields that this version knows, at each level. Any other one is named, and never read as one of these, as the
// reader of JSON would by another case.
var (
	topFields = []string{
		"backup", "catalog", "environments", "people", "secrets", "sharedInfra", "teams", "times",
	}
	headFields   = []string{"list", "made", "ploceus", "version", "missing"}
	envFields    = []string{"closed", "deleteAfter", "keep", "owner", "repositories", "sleepAfter", "team"}
	ownerFields  = []string{"name", "number", "provider"}
	repoFields   = []string{"commit", "ref"}
	sharedFields = []string{"version"}
	personFields = []string{"admin", "name", "number", "provider", "state", "teams"}
	teamFields   = []string{"limits", "repositories"}
	limitFields  = []string{"environments", "memoryGi", "sleepAfter", "deleteAfter", "noLimit"}
)

// backupFile is a file as it was read, with what it says that isn't known.
type backupFile struct {
	file
	doubtPeople map[int]string
	doubtTeams  map[string]bool
	unknown     []string
}

// parse reads a whole file, or none of it.
func parse(text []byte) (backupFile, error) {
	f := backupFile{doubtPeople: map[int]string{}, doubtTeams: map[string]bool{}}
	if len(text) > mostBytes {
		return f, errors.New("the file is larger than 8 MiB: it is no backup of Ploceus")
	}
	lines := strings.Split(strings.TrimRight(string(text), " \t\r\n"), "\n")
	if strings.TrimRight(lines[len(lines)-1], " \t\r") != strings.TrimSpace(foot) {
		return f, fmt.Errorf("the file has no last line %q: it is cut off, or it is no backup", strings.TrimSpace(foot))
	}
	if err := oneDocument(text); err != nil {
		return f, err
	}
	raw, err := yaml.YAMLToJSONStrict(text)
	if err != nil {
		return f, fmt.Errorf("the file can't be read: %w", err)
	}
	var all map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&all); err != nil {
		return f, errors.New("the file is no backup")
	}
	head, is := all["backup"].(map[string]any)
	if !is {
		return f, errors.New("the file has no head \"backup\": it is no backup")
	}
	// Before anything else: a later version may write the rest otherwise.
	number, _ := head["version"].(json.Number)
	switch v, err := number.Int64(); {
	case err != nil || v < 1:
		return f, errors.New("the head of the file has no version")
	case v > version:
		return f, errors.New("the file was made by a newer Ploceus: use that version")
	}
	f.strip(all)
	if raw, err = json.Marshal(all); err != nil {
		return f, err
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&f.file); err != nil {
		return f, fmt.Errorf("the file can't be read: %w", err)
	}
	return f, f.check()
}

// oneDocument refuses a file with a second document: only the first would be read, and the rest passed over.
func oneDocument(text []byte) error {
	d := goyaml.NewDecoder(bytes.NewReader(text))
	var first, second any
	if err := d.Decode(&first); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("the file can't be read: %w", err)
	}
	if err := d.Decode(&second); !errors.Is(err, io.EOF) {
		return errors.New("the file has more than one YAML document, after a line \"---\" or \"...\": it is refused, as only the first would be read")
	}
	return nil
}

// strip takes out what isn't known, and remembers where it was.
func (f *backupFile) strip(all map[string]any) {
	only := func(where string, m map[string]any, known []string) (found bool) {
		for _, name := range slices.Sorted(maps.Keys(m)) {
			if !slices.Contains(known, name) {
				f.unknown = append(f.unknown, fmt.Sprintf("%s: the field %q isn't known to this version", where, name))
				delete(m, name)
				found = true
			}
		}
		return found
	}
	only("the file", all, topFields)
	head, _ := all["backup"].(map[string]any)
	only("backup", head, headFields)
	persons, _ := all["people"].([]any)
	for i, one := range persons {
		if m, is := one.(map[string]any); is && only(fmt.Sprintf("person %d of the file", i+1), m, personFields) {
			f.doubtPeople[i] = "the file says something of them that this version doesn't know"
		}
	}
	teams, _ := all["teams"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(teams)) {
		m, _ := teams[name].(map[string]any)
		limits, _ := m["limits"].(map[string]any)
		of := only("team "+name, m, teamFields)
		if only("the limits of team "+name, limits, limitFields) || of {
			f.doubtTeams[name] = true
		}
	}
	// Of an environment nothing is written, so an unknown field there is only named.
	envs, _ := all["environments"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(envs)) {
		m, _ := envs[name].(map[string]any)
		only("environment "+name, m, envFields)
		o, _ := m["owner"].(map[string]any)
		only("the owner of environment "+name, o, ownerFields)
		repos, _ := m["repositories"].(map[string]any)
		for _, repo := range slices.Sorted(maps.Keys(repos)) {
			r, _ := repos[repo].(map[string]any)
			only("repository "+repo+" of environment "+name, r, repoFields)
		}
	}
	shared, _ := all["sharedInfra"].(map[string]any)
	only("sharedInfra", shared, sharedFields)
}

// check refuses the whole file for what would make somebody else of a person, or a team something else.
func (f *backupFile) check() error {
	if f.Backup.List == "" {
		return errors.New("the head of the file has no list: it doesn't say which list of people it is of")
	}
	for name, t := range f.Teams {
		if !people.TeamName(name) {
			return fmt.Errorf("%q: %s", name, people.TeamNameRule)
		}
		if t.Limits != nil {
			if err := t.Limits.Check(); err != nil {
				return fmt.Errorf("the limits of team %s: %w", name, err)
			}
		}
	}
	seen := map[string]bool{}
	for i, p := range f.People {
		if err := people.CheckAccount(p.Provider, p.Number); err != nil {
			return fmt.Errorf("person %d of the file: %w", i+1, err)
		}
		key := people.Key(p.Provider, p.Number)
		if seen[key] {
			return fmt.Errorf("person %d of the file is in it twice: number %q at %s", i+1, p.Number, p.Provider)
		}
		seen[key] = true
		for name := range p.Teams {
			if _, is := f.Teams[name]; !is {
				return fmt.Errorf("person %d of the file is in team %q, which the file doesn't have", i+1, name)
			}
		}
	}
	return nil
}

// putting is what of the file can be put back, and what is named because it isn't known.
func (f *backupFile) putting(same bool, give []string) (people.Restoring, []string) {
	r := people.Restoring{Same: same, Give: give, Teams: map[string]people.PuttingTeam{}}
	unknown := slices.Clone(f.unknown)
	for _, name := range slices.Sorted(maps.Keys(f.Teams)) {
		t := f.Teams[name]
		r.Teams[name] = people.PuttingTeam{KeptTeam: t, Doubt: f.doubtTeams[name]}
		why := ""
		switch {
		case f.doubtTeams[name]:
			why = "its repositories aren't taken, as something of the team isn't known"
		case t.Repositories == "":
		case people.CheckRepositories(t.Repositories) != nil:
			why = "its repositories can't be read, and aren't taken"
		case name == people.All:
			why = "its repositories aren't taken, as a team of that name can't choose"
		}
		if why != "" {
			unknown = append(unknown, fmt.Sprintf("team %s: %s; made anew, it gets nothing from any organisation until they are chosen", name, why))
		}
	}
	for i, p := range f.People {
		put := people.Putting{KeptPerson: p, Doubt: f.doubtPeople[i]}
		if p.State != people.Approved && p.State != people.Blocked {
			unknown = append(unknown, fmt.Sprintf("person %d of the file: the state %q means nothing", i+1, p.State))
		}
		put.Teams = map[string]string{}
		for _, name := range slices.Sorted(maps.Keys(p.Teams)) {
			if role := p.Teams[name]; role == people.Member || role == people.TeamAdmin {
				put.Teams[name] = role
			} else {
				unknown = append(unknown, fmt.Sprintf("person %d of the file: the role %q in team %s means nothing", i+1, role, name))
			}
		}
		r.People = append(r.People, put)
	}
	return r, unknown
}
