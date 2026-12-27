package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Person is who asks: the key and the name of whoever signed in. On a laptop there is no sign-in, and both are empty.
type Person struct {
	Key, Login   string
	State, Since string       // of who isn't approved: their state, and since when they asked
	Actor        people.Actor // as the table takes them: empty of who isn't approved; on a laptop whoever it is may all
}

// asked is what a function of the table needs to know of the request.
type asked struct {
	who         Person
	route       Route // to ask allowed again, for each thing of a list
	host, token string
	place       string // where the request comes from, empty when everybody shares one
}

type (
	askedKey struct{}
	placeKey struct{}
)

// AtPlace says where a request comes from. What one place may ask at once doesn't count against another.
func AtPlace(r *http.Request, place string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), placeKey{}, place))
}

// Log is where the server writes down the changes that are asked for.
type Log interface {
	Begin(audit.Entry) (key string, err error) // when this fails, nothing may change
	End(key string, e audit.Entry)
	Drop(key string, e audit.Entry) error // takes the entry of Begin out again
	Refused(audit.Entry)
	Note(audit.Entry) // of what changes no environment
}

// noLog stands in for a log that the server was not given.
type noLog struct{}

func (noLog) Begin(audit.Entry) (string, error) { return "", errors.New("the server has none") }
func (noLog) End(string, audit.Entry)           {}
func (noLog) Drop(string, audit.Entry) error    { return nil }
func (noLog) Refused(audit.Entry)               {}
func (noLog) Note(audit.Entry)                  {}

