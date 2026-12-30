package deploy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

// commands is a repository whose deploy commands are this script.
func commands(t *testing.T, f fake, script string) (dir string) {
	t.Helper()
	dir = deployable(t, f)
	f.script(t, "docker", script)
	return dir
}

func (f fake) listed(repo string) []string {
	lists, err := f.k.Leftovers()
	if err != nil {
		return []string{err.Error()}
	}
	slices.Sort(lists[repo])
	return lists[repo]
}

func (f fake) recorded(repo string) []string {
	repos, _ := f.k.Repos()
	return repos[repo].Resources
}

func same(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// Catches: nothing is known of what a command applied when a later one fails, also of a last line without an end.
func TestWhatAFailedDeployAppliedIsKnown(t *testing.T) {
	f := fakeCluster(t)
	dir := commands(t, f, `echo "deployment.apps/shop created"; printf 'service/shop created'; exit 1`)
	if err := Run(Source{Dir: dir}, "alpha"); err == nil {
		t.Fatal("succeeded")
	}
	fmt.Println() // or the line without an end takes the result of this test along
	same(t, "list", f.listed("shop"), "deployment.apps/shop", "service/shop")
}

// Catches: names that are only written at the end, so that a kill loses them.
func TestANameIsOnTheListWhileTheCommandsStillRun(t *testing.T) {
	f := fakeCluster(t)
	dir := commands(t, f, `echo "service/shop created"; while [ ! -e "`+f.path("go")+`" ]; do sleep 0.05; done; exit 1`)
	ended := make(chan error, 1)
	go func() { ended <- Run(Source{Dir: dir}, "alpha") }()
	defer func() { f.flag("go"); <-ended }()
	waitFor(t, func() bool { return slices.Contains(f.listed("shop"), "service/shop") })
}

// Catches: a last write that is skipped or cut off once the limit of a Job or a cancel asked to stop.
func TestTheLimitAndACancelKeepWhatWasApplied(t *testing.T) {
	for name, limit := range map[string]bool{"the limit": true, "a cancel": false} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			asked := stops(t)
			was := termAfter // killAfter stays long: the commands get all the time they need to clean up
			termAfter = 200 * time.Millisecond
			t.Cleanup(func() { termAfter = was })
			dir := inAPod(t, f)
			p := prepared(t, f, dir)
			f.script(t, "bash", `trap 'echo "service/late created"; exit 1' TERM; touch "`+f.path("applying")+`"; sleep 60 & wait`)
			if limit {
				limitAt(t, f, "applying")
			} else {
				cancelAt(t, f, "applying", asked)
			}
			if err := ApplyJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p); err == nil {
				t.Fatal("succeeded")
			}
			same(t, "list", f.listed("shop"), "service/late")
		})
	}
}

