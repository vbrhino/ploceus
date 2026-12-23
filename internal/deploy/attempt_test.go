package deploy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: the laptop's time in the record, and an end that isn't written.
func TestAttemptIsWrittenAtTheStartAndClosedAtTheEnd(t *testing.T) {
	f := fakeCluster(t)
	begin(f.k, "shop", "abc", "main").end(errors.New("no luck"))
	got := kube.ParseAttempt(f.entry("shop"))
	started, err := time.Parse(time.RFC3339, got.Started)
	if err != nil || started.Sub(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)).Abs() > time.Minute || got.Ended < got.Started || got.Reason != "no luck" || got.Commit != "abc" {
		t.Errorf("%+v", got)
	}
}

// Catches: an environment without the ConfigMap never keeps a result.
func TestAttemptMakesItsConfigMapOnce(t *testing.T) {
	f := fakeCluster(t)
	begin(f.k, "shop", "abc", "main").end(nil)
	if got := strings.Count(f.calls(), "create configmap ploceus-deploys\n"); got != 1 || kube.ParseAttempt(f.entry("shop")).Ended == "" {
		t.Errorf("created %d times:\n%s", got, f.calls())
	}
}

// Catches: a deploy that isn't renewed and counts as unfinished while it runs.
func TestAttemptIsRenewedWhileItRuns(t *testing.T) {
	f := fakeCluster(t)
	beatFast(t)
	a := begin(f.k, "shop", "abc", "main")
	defer a.end(nil)
	waitFor(t, func() bool { return f.entry("shop") != "" })
	first := f.entry("shop")
	waitFor(t, func() bool { return f.entry("shop") != first })
}

// Catches: one lost reply, after which no write succeeds any more.
func TestAttemptGoesOnAfterALostReply(t *testing.T) {
	f := fakeCluster(t)
	beatFast(t)
	a := begin(f.k, "shop", "abc", "main")
	waitFor(t, func() bool { return f.entry("shop") != "" })
	f.flag("lose")
	waitFor(t, func() bool { return !f.flagged("lose") })
	a.end(errors.New("no luck"))
	if got := kube.ParseAttempt(f.entry("shop")); got.Ended == "" || got.Reason != "no luck" {
		t.Errorf("%+v", got)
	}
}

// Catches: a deploy that replaces the entry of one that started after it, or that leaves an older one in place.
func TestAttemptOfTheLastStartWins(t *testing.T) {
	newer := `{"commit":"new","started":"2001-01-01T00:05:00.000Z"}`
	for name, c := range map[string]struct {
		late  bool // the cluster doesn't answer at the start
		other string
		want  string // the commit that stays
	}{
		"newer, after our first write":  {false, newer, "new"},
		"newer, before our first write": {true, newer, "new"},
		"older, after our first write":  {false, `{"commit":"old","started":"2000-01-01T00:00:00.000Z"}`, "abc"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			if c.late {
				f.flag("down")
			}
			a := begin(f.k, "shop", "abc", "main")
			waitFor(t, func() bool { return f.entry("shop") != "" || c.late && f.calls() != "" })
			f.set("shop", c.other)
			f.unflag("down")
			a.end(nil)
			if got := kube.ParseAttempt(f.entry("shop")).Commit; got != c.want {
				t.Errorf("%s stays, want %s", got, c.want)
			}
		})
	}
}

// Catches: a deploy that puts back its entry after destroy removed it, or gives up when the one before it was removed.
func TestOnlyItsOwnRemovedEntryStaysAway(t *testing.T) {
	for name, c := range map[string]struct {
		wrote bool // before destroy ends
		want  string
	}{
		"ours":              {true, ""},
		"the one before us": {false, "no luck"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			f.set("shop", `{"commit":"old","started":"2000-01-01T00:00:00.000Z"}`)
			if !c.wrote {
				f.flag("destroy")
			}
			a := begin(f.k, "shop", "abc", "main")
			waitFor(t, func() bool { return kube.ParseAttempt(f.entry("shop")).Commit == "abc" || !c.wrote })
			if c.wrote {
				f.flag("destroy")
			}
			a.end(errors.New("no luck"))
			if got := f.entry("shop"); kube.ParseAttempt(got).Reason != c.want || (got == "") != c.wrote {
				t.Errorf("%q", got)
			}
		})
	}
}

// Catches: a neighbour that writes at the same moment makes the first write of a repository get lost.
func TestFirstEntrySurvivesANeighboursWrite(t *testing.T) {
	f := fakeCluster(t)
	f.set("neighbour", "{}")
	f.flag("conflict")
	if err := f.k.RecordAttempt("shop", "", "{}"); err != nil || f.entry("shop") != "{}" {
		t.Errorf("%v: %q", err, f.entry("shop"))
	}
}

// Catches: a ConfigMap that can't be made looks like another deploy that took over, and no beat tries again.
func TestFirstEntryTellsWhyTheConfigMapIsNotMade(t *testing.T) {
	f := fakeCluster(t)
	f.flag("forbidden")
	if err := f.k.RecordAttempt("shop", "", "{}"); err == nil || errors.Is(err, kube.ErrChanged) {
		t.Errorf("%v", err)
	}
}

