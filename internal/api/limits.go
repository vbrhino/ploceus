package api

// The limits of a team, and the count of its environments that the server holds everybody to.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

type inLimit struct {
	inTeamName
	Environments *int          `json:"environments,omitempty" doc:"the most environments that the team can have, 0 to 1000; left out: no limit"`
	Shown        people.Limits `json:"shown,omitzero" doc:"the limits that the list showed; left out: none"`
}

func (in inLimit) check() error {
	if err := in.inTeamName.check(); err != nil {
		return err
	}
	if err := (people.Limits{Environments: in.Environments}).Check(); err != nil {
		return Problem{http.StatusBadRequest, err.Error()}
	}
	return nil
}

// limitsInTheLog writes down what the limits become: the log takes only text from a tagged field.
func limitsInTheLog(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		var to struct{ Environments *int }
		if err == nil && json.Unmarshal(body, &to) == nil {
			c.what = "no limit"
			if to.Environments != nil {
				c.what = fmt.Sprintf("environments: %d", *to.Environments)
			}
		}
		return c, err
	}
	return r
}

func (s *Service) limitTeam(ctx context.Context, in inLimit) (Empty, error) {
	return Empty{}, s.asAdmin(ctx, "change of the team", func(by, issuer string) error {
		return s.People.ChangeTeam(ctx, people.TeamChange{Action: people.Limit, Team: in.Team, By: by, Issuer: issuer,
			Limits: people.Limits{Environments: in.Environments}, Shown: in.Shown}, time.Now())
	})
}

// teamEnvironments are the environments of the teams that match, those being deleted too: their pods and volumes are
// still there.
func teamEnvironments(k kube.Cluster, selector string) ([]kube.Namespace, error) {
	var list struct{ Items []kube.Namespace }
	err := k.In("").Get(&list, "namespaces", "-l", selector)
	return list.Items, err
}

// room says why team can't get one more environment. It goes under the lock of the people, on who was read there, so
// that of two who ask for the last place the second counts the first.
func room(k kube.Cluster, d people.Directory, team string) error {
	limits := d.Teams[team].Limits
	switch {
	case limits.Unreadable:
		return Problem{http.StatusConflict, "the limits of team " + team + " can't be read, so it gets nothing new; a global admin sets them anew"}
	case limits.Environments == nil:
		return nil
	}
	list, err := teamEnvironments(k, kube.TeamLabel+"="+team)
	if err != nil {
		fmt.Fprintln(os.Stderr, "the environments of team "+team+" can't be listed:", err)
		return Problem{http.StatusServiceUnavailable, "the environments of team " + team + " can't be counted, so it gets no new one; try again"}
	}
	if len(list) < *limits.Environments {
		return nil
	}
	var going []string
	for _, n := range list {
		if n.Metadata.DeletionTimestamp != nil {
			going = append(going, n.Metadata.Name)
		}
	}
	return Problem{http.StatusConflict, fmt.Sprintf("team %s can't get another environment: it has %d, and its limit is %d; %s",
		team, len(list), *limits.Environments, makingRoom(len(list), *limits.Environments, going))}
}

// makingRoom says what gets a team that has this many under its limit; going are those that are being deleted already.
func makingRoom(has, limit int, going []string) string {
	const raise = "ask a global admin for a higher limit"
	more := has - len(going) - limit + 1 // to delete besides those
	switch {
	case limit == 0:
		return raise
	case more <= 0:
		return "wait, " + strings.Join(going, ", ") + " is being deleted"
	case more == 1:
		return "delete one first, or " + raise
	}
	return fmt.Sprintf("delete %d first, or %s", more, raise)
}

// inUse counts the environments of each team, once for everybody who asks now. A list that fails gives nil: the number
// isn't known then, which isn't the same as none.
func (s *Service) inUse(ctx context.Context) map[string]int {
	counts, err := shared(ctx, s, "team-environments", func(ctx context.Context) (map[string]int, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return nil, err
		}
		list, err := teamEnvironments(k, kube.TeamLabel)
		if err != nil {
			return nil, err
		}
		counts := map[string]int{}
		for _, n := range list {
			counts[n.Metadata.Labels[kube.TeamLabel]]++
		}
		return counts, nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "the environments of the teams can't be counted:", err)
		return nil
	}
	return counts
}

// mayKeep says why who asks, no global admin, keeps nothing in a team whose limits can't be read.
func (s *Service) mayKeep(ctx context.Context, ns string) error {
	if can(ctx, people.RightGlobal, where{}) == nil {
		return nil
	}
	team, err := s.teamOf(context.WithoutCancel(ctx), ns)
	if err != nil {
		return err
	}
	d, err := s.directory()
	if err != nil {
		return err
	}
	if d.Teams[team].Limits.Unreadable {
		return Problem{http.StatusConflict, "the limits of team " + team + " can't be read, so nothing new is kept in it; a global admin sets them anew"}
	}
	return nil
}
