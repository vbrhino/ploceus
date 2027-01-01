package offload

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

// Catches: a folder that the pod of a run mounts, and a cache that hides it.
func TestNoCacheHidesAFolderOfTheRun(t *testing.T) {
	for _, own := range []string{InPod.Chunks, InPod.Ctl, InPod.Work, InPod.Out, ToolsDir, cacheDir} {
		for _, p := range []string{own, path.Join(own, "x")} {
			if err := runs.Cache([]string{p}); err == nil {
				t.Errorf("%s is taken", p)
			}
		}
	}
}

// Catches: a refused path that makes a volume or a Job.
func TestARefusedCacheMakesNothing(t *testing.T) {
	c := aCluster(t)
	s := aStart("shop")
	s.Cache = []string{"/work"}
	var lines heard
	if _, err := start(t, context.Background(), s, &lines); err == nil || !strings.Contains(err.Error(), "of its own") {
		t.Error(err)
	}
	if calls := c.Calls(); len(calls) != 0 {
		t.Errorf("asked %v", calls)
	}
}

// Catches: a start of an older cluster that fails over caches, mounts them, or says nothing of them.
func TestAnOlderClusterRunsWithoutTheCaches(t *testing.T) {
	c := aCluster(t)
	c.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1", "runs": "2"})
	getsReady(t, c)
	s := aStart("shop")
	s.Cache = []string{"/root/.kept"}
	var lines heard
	if _, err := start(t, context.Background(), s, &lines); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	for _, call := range c.Calls() {
		if strings.Contains(call, "persistentvolumeclaim") {
			t.Error("asked", call)
		}
	}
	name, _ := onlyJob(t)
	var job object
	if err := env().Get(&job, "job", name); err != nil {
		t.Fatal(err)
	}
	spec := job["spec"].(map[string]any)["template"].(map[string]any)["spec"]
	if said := strings.Join(lines, "\n"); !strings.Contains(said, "no caches") || strings.Contains(said, "/root/.kept") {
		t.Errorf("said %q", lines)
	}
	got, err := json.Marshal(spec)
	if err != nil || strings.Contains(string(got), "/root/.kept") || strings.Contains(string(got), "--keep") {
		t.Errorf("%v: the pod %s", err, got)
	}
}

// Catches: a start that is refused for want of room and asks for a volume, or makes one, first.
func TestARefusedStartAsksForNoVolume(t *testing.T) {
	c := aCluster(t)
	aRun(t, c, "other", "shop", "queued")
	before := len(c.Calls())
	var lines heard
	if _, err := start(t, context.Background(), aStart("shop"), &lines); err == nil || !strings.Contains(err.Error(), "has a run already") {
		t.Fatal(err)
	}
	for _, call := range c.Calls()[before:] {
		if strings.Contains(call, "persistentvolumeclaim") || strings.Contains(call, "create -f -") {
			t.Error("asked", call)
		}
	}
	if names := claimNames(t); len(names) != 0 {
		t.Error("made", names)
	}
}

// Catches: another claim than the highest usable one, numbers compared as text, an unusable one among the others, and
// a next number that is taken or wraps.
func TestChooseClaim(t *testing.T) {
	of := func(name, label, owner string, going bool) claim {
		var c claim
		c.Metadata.Name = name
		c.Metadata.Labels = map[string]string{kube.RunLabel: label}
		c.Metadata.OwnerReferences = []struct{ UID string }{{owner}}
		if going {
			at := "now"
			c.Metadata.DeletionTimestamp = &at
		}
		return c
	}
	mine := func(n string) claim { return of(shopClaim(n), shopShort, "uid", false) }
	for name, row := range map[string]struct {
		all    []claim
		name   string
		others []string
		next   int
	}{
		"none":               {next: 1},
		"one":                {all: []claim{mine("1")}, name: "1", next: 2},
		"as numbers":         {all: []claim{mine("9"), mine("10"), mine("1")}, name: "10", others: []string{"9", "1"}, next: 11},
		"another owner":      {all: []claim{of(shopClaim("7"), shopShort, "x", false)}, next: 8},
		"without the label":  {all: []claim{of(shopClaim("7"), "", "uid", false)}, next: 8},
		"going away":         {all: []claim{mine("2"), of(shopClaim("7"), shopShort, "uid", true)}, name: "2", next: 8},
		"no number":          {all: []claim{mine("x"), mine("0"), mine("-3")}, next: 1},
		"another repository": {all: []claim{of("exec-cart-abc123-5", shopShort, "uid", false)}, next: 1},
		"the largest number": {all: []claim{of(shopClaim("9223372036854775807"), shopShort, "x", false)}, next: 1},
	} {
		use, others, next := chooseClaim(row.all, shopShort, "uid")
		got := use.Metadata.Name
		want := ""
		if row.name != "" {
			want = shopClaim(row.name)
		}
		var names, wanted []string
		for _, c := range others {
			names = append(names, c.Metadata.Name)
		}
		for _, n := range row.others {
			wanted = append(wanted, shopClaim(n))
		}
		if got != want || !slices.Equal(names, wanted) || next != row.next {
			t.Errorf("%s: %q, others %q, next %d", name, got, names, next)
		}
	}
}

// Catches: a cache of another user that stops every later run, and a refused change of any other folder that passes.
func TestACacheThatMayNotBeChangedStays(t *testing.T) {
	was := chmod
	t.Cleanup(func() { chmod = was })
	refuse := func(name string, with error) {
		chmod = func(root *os.Root, n string, mode os.FileMode) error {
			if n == name {
				return &fs.PathError{Op: "chmodat", Path: n, Err: with}
			}
			return was(root, n, mode)
		}
	}
	for name, row := range map[string]struct {
		folder string
		there  bool
		with   error
		passes bool
	}{
		"a cache":             {"paths/go", true, syscall.EPERM, true},
		"a cache, access":     {"paths/go", true, syscall.EACCES, true},
		"a cache, other fail": {"paths/go", true, syscall.EROFS, false},
		"a new cache":         {"paths/go", false, syscall.EPERM, false},
		"the chunks":          {"chunks", true, syscall.EPERM, false},
		"paths itself":        {"paths", true, syscall.EPERM, false},
	} {
		dir := t.TempDir()
		chmod = was
		if row.there {
			if err := os.MkdirAll(filepath.Join(dir, row.folder), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		refuse(filepath.FromSlash(row.folder), row.with)
		// So that a folder that is made now has another mode than 0777, and is changed.
		old := syscall.Umask(0o077)
		err := PrepareVolume(dir, []string{"go"})
		syscall.Umask(old)
		if row.passes && err != nil || !row.passes && !errors.Is(err, row.with) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