// Catches: destroy keeps the entry, also because its deploy still beats, or removes the one of a later deploy.
func TestDestroyRemovesOnlyTheEntryItFound(t *testing.T) {
	was := `{"commit":"abc","started":"2001-01-01T00:00:00.000Z","applied":true}`
	renewed := `{"commit":"abc","started":"2001-01-01T00:00:00.000Z","seen":"2001-01-01T00:00:30.000Z","applied":true}`
	newer := `{"commit":"new","started":"2001-01-01T00:05:00.000Z"}`
	for meanwhile, want := range map[string]string{"": "", renewed: "", newer: newer} {
		f := fakeCluster(t)
		t.Setenv("KUBERNETES_SERVICE_HOST", "test")
		f.put(kube.ReposState, "shop", `{}`)
		f.put(kube.Activity, "last", "")
		f.put(kube.InfraState, kube.InfraKey, `{}`)
		f.set("shop", was)
		f.meanwhile(meanwhile)
		if err := Destroy(io.Discard, "shop", "alpha"); err != nil || f.entry("shop") != want {
			t.Errorf("%q written meanwhile: %v, %q", meanwhile, err, f.entry("shop"))
		}
	}
}

// Catches: status says nothing, or only how the deploy ended, about a removal that stopped halfway.
func TestStatusNamesAHalfRemovedRepository(t *testing.T) {
	for _, reason := range []string{"", "deployed, but not running"} {
		f := fakeCluster(t)
		f.put(kube.ReposState, "other", `{}`)
		f.set("shop", `{"ended":"2001-01-01T00:00:00.000Z","applied":true,"reason":"`+reason+`"}`)
		var out strings.Builder
		if err := RepoStatus(f.k, &out); err != nil || !strings.Contains(out.String(), "shop: not fully removed") || strings.Contains(out.String(), "last deploy") {
			t.Errorf("%v: %q", err, out.String())
		}
	}
}

// Catches: output of a command or a secret in the record, also a secret cut by the limit or inside another one.
func TestReasonHoldsNoOutputAndNoSecrets(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"value of a variable":   {errors.New("app cannot start: no command swordfish"), "app cannot start: no command ***"},
		"short value":           {errors.New("exit code 1"), "exit code 1"},
		"one value in another":  {errors.New("no hunter22-extra"), "no ***"},
		"several lines":         {errors.New("a\n\tb\x1b[31m\r\nc"), "a b[31m c"},
		"too long":              {errors.New(strings.Repeat("é", 400)), strings.Repeat("é", 148) + "…"},
		"a secret at the limit": {errors.New(strings.Repeat("x", 295) + "hunter22"), strings.Repeat("x", 295) + "***"},
	} {
		if got := reasonOf(c.err, []string{"hunter22", "1", "hunter22-extra", "swordfish\n", "hunter22\n\n\n\n\n\n\n\n"}); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Catches: a record over 1 KiB, by characters of several bytes or ones that JSON escapes.
func TestRecordStaysSmall(t *testing.T) {
	for _, r := range []string{"😀", "<", `"`, `\`} {
		long := strings.Repeat(r, 1000)
		stamp := "2030-01-01T00:00:00.000Z"
		got, err := encode(kube.Attempt{Commit: strings.Repeat("a", 40), Ref: kube.OneLine(long, refSize), Started: stamp, Seen: stamp,
			Ended: stamp, Applied: true, Reason: reasonOf(errors.New(long), nil)})
		if err != nil || len(got) >= 1024 {
			t.Errorf("%s: %d bytes, %v", r, len(got), err)
		}
	}
}

// Catches: output that looks like a step ends up in the reason.
func TestFailedStepIsNameFromTheManifest(t *testing.T) {
	m := &manifest{deployNames: []string{"Set the image", "Apply"}}
	for log, want := range map[string]string{
		"==> 2030-01-01T00:00:00Z Set the image\n+ x\n==> 2030-01-01T00:00:01Z Apply\n+ y\n": ` "Apply"`,
		"==> 2030-01-01T00:00:00Z Set the image\n==> 2030-01-01T00:00:01Z token=hunter22\n":  ` "Set the image"`,
		"docker: no such image\n": "",
	} {
		if got := m.failedStep(log); got != want {
			t.Errorf("%q: %q", log, got)
		}
	}
}

// Catches: a failing kubectl, Helm or buildx whose output reaches the record.
func TestReasonOfAFailedToolHoldsNoOutput(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"kubectl", "docker"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho token=hunter22 >&2; exit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	was := output
	output = io.Discard
	t.Cleanup(func() { output = was })
	k := kube.Cluster{NS: "alpha"}
	_, patch := k.Run(nil, "patch")
	_, show := resolve(k, nil)
	for want, err := range map[string]error{
		"kubectl patch failed":          fmt.Errorf("infra: %w", patch),
		"the infra chart can't be read": show,
		"Helm can't roll out the infra": rollOut(k, chart{}, nil, nil),
		"docker buildx create failed":   (&manifest{}).buildImage(k, "app", buildSpec{}, nil),
	} {
		if got := reasonOf(err, nil); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
