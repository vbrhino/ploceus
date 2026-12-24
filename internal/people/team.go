package people

// Teams: who has which role in one. An object each, so that "one admin remains" is one write.

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// The roles of a team. Any other one gives nothing.
const (
	Member    = "member"
	TeamAdmin = "admin"
)

// The actions on a team, all of a global admin: those that give a role are named after it.
const (
	Make       = "make"
	MakeAdmin  = TeamAdmin
	MakeMember = Member
	Drop       = "drop"
)

const teamPrefix = "team-"

// keyPattern is what a key of a person looks like. Other entries of a team, such as limits, are no entries of people.
var keyPattern = regexp.MustCompile(`^[0-9a-f]{20}$`)

// IsKey says whether a text can be the key of a person.
func IsKey(key string) bool { return keyPattern.MatchString(key) }

// TeamName says whether a team can have this name: it becomes a label, and "all" is to mean everybody.
func TeamName(name string) bool { return kube.NamePattern.MatchString(name) && name != "all" }

// Team is one team at the moment of the directory.
type Team struct {
	Roles   map[string]string // by key, Member or TeamAdmin; only of who is approved
	entries map[string]string // as the object holds them, also those that count for nothing
	version string
}

func (d *Directory) addTeam(o object) {
	name, is := strings.CutPrefix(o.Metadata.Name, teamPrefix)
	if !is || !TeamName(name) {
		d.skip(o.Metadata.Name, "it is no name of a team")
		return
	}
	d.Teams[name] = Team{Roles: map[string]string{}, entries: o.Data, version: o.Metadata.ResourceVersion}
}

// countRoles is done once everybody is read: a role counts only for who is approved.
func (d *Directory) countRoles() {
	for _, name := range slices.Sorted(maps.Keys(d.Teams)) {
		t := d.Teams[name]
		for _, key := range slices.Sorted(maps.Keys(t.entries)) {
			if !IsKey(key) {
				continue
			}
			var entry struct{ Role string }
			if err := json.Unmarshal([]byte(t.entries[key]), &entry); err != nil {
				d.Problems = append(d.Problems, fmt.Sprintf("configmap %s%s in %s: entry %q can't be read, and gives nothing", teamPrefix, name, Namespace, key))
				continue
			}
			if (entry.Role == Member || entry.Role == TeamAdmin) && d.People[key].State == Approved {
				t.Roles[key] = entry.Role
			}
		}
	}
}

// TeamNames are the names of all teams, in order.
func (d Directory) TeamNames() []string { return slices.Sorted(maps.Keys(d.Teams)) }

// Asked is the team that who waits, or was refused, asked for. A team that is gone counts as none.
func (d Directory) Asked(p Person) string {
	if _, is := d.Teams[p.Team]; !is || p.State != Waiting && p.State != Refused {
		return ""
	}
	return p.Team
}

// teamAdmin says whether a team has an admin of the provider, the one with this key apart.
func (d Directory) teamAdmin(team, apart, issuer string) bool {
	for key, role := range d.Teams[team].Roles {
		if key != apart && role == TeamAdmin && d.People[key].Issuer == issuer {
			return true
		}
	}
	return false
}

// Orphaned are the teams that name this person as their admin and have none who counts.
func (d Directory) Orphaned(key, issuer string) []string {
	var names []string
	for _, name := range d.TeamNames() {
		var entry struct{ Role string }
		if json.Unmarshal([]byte(d.Teams[name].entries[key]), &entry) == nil && entry.Role == TeamAdmin && !d.teamAdmin(name, "", issuer) {
			names = append(names, name)
		}
	}
	return names
}

func teamWrite(name string, t Team) Write {
	return Write{Name: teamPrefix + name, Kind: kindTeam, version: t.version}
}

// give writes a role into a team; a team that wasn't read is made.
func give(name string, t Team, key, role, by string, now time.Time) (Write, error) {
	entry, err := json.Marshal(map[string]string{"role": role, "by": by, "at": now.UTC().Format(time.RFC3339)})
	w := teamWrite(name, t)
	w.Fields = map[string]string{key: string(entry)}
	return w, err
}