// limitAt lets the limit of a Job come once the program that runs has made the file.
func limitAt(t *testing.T, f fake, file string) {
	was := limitIn
	t.Cleanup(func() { limitIn = was })
	limitIn = func(_ time.Duration, reached func()) func() {
		quit, gone := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(gone)
			for !f.flagged(file) {
				select {
				case <-quit:
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
			reached()
		}()
		return func() { close(quit); <-gone }
	}
}

// applies deploys commands that print these names as applied.
func applies(t *testing.T, f fake, dir string, fails bool, names ...string) error {
	t.Helper()
	script := ""
	for _, name := range names {
		script += "echo '" + name + " created'\n"
	}
	if fails {
		script += "exit 1"
	}
	f.script(t, "docker", script)
	return Run(Source{Dir: dir}, "alpha")
}

// Catches: a list that the next deploy replaces, and a name that is forgotten when a deploy succeeds without it.
func TestNoNameIsForgotten(t *testing.T) {
	f := fakeCluster(t)
	dir := deployable(t, f)
	_ = applies(t, f, dir, true, "configmap/a")
	_ = applies(t, f, dir, true, "configmap/b")
	same(t, "after two that failed", f.listed("shop"), "configmap/a", "configmap/b")
	if err := applies(t, f, dir, false, "configmap/a"); err != nil {
		t.Fatal(err)
	}
	same(t, "record", f.recorded("shop"), "configmap/a")
	same(t, "after one that succeeded with a", f.listed("shop"), "configmap/b")
	// a is applied again by one that fails, while it is on the record.
	_ = applies(t, f, dir, true, "configmap/a")
	if err := applies(t, f, dir, false, "configmap/c"); err != nil {
		t.Fatal(err)
	}
	same(t, "record", f.recorded("shop"), "configmap/c")
	same(t, "after one that dropped a", f.listed("shop"), "configmap/a", "configmap/b")
}

// Catches: names that leave the list, or were never put on it, before the record holds them.
func TestNamesStayOnTheListUntilTheyAreOnTheRecord(t *testing.T) {
	f := fakeCluster(t)
	dir := deployable(t, f)
	f.put(kube.ReposState, "shop", `{"resources":["configmap/old"]}`)
	f.flag("no-record")
	if err := applies(t, f, dir, false, "configmap/new"); err == nil {
		t.Fatal("succeeded")
	}
	same(t, "list", f.listed("shop"), "configmap/new", "configmap/old")
}

// Catches: a neighbour's write, or one before ours of the same repository, that ours drops.
func TestNamesSurviveAWriteInBetween(t *testing.T) {
	f := fakeCluster(t)
	f.put(kube.LeftoversState, "shop", `["service/first"]`)
	f.flag("neighbour")
	if _, err := f.k.ChangeLeftovers("shop", []string{"service/mine"}, nil); err != nil {
		t.Fatal(err)
	}
	same(t, "ours", f.listed("shop"), "service/earlier", "service/mine")
	same(t, "the neighbour's", f.listed("other"), "service/theirs")
}

// Catches: a patch that is too long for kubectl, and a list that drops names without a word.
func TestAListThatIsFullSaysSo(t *testing.T) {
	f := fakeCluster(t)
	dir := commands(t, f, `i=0; while [ $i -lt 700 ]; do echo "configmap/`+strings.Repeat("x", 50)+`-$i created"; i=$((i+1)); done; exit 1`)
	_ = Run(Source{Dir: dir}, "alpha")
	cm, _ := f.load(kube.LeftoversState)
	log, _ := os.ReadFile(LogFile("alpha", "shop"))
	if n := len(cm.Data["shop"]); n > kube.LeftoversSize || n < kube.LeftoversSize-100 || !strings.HasSuffix(cm.Data["shop"], `,"..."]`) ||
		!strings.Contains(string(log), "note: more was applied than the environment keeps names of (32 KiB)") {
		t.Errorf("%d bytes\n%s", n, log[max(0, len(log)-300):])
	}
}

// Catches: a list that can't be written and fails the deploy, or says nothing.
func TestAListThatCantBeWrittenGivesANote(t *testing.T) {
	f := fakeCluster(t)
	dir := deployable(t, f)
	f.put(kube.LeftoversState, "shop", `not a list`)
	said := func() string {
		log, _ := os.ReadFile(LogFile("alpha", "shop"))
		return string(log)
	}
	const note = "destroy may leave some of it: ploceus-leftovers/shop can't be read"
	// While the commands run.
	if err := applies(t, f, dir, true, "configmap/a", "configmap/b"); err == nil || !strings.Contains(said(), note) {
		t.Errorf("%v\n%s", err, said())
	}
	// When the record is written: the commands had nothing new, but the old record has more.
	f.put(kube.ReposState, "shop", `{"resources":["configmap/a","configmap/b"]}`)
	err := applies(t, f, dir, false, "configmap/a")
	cm, _ := f.load(kube.LeftoversState)
	if err != nil || !strings.Contains(said(), note) || cm.Data["shop"] != "not a list" {
		t.Errorf("%v %q\n%s", err, cm.Data["shop"], said())
	}
}

// Catches: names that are dropped because one write of them failed.
func TestNamesOfAFailedWriteGoWithTheNext(t *testing.T) {
	f := fakeCluster(t)
	f.put(kube.LeftoversState, "other", `[]`)
	f.flag("fail-once")
	dir := commands(t, f, `echo "service/shop created"; exit 1`)
	_ = Run(Source{Dir: dir}, "alpha")
	same(t, "list", f.listed("shop"), "service/shop")
}

// Catches: a deploy that was overtaken and writes its record over the newer one, keeps no name of what it applied,
// doesn't say why it stopped, or leaves the process asked to stop.
func TestAnOvertakenDeploy(t *testing.T) {
	for name, c := range map[string]struct {
		noticed bool
		end     string // of the commands
		also    string // in the error
	}{"noticed by the beat": {true, "", ""}, "ended before that": {false, "", ""}, "and it failed by itself": {false, "exit 1", "; deploy command: "}} {
		t.Run(name, func(t *testing.T) {
			noticed := c.noticed
			f := fakeCluster(t)
			if noticed {
				beatFast(t)
			}
			dir := commands(t, f, `echo "configmap/a configured"; touch "`+f.path("applying")+`"; while [ ! -e "`+f.path("go")+`" ]; do sleep 0.05; done; `+c.end)
			f.put(kube.ReposState, "shop", `{"resources":["configmap/a"]}`)
			ended := make(chan error, 1)
			go func() { ended <- Run(Source{Dir: dir}, "alpha") }()
			waitFor(t, func() bool { return f.flagged("applying") })
			f.set("shop", `{"id":"another","commit":"new"}`)
			f.put(kube.ReposState, "shop", `{"resources":["configmap/newer"]}`)
			if noticed {
				waitFor(t, stop.Asked)
			}
			f.flag("go")
			err := <-ended
			const says = "another deploy or a destroy of this repository came after it in alpha, so this one stopped; what it applied stays"
			if !errors.Is(err, ErrOvertaken) || !strings.HasPrefix(err.Error(), says) || (c.also == "") != (err.Error() == says) || !strings.Contains(err.Error(), c.also) || stop.Asked() {
				t.Errorf("%v, asked to stop %t", err, stop.Asked())
			}
			same(t, "record", f.recorded("shop"), "configmap/newer")
			same(t, "list", f.listed("shop"), "configmap/a")
		})
	}
}

// Catches: a deploy that was overtaken and can't keep the names of what it applied, without a word.
func TestAnOvertakenDeploySaysWhenItsNamesArentKept(t *testing.T) {
	f := fakeCluster(t)
	dir := commands(t, f, `echo "configmap/a configured"; touch "`+f.path("applying")+`"; while [ ! -e "`+f.path("go")+`" ]; do sleep 0.05; done`)
	f.put(kube.ReposState, "shop", `{"resources":["configmap/a"]}`)
	ended := make(chan error, 1)
	go func() { ended <- Run(Source{Dir: dir}, "alpha") }()
	defer func() { f.flag("go") }()
	waitFor(t, func() bool { return f.flagged("applying") })
	f.set("shop", `{"id":"another","commit":"new"}`)
	f.put(kube.LeftoversState, "shop", "nonsense")
	f.flag("go")
	err := <-ended
	log, _ := os.ReadFile(LogFile("alpha", "shop"))
	if !errors.Is(err, ErrOvertaken) || !strings.Contains(string(log), "destroy may leave some of it: ploceus-leftovers/shop can't be read") {
		t.Errorf("%v\n%s", err, log)
	}
}

// Catches: a name that was known at the start and is forgotten, as a destroy cleared record and list while the commands
// of a deploy that then failed applied it again. The entry is still there: destroy removes it last.
func TestANameSurvivesADestroyDuringAFailedDeploy(t *testing.T) {
	for name, c := range map[string]struct{ from, value, now string }{
		"from the record":          {kube.ReposState, `{"resources":["configmap/a"]}`, `{}`},
		"from the list":            {kube.LeftoversState, `["configmap/a"]`, `[]`},
		"and no record to be read": {kube.ReposState, `{"resources":["configmap/a"]}`, "nonsense"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			dir := commands(t, f, `echo "configmap/b created"; touch "`+f.path("applying")+`"; while [ ! -e "`+f.path("go")+`" ]; do sleep 0.05; done; echo "configmap/a created"; exit 1`)
			f.put(c.from, "shop", c.value)
			ended := make(chan error, 1)
			go func() { ended <- Run(Source{Dir: dir}, "alpha") }()
			defer func() { f.flag("go") }()
			waitFor(t, func() bool { return f.flagged("applying") && slices.Contains(f.listed("shop"), "configmap/b") })
			f.put(c.from, "shop", c.now)
			f.flag("go")
			if err := <-ended; err == nil {
				t.Fatal("succeeded")
			}
			same(t, "list", f.listed("shop"), "configmap/a", "configmap/b")
		})
	}
}

