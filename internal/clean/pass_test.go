package clean

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: one environment that fails holding up all that come after it.
func TestARoundGoesOnAfterOneThatFails(t *testing.T) {
	s := lived()
	other := lived().Namespace
	other.Metadata.Name = "beta"
	s.Also, s.Broken = []thing{other}, "patch namespace beta"
	k, state, _ := cluster(t, s)
	if err := round(k, nil); err == nil || !strings.Contains(err.Error(), "beta") {
		t.Fatal(err)
	}
	if got := state(); got.Namespace.Metadata.Annotations[kube.DefaultNote] == "" {
		t.Errorf("%v", got.Calls)
	}
}

// Catches: a pass that leaves the Jobs of the builds, with their account, which is admin in the environment.
func TestAPassEndsTheJobsOfTheBuilds(t *testing.T) {
	k, state, _ := cluster(t, lived())
	t.Setenv("PLOCEUS_JOB_IMAGE", "platform")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "buildkit")
	if err := passes(k, state, 2); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"delete jobs ", "delete serviceaccounts "} {
		if !slices.ContainsFunc(state().Calls, func(c string) bool { return strings.HasPrefix(c, kind) }) {
			t.Error(kind, state().Calls)
		}
	}
}

// Catches: an environment with thousands of objects holding up the others, and what a finalizer holds taking every turn,
// so that the bindings are never reached.
func TestAPassDeletesOnlySoMany(t *testing.T) {
	var n kube.Namespace
	n.Metadata.Labels = map[string]string{kube.ClosedLabel: kube.Cleaning}
	ending := "2026-01-01T00:00:00Z"
	var all []Object
	for range 300 {
		pod := Object{Kind: "Pod"}
		pod.Metadata.DeletionTimestamp = &ending
		all = append(all, pod)
	}
	all = append(all, Object{Kind: "RoleBinding"})
	got := plan(n, all, time.Now()).delete
	if len(got) != 200 || got[0].Kind != "RoleBinding" {
		t.Errorf("%d, first %s", len(got), got[0].Kind)
	}
}

// Catches: what an earlier clean-up noted standing beside the new one, such as an account of before that no more is.
func TestTheNotesOfAnEarlierCleanUpAreGone(t *testing.T) {
	s := lived()
	delete(s.Namespace.Metadata.Labels, kube.ClosedLabel)
	for _, name := range kube.CleanNotes {
		s.Namespace.Metadata.Annotations[name] = "old"
	}
	k, state, _ := cluster(t, s)
	if err := Start(k, namespace(state()), "bob", nil); err != nil {
		t.Fatal(err)
	}
	notes := state().Namespace.Metadata.Annotations
	if len(notes) != 2 || notes[kube.CleanByNote] != "bob" || notes[kube.CleanSinceNote] == "old" {
		t.Errorf("%v", notes)
	}
}
