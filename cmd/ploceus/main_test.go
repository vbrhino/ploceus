package main

import (
	"io"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lifetime"
)

func TestEveryActivityCallsTheDeletionOff(t *testing.T) {
	for name, act := range map[string]func() error{
		"extend":    func() error { return lifetime.Extend(io.Discard, "alpha") },
		"persist":   func() error { return lifetime.Persist(io.Discard, "alpha", true) },
		"unpersist": func() error { return lifetime.Persist(io.Discard, "alpha", false) },
		"create":    func() error { return lifetime.Create(io.Discard, "alpha", "alice", nil) },
		"wake":      func() error { return sleepWake(io.Discard, "alpha", "wake", "", false) },
	} {
		calls := kubetest.Kubectl(t, kubetest.Environment("alice"))
		if err := act(); err != nil || !strings.Contains(calls(), `"delete-at":null`) {
			t.Errorf("%s: err %v\n%s", name, err, calls())
		}
	}
}
