package limits

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

func TestMain(m *testing.M) { os.Exit(kubetest.Run(m)) }

// directory has team blue with this limit, none when 0, and team broken whose limits can't be read.
func directory(gi int) people.Directory {
	blue := people.Limits{}
	if gi > 0 {
		blue.MemoryGi = &gi
	}
	return people.Directory{Teams: map[string]people.Team{"blue": {Limits: blue}, "broken": {Limits: people.Limits{Unreadable: true}}}}
}

func environment(name, team string) kube.Namespace {
	var n kube.Namespace
	n.Metadata.Name, n.Metadata.Labels = name, map[string]string{kube.EnvLabel: "true", kube.TeamLabel: team}
	return n
}

// ceiling is a quota as read, with this limit and mark; empty: without.
func ceiling(has, marked string) quota {
	var q quota
	q.Metadata.ResourceVersion, q.Spec.Hard = "7", map[string]string{"pods": "100"}
	if has != "" {
		q.Spec.Hard[resource] = has
	}
	if marked != "" {
		q.Metadata.Annotations = map[string]string{mark: marked}
	}
	return q
}

// Catches, by row: a limit that doesn't arrive or isn't put right after a change by hand; one that is written again for
// ever; a cluster admin's own limit taken away, or one that lets through more than the team allows; and a change made in doubt or where it isn't the server's.
func TestWhatAQuotaNeeds(t *testing.T) {
	going := environment("alpha", "blue")
	going.Metadata.DeletionTimestamp = new(string)
	foreign := environment("alpha", "blue")
	delete(foreign.Metadata.Labels, kube.EnvLabel)
	closed := environment("alpha", "blue")
	closed.Metadata.Labels[kube.ClosedLabel] = "true"
	blue := environment("alpha", "blue")
	for name, c := range map[string]struct {
		n           kube.Namespace
		gi          int
		has, marked string
		write       bool
		value       string
	}{
		"new":                       {blue, 16, "", "", true, "16Gi"},
		"right":                     {blue, 16, "16Gi", "16Gi", false, ""},
		"spelled otherwise":         {blue, 16, "17179869184", "16Gi", false, ""},
		"raised":                    {blue, 32, "16Gi", "16Gi", true, "32Gi"},
		"changed by hand":           {blue, 16, "64Gi", "16Gi", true, "16Gi"},
		"taken off by hand":         {blue, 16, "", "16Gi", true, "16Gi"},
		"less, of a cluster admin":  {blue, 16, "8Gi", "", false, ""},
		"less, spelled otherwise":   {blue, 16, "16G", "", false, ""},
		"more, of a cluster admin":  {blue, 16, "1T", "", true, "16Gi"},
		"the mark is gone":          {blue, 16, "16Gi", "", true, "16Gi"},
		"closed":                    {closed, 16, "", "", true, "16Gi"},
		"no limit any more":         {blue, 0, "16Gi", "16Gi", true, ""},
		"no limit, never one":       {blue, 0, "", "", false, ""},
		"no limit, a cluster admin": {blue, 0, "8Gi", "", false, ""},
		"no limit, changed since":   {blue, 0, "8Gi", "16Gi", false, ""},
		"unreadable":                {environment("alpha", "broken"), 16, "8Gi", "8Gi", false, ""},
		"team gone":                 {environment("alpha", "red"), 16, "8Gi", "8Gi", false, ""},
		"no team":                   {environment("alpha", ""), 16, "8Gi", "8Gi", false, ""},
		"being deleted":             {going, 16, "", "", false, ""},
		"no environment":            {foreign, 16, "", "", false, ""},
	} {
		got, write := decide(c.n, ceiling(c.has, c.marked), directory(c.gi))
		if write != c.write || write && (got != change{"alpha", "7", c.value}) {
			t.Errorf("%s: %v %+v", name, write, got)
		}
	}
}