// Catches: a deploy that succeeded and writes no record because the last look at its entry failed.
func TestAnEntryThatCantBeReadKeepsNoRecordBack(t *testing.T) {
	f := fakeCluster(t)
	dir := commands(t, f, `echo "configmap/a configured"; touch "`+f.path("no-entry")+`"`)
	if err := Run(Source{Dir: dir}, "alpha"); err != nil {
		t.Fatal(err)
	}
	same(t, "record", f.recorded("shop"), "configmap/a")
}

// Catches: what the commands print kept in memory, so that a deploy that prints a lot needs more room; a name after a
// line that never ends never read; and half a name, or one cut off in the middle of a long line, taken for a whole one.
func TestWhatTheCommandsPrintIsReadAndNotKept(t *testing.T) {
	f := fakeCluster(t)
	c := collect(&attempt{k: f.k, repo: "shop"}, nil, nil)
	c.Write([]byte("configmap/before created\n"))
	// 200 MB of output, of which one line of 50 MB, in pieces as big as a pipe gives them.
	piece := strings.Repeat("x", 1<<20)
	for range 200 {
		c.Write([]byte(piece + "\n"))
		if n := len(c.line.buf); n > lineLimit {
			t.Fatalf("%d bytes of one line kept", n)
		}
	}
	for range 50 {
		c.Write([]byte(piece))
		if n := len(c.line.buf); n > lineLimit {
			t.Fatalf("%d bytes of one line kept", n)
		}
	}
	c.Write([]byte("configmap/hidden created\nconfigmap/after created\nconfigmap/half"))
	c.end(true)
	same(t, "list", f.listed("shop"), "configmap/after", "configmap/before")
}

