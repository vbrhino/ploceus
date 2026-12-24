package api

import (
	"context"
	"net/http"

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

// enter runs one request: who, may they, do it. Mux reaches no function of the table without passing here.
func enter(rows []Route, r *http.Request) (any, error) {
	row, run, err := read(rows, r)
	if err != nil {
		return nil, err
	}
	who := Person{Name: r.Header.Get("X-Ploceus-Name")}
	if !kube.NamePattern.MatchString(who.Name) {
		who.Name = "unknown"
	}
	if err := allowed(who, row, r.PathValue("ns")); err != nil {
		return nil, err
	}
	return run(context.WithValue(r.Context(), askedKey{}, asked{who, row}))
}

// allowed is the only place that decides about rights. Until people can log in, whoever gets here may do everything.
// It is a variable for the test that proves that nothing goes around it.
var allowed = func(Person, Route, string) error { return nil }
