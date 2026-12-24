package api

import (
	"encoding/json"
	"errors"
	"net/http"
)

// Problem is an error that knows its status. Every other error is answered with 502.
type Problem struct {
	Status int
	Text   string
}

func (p Problem) Error() string { return p.Text }

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		status := http.StatusBadGateway
		var p Problem
		if errors.As(err, &p) {
			status = p.Status
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
