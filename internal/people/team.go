package people

// Teams: who has which role in one. An object each, so that "one admin remains" is one write.

import (
	"context"
	"encoding/json"
	"errors"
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

// The actions on a team: to make, to remove and to limit one is up to global admins, the rest also to an admin of the
// team. Those that give a role are named after it.
const (
	Make       = "make"
	MakeAdmin  = TeamAdmin
	MakeMember = Member
	Drop       = "drop"
	Remove     = "remove"
	Limit      = "limit"
	Catalog    = "catalog"
)

// All is no name of a new team: in the teams of an entry of the catalog it means every team.
const All = "all"

const teamPrefix = "team-"

// keyPattern is what a key of a person looks like. Other entries of a team, such as limits, are no entries of people.
var keyPattern = regexp.MustCompile(`^[0-9a-f]{20}$`)

// IsKey says whether a text can be the key of a person.
func IsKey(key string) bool { return keyPattern.MatchString(key) }

// TeamNameRule says what TeamName takes.
const TeamNameRule = `a team has a name of lowercase letters, digits and hyphens, at most 40`

// TeamName says whether this can be the name of a team: it becomes a label.
func TeamName(name string) bool { return kube.NamePattern.MatchString(name) }

// Team is one team at the moment of the directory.
type Team struct {
	Roles   map[string]string // by key, Member or TeamAdmin; only of who is approved
	Blocked map[string]string // the roles of who is blocked, which count again after an unblock
	Limits  Limits
	Choice  Choice
	entries map[string]string // as the object holds them, also those that count for nothing
	version string
}

// Has says whether the team holds an entry for this key, also one that counts for nothing.
func (t Team) Has(key string) bool {
	for _, entries := range []map[string]string{t.entries, t.Roles, t.Blocked} {
		if _, is := entries[key]; is {
			return true
		}
	}
	return false
}

func (d *Directory) addTeam(o object) {
	name, is := strings.CutPrefix(o.Metadata.Name, teamPrefix)
	if !is || !TeamName(name) {
		d.skip(o.Metadata.Name, "it is no name of a team")
		return
	}
	t := Team{Roles: map[string]string{}, Blocked: map[string]string{}, entries: o.Data, version: o.Metadata.ResourceVersion}
	var err error
	if raw, is := o.Data[limitsEntry]; is {
		t.Limits, err = parseLimits(raw)
	}
	if err != nil {
		// Not in unread: that would stop the clean-up of who is blocked or out of the team.
		d.Problems = append(d.Problems, fmt.Sprintf("configmap %s%s in %s: its limits can't be read, so it gets nothing new: %v", teamPrefix, name, Namespace, err))
		t.Limits = Limits{Unreadable: true}
	}
	// Also beside limits that can't be read: else saving those anew would take away what was chosen here.
	t.Limits.NoLimit = noneOf(o.Data[noLimitEntry], t.Limits)
	if raw, is := o.Data[catalogEntry]; is {
		t.Choice, err = readChoice(raw)
		if name == All {
			t.Choice, err = Choice{Unreadable: true}, errors.New(`a team that is called "all" can't choose`)
		}
		if t.Choice.Unreadable {
			// Not in unread either: who may deploy what says nothing about who is in the team.
			d.Problems = append(d.Problems, fmt.Sprintf("configmap %s%s in %s: its repositories can't be read, so it gets nothing from any organisation: %v", teamPrefix, name, Namespace, err))
		}
	}
	d.Teams[name] = t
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
				d.unread[name] = true
				continue
			}
			if entry.Role != Member && entry.Role != TeamAdmin {
				continue
			}
			switch d.People[key].State {
			case Approved:
				t.Roles[key] = entry.Role
			case Blocked:
				t.Blocked[key] = entry.Role
			}
		}
	}
}