// leave takes the entries of a person away in every team but one.
func (d Directory) leave(key, but string) []Write {
	var writes []Write
	for _, name := range d.TeamNames() {
		if _, is := d.Teams[name].entries[key]; is && name != but {
			w := teamWrite(name, d.Teams[name])
			w.Null = []string{key}
			writes = append(writes, w)
		}
	}
	return writes
}

// TeamChange is what a global admin does with a team. Key and Login are of the person it is about, as the admin saw them,
// By the key of the admin, and Issuer the provider that signs in now.
type TeamChange struct{ Action, Team, Key, Login, By, Issuer string }

// planTeam decides what an action on a team writes.
func planTeam(d Directory, c TeamChange, now time.Time) ([]Write, error) {
	if !d.admin(c.By, c.Issuer) {
		return nil, Denial(OnlyAdmins)
	}
	t, exists := d.Teams[c.Team]
	switch {
	case !TeamName(c.Team):
		return nil, Denial(fmt.Sprintf("%q is no name for a team", c.Team))
	case c.Action == Make && exists:
		return nil, Denial("there is a team " + c.Team + " already")
	case c.Action != Make && !exists:
		return nil, Denial("there is no team " + c.Team)
	}
	p, known := d.People[c.Key]
	switch {
	case !known:
		return nil, Denial("there is no such person")
	case p.Login != c.Login && !p.Gone(now):
		return nil, Denial(fmt.Sprintf("the name of this account is %s now, not %s; look at the list again", p.Login, c.Login))
	}
	_, in := t.entries[c.Key]
	lastAdmin := t.Roles[c.Key] == TeamAdmin && p.Issuer == c.Issuer && !d.teamAdmin(c.Team, c.Key, c.Issuer)
	switch {
	case c.Action == Drop && !in:
		return nil, Denial(p.Login + " isn't in team " + c.Team)
	case c.Action != Drop && (p.State != Approved || p.Issuer != c.Issuer):
		return nil, Denial(p.Login + " isn't approved, so can't have a role; approve them first")
	case (c.Action == Drop || c.Action == MakeMember) && lastAdmin:
		return nil, Denial(p.Login + " is the only admin of team " + c.Team + "; make somebody else its admin first")
	case c.Action == Drop:
		w := teamWrite(c.Team, t)
		w.Null = []string{c.Key}
		return []Write{w}, nil
	}
	role := c.Action
	if c.Action == Make {
		role = TeamAdmin // whoever is named first
	}
	if t.Roles[c.Key] == role {
		return nil, nil
	}
	w, err := give(c.Team, t, c.Key, role, c.By, now)
	return []Write{w}, err
}

// ChangeTeam makes what a global admin did with a team, when it still can be done.
func ChangeTeam(k kube.Cluster, c TeamChange, now time.Time) error {
	return Change(k, func(d Directory) ([]Write, error) { return planTeam(d, c, now) })
}

// PickTeam sets the team that who waits asks for. wrote is false when nothing had to be written.
func PickTeam(k kube.Cluster, issuer, key, team string, now time.Time) (wrote bool, err error) {
	err = Change(k, func(d Directory) ([]Write, error) {
		wrote = false
		p, known := d.People[key]
		switch {
		case !known || p.Issuer != issuer || p.State != Waiting || p.Gone(now):
			return nil, Denial("you don't wait for an approval; load the page again")
		case !TeamName(team):
			return nil, Denial("there is no such team; pick another one")
		}
		if _, is := d.Teams[team]; !is {
			return nil, Denial("there is no team " + team + "; pick another one")
		}
		if p.Team == team {
			return nil, nil
		}
		wrote = true
		return []Write{{Name: "person-" + key, Kind: kindPerson, version: p.version, Fields: map[string]string{"team": team}}}, nil
	})
	return wrote, err
}