// fake is a kubectl with these environments of team blue and their quotas. A patch of an environment with a file named
// after it says what is in that file and fails. It gives the patches made since it was last asked.
func fake(t *testing.T, quotas string, envs ...string) (dir string, patches func() []string) {
	t.Helper()
	dir = t.TempDir()
	var items []string
	for _, name := range envs {
		items = append(items, fmt.Sprintf(`{"metadata":{"name":%q,"labels":{%q:"true",%q:"blue"}}}`, name, kube.EnvLabel, kube.TeamLabel))
	}
	script := `#!/bin/sh
case "$*" in
  *"get -o json namespaces -l"*) echo '{"items":[` + strings.Join(items, ",") + `]}';;
  *"get -o json resourcequotas --all-namespaces --field-selector metadata.name=ceiling"*) echo '{"items":[` + quotas + `]}';;
  *"get -o json resourcequota ceiling"*) echo '{"metadata":{"resourceVersion":"7"},"spec":{"hard":{}}}';;
  *"patch resourcequota ceiling"*) echo "$*" >> "` + dir + `/patches"
    for f in "` + dir + `"/env*; do n=${f##*/}; case "$*" in "--request-timeout=8s -n $n "*|"-n $n "*) cat "$f" >&2; [ -e "$f.keep" ] || rm "$f"; exit 1;; esac; done;;
  *) echo "unexpected: $*" >&2; exit 1;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir, func() []string {
		raw, _ := os.ReadFile(filepath.Join(dir, "patches"))
		_ = os.Remove(filepath.Join(dir, "patches"))
		return strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
	}
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func listed(ns string) string {
	return fmt.Sprintf(`{"metadata":{"name":"ceiling","namespace":%q,"resourceVersion":"7"},"spec":{"hard":{"pods":"100"}}}`, ns)
}

type read struct {
	d   people.Directory
	err error
}

func (r read) Read() (people.Directory, error) { return r.d, r.err }

// Catches: a write without the version that was read, one that touches the rest of the quota or a quota outside an
// environment, and writes while the people can't be read.
func TestARoundWritesOnlyTheLimit(t *testing.T) {
	_, patches := fake(t, listed("env1")+","+listed("elsewhere"), "env1", "env2")
	k := kube.Cluster{}
	w := &Writer{People: read{d: directory(16)}}
	lines := w.round(k)
	want := `-n env1 patch resourcequota ceiling --type=merge -p {"metadata":{"annotations":{"ploceus.dev/memory":"16Gi"},"resourceVersion":"7"},"spec":{"hard":{"limits.memory":"16Gi"}}}`
	if got := patches(); !slices.Equal(got, []string{want}) || !slices.Equal(lines, []string{"resourcequota ceiling of env1: limits.memory 16Gi"}) {
		t.Errorf("%q %q", got, lines)
	}
	w.People = read{d: directory(16), err: errors.New("no people")}
	if lines := w.round(k); len(patches()) != 0 || !slices.Equal(lines, []string{"no people"}) {
		t.Errorf("%q", lines)
	}
}

// Catches: one that fails stopping the others or taking their turns for ever, more than ten writes in a round, and a
// failure that is said no more, and then again, while others are tried in its place.
func TestOneThatFailsDoesNotStopTheOthers(t *testing.T) {
	var names, all []string
	for i := range atOnce + 1 {
		names = append(names, fmt.Sprintf("env%02d", i))
		all = append(all, listed(names[i]))
	}
	dir, patches := fake(t, strings.Join(all, ","), names...)
	for _, name := range names[:atOnce] {
		put(t, filepath.Join(dir, name), "Error from server (Forbidden): no")
		put(t, filepath.Join(dir, name+".keep"), "")
	}
	w := &Writer{People: read{d: directory(16)}}
	failures := func(lines []string) (found []string) {
		for _, line := range lines {
			if strings.Contains(line, "Forbidden") {
				found = append(found, line)
			}
		}
		slices.Sort(found)
		return found
	}
	first := w.round(kube.Cluster{})
	if written := patches(); len(written) != atOnce || len(failures(first)) != atOnce {
		t.Fatalf("%d writes, %q", len(written), first)
	}
	second := w.round(kube.Cluster{})
	written := patches()
	if len(written) != atOnce || !strings.Contains(written[0], "-n env10 ") || !slices.Equal(failures(second), failures(first)) {
		t.Errorf("%q, %q", written, second)
	}
}

// Catches: a change that came between reported as a failure.
func TestAConflictIsNoNews(t *testing.T) {
	dir, patches := fake(t, listed("env1"), "env1")
	put(t, filepath.Join(dir, "env1"), "Error from server (Conflict): the object has been modified")
	w := &Writer{People: read{d: directory(16)}}
	if lines := w.round(kube.Cluster{}); len(patches()) != 1 || len(lines) != 0 {
		t.Errorf("%q", lines)
	}
}

// Catches: a new environment left without the limit after one conflict with the status that Kubernetes writes.
func TestSetTriesAgainAfterAConflict(t *testing.T) {
	dir, patches := fake(t, "", "env1")
	put(t, filepath.Join(dir, "env1"), "Error from server (Conflict): the object has been modified")
	if err := Set(kube.Cluster{}, environment("env1", "blue"), directory(16)); err != nil || len(patches()) != 2 {
		t.Error(err)
	}
}

// Catches: a quota that counts nothing yet shown as using none, and the use read from another field.
func TestUsed(t *testing.T) {
	with := `{"metadata":{"namespace":"env1"},"status":{"used":{"limits.memory":"20Gi"}}}`
	fake(t, with+","+listed("env2"))
	used, err := Used(kube.Cluster{})
	if err != nil || len(used) != 1 || used["env1"] != 20<<30 {
		t.Error(used, err)
	}
}
