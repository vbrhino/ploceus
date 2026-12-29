package api

// The teams of the server: whoever is in one sees it. Global admins change them, and the admins of each who is in it.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
)

// Team is a team with who has a role in it.
type Team struct {
	Name string `json:"name"`
	// Left out when they can't be counted.
	Environments *int          `json:"environments,omitempty" doc:"how many it has, those being deleted too"`
	Limits       people.Limits `json:"limits,omitzero" doc:"what holds for it; left out: no limit"`
	Standard     people.Limits `json:"standard,omitzero" doc:"what the values of the chart give a team that decides nothing itself; left out: nothing"`
	Members      []Teammate    `json:"members" doc:"those who are approved, and for who decides about the team those who are blocked, by name"`
	// The catalog of the team: what it chose, and what it follows without a choice.
	Repositories         []string `json:"repositories,omitempty" doc:"the organisations, and repositories as organisation/name, that the team chose; left out: none of its own"`
	StandardRepositories []string `json:"standardRepositories,omitempty" doc:"the organisations of the values of the chart, which a team without a choice follows; left out: none, or they can't be read"`
	RepositoriesProblem  string   `json:"repositoriesProblem,omitempty" doc:"why the team gets nothing from any organisation: its choice can't be read"`
}

// Teammate is a person in a team.
type Teammate struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Role string `json:"role" enum:"member,admin"`
	// Their role counts for nothing until an unblock.
	Blocked bool `json:"blocked,omitempty"`
}

type inTeamName struct {
	Team string `path:"team" json:"-" audit:"team"`
}

func (in inTeamName) check() error {
	if !people.TeamName(in.Team) {
		return Problem{http.StatusBadRequest, people.TeamNameRule}
	}
	return nil
}

type inTeam struct {
	Team   string `path:"team" json:"-" audit:"team"`
	Person string `json:"person" doc:"the key of the person" audit:"detail"`
	Login  string `json:"login" doc:"the name that the list showed" audit:"what"`
}

func (in inTeam) check() error {
	if err := (inTeamName{in.Team}).check(); err != nil {
		return err
	}
	return inPerson{Key: in.Person}.check()
}

// ofATeam tells whether the person, and the team of an action on one that exists, are there, before anything is written
// down about them.
func (s *Service) ofATeam(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		// The person is in the body, so the field that the log has of it says who.
		name, person := req.PathValue("team"), c.detail
		c.there = func(ctx context.Context) (where, string, error) {
			at := where{Spot: people.Spot{Team: name}}
			d, err := s.directory()
			if err != nil {
				return at, "", err
			}
			// Before whether the person is known: who decides about this team alone hears the same either way.
			if r.Right == people.RightPeople && can(ctx, people.RightPeople, at) == nil && can(ctx, people.RightGlobal, at) != nil && !d.Teams[name].Has(person) {
				return at, "", Problem{http.StatusNotFound, people.NotThere(name)}
			}
			if _, known := d.People[person]; !known && r.Action != people.Remove && r.Action != people.Limit && r.Action != people.Catalog {
				return at, "", noSuchPerson
			}
			if _, exists := d.Teams[name]; !exists && r.Action != people.Make {
				return at, "", Problem{http.StatusNotFound, "there is no team " + name}
			}
			return at, "", nil
		}
		return c, nil
	}
	return r
}

func (s *Service) teams(ctx context.Context, _ None) ([]Team, error) {
	if err := s.onlyHere(); err != nil {
		return nil, err
	}
	settings, err := s.settings()
	if err != nil {
		return nil, err
	}
	d, err := s.directory()
	if err != nil {
		return nil, err
	}
	inUse, standard := s.inUse(ctx), s.standardRepositories(ctx)
	list := []Team{}
	for _, name := range d.TeamNames() {
		at := where{Spot: people.Spot{Team: name}}
		if can(ctx, people.RightCreate, at) != nil { // who has a role in it
			continue
		}
		team := Team{Name: name, Limits: d.Teams[name].Limits, Standard: d.Standard, Members: []Teammate{},
			Repositories: d.Teams[name].Choice.Repositories, StandardRepositories: standard}
		if d.Teams[name].Choice.Unreadable {
			team.RepositoriesProblem = "its choice of repositories can't be read, so it gets nothing from any organisation; choose them anew"
		}
		if inUse != nil {
			n := inUse[name]
			team.Environments = &n
		}
		add := func(roles map[string]string, blocked bool) {
			for key, role := range roles {
				if p := d.People[key]; p.Issuer == settings.Issuer {
					team.Members = append(team.Members, Teammate{key, p.Login, role, blocked})
				}
			}
		}
		add(d.Teams[name].Roles, false)
		if can(ctx, people.RightPeople, at) == nil {
			add(d.Teams[name].Blocked, true)
		}
		slices.SortFunc(team.Members, func(a, b Teammate) int { return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Key, b.Key)) })
		list = append(list, team)
	}
	return list, nil
}

