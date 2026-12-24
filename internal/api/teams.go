package api

// The teams, for the global admins of the server.

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/people"
)

// Team is a team with who has a role in it.
type Team struct {
	Name    string     `json:"name"`
	Members []Teammate `json:"members" doc:"those who are approved or blocked, by name"`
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
		c.there = func(context.Context) (string, error) {
			d, err := s.directory()
			if err != nil {
				return "", err
			}
			if _, known := d.People[person]; !known && r.Action != people.Remove {
				return "", noSuchPerson
			}
			if _, exists := d.Teams[name]; !exists && r.Action != people.Make {
				return "", Problem{http.StatusNotFound, "there is no team " + name}
			}
			return "", nil
		}
		return c, nil
	}
	return r
}

func (s *Service) teams(context.Context, None) ([]Team, error) {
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
	list := []Team{}
	for _, name := range d.TeamNames() {
		team := Team{Name: name, Members: []Teammate{}}
		add := func(roles map[string]string, blocked bool) {
			for key, role := range roles {
				if p := d.People[key]; p.Issuer == settings.Issuer {
					team.Members = append(team.Members, Teammate{key, p.Login, role, blocked})
				}
			}
		}
		add(d.Teams[name].Roles, false)
		add(d.Teams[name].Blocked, true)
		slices.SortFunc(team.Members, func(a, b Teammate) int { return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Key, b.Key)) })
		list = append(list, team)
	}
	return list, nil
}

func (s *Service) changeTeam(action string) func(context.Context, inTeam) (Empty, error) {
	return func(ctx context.Context, in inTeam) (Empty, error) {
		return Empty{}, s.global(ctx, "change of the team", func(by, issuer string) error {
			return s.People.ChangeTeam(people.TeamChange{Action: action, Team: in.Team, Key: in.Person, Login: in.Login, By: by, Issuer: issuer}, time.Now())
		})
	}
}

func (s *Service) removeTeam(ctx context.Context, in inTeamName) (Empty, error) {
	return Empty{}, s.global(ctx, "change of the team", func(by, issuer string) error {
		return s.People.ChangeTeam(people.TeamChange{Action: people.Remove, Team: in.Team, By: by, Issuer: issuer}, time.Now())
	})
}
