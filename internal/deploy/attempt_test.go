package deploy

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

func mustBegin(t *testing.T, f fake, commit string) *attempt {
	t.Helper()
	a, err := begin(f.k, "shop", commit, "main")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Catches: the laptop's time in the record, and an end that isn't written.
func TestAttemptIsWrittenAtTheStartAndClosedAtTheEnd(t *testing.T) {
	f := fakeCluster(t)
	mustBegin(t, f, "abc").end(errors.New("no luck"))
	got := kube.ParseAttempt(f.entry("shop"))
	started, err := time.Parse(time.RFC3339, got.Started)
	if err != nil || started.Sub(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)).Abs() > time.Minute || got.Ended < got.Started || got.Reason != "no luck" || got.Commit != "abc" {
		t.Errorf("%+v", got)
	}
}

// Catches: an environment without the ConfigMap never keeps a result.
func TestAttemptMakesItsConfigMapOnce(t *testing.T) {
	f := fakeCluster(t)
	mustBegin(t, f, "abc").end(nil)
	if got := strings.Count(f.calls(), "create configmap ploceus-deploys\n"); got != 1 || kube.ParseAttempt(f.entry("shop")).Ended == "" {
		t.Errorf("created %d times:\n%s", got, f.calls())
	}
}

// Catches: a deploy that isn't renewed and counts as unfinished while it runs.
func TestAttemptIsRenewedWhileItRuns(t *testing.T) {
	f := fakeCluster(t)
	beatFast(t)
	a := mustBegin(t, f, "abc")
	defer a.end(nil)
	first := f.entry("shop")
	waitFor(t, func() bool { return f.entry("shop") != first })
}

// Catches: one lost reply, after which no write succeeds any more.
func TestAttemptGoesOnAfterALostReply(t *testing.T) {
	f := fakeCluster(t)
	beatFast(t)
	a := mustBegin(t, f, "abc")
	f.flag("lose")
	waitFor(t, func() bool { return !f.flagged("lose") })
	a.end(errors.New("no luck"))
	if got := kube.ParseAttempt(f.entry("shop")); got.Ended == "" || got.Reason != "no luck" {
		t.Errorf("%+v", got)
	}
}

// Catches: two that begin together both run, also in the same second; a killed one keeps the next out for ever; one
// that was taken over writes over the newer one.
func TestOneDeployOfARepositoryAtATime(t *testing.T) {
	f := fakeCluster(t)
	var mu sync.Mutex
	var won []*attempt
	var all sync.WaitGroup
	for range 3 {
		all.Go(func() {
			a, err := begin(f.k, "shop", "abc", "main")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won = append(won, a)
			case !errors.Is(err, ErrRunning) || !strings.Contains(err.Error(), "another deploy of shop runs in alpha (main abc, since 2001-"):
				t.Error(err)
			}
		})
	}
	all.Wait()
	if len(won) != 1 {
		t.Fatalf("%d began", len(won))
	}
	old := won[0]
	old.quiet()
	neighbour, err := begin(f.k, "other", "abc", "")
	if err != nil {
		t.Fatal(err)
	}
	neighbour.end(nil)

	f.clock("2001-01-01T00:10:00Z") // silent for longer than any deploy that runs
	next := mustBegin(t, f, "def")
	next.quiet()
	if err := old.save(); !errors.Is(err, ErrOvertaken) || kube.ParseAttempt(f.entry("shop")).Commit != "def" {
		t.Errorf("an old deploy goes on beside a new one: %v, %s", err, f.entry("shop"))
	}
	// The same second is not the same deploy.
	old.lost = false
	twin := old.record
	twin.ID = "another"
	entry, err := encode(twin)
	if err != nil {
		t.Fatal(err)
	}
	f.set("shop", entry)
	if err := old.save(); !errors.Is(err, ErrOvertaken) || f.entry("shop") != entry {
		t.Errorf("taken for our own: %v, %s", err, f.entry("shop"))
	}
}

// Catches: a deploy whose first write arrived, but not its reply, is refused and keeps everybody out.
func TestAStartWithALostReplyBegins(t *testing.T) {
	f := fakeCluster(t)
	f.put(kube.DeploysState, "other", "{}")
	f.flag("lose")
	mustBegin(t, f, "abc").end(nil)
}

// Catches: a deploy that was taken over, or whose repository was destroyed, goes on.
func TestADeployThatIsTakenOverStops(t *testing.T) {
	f := fakeCluster(t)
	beatFast(t)
	asked := stops(t)
	a := mustBegin(t, f, "abc")
	defer a.end(nil)
	f.set("shop", `{"id":"another","commit":"new"}`)
	waitFor(t, asked.Load)
}

