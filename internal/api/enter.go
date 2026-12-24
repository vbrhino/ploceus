package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/people"
)

// Person is who asks: the key and the name of whoever signed in. On a laptop there is no sign-in, and both are empty.
type Person struct {
	Key, Login   string
	State, Since string // of who isn't approved: their state, and since when they asked
	Admin        bool   // a global admin; on a laptop whoever it is
}

// asked is what a function of the table needs to know of the request.
type asked struct {
	who         Person
	route       Route // to ask allowed again, for each thing of a list
	host, token string
}

type askedKey struct{}

// Log is where the server writes down the changes that are asked for.
type Log interface {
	Begin(audit.Entry) (key string, err error) // when this fails, nothing may change
	End(key string, e audit.Entry)
	Refused(audit.Entry)
	Note(audit.Entry) // of what changes no environment
}

// noLog stands in for a log that the server was not given.
type noLog struct{}

func (noLog) Begin(audit.Entry) (string, error) { return "", errors.New("the server has none") }
func (noLog) End(string, audit.Entry)           {}
func (noLog) Refused(audit.Entry)               {}
func (noLog) Note(audit.Entry)                  {}

// enter runs one request: who, may they, can it happen, write it down, do it. Mux reaches no function of the table
// without passing here. Without a session nothing is said about what was asked: not even whether it can be read.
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
	ctx := context.WithValue(r.Context(), askedKey{}, asked{who, row, r.Host, token})
	if refusal == nil {
		refusal = allowed(who, row, ns)
	}
	if refusal != nil {
		// Only what could happen is written down, or names that lead nowhere push the rest out of the log.
		if row.log != nil && c.possible(ctx) == nil {
			row.log.Refused(entryOf(who, row, ns, c))
		}
		return nil, refusal
	}
	if err := c.possible(ctx); err != nil {
		return nil, err
	}
	if c.hold != nil {
		release, err := c.hold(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if row.log == nil {
		return c.run(ctx)
	}
	return logged(ctx, row.log, entryOf(who, row, ns, c), c.run)
}

// possible is what can be told before anything happens: the input, and whether what the path names is there. A team that
// the request names goes before the one that was found.
func (c *call) possible(ctx context.Context) error {
	if c.check != nil {
		if err := c.check(); err != nil {
			return err
		}
	}
	if c.there != nil {
		found, err := c.there(ctx)
		c.team = cmp.Or(c.team, found)
		return err
	}
	return nil
}

func entryOf(who Person, row Route, ns string, c call) audit.Entry {
	return audit.Entry{Who: who.Login, ID: who.Key, Checked: who.Key != "", Action: row.Action, Env: ns, Team: c.team, What: c.what, Detail: c.detail}
}

// logged writes the change down before it happens, and how it ended. Never why: errors can hold secrets.
func logged(ctx context.Context, log Log, e audit.Entry, run func(context.Context) (any, error)) (any, error) {
	key, err := log.Begin(e)
	if err != nil {
		return nil, Problem{http.StatusServiceUnavailable, "the audit log can't be written, so nothing was changed: " + err.Error()}
	}
	v, err := run(ctx)
	// Never "refused" once it began: part of the change may be made.
	e.Outcome = "done"
	if err != nil {
		e.Outcome = "failed"
	}
	log.End(key, e)
	return v, err
}

// allowed is the only place that decides about rights. Whoever the door let in may do everything, apart from what takes
// a global admin. It is a variable for the test that proves that nothing goes around it.
var allowed = func(who Person, row Route, _ string) error {
	if row.GlobalAdmin && !who.Admin {
		return Problem{http.StatusForbidden, people.OnlyAdmins}
	}
	return nil
}
