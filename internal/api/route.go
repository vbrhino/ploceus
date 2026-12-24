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
)

// Route is one thing that can be asked. The mux and docs/api.md go by the list of these.
type Route struct {
	Method, Path string
	Action       string // only for POST: the field "action" of the body
	About        string // one sentence, for docs/api.md
	Changes      bool   // changes something
	Laptop       bool   // needs the machine of the person who asks
	in, out      reflect.Type
	read         func(r *http.Request, body json.RawMessage) (call, error)
}

// call is a route with its input read, ready to run.
type call func(context.Context) (any, error)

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
				return nil, err
			}
		}
		fill(reflect.ValueOf(&in).Elem(), req)
		return func(ctx context.Context) (any, error) { return run(ctx, in) }, nil
	}
	return r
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
			v, err := enter(same, r)
			reply(w, v, err)
		})
	}
	return mux
}

// read picks the row a request is for, and reads its input.
func read(rows []Route, r *http.Request) (Route, call, error) {
	if r.Method != http.MethodPost {
		run, err := rows[0].read(r, nil)
		return rows[0], run, err
	}
	invalid := Problem{http.StatusBadRequest, "invalid request"}
	if ns := r.PathValue("ns"); ns != "" && !kube.EnvironmentName(ns) {
		return Route{}, nil, invalid
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	var body map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &body) != nil {
		return Route{}, nil, invalid
	}
	var action string
	_ = json.Unmarshal(body["action"], &action)
	i := slices.IndexFunc(rows, func(row Route) bool { return row.Action == action })
	if i < 0 {
		return Route{}, nil, Problem{http.StatusBadRequest, "unknown action"}
	}
	delete(body, "action")
	if raw, err = json.Marshal(body); err != nil {
		return Route{}, nil, invalid
	}
	run, err := rows[i].read(r, raw)
	return rows[i], run, err
}
