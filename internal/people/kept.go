package people

// What people decided, as plain values, for a backup. Only the data of the objects says it: what a Directory holds
// has the values of the chart merged in, and names that are cut for a terminal.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// KeptPerson is one who is approved or blocked, with the roles that they have, or that would count again.
type KeptPerson struct {
	Admin    bool              `json:"admin,omitempty"`
	Name     string            `json:"name"` // only to read: a person is the provider and the number
	Number   string            `json:"number"`
	Provider string            `json:"provider"`
	State    string            `json:"state"`
	Teams    map[string]string `json:"teams,omitempty"` // by team: the role
}

// KeptTeam is what was decided about a team: what the values of the chart give it isn't in it.
type KeptTeam struct {
	Limits       *Limits `json:"limits,omitempty"`
	Repositories string  `json:"repositories,omitempty"`
}

// unreadableChoice stands in a file for a choice that can't be read: no reader takes it, so it gives nothing.
const unreadableChoice = "?"

// The keys that this version writes. Any other one can be a decision of a later version, so it is named.
var (
	personKeys = []string{"issuer", "subject", "login", "state", "asked", "decided", "by", "team", "sessions"}
	roleKeys   = []string{"role", "by", "at"}
	grantKeys  = []string{"by", "at"}
)

// Kept gives the people by name, the teams by name, and what of them isn't in there: each a sentence that names the
// object and the key, never a value.
func (d Directory) Kept() (kept []KeptPerson, teams map[string]KeptTeam, missing []string) {
	for _, name := range slices.Sorted(maps.Keys(d.skipped)) {
		missing = append(missing, fmt.Sprintf("configmap %s in %s is passed over; ploceus people says why", name, Namespace))
	}
	for _, key := range slices.Sorted(maps.Keys(d.People)) {
		object := "person-" + key
		missing = append(missing, unknownKeys(object, d.data[key], func(name string) bool { return slices.Contains(personKeys, name) })...)
		p := d.People[key]
		switch p.State {
		case Approved, Blocked:
			kept = append(kept, d.keptPerson(p))
		case Waiting, Refused:
		default:
			missing = append(missing, fmt.Sprintf("configmap %s in %s: its state means nothing", object, Namespace))
		}
	}
	slices.SortFunc(kept, func(a, b KeptPerson) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Number, b.Number), strings.Compare(a.Provider, b.Provider))
	})
	for _, key := range slices.Sorted(maps.Keys(d.grants)) {
		missing = append(missing, unknownFields(kindAdmins, key, d.grants[key], grantKeys)...)
	}
	teams = map[string]KeptTeam{}
	for _, name := range d.TeamNames() {
		team, lost := d.Teams[name].kept(teamPrefix + name)
		teams[name], missing = team, append(missing, lost...)
	}
	return kept, teams, missing
}

func (d Directory) keptPerson(p Person) KeptPerson {
	kept := KeptPerson{Admin: d.Admins[p.Key], Name: d.data[p.Key]["login"], Number: p.Subject, Provider: p.Issuer, State: p.State, Teams: map[string]string{}}
	for name, t := range d.Teams {
		if role := cmp.Or(t.Roles[p.Key], t.Blocked[p.Key]); role != "" {
			kept.Teams[name] = role
		}
	}
	return kept
}

// kept is the team of this object, from its entries.
func (t Team) kept(object string) (team KeptTeam, missing []string) {
	missing = unknownKeys(object, t.entries, func(name string) bool {
		return IsKey(name) || name == limitsEntry || name == noLimitEntry || name == catalogEntry
	})
	cannot := func(sentence string, args ...any) {
		missing = append(missing, fmt.Sprintf("configmap %s in %s: ", object, Namespace)+fmt.Sprintf(sentence, args...))
	}
	var limits Limits
	if raw, is := t.entries[limitsEntry]; is {
		var err error
		if limits, err = parseLimits(raw); err != nil {
			limits = Limits{}
			cannot("its %s can't be read", limitsEntry)
		}
	}
	limits.NoLimit = noneOf(t.entries[noLimitEntry], limits)
	for _, name := range strings.Split(t.entries[noLimitEntry], ",") {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(noLimitNames, name) {
			cannot("its %s names a limit that isn't known", noLimitEntry)
			break
		}
	}
	if limits.has(environments) || limits.has(memoryGi) || limits.has(sleepAfter) || len(limits.NoLimit) > 0 {
		team.Limits = &limits
	}
	if raw, is := t.entries[catalogEntry]; is {
		// An unreadable one may hold anything, so not its text: but not nothing, which is the default of the values.
		if t.Choice.Unreadable {
			team.Repositories = unreadableChoice
			cannot("its %s can't be read", catalogEntry)
		} else {
			team.Repositories = raw
		}
	}
	for _, key := range slices.Sorted(maps.Keys(t.entries)) {
		if !IsKey(key) {
			continue
		}
		var entry struct{ Role string }
		if json.Unmarshal([]byte(t.entries[key]), &entry) != nil {
			cannot("entry %s can't be read", key)
			continue
		}
		if entry.Role != Member && entry.Role != TeamAdmin {
			cannot("the role in entry %s means nothing", key)
		}
		missing = append(missing, unknownFields(object, key, t.entries[key], roleKeys)...)
	}
	return team, missing
}

func unknownKeys(object string, data map[string]string, known func(string) bool) (missing []string) {
	for _, key := range slices.Sorted(maps.Keys(data)) {
		if !known(key) {
			missing = append(missing, fmt.Sprintf("configmap %s in %s: key %q isn't known to this version", object, Namespace, key))
		}
	}
	return missing
}

// unknownFields are those of an entry that is a JSON object; one that can't be read is named elsewhere.
func unknownFields(object, key, raw string, known []string) (missing []string) {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(raw), &fields)
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(known, field) {
			missing = append(missing, fmt.Sprintf("configmap %s in %s: entry %s has a field %q that this version doesn't know", object, Namespace, key, field))
		}
	}
	return missing
}
