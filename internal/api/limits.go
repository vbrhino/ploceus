package api

// The limits of a team, and the count of its environments that the server holds everybody to.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	memory "github.com/vbrhino/ploceus/internal/limits"
	"github.com/vbrhino/ploceus/internal/people"
)

type inLimit struct {
	inTeamName
	Environments *int          `json:"environments,omitempty" doc:"the most environments that the team can have, 0 to 1000; left out: the standard, and no limit where there is none"`
	MemoryGi     *int          `json:"memoryGi,omitempty" doc:"the most memory of each environment in Gi, 4 to 1000; left out: the standard, and no limit where there is none"`
	SleepAfter   *string       `json:"sleepAfter,omitempty" doc:"the longest without use before one sleeps, such as 8h or 3d; with deleteAfter left out too: the standard times, and no limit where there are none"`
	DeleteAfter  *string       `json:"deleteAfter,omitempty" doc:"the longest asleep before one is deleted, only with sleepAfter; left out beside sleepAfter: no limit"`
	NoLimit      []string      `json:"noLimit,omitempty" doc:"the limits that the team has none of, whatever the standard: environments, memoryGi and sleepAfter, which stands for both times; none that also has a value"`
	Shown        people.Limits `json:"shown,omitzero" doc:"the limits that the list showed; left out: none"`
}

func (in inLimit) limits() people.Limits {
	l := people.Limits{Environments: in.Environments, MemoryGi: in.MemoryGi, NoLimit: in.NoLimit}
	if in.SleepAfter != nil {
		l.SleepAfter = *in.SleepAfter
	}
	if in.DeleteAfter != nil {
		l.DeleteAfter = *in.DeleteAfter
	}
	return l
}

func (in inLimit) check() error {
	if err := in.inTeamName.check(); err != nil {
		return err
	}
	for i, text := range []*string{in.SleepAfter, in.DeleteAfter} {
		if noPeriod(text) {
			return Problem{http.StatusBadRequest, in.instead(i == 1, *text == "never")}
		}
	}
	if err := in.limits().Check(); err != nil {
		return Problem{http.StatusBadRequest, err.Error()}
	}
	return nil
}

// noPeriod is a time that is given and limits nothing. An empty one would read as left out, and take the limit away.
func noPeriod(text *string) bool { return text != nil && (*text == "never" || *text == "") }

// instead says what to do about a time that is no period. The two are one: deleteAfter needs a sleepAfter, and noLimit
// sleepAfter takes the limit on both away.
func (in inLimit) instead(deleting, never bool) string {
	why := "a limit is a period such as 8h; "
	if never {
		why = "never can't be a limit; "
	}
	if in.SleepAfter != nil && slices.Contains(in.NoLimit, "sleepAfter") {
		return why + "leave sleepAfter and deleteAfter out: sleepAfter in noLimit already takes both limits away"
	}
	if deleting && (in.SleepAfter != nil || slices.Contains(in.NoLimit, "sleepAfter")) {
		return why + "leave deleteAfter out, or empty on the page, and there is no limit on deleting"
	}
	if !deleting && in.DeleteAfter != nil {
		if !noPeriod(in.DeleteAfter) {
			why += "give sleepAfter a time, or "
		}
		why += "leave deleteAfter out, or empty on the page, and "
	}
	switch {
	case never:
		return why + "name sleepAfter in noLimit, or type none on the page, to have no limit on time"
	case deleting:
		return why + "leave it out for the standard, or name sleepAfter in noLimit, which stands for both times"
	case in.DeleteAfter != nil:
		return why + "leave sleepAfter out for the standard, or name it in noLimit"
	}
	return why + "leave it out for the standard, or name it in noLimit"
}

// limitsInput refuses a null, which would read as left out and take that limit away, and writes down what the limits
// become: the log takes only text from a tagged field.
func limitsInput(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		// Matched as the input is, whatever the case of the names.
		var given struct{ Environments, MemoryGi, SleepAfter, DeleteAfter, NoLimit json.RawMessage }
		var to inLimit
		if err := errors.Join(json.Unmarshal(body, &given), json.Unmarshal(body, &to)); err != nil {
			return c, err
		}
		for _, value := range []json.RawMessage{given.Environments, given.MemoryGi, given.SleepAfter, given.DeleteAfter, given.NoLimit} {
			if string(value) == "null" {
				return c, Problem{http.StatusBadRequest, "a limit can't be null; leave it out for the standard, or name it in noLimit, where sleepAfter stands for both times"}
			}
		}
		c.what = inWords(to.limits())
		return c, nil
	}
	return r
}

// inWords is what the log says of a change. A limit that is left out is none of the team's own, which isn't "no limit":
// the values of the chart can give one.
func inWords(l people.Limits) string {
	var set []string
	if l.Environments != nil {
		set = append(set, fmt.Sprintf("environments: %d", *l.Environments))
	}
	if l.MemoryGi != nil {
		set = append(set, fmt.Sprintf("memory: %dGi", *l.MemoryGi))
	}
	if l.SleepAfter != "" {
		set = append(set, "sleep after: "+l.SleepAfter)
	}
	if l.DeleteAfter != "" {
		set = append(set, "delete after: "+l.DeleteAfter)
	}
	for _, none := range []struct{ name, said string }{{"environments", "environments"}, {"memoryGi", "memory"}, {"sleepAfter", "sleep after"}} {
		if slices.Contains(l.NoLimit, none.name) {
			set = append(set, none.said+": no limit")
		}
	}
	return cmp.Or(strings.Join(set, ", "), "none of its own")
}

func (s *Service) limitTeam(ctx context.Context, in inLimit) (Empty, error) {
	return Empty{}, s.asAdmin(ctx, "change of the team", func(by, issuer string) error {
		return s.People.ChangeTeam(ctx, people.TeamChange{Action: people.Limit, Team: in.Team, By: by, Issuer: issuer,
			Limits: in.limits(), Shown: in.Shown}, time.Now())
	})
}

// capMemory gives an environment that was just made whole the memory of its team. It fails nothing: the loop of the
// server writes what didn't get there.
func (s *Service) capMemory(k kube.Cluster, n kube.Namespace) {
	d, err := s.directory()
	if err == nil {
		err = memory.Set(k, n, d)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "the memory limit of "+n.Metadata.Name+" isn't written yet:", err)
	}
}

// memoryUsed is how many bytes of memory limits the containers of each environment have together, asked once for
// everybody. A list that fails gives nil: who is above isn't known then.
func (s *Service) memoryUsed(ctx context.Context) map[string]float64 {
	used, err := shared(ctx, s, "team-memory", func(ctx context.Context) (map[string]float64, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return nil, err
		}
		return memory.Used(k)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "the memory of the environments can't be listed:", err)
		return nil
	}
	return used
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
		return Problem{http.StatusConflict, "the limits of team " + team + " can't be read, so it gets nothing new; " + limits.Remedy()}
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