// Catches: output that looks like a step ending up in the reason, and a step missed because the line before it had no
// end.
func TestTheFailedStepIsOneFromTheManifest(t *testing.T) {
	f := fakeCluster(t)
	c := collect(&attempt{k: f.k, repo: "shop"}, nil, []string{"Set the image", "Apply"})
	c.Write([]byte("==> 2030-01-01T00:00:00Z Set the image\n+ kubectl apply -f Apply\n" +
		"==> 2030-01-01T00:00:01Z Apply\n==> 2030-01-01T00:00:02Z token=hunter22\n==> not a step"))
	c.end(false)
	if got := c.failedStep(); got != ` "Apply"` {
		t.Errorf("%q", got)
	}
	// Nothing of the rest named one of the commands.
	other := collect(&attempt{k: f.k, repo: "shop"}, nil, []string{"Apply"})
	other.Write([]byte("docker: no such image\n==> 2030-01-01T00:00:00Z Something\n"))
	other.end(false)
	if got := other.failedStep(); got != "" {
		t.Errorf("%q", got)
	}
}

// Catches: what the commands took away again staying on the record as one that runs, in any of the words kubectl has
// for that, and a removal not knowing what is still left of it.
func TestWhatTheCommandsTookAwayIsNotOnTheRecord(t *testing.T) {
	for _, said := range []string{`deleted`, `force deleted`, `deleted from alpha namespace`,
		`force deleted from alpha namespace`} {
		t.Run(said, func(t *testing.T) {
			f := fakeCluster(t)
			lookFast(t)
			dir := commands(t, f, `echo "deployment.apps/shop created"; echo 'deployment.apps "shop" `+said+`'`)
			if err := Run(Source{Dir: dir}, "alpha"); err != nil {
				t.Fatal(err)
			}
			same(t, "record", f.recorded("shop"))
			same(t, "list", f.listed("shop"), "deployment.apps/shop")
			f.put(kube.InfraState, kube.InfraKey, `{}`) // what destroy goes over last
			if said, err := destroyed(t); err != nil || !strings.Contains(said, `"deployment.apps/shop" deleted`) {
				t.Errorf("destroy: %v %q", err, said)
			}
		})
	}
}

// Catches: a workload that a forced replace made anew counted as taken away, so it isn't waited for and leaves the record.
func TestAForcedReplaceLeavesWhatWasApplied(t *testing.T) {
	f := fakeCluster(t)
	dir := commands(t, f, `echo "deployment.apps/shop created"; echo 'deployment.apps "shop" deleted'; `+
		`echo "deployment.apps/shop replaced"; echo "service/shop replaced"`)
	f.write(t, "workloads", workload("Deployment", "shop", 0))
	if err := Run(Source{Dir: dir}, "alpha"); err != nil {
		t.Fatal(err)
	}
	same(t, "record", f.recorded("shop"), "deployment.apps/shop")
}

// Catches: the output of the commands kept while they run, so that a deploy that prints a lot needs as much memory.
func TestARunningDeployKeepsNoneOfWhatTheCommandsPrinted(t *testing.T) {
	const printed = 8 << 20
	f := fakeCluster(t)
	dir := commands(t, f, fmt.Sprintf(`head -c %d /dev/zero | LC_ALL=C tr '\0' x | LC_ALL=C fold -w 999; echo; `, printed)+
		`echo "configmap/after created"; while [ ! -e "`+f.path("go")+`" ]; do sleep 0.05; done`)
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := heap()
	ended := make(chan error, 1)
	go func() { ended <- Run(Source{Dir: dir}, "alpha") }()
	defer func() {
		f.flag("go")
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}()
	waitFor(t, func() bool { return slices.Contains(f.listed("shop"), "configmap/after") }) // all before it was read
	if grown := heap() - before; grown > printed/4 {
		t.Errorf("%d bytes more in use after %d were printed", grown, printed)
	}
}

