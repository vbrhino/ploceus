package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
)

// Person is who asks, as far as anybody knows.
type Person struct {
	Name    string
	Checked bool // false until people can log in: then the name is only what the page says
}

// asked is what a function of the table needs to ask allowed again, for each thing of a list.
type asked struct {
	who   Person
	route Route
}

type askedKey struct{}

// Log is where the server writes down the changes that are asked for.
type Log interface {
	Begin(audit.Entry) (key string, err error) // when this fails, nothing may change
	End(key string, e audit.Entry)
	Refused(audit.Entry)
}

// noLog stands in for a log that the server was not given.
type noLog struct{}

func (noLog) Begin(audit.Entry) (string, error) { return "", errors.New("the server has none") }
func (noLog) End(string, audit.Entry)           {}
func (noLog) Refused(audit.Entry)               {}

// enter runs one request: who, may they, can it happen, write it down, do it. Mux reaches no function of the table
// without passing here.
func enter(rows []Route, r *http.Request) (any, error) {
	row, c, err := read(rows, r)
	if err != nil {
		return nil, err
	}
	who := Person{Name: r.Header.Get("X-Ploceus-Name")}
	if !kube.NamePattern.MatchString(who.Name) {
		who.Name = "unknown"
	}
	ns := r.PathValue("ns")
	ctx := context.WithValue(r.Context(), askedKey{}, asked{who, row})
	if refusal := allowed(who, row, ns); refusal != nil {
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

// possible is what can be told before anything happens: the input, and whether the environment is there.
func (c call) possible(ctx context.Context) error {
	if c.check != nil {
		if err := c.check(); err != nil {
			return err
		}
	}
	if c.there != nil {
		return c.there(ctx)
	}
	return nil
}

func entryOf(who Person, row Route, ns string, c call) audit.Entry {
	return audit.Entry{Who: who.Name, Checked: who.Checked, Action: row.Action, Env: ns, What: c.what, Detail: c.detail}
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

// allowed is the only place that decides about rights. Until people can log in, whoever gets here may do everything.
// It is a variable for the test that proves that nothing goes around it.
var allowed = func(Person, Route, string) error { return nil }