// deployable is a repository without builds and infra, a fake docker that notes that it ran, and what a deploy reads.
func deployable(t *testing.T, f fake) (dir string) {
	t.Helper()
	t.Setenv("PLOCEUS_HOME", f.dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "test") // no credentials to check
	f.put(kube.ReposState, "other", `{}`)
	f.put(kube.Activity, "last", "")
	for name, text := range map[string]string{"docker": "#!/bin/sh\ntouch \"" + f.path("ran") + "\"\n", "helm": "#!/bin/sh\nexit 1\n", "shop/ploceus.yaml": "name: shop\ndeploy: [echo]\n", "builder/cert.pem": ""} {
		if err := os.MkdirAll(filepath.Dir(f.path(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path(name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return f.path("shop")
}

// Catches: missing infra that the record doesn't name, and a cancel or a later step named as missing infra.
func TestTheRecordSaysWhenTheInfraFailed(t *testing.T) {
	for name, c := range map[string]struct {
		infra           string
		cancelled, want bool
	}{
		"while preparing the infra": {"infra: {needs: [radis]}\n", false, true},
		"cancelled during that":     {"infra: {needs: [radis]}\n", true, false},
		"in a later step":           {"", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			stops(t)
			stopAsked = func() bool { return c.cancelled && f.flagged("ran") } // while docker runs
			dir := deployable(t, f)
			f.put(kube.InfraState, kube.InfraKey, `{}`)
			for file, text := range map[string]string{"docker": "#!/bin/sh\ntouch \"" + f.path("ran") + "\"\nexit 1\n", "shop/ploceus.yaml": "name: shop\n" + c.infra + "deploy: [echo]\n"} {
				if err := os.WriteFile(f.path(file), []byte(text), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			err := Run(Source{Dir: dir}, "alpha")
			if got := kube.ParseAttempt(f.entry("shop")); err == nil || !f.flagged("ran") || got.Ended == "" || got.Infra != c.want {
				t.Errorf("%v: %+v", err, got)
			}
		})
	}
}

// Catches: a deploy that was taken over before the beat noticed runs its commands over those of the newer one.
func TestATakenOverDeployAppliesNothing(t *testing.T) {
	f := fakeCluster(t)
	asked := stops(t)
	deployable(t, f)
	m, err := load(f.path("shop"))
	if err != nil {
		t.Fatal(err)
	}
	a := mustBegin(t, f, "abc")
	defer a.end(nil)
	f.meanwhile(`{"id":"another","commit":"new"}`) // written when the deploy records its activity
	if err := m.deployTo(f.k, Source{Commit: "abc"}, a); !errors.Is(err, stop.ErrStopped) || f.flagged("ran") || !asked.Load() || !a.overtaken() {
		t.Errorf("%v, ran %v", err, f.flagged("ran"))
	}
}

// Catches: a deploy that is cancelled at its start still wakes what sleeps.
func TestACancelledDeployWakesNothing(t *testing.T) {
	f := fakeCluster(t)
	stops(t).Store(true)
	dir := deployable(t, f)
	if err := Run(Source{Dir: dir}, "alpha"); !errors.Is(err, stop.ErrStopped) || strings.Contains(f.calls(), "patch configmap "+kube.Activity) {
		t.Errorf("%v\n%s", err, f.calls())
	}
}

// Catches: a cancelled deploy that waits for the infra lock goes on waiting, and can then take it.
func TestACancelEndsTheWaitForTheLock(t *testing.T) {
	f := fakeCluster(t)
	stops(t).Store(true)
	since := kube.Now()
	f.put(kube.InfraLock, "since", since)
	done := make(chan error, 1)
	go func() { _, err := lock(f.k, "shop"); done <- err }()
	select {
	case err := <-done:
		if held, _ := f.load(kube.InfraLock); !errors.Is(err, stop.ErrStopped) || held.Data["since"] != since {
			t.Errorf("%v, %v", err, held.Data)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waits")
	}
}

// Catches: a lock that was made and whose answer got lost stays with nobody to release it, and keeps every deploy of infra
// out until it expires; a stop goes on into Helm with it; and the lock of another deploy taken for ours.
func TestAnInfraLockWhoseReplyGotLost(t *testing.T) {
	for name, c := range map[string]struct {
		flag          string
		others, asked bool
	}{
		"it is ours":                      {flag: "lose-lock"},
		"a stop releases it":              {flag: "lose-lock", asked: true},
		"one of another deploy is theirs": {flag: "refuse-lock", others: true},
	} {
		f := fakeCluster(t)
		stops(t)
		f.flag(c.flag)
		if c.others {
			f.put(kube.InfraLock, "id", "another")
		}
		if c.asked { // the stop comes with the create, which the fake can't do: asked from the second look on
			looks := 0
			stopAsked = func() bool { looks++; return looks > 1 }
		}
		unlock, err := lock(f.k, "shop")
		held, there := f.load(kube.InfraLock)
		switch {
		case c.others:
			if err == nil || held.Data["id"] != "another" {
				t.Errorf("%s: %v, %v", name, err, held.Data)
			}
		case c.asked:
			if !errors.Is(err, stop.ErrStopped) || there {
				t.Errorf("%s: %v, the lock is there: %v", name, err, there)
			}
		case err != nil || held.Data["by"] != "shop":
			t.Errorf("%s: %v, %v", name, err, held.Data)
		default:
			unlock()
			if _, there := f.load(kube.InfraLock); there {
				t.Errorf("%s: it stays after its release", name)
			}
		}
	}
}

// Catches: a deploy that begins although nobody can say whether another one runs.
func TestNoDeployBeginsWithoutTheCluster(t *testing.T) {
	f := fakeCluster(t)
	f.flag("down")
	if _, err := begin(f.k, "shop", "abc", "main"); err == nil || !strings.Contains(err.Error(), "Unable to connect") {
		t.Errorf("%v", err)
	}
}

// Catches: a deploy that is refused empties the log of the one that runs.
func TestARefusedDeployLeavesTheLog(t *testing.T) {
	f := fakeCluster(t)
	dir := deployable(t, f)
	log := LogFile("alpha", "shop")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("==> Build\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := mustBegin(t, f, "abc")
	defer a.end(nil)
	err := Run(Source{Dir: dir}, "alpha")
	if left, _ := os.ReadFile(log); err == nil || !strings.Contains(err.Error(), "another deploy of shop") || string(left) != "==> Build\n" {
		t.Errorf("%v: %q", err, left)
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
			a := mustBegin(t, f, "abc")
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
	if running, err := f.k.StartAttempt("shop", `{"id":"a"}`, time.Now()); err != nil || running != nil || f.entry("shop") != `{"id":"a"}` {
		t.Errorf("%v: %q", err, f.entry("shop"))
	}
}

// Catches: a ConfigMap that can't be made gives another error than what is wrong.
func TestFirstEntryTellsWhyTheConfigMapIsNotMade(t *testing.T) {
	f := fakeCluster(t)
	f.flag("forbidden")
	if _, err := f.k.StartAttempt("shop", `{"id":"a"}`, time.Now()); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Errorf("%v", err)
	}
}

// Catches: destroy keeps the entry, also because its deploy still beats, or removes the one of a later deploy.
func TestDestroyRemovesOnlyTheEntryItFound(t *testing.T) {
	was := `{"commit":"abc","started":"2001-01-01T00:00:00.000Z","applied":true}`
	renewed := `{"commit":"abc","started":"2001-01-01T00:00:00.000Z","seen":"2001-01-01T00:00:30.000Z","applied":true}`
	newer := `{"commit":"new","started":"2001-01-01T00:05:00.000Z"}`
	twin := `{"id":"b","commit":"new","started":"2001-01-01T00:00:00.000Z"}` // began in the same second
	for meanwhile, want := range map[string]string{"": "", renewed: "", newer: newer, twin: twin} {
		f := fakeCluster(t)
		t.Setenv("KUBERNETES_SERVICE_HOST", "test")
		f.put(kube.ReposState, "shop", `{}`)
		f.put(kube.Activity, "last", "")
		f.put(kube.InfraState, kube.InfraKey, `{}`)
		f.set("shop", was)
		f.put(kube.TimesState, "shop", "[]")
		f.meanwhile(meanwhile)
		if err := Destroy(io.Discard, "shop", "alpha"); err != nil || f.entry("shop") != want {
			t.Errorf("%q written meanwhile: %v, %q", meanwhile, err, f.entry("shop"))
		}
		if times, _ := f.load(kube.TimesState); len(times.Data) != 0 {
			t.Errorf("the times of a removed repository stay: %v", times.Data)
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
		got, err := encode(kube.Attempt{ID: rand.Text()[:10], Commit: strings.Repeat("a", 40), Ref: kube.OneLine(long, refSize), Started: stamp, Seen: stamp,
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
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "builder"), 0o700), os.WriteFile(filepath.Join(dir, "builder/cert.pem"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	was := output
	output = io.Discard
	t.Cleanup(func() { output = was })
	k := kube.Cluster{NS: "alpha"}
	_, patch := k.Run(nil, "patch")
	_, show := resolve(k, nil)
	_, build := docker{}.Build(k, Build{Context: dir, Dockerfile: dir, Repo: "alpha/app"}, output)
	for want, err := range map[string]error{
		"kubectl patch failed":          fmt.Errorf("infra: %w", patch),
		"the infra chart can't be read": show,
		"Helm can't roll out the infra": rollOut(k, chart{}, nil, nil),
		"docker buildx create failed":   build,
	} {
		if got := reasonOf(err, nil); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