// Catches: a name that the commands applied again left out of what is waited for, and one they took away waited for.
func TestWhatIsAppliedAgainIsWaitedForAgain(t *testing.T) {
	const applies = `echo "deployment.apps/shop created"; echo 'deployment.apps "shop" deleted'; ` +
		`echo "deployment.apps/shop created"`
	f := fakeCluster(t)
	lookFast(t)
	dir := commands(t, f, applies)
	err := Run(Source{Dir: dir}, "alpha")
	if err == nil || !strings.Contains(err.Error(), "deployed, but not there: shop (Deployment)") {
		t.Errorf("gone after that: %v", err)
	}
	// One that is there again is on the record.
	f = fakeCluster(t)
	dir = commands(t, f, applies)
	f.write(t, "workloads", workload("Deployment", "shop", 0))
	if err := Run(Source{Dir: dir}, "alpha"); err != nil {
		t.Fatal(err)
	}
	same(t, "record", f.recorded("shop"), "deployment.apps/shop")
}

// Catches: a delete in another namespace taken for one here, so that what runs here stops being waited for and leaves
// the record.
func TestADeleteSomewhereElseLeavesWhatRunsHere(t *testing.T) {
	f := fakeCluster(t)
	dir := commands(t, f, `echo "deployment.apps/shop unchanged"; `+
		`echo 'deployment.apps "shop" deleted from beta namespace'`)
	awake(t, f, "shop")
	if err := Run(Source{Dir: dir}, "alpha"); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(LogFile("alpha", "shop"))
	if !strings.Contains(string(log), "no deployment or statefulset changed, and they already run") {
		t.Errorf("%s", log)
	}
	same(t, "record", f.recorded("shop"), "deployment.apps/shop")
}

// awake puts one settled Deployment of each name in the environment, each with a pod that has been running for a year.
func awake(t *testing.T, f fake, names ...string) {
	t.Helper()
	f.clock("2030-01-01T00:00:00Z")
	var workloads, pods []string
	for _, name := range names {
		workloads = append(workloads, workload("Deployment", name, 1))
		pods = append(pods, `{"metadata":{"name":"`+name+`-1"},"status":{"containerStatuses":[`+
			`{"ready":true,"state":{"running":{"startedAt":"2026-01-01T00:00:00Z"}}}]}}`)
	}
	f.write(t, "workloads", strings.Join(workloads, ","))
	f.write(t, "pods", strings.Join(pods, ","))
}

// workload is one Kubernetes has settled, with the kind, the name and the replicas given.
func workload(kind, name string, replicas int) string {
	return fmt.Sprintf(`{"kind":%q,"metadata":{"name":%q,"uid":%q,"generation":1},"spec":{"replicas":%d},`+
		`"status":{"observedGeneration":1,"replicas":%d,"readyReplicas":%d,"updatedReplicas":%d}}`,
		kind, name, name, replicas, replicas, replicas, replicas)
}

// Catches: a deploy that needs a login for the registry although it has no image to look up.
func TestADeployWithoutImagesNeedsNoLogin(t *testing.T) {
	f := fakeCluster(t)
	dir := deployable(t, f)
	f.write(t, "registry.json", "nonsense")
	if err := applies(t, f, dir, false, "configmap/a"); err != nil {
		t.Fatal(err)
	}
}

// Catches: a list that a neighbour changes for ever, without a word on what to do.
func TestAListThatStaysBusySaysToTryAgain(t *testing.T) {
	f := fakeCluster(t)
	f.put(kube.LeftoversState, "other", `[]`)
	f.flag("always-busy")
	if _, err := f.k.ChangeLeftovers("shop", []string{"service/shop"}, nil); err == nil || !strings.HasSuffix(err.Error(), "changes all the time; try again") {
		t.Errorf("%v", err)
	}
}

// Catches: a removal that waited and, after looking at the objects, takes what a deploy that began meanwhile has, also
// its record when none of them was live, or goes on although the entry can't be read any more.
func TestARemovalThatWaitedLooksAtTheEntryAgain(t *testing.T) {
	const newer = `{"id":"b","started":"2001-01-01T00:00:00Z","seen":"2001-01-01T00:00:00Z"}`
	for name, c := range map[string]struct {
		live, says string
		unread     bool
	}{
		"its objects are live": {"", "shop is being deployed in alpha", false},
		"none of them is":      {`{"kind":"List","items":[]}`, "shop is being deployed in alpha", false},
		"the entry is unread":  {"", "nothing was removed: kubectl get", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := removable(t)
			f.put(kube.ReposState, "shop", `{"resources":["service/shop"]}`)
			if c.live != "" {
				f.flag("live")
				f.write(t, "live", c.live)
			}
			if c.unread {
				stops(t)
				stopAsked = func() bool { // asked right before the objects are read
					f.flag("no-entry")
					return false
				}
			} else {
				f.write(t, "after-get", kube.DeploysState+" "+newer)
			}
			seen := ""
			err := destroy(io.Discard, "shop", "alpha", &seen)
			if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(f.calls(), "delete ") {
				t.Errorf("%v\n%s", err, f.calls())
			}
			same(t, "record", f.recorded("shop"), "service/shop")
		})
	}
}