// enter runs one request: who, can it be read, where is it, may they, write it down, do it. Mux reaches no function of the
// table without passing here. Without a session nothing is said about what was asked: not even whether it can be read.
func enter(rows []Route, r *http.Request) (any, error) {
	// The strictest of the rows that share a path, before the body says which one is meant.
	need := slices.MinFunc(rows, func(a, b Route) int { return cmp.Compare(a.Who, b.Who) })
	if need.door == nil {
		return nil, Problem{http.StatusServiceUnavailable, "sign-in is off: this server has none"}
	}
	who, refusal := need.door(r, need.Who)
	// Who waits is a stranger: nothing is read, asked of the cluster or written down for them.
	if refusal != nil && (who.Key == "" || who.State == people.Waiting) {
		return nil, refusal
	}
	row, c, err := read(rows, r)
	if err != nil {
		return nil, cmp.Or(refusal, err)
	}
	ns := r.PathValue("ns")
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	place, _ := r.Context().Value(placeKey{}).(string)
	ctx := context.WithValue(r.Context(), askedKey{}, asked{who, row, r.Host, token, place})
	at, wrong := where{ns: ns}, error(nil)
	if refusal == nil || row.log != nil { // for who is refused anyway the place is only asked to write it down
		at, wrong = c.possible(ctx, ns)
	}
	if err := ruling(who, refusal, row, at, wrong, entryOf(who, row, ns, c)); err != nil {
		return nil, err
	}
	// Before the wait for a place that everybody shares, or no more of one person are ever counted than it has places.
	done, err := inProgress(row, entryOf(who, row, ns, c))
	if err != nil {
		return nil, err
	}
	defer done()
	if c.hold != nil {
		release, err := c.hold(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if c.fresh != nil {
		// The wait can have been long: the person, the place and the right are read once more.
		now, refusal := need.door(r, need.Who)
		at, wrong = c.fresh(ctx)
		c.team = at.Team
		if err := ruling(now, refusal, row, at, wrong, entryOf(who, row, ns, c)); err != nil {
			return nil, err
		}
		who = now
		ctx = context.WithValue(ctx, askedKey{}, asked{who, row, r.Host, token, place})
	}
	run := func(ctx context.Context) (any, error) {
		v, err := c.run(ctx)
		if row.Method == http.MethodPost && kube.TimedOut(err) {
			err = notAnswered(err)
		}
		return v, err
	}
	if row.log == nil {
		return run(ctx)
	}
	return logged(ctx, row, entryOf(who, row, ns, c), run)
}

// ruling says why a request goes no further. In this order: the refusal of the door, an error of the place, the right,
// and only then that there is nothing at that place, so that hidden and absent go the same way.
func ruling(who Person, refusal error, row Route, at where, wrong error, entry audit.Entry) error {
	if refusal == nil {
		var p Problem
		if wrong != nil && (!errors.As(wrong, &p) || p.Status != http.StatusNotFound) {
			return wrong
		}
		refusal = allowed(who, row, at)
		if refusal == nil {
			refusal = shut(row, at) // only now: who may not change it hears that first
		}
	}
	if refusal == nil {
		return wrong
	}
	// Only what could happen is written down, or names that lead nowhere push the rest out of the log.
	if row.log != nil && wrong == nil {
		row.log.Refused(entry)
	}
	return refusal
}

// shut refuses what needs an open environment in a closed one.
func shut(row Route, at where) error {
	if row.NeedsOpen && at.closed {
		return Problem{http.StatusConflict, kube.ClosedWhy(at.ns)}
	}
	return nil
}

// possible is what can be told before anything happens: the input, and where what the path names is. A team that the
// request names goes into the log before the one that was found.
func (c *call) possible(ctx context.Context, ns string) (where, error) {
	at := where{ns: ns}
	if c.check != nil {
		if err := c.check(); err != nil {
			return at, err
		}
	}
	if c.there == nil {
		return at, nil
	}
	found, team, err := c.there(ctx)
	found.ns = ns
	c.team = cmp.Or(c.team, team)
	return found, err
}

func entryOf(who Person, row Route, ns string, c call) audit.Entry {
	return audit.Entry{Who: who.Login, ID: who.Key, Checked: who.Key != "", Action: row.Action, Env: ns, Team: c.team, What: c.what, Detail: c.detail}
}

// logged writes the change down before it happens, and how it ended. Never why: errors can hold secrets.
func logged(ctx context.Context, row Route, e audit.Entry, run func(context.Context) (any, error)) (any, error) {
	key, err := row.log.Begin(e)
	if err != nil {
		return nil, Problem{http.StatusServiceUnavailable, "the audit log can't be written, so nothing was changed: " + err.Error()}
	}
	v, err := run(ctx)
	// What only the change itself can tell, such as which version a cancelled Job was of.
	if more, ok := v.(interface{ inLog() string }); ok && more.inLog() != "" {
		e.Detail = more.inLog()
	}
	// Never "refused" once it began: part of the change may be made.
	e.Outcome = "done"
	switch {
	case isUnanswered(err): // not known: it stays "asked"
		e.Outcome = "asked"
	case err != nil:
		e.Outcome = "failed"
	}
	// Who gets no turn changed nothing and can ask over and over: a later entry within the hour is taken out again, so
	// that they can't push the rest out of the log. One that can't be taken out ends like every other.
	if errors.Is(err, tooMany) && row.turnedAway.again(e.ID) && row.log.Drop(key, e) == nil {
		return v, err
	}
	row.log.End(key, e)
	return v, err
}

// inProgress counts a change among those of its person until done. One too many goes to the output only: an entry in the
// ring for each would let one person move it on.
func inProgress(row Route, e audit.Entry) (done func(), err error) {
	done, ok := row.running.take(e.ID)
	if !ok {
		row.log.Note(audit.Entry{Who: e.Who, ID: e.ID, Checked: e.Checked, Action: "change", Env: e.Env, Team: e.Team,
			What: e.Action, Detail: "too many in progress", Outcome: "refused"})
		return nil, tooManyRunning
	}
	return done, nil
}

// changesAtOnce is how many changes of one person are in progress at once, so that one can't move the log on.
const changesAtOnce = 20

var tooManyRunning = Problem{http.StatusTooManyRequests,
	fmt.Sprintf("you have %d changes in progress, the most at once; try again when one has ended", changesAtOnce)}

// running counts the changes in progress of each person, by their key. The zero value is ready; nil counts none.
type running struct {
	mu sync.Mutex
	of map[string]int
}

// take gives a place to a change of who, when there is one left. done gives it back. Who has no key has no limit.
func (p *running) take(who string) (done func(), ok bool) {
	if p == nil || who == "" {
		return func() {}, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.of[who] >= changesAtOnce {
		return nil, false
	}
	if p.of == nil {
		p.of = map[string]int{}
	}
	p.of[who]++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.of[who]--; p.of[who] == 0 {
			delete(p.of, who)
		}
	}, true
}

// lately says who was counted within the last hour. The zero value is ready.
type lately struct {
	mu sync.Mutex
	at map[string]time.Time
}

// again says whether this person was counted within the hour; who wasn't is from now.
func (l *lately) again(who string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(l.at, func(_ string, at time.Time) bool { return now.Sub(at) >= time.Hour })
	if _, counted := l.at[who]; counted {
		return true
	}
	if l.at == nil {
		l.at = map[string]time.Time{}
	}
	l.at[who] = now
	return false
}

// where is the place of what a request is about.
type where struct {
	ns     string
	owner  string // the name on the label, for a refusal
	person bool   // it is somebody who asks to be let in, not a team or an environment
	closed bool   // the environment is closed
	cleans bool   // its clean-up began: what somebody left there ends
	people.Spot
}

// whereIs reads the place of an environment. A namespace that is none has no person and no team.
func whereIs(n kube.Namespace) where {
	at := where{ns: n.Metadata.Name}
	if n.Managed() {
		at.closed, at.cleans = n.Closed(), clean.Started(n)
		labels := n.Metadata.Labels
		at.owner, at.Spot = labels[kube.OwnerLabel], people.SpotOf(labels[kube.PersonLabel], labels[kube.TeamLabel], n.Metadata.Annotations[kube.SharedAnnotation])
	}
	return at
}

// allowed is the only place that decides about rights, for a request and for each thing that it gives. It is a variable
// for the test that proves that nothing goes around it.
var allowed = func(who Person, row Route, at where) error {
	switch row.Right {
	case people.RightSee, people.RightChange, people.RightOwn, people.RightTimes:
		// Who may not see an environment hears the same about every one that they ask for, also one that isn't there.
		if !people.May(who.Actor, people.RightSee, at.Spot) {
			return noEnvironment(at.ns)
		}
	}
	if people.May(who.Actor, row.Right, at.Spot) {
		return nil
	}
	// An admin of another team hears of somebody what they hear of a key that nobody has.
	if row.Right == people.RightPeople && at.person && people.May(who.Actor, people.RightPeopleList, at.Spot) {
		return noSuchPerson
	}
	return Problem{http.StatusForbidden, whyNot(row.Right, at)}
}

// whyNot says whom to ask.
func whyNot(right people.Right, at where) string {
	switch right {
	case people.RightCreate:
		return people.NotInTeam(at.Team)
	case people.RightChange:
		return "environment " + at.ns + " is of " + at.owner + ": ask them to share it with you, or an admin of team " + at.Team
	case people.RightOwn:
		return "only the owner of environment " + at.ns + " and the admins of team " + at.Team + " may do that"
	case people.RightTimes:
		return "only an admin of team " + at.Team + " decides when environment " + at.ns + " sleeps and is deleted, and whether it is kept"
	case people.RightPeople:
		return people.OnlyAdminsOrTeam
	case people.RightPeopleList:
		return "only admins may see who is let in"
	case people.RightNone:
		return "nobody may do that"
	}
	return people.OnlyAdmins
}

// can asks allowed about one thing that a request gives, or one thing more.
func can(ctx context.Context, right people.Right, at where) error {
	a, _ := ctx.Value(askedKey{}).(asked)
	row := a.route
	row.Right = right
	return allowed(a.who, row, at)
}
