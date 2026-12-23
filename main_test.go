package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lifetime"
)

func TestManifest(t *testing.T) {
	read := func(text string) *manifest {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "ploceus.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := read("name: a"); m.infra != nil || len(m.issues) > 0 {
		t.Errorf("no infra section must stay unknown, got %+v %v", m.infra, m.issues)
	}
	if m := read("infra: {needs: []}"); m.infra == nil || len(m.infra.Needs) != 0 || len(m.issues) > 0 {
		t.Errorf("empty needs must be an explicit choice, got %+v %v", m.infra, m.issues)
	}
	for text, want := range map[string]string{
		"infra: {version: 1.0.0}":             "infra has no needs",
		"infra: {needs: [a], extra: 1}":       "extra",
		"infra: {needs: [a], version: 'x;y'}": "invalid infra version",
		"external: {}":                        `"external" is not supported`,
	} {
		if m := read(text); !strings.Contains(strings.Join(m.issues, " "), want) {
			t.Errorf("%s: want %q, got %v", text, want, m.issues)
		}
	}
	if _, err := load(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no ploceus.yaml") {
		t.Errorf("missing manifest: %v", err)
	}
}

func TestSplitSharesUnlessARepoWantsItsOwn(t *testing.T) {
	running := map[string][]string{"jaeger": {"jaeger"}, "flags": {"flags"}}
	consumers := map[string]kube.Needs{"a": {Needs: []string{"redis", "jaeger", "flags"}}, "b": {Needs: []string{"flags"}, Own: []string{"flags"}}}
	own, shared := split([]string{"flags", "jaeger", "redis"}, consumers, running)
	if strings.Join(own, ",") != "flags,redis" || strings.Join(shared, ",") != "jaeger" {
		t.Errorf("own %v, shared %v", own, shared)
	}
	if own, _ := split(nil, consumers, running); own == nil {
		t.Error("no components must be stored as an empty list, not null")
	}
	if own, shared = split([]string{"jaeger"}, consumers, nil); len(own) != 1 || shared != nil {
		t.Errorf("without a central install everything is own: %v %v", own, shared)
	}
}

func TestWakeRetriesWhenAWorkloadChangedMeanwhile(t *testing.T) {
	calls := kubetest.Kubectl(t, kubetest.Environment("alice"))
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := requestWake(k, ""); n != 1 || err != nil {
		t.Errorf("queued %d, err %v", n, err)
	}
	if got := strings.Count(calls(), "patch Deployment redis"); got != 2 {
		t.Errorf("a conflict must be tried again, saw %d patches", got)
	}
}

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