// Catches: an error about a list that doesn't say where it is or what to do, that prints what the list holds, or that
// offers to take away the list that keeps a neighbour's objects.
func TestAListThatCantBeReadSaysWhatToRepair(t *testing.T) {
	const (
		at     = "; put a JSON list of names at that key of the ConfigMap"
		own    = at + ", or take the key away, and then what it named stays"
		others = at + ": without the key, this removal can delete what that repository applied too"
	)
	for name, c := range map[string]struct {
		breaks             func(f fake)
		repo, says, repair string
	}{
		"its own":          {func(f fake) { f.put(kube.LeftoversState, "shop", "hunter22") }, "shop", "nothing was removed: ", own},
		"a neighbour's":    {func(f fake) { f.put(kube.LeftoversState, "other", "hunter22") }, "other", "nothing was removed: ", others},
		"broken meanwhile": {func(f fake) { f.write(t, "after-get", kube.LeftoversState+" hunter22") }, "other", "so nothing was removed: ", others},
	} {
		t.Run(name, func(t *testing.T) {
			f := removable(t)
			f.put(kube.LeftoversState, "shop", `["service/shop"]`)
			c.breaks(f)
			_, err := destroyed(t)
			want := c.says + "ploceus-leftovers/" + c.repo + " can't be read" + c.repair
			if err == nil || !strings.HasSuffix(err.Error(), want) || strings.Contains(err.Error(), "hunter22") || strings.Contains(f.calls(), "delete ") {
				t.Errorf("%v\n%s", err, f.calls())
			}
		})
	}
}

// removable is an environment in which destroy runs.
func removable(t *testing.T) fake {
	t.Helper()
	f := fakeCluster(t)
	t.Setenv("PLOCEUS_HOME", f.dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "test")
	f.put(kube.ReposState, "other", `{}`)
	f.put(kube.Activity, "last", "")
	f.put(kube.InfraState, kube.InfraKey, `{}`)
	return f
}

func destroyed(t *testing.T) (said string, err error) {
	t.Helper()
	var out strings.Builder
	err = Destroy(&out, "shop", "alpha")
	return out.String(), err
}

// Catches: a removal that takes what a neighbour, the infra or the shared infra uses, or a volume, also when the own
// record spells it in another way than kubectl prints it.
func TestARemovalKeepsWhatOthersUse(t *testing.T) {
	f := removable(t)
	f.put(kube.ReposState, "shop", `{"resources":["deploy/theirs","pvc/data"]}`)
	f.put(kube.LeftoversState, "shop", `["deploy/mine","svc/listed","deploy/redis","svc/keycloak","..."]`)
	f.put(kube.ReposState, "other", `{"resources":["deployment.apps/theirs"]}`)
	f.put(kube.LeftoversState, "other", `["service/listed"]`)
	object := func(version, kind, name, meta string) string {
		return fmt.Sprintf(`{"apiVersion":%q,"kind":%q,"metadata":{"name":%q%s}}`, version, kind, name, meta)
	}
	f.flag("live")
	f.write(t, "live", `{"kind":"List","items":[`+strings.Join([]string{
		object("apps/v1", "Deployment", "theirs", ""),
		object("v1", "PersistentVolumeClaim", "data", ""),
		object("apps/v1", "Deployment", "mine", ""),
		object("v1", "Service", "listed", ""),
		object("apps/v1", "Deployment", "redis", `,"annotations":{"meta.helm.sh/release-name":"infra"}`),
		object("v1", "Service", "keycloak", `,"labels":{"ploceus.dev/shared-alias":"true"}`),
	}, ",")+`]}`)
	said, err := destroyed(t)
	for _, want := range []string{
		"kept deployment.apps/theirs (also applied by another repo)\n",
		"kept persistentvolumeclaim/data\n",
		"kept service/listed (also applied by another repo)\n",
		"kept deployment.apps/redis (part of the infra)\n",
		"kept service/keycloak (points at the shared infra)\n",
		"more was applied than the environment keeps names of",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("no %q in %q", want, said)
		}
	}
	if err != nil || !strings.Contains(f.calls(), "delete --ignore-not-found deployment.apps/mine\n") {
		t.Errorf("%v\n%s", err, f.calls())
	}
	same(t, "list", f.listed("shop"))
	same(t, "the neighbour's list", f.listed("other"), "service/listed")
}