// standardRepositories are the organisations of the values, once for everybody who asks now; none when they can't be read.
func (s *Service) standardRepositories(ctx context.Context) []string {
	standard, err := shared(ctx, s, "standard-repositories", func(ctx context.Context) ([]string, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return nil, err
		}
		data, err := lifetime.Defaults(k)
		if err != nil {
			return nil, err
		}
		return catalog.Standard(data), nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "ploceus-defaults can't be read:", err)
	}
	return standard
}

type inChoice struct {
	inTeamName
	Repositories []string `json:"repositories" doc:"organisations, and repositories as organisation/name; empty: those of the values of the chart"`
	Shown        []string `json:"shown,omitzero" doc:"the own choice that the list showed; left out: none"`
}

func (in inChoice) check() error {
	if err := in.inTeamName.check(); err != nil {
		return err
	}
	if _, err := people.ParseChoice(in.Repositories); err != nil {
		return Problem{http.StatusBadRequest, err.Error()}
	}
	return nil
}

// choiceInput writes down what the choice becomes: the log takes only text from a tagged field.
func choiceInput(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		var to inChoice
		if err := json.Unmarshal(body, &to); err != nil {
			return c, err
		}
		if choice, err := people.ParseChoice(to.Repositories); err == nil {
			c.what = cmp.Or(strings.Join(choice, ", "), "the default")
		}
		return c, nil
	}
	return r
}

func (s *Service) chooseRepositories(ctx context.Context, in inChoice) (Empty, error) {
	err := s.asAdmin(ctx, "change of the team", func(by, issuer string) error {
		return s.People.ChangeTeam(ctx, people.TeamChange{Action: people.Catalog, Team: in.Team, By: by, Issuer: issuer,
			Repositories: in.Repositories, ShownRepositories: in.Shown}, time.Now())
	})
	// The catalog that was kept is of before.
	s.recent.drop()
	return Empty{}, err
}

func (s *Service) changeTeam(action string) func(context.Context, inTeam) (Reach, error) {
	return func(ctx context.Context, in inTeam) (Reach, error) {
		// Only these two take rights away.
		takes := action == people.Drop || action == people.MakeMember
		var was lookedAt
		if takes {
			was = s.lookBefore()
		}
		err := s.asAdmin(ctx, "change of the team", func(by, issuer string) error {
			return s.People.ChangeTeam(ctx, people.TeamChange{Action: action, Team: in.Team, Key: in.Person, Login: in.Login, By: by, Issuer: issuer}, time.Now())
		})
		var r Reach
		if err != nil {
			return r, err
		}
		if !takes {
			_, _ = s.bind(after(ctx), rights.Touched{Key: in.Person}) // nobody lost anything
			return r, nil
		}
		// Who was a member already, or is no member now, loses nothing by being made one.
		if action == people.Drop || was.err != nil || was.d.Teams[in.Team].Roles[in.Person] == people.TeamAdmin {
			r.Left = slices.Clone(unreached)
			s.reach(ctx, &r, was, in.Person, action, in.Team)
		}
		// After what closes their own, so that those lose their binding in the same answer.
		r.Left = append(r.Left, s.taken(ctx, in.Person, stillLets, s.lostBy(was, in.Person, action, in.Team))...)
		return r, nil
	}
}

func (s *Service) removeTeam(ctx context.Context, in inTeamName) (Empty, error) {
	return Empty{}, s.asAdmin(ctx, "change of the team", func(by, issuer string) error {
		return s.People.ChangeTeam(ctx, people.TeamChange{Action: people.Remove, Team: in.Team, By: by, Issuer: issuer}, time.Now())
	})
}