// MayMake says why the person with this key can't make an environment in a team: for want of the right it is NoRight. A
// person who isn't approved, or of another provider, is ErrNotApproved.
func (d Directory) MayMake(key, team, issuer string) error {
	a := d.Actor(key, issuer)
	if a.Key == "" {
		return ErrNotApproved
	}
	switch _, exists := d.Teams[team]; {
	case !exists:
		return Denial("there is no team " + team + "; pick another one")
	case !May(a, RightCreate, Spot{Team: team}):
		return NoRight(NotInTeam(team))
	}
	return nil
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

// TeamChange is what an admin does with a team. Key and Login are of the person it is about, as the admin saw them,
// By the key of the admin, and Issuer the provider that signs in now. A removal is about no person, and nor are limits:
// Limits are those to set, Shown those that the admin saw. Repositories and ShownRepositories are the same of a choice.
type TeamChange struct {
	Action, Team, Key, Login, By, Issuer string
	Limits, Shown                        Limits
	Repositories, ShownRepositories      []string
	environments                         []string // of the team, read inside the lock: see usedBy
	going                                bool     // every one of them is being deleted
}

// mayChange says why who asks may not make this change of the team. An admin of the team who is no global one can only
// change who is in it already: that comes before anything about the person, such as their name, is told.
func (d Directory) mayChange(c TeamChange, t Team) error {
	a := d.Actor(c.By, c.Issuer)
	switch {
	case c.Action == Make || c.Action == Remove || c.Action == Limit:
		if !May(a, RightGlobal, Spot{}) {
			return Denial(OnlyAdmins)
		}
	case c.Action == Catalog: // about the team, not about a person
		if !May(a, RightCatalog, Spot{Team: c.Team}) {
			return NoRight(OnlyAdminsOrTeam)
		}
	case !May(a, RightPeople, Spot{Team: c.Team}):
		return NoRight(OnlyAdminsOrTeam)
	case !May(a, RightGlobal, Spot{}) && !t.Has(c.Key):
		return NoPerson(NotThere(c.Team))
	}
	return nil
}

// nameFor says why the action can't be about a team of this name.
func nameFor(c TeamChange, exists bool) error {
	switch {
	case !TeamName(c.Team):
		return Denial(fmt.Sprintf("%q: %s", c.Team, TeamNameRule))
	// Only here: a team of that name that is there is read, changed and removed like any other.
	case c.Action == Make && c.Team == All:
		return Denial(`no new team is called "` + All + `": in the catalog that means every team`)
	case c.Action == Make && exists:
		return Denial("there is a team " + c.Team + " already")
	case c.Action != Make && !exists:
		return Denial("there is no team " + c.Team)
	}
	return nil
}

// planTeam decides what an action on a team writes.
func planTeam(d Directory, c TeamChange, now time.Time) ([]Write, error) {
	t, exists := d.Teams[c.Team]
	if err := d.mayChange(c, t); err != nil {
		return nil, err
	}
	if err := nameFor(c, exists); err != nil {
		return nil, err
	}
	switch {
	case c.Action == Remove:
		return removeTeam(c, t)
	case c.Action == Limit:
		return limitTeam(c, t, now)
	case c.Action == Catalog:
		return chooseTeam(c, t)
	case c.Action == Make && len(c.environments) > 0:
		// Only a team that was lost leaves these: with one admin in it again, their owners would be out of it.
		return nil, Denial(fmt.Sprintf("team %s was lost, but open environments still belong to it: %s; "+
			"making it anew would clean them up. Clean them up first, or ask a cluster admin to restore configmap team-%s in %s",
			c.Team, strings.Join(c.environments, ", "), c.Team, Namespace))
	}
	p, known := d.People[c.Key]
	switch {
	case !known:
		return nil, Denial(NoSuchPerson)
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

// removeTeam keeps a team that has environments, one that is being deleted too: they would belong to nothing.
func removeTeam(c TeamChange, t Team) ([]Write, error) {
	if len(c.environments) > 0 {
		advice := "delete them first"
		if c.going {
			advice = "they are being deleted: wait and try again"
		}
		return nil, Denial(fmt.Sprintf("team %s has environments, so it stays: %s; %s", c.Team, strings.Join(c.environments, ", "), advice))
	}
	w := teamWrite(c.Team, t)
	w.remove = true
	return []Write{w}, nil
}

// ChangeTeam makes what an admin did with a team, when it still can be done.
func ChangeTeam(ctx context.Context, k kube.Cluster, c TeamChange, now time.Time) error {
	by := For(c.By)
	if c.Action == Drop || c.Action == MakeMember {
		by = by.First()
	}
	return Change(ctx, k, by, func(d Directory) ([]Write, error) {
		// Inside the lock, and again on a conflict: no environment is made in the team meanwhile.
		if (c.Action == Remove || c.Action == Make) && TeamName(c.Team) {
			var list struct{ Items []kube.Namespace }
			if err := k.In("").Get(&list, "namespaces", "-l", kube.TeamLabel+"="+c.Team); err != nil {
				return nil, fmt.Errorf("the environments of the team can't be listed: %w", err)
			}
			c.environments, c.going = nil, true
			made := d.with(c.Team, c.Key)
			for _, n := range list.Items {
				if c.Action == Make && made.Closes(c.Issuer, n) == "" {
					continue
				}
				c.environments = append(c.environments, n.Metadata.Name)
				c.going = c.going && n.Metadata.DeletionTimestamp != nil
			}
		}
		return planTeam(d, c, now)
	})
}

// with is the directory as it would be after the team is made with this admin and nobody else.
func (d Directory) with(team, admin string) Directory {
	d.Teams = maps.Clone(d.Teams)
	if d.Teams == nil {
		d.Teams = map[string]Team{}
	}
	d.Teams[team] = Team{Roles: map[string]string{admin: TeamAdmin}}
	return d
}

// PickTeam sets the team that who waits asks for. wrote is false when nothing had to be written.
func PickTeam(ctx context.Context, k kube.Cluster, issuer, key, team string, now time.Time) (wrote bool, err error) {
	err = Change(ctx, k, For(key), func(d Directory) ([]Write, error) {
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