// Catches: a removal in a closed environment that deletes what was applied, as the API server lets a delete through,
// and fails only at the record.
func TestARemovalOfAClosedEnvironmentRemovesNothing(t *testing.T) {
	f := removable(t)
	f.put(kube.LeftoversState, "shop", `["deploy/mine"]`)
	f.flag("closed")
	if _, err := destroyed(t); err == nil || err.Error() != kube.ClosedWhy("alpha") || strings.Contains(f.calls(), "delete") {
		t.Errorf("%v\n%s", err, f.calls())
	}
}

// Catches: a removal that takes an environment for open although it couldn't read that, and deletes in a closed one.
func TestARemovalThatCantReadWhetherItIsClosedRemovesNothing(t *testing.T) {
	f := removable(t)
	f.put(kube.LeftoversState, "shop", `["deploy/mine"]`)
	f.flag("no-namespace")
	if _, err := destroyed(t); err == nil || !strings.Contains(err.Error(), "nothing was removed") || strings.Contains(f.calls(), "delete") {
		t.Errorf("%v\n%s", err, f.calls())
	}
}

// Catches: a list that a developer wrote and that reaches kubectl, which would print a file of the container.
func TestARemovalReadsNamesOfResourcesOnly(t *testing.T) {
	f := removable(t)
	f.put(kube.LeftoversState, "shop", `["service/shop","-f=/registry-login/config.json"]`)
	_, err := destroyed(t)
	if err == nil || !strings.Contains(err.Error(), "names no resource") || strings.Contains(f.calls(), "--ignore-not-found") {
		t.Errorf("%v\n%s", err, f.calls())
	}
}

