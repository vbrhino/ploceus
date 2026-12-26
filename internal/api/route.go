// Package api is what the web UI asks: every path, its input and its answer, and the functions behind them.
package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Route is one thing that can be asked. The mux and docs/api.md go by the list of these.
type Route struct {
	Method, Path string
	Action       string       // only for POST: the field "action" of the body
	About        string       // one sentence, for docs/api.md
	Changes      bool         // changes something
	Laptop       bool         // needs the machine of the person who asks
	Who          Access       // of the server: who may ask. Left out, an approved person
	Right        people.Right // what it takes; a row without one is refused
	NeedsOpen    bool         // refused while the environment is closed, which is no matter of rights
	door         func(*http.Request, Access) (Person, error)
	in, out      reflect.Type
	read         func(r *http.Request, body json.RawMessage) (call, error)
	log          Log // of a change on the server; nil where nothing is written down
	turnedAway   *lately
	running      *running // the changes in progress of each person
}

// call is a route with its input read, ready to run.
type call struct {
	check func() error // of the input, without asking the cluster; may be nil
	// there says where what the path names is, and the team it found for the audit log; may be nil. A thing that isn't
	// there is a Problem 404.
	there func(context.Context) (at where, team string, err error)
	// fresh reads the place of a change of an environment once more, when it has its turn; may be nil.
	fresh              func(context.Context) (where, error)
	hold               func(context.Context) (release func(), err error) // waits for its turn; may be nil
	run                func(context.Context) (any, error)
	what, team, detail string // for the audit log: the fields of the input that are tagged so
}

// route ties a function to a path. In says with its tags where a field comes from: path, query or the body (json).
// A field from the path or the query has json:"-", so the body can't set it.
func route[In, Out any](r Route, run func(context.Context, In) (Out, error)) Route {
	r.in, r.out = reflect.TypeFor[In](), reflect.TypeFor[Out]()
	required := SchemaOf(r.in)["required"].([]string)
	post := r.Method == http.MethodPost
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		var in In
		if post {
			if err := Decode(body, &in, required); err != nil {
				return call{}, err
			}
		}
		fill(reflect.ValueOf(&in).Elem(), req)
		c := call{run: func(ctx context.Context) (any, error) { return run(ctx, in) }}
		if checked, ok := any(in).(interface{ check() error }); ok {
			c.check = checked.check
		}
		c.what, c.team, c.detail = tagged(reflect.ValueOf(in))
		return c, nil
	}
	return r
}

// tagged gives the fields that may stand in the audit log. A field without the tag never does.
func tagged(in reflect.Value) (what, team, detail string) {
	for _, f := range reflect.VisibleFields(in.Type()) {
		switch f.Tag.Get("audit") {
		case "what":
			what = in.FieldByIndex(f.Index).String()
		case "team":
			team = in.FieldByIndex(f.Index).String()
		case "detail":
			detail = in.FieldByIndex(f.Index).String()
		}
	}
	return what, team, detail
}

// fill sets the fields that come from the path and the query. A number that isn't one counts as 0.
func fill(in reflect.Value, r *http.Request) {
	for _, f := range reflect.VisibleFields(in.Type()) {
		var text string
		if name := f.Tag.Get("path"); name != "" {
			text = r.PathValue(name)
		} else if name := f.Tag.Get("query"); name != "" {
			text = r.URL.Query().Get(name)
		} else {
			continue
		}
		if f.Type.Kind() == reflect.Int {
			n, _ := strconv.Atoi(text)
			in.FieldByIndex(f.Index).SetInt(int64(n))
		} else {
			in.FieldByIndex(f.Index).SetString(text)
		}
	}
}

// Mux serves the routes. Rows with the same method and path share a handler, which picks one by the action.
func Mux(routes []Route) *http.ServeMux {
	rows := map[string][]Route{}
	for _, r := range routes {
		pattern := r.Method + " " + r.Path
		rows[pattern] = append(rows[pattern], r)
	}
	mux := http.NewServeMux()
	for pattern, same := range rows {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store") // a session and what it may see belong to nobody who comes later
			v, err := enter(same, r)
			reply(w, v, err)
		})
	}
	return mux
}

// read picks the row a request is for, and reads its input.
func read(rows []Route, r *http.Request) (Route, call, error) {
	if r.Method != http.MethodPost {
		c, err := rows[0].read(r, nil)
		return rows[0], c, err
	}
	invalid := Problem{http.StatusBadRequest, "invalid request"}
	if ns := r.PathValue("ns"); ns != "" && !kube.EnvironmentName(ns) {
		return Route{}, call{}, invalid
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	var body map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &body) != nil {
		return Route{}, call{}, invalid
	}
	var action string
	_ = json.Unmarshal(body["action"], &action)
	i := slices.IndexFunc(rows, func(row Route) bool { return row.Action == action })
	if i < 0 {
		return Route{}, call{}, Problem{http.StatusBadRequest, "unknown action"}
	}
	delete(body, "action")
	if raw, err = json.Marshal(body); err != nil {
		return Route{}, call{}, invalid
	}
	c, err := rows[i].read(r, raw)
	return rows[i], c, err
}