// Catches: a removal that goes on although it doesn't know what is its own, and a value of a Secret in what it says.
func TestARemovalInDoubtRemovesNothing(t *testing.T) {
	const secretObject = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"s"},"data":{"password":"aHVzaA=="}}`
	for name, c := range map[string]struct {
		breaks func(f fake)
		says   string
	}{
		"a neighbour's list":   {func(f fake) { f.put(kube.LeftoversState, "other", "nonsense") }, "ploceus-leftovers/other can't be read"},
		"a neighbour's record": {func(f fake) { f.put(kube.ReposState, "other", "nonsense") }, "ploceus-repos/other"},
		"the get":              {func(f fake) { f.flag("no-get") }, "nothing was removed: kubectl get:"},
		"the answer": {func(f fake) { f.flag("live"); _ = os.WriteFile(f.path("live"), []byte(secretObject+"aHVzaA=="), 0o600) },
			"something else than objects"},
	} {
		t.Run(name, func(t *testing.T) {
			f := removable(t)
			f.put(kube.LeftoversState, "shop", `["secret/s"]`)
			c.breaks(f)
			said, err := destroyed(t)
			if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(said+err.Error(), "aHVzaA") || strings.Contains(f.calls(), "delete ") {

				t.Errorf("%v %q\n%s", err, said, f.calls())
			}
		})
	}
	// One object comes back by itself, and none as nothing at all.
	for answer, deletes := range map[string]string{secretObject: "delete --ignore-not-found secret/s\n", "": ""} {
		f := removable(t)
		f.put(kube.LeftoversState, "shop", `["secret/s"]`)
		f.flag("live")
		f.write(t, "live", answer)
		said, err := destroyed(t)
		if err != nil || strings.Contains(said, "aHVzaA") || strings.Contains(f.calls(), "delete ") != (deletes != "") || !strings.Contains(f.calls(), deletes) {
			t.Errorf("%q: %v %q\n%s", answer, err, said, f.calls())
		}
		same(t, "list", f.listed("shop"))
	}
}

// Catches: a removal that decides on what it read before it looked at the objects, or deletes after it was asked to stop.
func TestARemovalLooksAgainBeforeItDeletes(t *testing.T) {
	for name, c := range map[string]struct{ change, says string }{
		"a neighbour records it": {kube.ReposState + ` {"resources":["service/shop"]}`, ""},
		"a neighbour lists it":   {kube.LeftoversState + ` ["service/shop"]`, ""},
		"a record breaks":        {kube.ReposState + " nonsense", "what the other repositories applied isn't known, so nothing was removed: ploceus-repos/other"},
		"a list breaks":          {kube.LeftoversState + " nonsense", "nothing was removed: ploceus-leftovers/other can't be read"},
		"somebody asks to stop":  {"", "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			f := removable(t)
			f.put(kube.LeftoversState, "shop", `["service/shop"]`)
			if c.change == "" {
				stops(t)
				stopAsked = func() bool { return f.flagged("got") }
			} else {
				f.write(t, "after-get", c.change)
			}
			_, err := destroyed(t)
			if (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) || strings.Contains(f.calls(), "delete ") ||
				err != nil && strings.Contains(err.Error(), "JSON list") != (name == "a list breaks") { // advice about a list for another fault

				t.Errorf("%v\n%s", err, f.calls())
			}
		})
	}
}

// Catches: "is not deployed" for a repository of which only a list or a failed deploy is left.
func TestARemovalOfWhatNeverSucceeded(t *testing.T) {
	f := removable(t)
	f.put(kube.LeftoversState, "shop", `["service/shop"]`)
	if said, err := destroyed(t); err != nil || !strings.Contains(said, `"service/shop" deleted`) {
		t.Errorf("only a list: %v %q", err, said)
	}
	f = removable(t)
	f.set("shop", `{"ended":"2001-01-01T00:00:00Z","reason":"no luck"}`)
	if said, err := destroyed(t); err != nil || said != "" || f.entry("shop") != "" {
		t.Errorf("only a failed entry: %v %q", err, said)
	}
	// One that was killed a moment ago still counts as running: its commands may go on just then.
	for _, seen := range []string{"2000-01-01T00:00:00Z", "2001-01-01T00:00:00Z"} {
		f = removable(t)
		f.set("shop", `{"started":"2000-01-01T00:00:00Z","seen":"`+seen+`"}`)
		if said, err := destroyed(t); err != nil || !strings.Contains(said, "shop: its deploy never wrote its end and may still be going on; what it makes after this isn't known. Deploy again and remove it to be sure") {
			t.Errorf("cut off, seen %s: %v %q", seen, err, said)
		}
	}
}

// Catches: a removal that stopped after its delete and can't be finished.
func TestARemovalThatStoppedHalfwayIsFinished(t *testing.T) {
	f := removable(t)
	f.put(kube.LeftoversState, "shop", `["service/shop"]`)
	f.flag("no-record")
	if _, err := destroyed(t); err == nil {
		t.Fatal("succeeded")
	}
	f.unflag("no-record")
	f.flag("live") // what was deleted is gone
	if _, err := destroyed(t); err != nil {
		t.Fatal(err)
	}
	same(t, "list", f.listed("shop"))
}

// Catches: status silent about what a failed deploy left, alarm about one that runs, or nothing for only a list.
func TestStatusCountsWhatIsntOnRecord(t *testing.T) {
	f := fakeCluster(t)
	f.clock("2030-01-01T00:00:00Z")
	f.put(kube.ReposState, "shop", `{"resources":["service/shop"]}`)
	f.put(kube.LeftoversState, "shop", `["service/shop","service/a","service/b","persistentvolumeclaim/c","..."]`)
	f.put(kube.LeftoversState, "lost", `["service/d"]`)
	f.put(kube.LeftoversState, "busy", `["service/e"]`)
	f.set("busy", `{"started":"2030-01-01T00:00:00Z","seen":"2030-01-01T00:00:00Z"}`)
	f.put(kube.ReposState, "other", `{"resources":["service/recorded"]}`)
	f.put(kube.LeftoversState, "other", `["service/listed"]`)
	f.put(kube.LeftoversState, "shared", `["service/recorded","service/listed"]`) // destroy keeps both
	var out strings.Builder
	if err := RepoStatus(f.k, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"shop: 2 objects that aren't part of what is on record are still here; destroy removes them too\n",
		"lost: 1 object that isn't part of what is on record is still here; destroy removes it too\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %q", want, out.String())
		}
	}
	if strings.Contains(out.String(), "shared: ") || strings.Contains(out.String(), "other: 1 object") {
		t.Errorf("about what destroy keeps: %q", out.String())
	}
	if strings.Contains(out.String(), "busy: 1 object") {
		t.Errorf("about one that is deploying: %q", out.String())
	}
	f.put(kube.LeftoversState, "lost", "nonsense")
	out.Reset()
	if err := RepoStatus(f.k, &out); err != nil || !strings.Contains(out.String(), "note: ploceus-leftovers/lost can't be read") || !strings.Contains(out.String(), "shop: ") {
		t.Errorf("%v %q", err, out.String())
	}
}
