package wake

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
)

// runClusterOf is a cluster with the environments env0 and env1, env-going that is being deleted, and one node of 1000 Mi
// of which used are taken. Only a question for the label gets the Jobs of runs alone. patches gives what was patched,
// with the manifest that came on stdin behind it.
func runClusterOf(t *testing.T, used int, patched, jobs, unlabelled string, workloads ...string) (patches func() []string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("environments", `{"items":[{"metadata":{"name":"env0"}},{"metadata":{"name":"env1"}},{"metadata":{"name":"env-going","deletionTimestamp":"2030-01-01T08:00:00Z"}}]}`)
	write("workloads", `{"items":[`+strings.Join(workloads, ",")+`]}`)
	write("jobs", `{"items":[`+jobs+`]}`)
	write("all-jobs", `{"items":[`+strings.Trim(jobs+","+unlabelled, ",")+`]}`)
	write("nodes", `{"items":[{"metadata":{"name":"b"},"status":{"allocatable":{"memory":"1000Mi","cpu":"4"},"conditions":[{"type":"Ready","status":"True"}]}}]}`)
	write("metrics", fmt.Sprintf(`{"items":[{"metadata":{"name":"b"},"usage":{"memory":"%dMi","cpu":"1"}}]}`, used))
	answer := "cat $d/jobs"
	if jobs == "refused" {
		answer = "echo 'jobs is forbidden' >&2; exit 1"
	}
	write("kubectl", "#!/bin/sh\nd='"+dir+"'\ncase \"$*\" in\n*' namespaces '*) cat $d/environments;;\n*deployments,statefulsets*) cat $d/workloads;;\n"+
		"*'get -o json jobs -A -l "+kube.RunLabel+"') "+answer+";;\n*' jobs '*) cat $d/all-jobs;;\n*'--raw '*) cat $d/metrics;;\n*' nodes') cat $d/nodes;;\n"+
		"*' patch '*) echo \"$* $(cat)\" >> $d/patches; "+patched+";;\n*) echo unknown call >&2; exit 1;;\nesac\n")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() []string {
		raw, _ := os.ReadFile(filepath.Join(dir, "patches"))
		return slices.DeleteFunc(strings.Split(string(raw), "\n"), func(l string) bool { return l == "" })
	}
}

// runJob is a Job of a run of 300 Mi, made at 08:00. annotations and status are the inside of those objects.
func runJob(ns, name string, suspended bool, annotations, status string) string {
	return fmt.Sprintf(`{"kind":"Job","metadata":{"name":%q,"namespace":%q,"uid":"%s-%s","resourceVersion":"5","generation":1,"creationTimestamp":"2030-01-01T08:00:00Z","annotations":{%s}},
		"spec":{"suspend":%t,"template":{"spec":{"containers":[{"name":"run","resources":{"requests":{"memory":"300Mi"}}}]}}},"status":{%s}}`,
		name, ns, ns, name, annotations, suspended, status)
}

func askedAt(at string) string { return `"ploceus.dev/wake-requested":"2030-01-01T` + at + `Z"` }

// releasedAgo says that a run was let go that long before the start.
func releasedAgo(ago time.Duration) string {
	return `"ploceus.dev/waking":"` + start.Add(-ago).Format(time.RFC3339) + `"`
}

// app is a queued workload of 300 Mi.
func app(ns, name, at string) string {
	return fmt.Sprintf(`{"kind":"Deployment","metadata":{"name":%q,"namespace":%q,"resourceVersion":"2","annotations":{"ploceus.dev/replicas":"1",%s}},
		"spec":{"replicas":0,"template":{"spec":{"containers":[{"name":"c","resources":{"requests":{"memory":"300Mi"}}}]}}}}`, name, ns, askedAt(at))
}

// letGo names what these patches started, in order.
func letGo(patches []string) (names []string) {
	for _, p := range patches {
		switch {
		case strings.Contains(p, `"suspend":false`):
			_, after, _ := strings.Cut(p, `"kind":"Job","metadata":{"name":"`)
			name, _, _ := strings.Cut(after, `"`)
			names = append(names, name)
		case strings.Contains(p, `"replicas":1`):
			names = append(names, strings.Fields(p)[4])
		}
	}
	return names
}

func round(t *testing.T, slots int) {
	t.Helper()
	if err := Round(kube.Cluster{}, slots, start, lease.Sightings{}, nil); err != nil {
		t.Fatal(err)
	}
}

// Catches: a suspended run that is never released, or released by another patch than one that ends the suspension,
// notes when, takes the message off and holds only for the Job as read; a patch by name, for which kubectl reads the Job,
// which the account may not; and what a run once said of itself taken for its state.
func TestARoundReleasesASuspendedRun(t *testing.T) {
	const want = `-n env0 patch -f - --type=merge -p {"metadata":{"annotations":{"ploceus.dev/wake-message":null,"ploceus.dev/waking":"2030-01-01T09:00:00Z"},"resourceVersion":"5"},"spec":{"suspend":false}} ` +
		`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"run-a","namespace":"env0"}}`
	for name, annotations := range map[string]string{
		"asked":                   askedAt("08:30:00") + `,"ploceus.dev/wake-message":"waits for its turn"`,
		"nothing on it":           "",
		"a start of before on it": releasedAgo(time.Hour),
		"marked as replaced":      `"ploceus.dev/replaced-by":"somebody"`,
	} {
		patches := runClusterOf(t, 100, "", runJob("env0", "run-a", true, annotations, ""), "")
		round(t, 4)
		if got := patches(); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Catches: a run released without room, and a round that releases over what the one before started and that still starts.
func TestARunIsReleasedOnlyWithRoom(t *testing.T) {
	queued := runJob("env0", "run-b", true, askedAt("08:30:00"), "")
	for name, c := range map[string]struct {
		used, slots int
		jobs        string
		want        []string
	}{
		"no room":                     {700, 4, queued, nil},
		"room for one of two":         {400, 4, runJob("env0", "run-a", true, askedAt("08:00:00"), "") + "," + queued, []string{"run-a"}},
		"the first still starts":      {400, 4, runJob("env0", "run-a", false, releasedAgo(2*time.Second), "") + "," + queued, nil},
		"the first takes the slot":    {0, 1, runJob("env0", "run-a", false, releasedAgo(2*time.Second), `"active":1`) + "," + queued, nil},
		"the first gets further":      {400, 4, runJob("env0", "run-a", false, releasedAgo(time.Minute), `"active":1`) + "," + queued, nil},
		"a pod refused for 40 s":      {400, 1, runJob("env0", "run-a", false, releasedAgo(40*time.Second), `"active":0`) + "," + queued, []string{"run-b"}},
		"no pod yet after 10 s":       {400, 1, runJob("env0", "run-a", false, releasedAgo(10*time.Second), `"active":0`) + "," + queued, nil},
		"the pod came later":          {400, 1, runJob("env0", "run-a", false, releasedAgo(time.Minute), `"active":1`) + "," + queued, nil},
		"its image is still pulled":   {400, 4, runJob("env0", "run-a", false, releasedAgo(3*time.Minute), `"active":1,"ready":0`) + "," + queued, nil},
		"almost never ready":          {400, 1, runJob("env0", "run-a", false, releasedAgo(stuckAfter-time.Second), `"active":1`) + "," + queued, nil},
		"never ready":                 {400, 1, runJob("env0", "run-a", false, releasedAgo(stuckAfter), `"active":1`) + "," + queued, []string{"run-b"}},
		"ended":                       {400, 1, runJob("env0", "run-a", false, releasedAgo(time.Minute), `"succeeded":1`) + "," + queued, []string{"run-b"}},
		"ended without a pod":         {400, 1, runJob("env0", "run-a", false, releasedAgo(time.Second), `"conditions":[{"type":"Failed","status":"True"}]`) + "," + queued, []string{"run-b"}},
		"ended while suspended":       {400, 1, runJob("env0", "run-a", true, "", `"conditions":[{"type":"Failed","status":"True"}]`) + "," + queued, []string{"run-b"}},
		"running that nobody started": {400, 1, runJob("env0", "run-a", false, "", `"active":1`) + "," + queued, []string{"run-b"}},
	} {
		patches := runClusterOf(t, c.used, "", c.jobs, "")
		round(t, c.slots)
		got := patches()
		if !slices.Equal(letGo(got), c.want) {
			t.Errorf("%s: released %q, want %q: %q", name, letGo(got), c.want, got)
		}
		// Only run-b and, where it waits, a queued run-a get a patch: nothing on these has to be cleared.
		for _, p := range got {
			if strings.Contains(p, `"name":"run-a"`) && len(c.want) > 0 && c.want[0] != "run-a" {
				t.Errorf("%s: patched %q", name, p)
			}
		}
	}
}

// Catches: a second line for runs, so that an environment that asked later goes first, and an order in one environment
// other than infra, workloads, runs by the time they asked.
func TestRunsWaitInTheSameLine(t *testing.T) {
	db := strings.Replace(app("env0", "zdb", "08:50:00"), `"annotations":{`, `"annotations":{"meta.helm.sh/release-name":"infra",`, 1)
	for name, c := range map[string]struct {
		slots     int
		jobs      string
		workloads []string
		want      []string
	}{
		"the run asked first":          {1, runJob("env1", "run-a", true, askedAt("08:00:00"), ""), []string{app("env0", "api", "08:30:00")}, []string{"run-a"}},
		"the workload asked first":     {1, runJob("env1", "run-a", true, askedAt("08:30:00"), ""), []string{app("env0", "api", "08:00:00")}, []string{"api"}},
		"made before the other asked":  {1, runJob("env1", "run-a", true, "", ""), []string{app("env0", "api", "08:30:00")}, []string{"run-a"}},
		"after a workload of its own":  {1, runJob("env0", "a-run", true, askedAt("08:00:00"), ""), []string{app("env0", "web", "08:30:00")}, []string{"web"}},
		"runs by the time they asked":  {1, runJob("env0", "run-a", true, askedAt("08:40:00"), "") + "," + runJob("env0", "run-b", true, askedAt("08:20:00"), ""), nil, []string{"run-b"}},
		"infra, workloads, then runs":  {4, runJob("env0", "a-run", true, askedAt("08:00:00"), ""), []string{app("env0", "api", "08:30:00")}, []string{"api", "a-run"}},
		"a run waits for no infra":     {4, runJob("env0", "run-a", true, "", ""), []string{db}, []string{"zdb", "run-a"}},
		"a run is never infra":         {1, runJob("env0", "run-a", true, `"meta.helm.sh/release-name":"infra"`, ""), []string{app("env0", "api", "08:30:00")}, []string{"api"}},
		"one too large for every node": {4, strings.Replace(runJob("env0", "run-a", true, askedAt("08:00:00"), ""), "300Mi", "2000Mi", 1), []string{app("env1", "api", "08:30:00")}, []string{"api"}},
	} {
		patches := runClusterOf(t, 100, "", c.jobs, "", c.workloads...)
		round(t, c.slots)
		if got := letGo(patches()); !slices.Equal(got, c.want) {
			t.Errorf("%s: released %q, want %q", name, got, c.want)
		}
	}
}

// Catches: Jobs that can't be read and stop the waking of workloads, or that nobody hears of.
func TestWorkloadsWakeWhenTheJobsCantBeRead(t *testing.T) {
	for name, c := range map[string]struct {
		workloads []string
		want      []string
	}{"with a workload": {[]string{app("env0", "api", "08:30:00")}, []string{"api"}}, "with nothing queued": {nil, nil}} {
		patches := runClusterOf(t, 100, "", "refused", "", c.workloads...)
		err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, nil)
		if got := letGo(patches()); err == nil || !strings.Contains(err.Error(), "jobs is forbidden") || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, released %q", name, err, got)
		}
	}
}

// Catches: a Job that is nobody's run released: one without the label, one outside an environment, or one in an
// environment that is being deleted.
func TestOnlyRunsOfEnvironmentsAreReleased(t *testing.T) {
	outside := runJob("ploceus-builds", "build", true, "", "") + "," + runJob("env-going", "run-a", true, "", "")
	patches := runClusterOf(t, 100, "", outside, runJob("env0", "nightly", true, "", ""))
	round(t, 4)
	if got := patches(); len(got) != 0 {
		t.Errorf("patched %q", got)
	}
}

// Catches: a run that was changed meanwhile released all the same, or reported as a failure or as started.
func TestARunThatChangedMeanwhileIsNotReleased(t *testing.T) {
	patches := runClusterOf(t, 100, "echo Conflict >&2; exit 1", runJob("env0", "run-a", true, "", ""), "")
	round(t, 4)
	if got := patches(); len(got) != 1 || !strings.Contains(got[0], `"resourceVersion":"5"`) {
		t.Errorf("patched %q", got)
	}
	var w kube.Workload
	w.Kind, w.Metadata.Namespace, w.Metadata.Name, w.Metadata.Annotations = "Job", "env0", "run-a", map[string]string{kube.ReplicasKey: "1"}
	var log strings.Builder
	if err := release(kube.Cluster{}, &log, w, start); err == nil || !strings.Contains(log.String(), "env0/Job/run-a not started") {
		t.Errorf("%v, logged %q", err, log.String())
	}
}

// Catches: a run whose count of replicas is not a number, released with a count that was never read.
func TestARunWithABrokenCountIsNotReleased(t *testing.T) {
	patches := runClusterOf(t, 100, "exit 0", runJob("env0", "run-a", true, "", ""), "")
	var w kube.Workload
	w.Kind, w.Metadata.Namespace, w.Metadata.Name, w.Metadata.Annotations = "Job", "env0", "run-a", map[string]string{kube.ReplicasKey: "many"}
	var log strings.Builder
	if err := release(kube.Cluster{}, &log, w, start); err == nil {
		t.Errorf("released a run whose count is not a number, logged %q", log.String())
	}
	if got := patches(); len(got) != 0 {
		t.Errorf("patched %q", got)
	}
}

// Catches: a run that waits without saying why, and a message that is written again every round.
func TestAWaitingRunSaysWhyOnce(t *testing.T) {
	patches := runClusterOf(t, 700, "", runJob("env0", "run-a", true, "", ""), "")
	round(t, 4)
	got := patches()
	if len(got) != 1 {
		t.Fatalf("patched %q", got)
	}
	_, message, _ := strings.Cut(got[0], `"ploceus.dev/wake-message":"`)
	message, _, _ = strings.Cut(message, `"`)
	if !strings.HasPrefix(message, "no node has room: run-a needs 300 MiB") || strings.Contains(got[0], "suspend") {
		t.Errorf("patched %q", got)
	}
	again := runClusterOf(t, 700, "", runJob("env0", "run-a", true, `"ploceus.dev/wake-message":"`+message+`"`, ""), "")
	round(t, 4)
	if got := again(); len(got) != 0 {
		t.Errorf("written again: %q", got)
	}
}

// Catches: a run that holds slots and memory again once its command ended and its pod, which goes on, is no longer
// ready; and times noted on a run.
func TestAReadyRunStaysReady(t *testing.T) {
	const want = `-n env0 patch -f - --type=merge -p {"metadata":{"annotations":{"ploceus.dev/waking":null},"resourceVersion":"5"}} ` +
		`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"run-a","namespace":"env0"}}`
	patches := runClusterOf(t, 100, "", runJob("env0", "run-a", false, releasedAgo(time.Hour), `"active":1,"ready":1`), "")
	round(t, 4)
	if got := patches(); len(got) != 1 || got[0] != want {
		t.Errorf("ready: %q", got)
	}
	var ended []string
	for _, name := range []string{"run-a", "run-b", "run-c", "run-d"} {
		ended = append(ended, runJob("env0", name, false, "", `"active":1,"ready":0`))
	}
	patches = runClusterOf(t, 0, "", strings.Join(ended, ","), "", app("env1", "api", "08:30:00"))
	round(t, 4)
	if got := patches(); len(got) != 1 || !slices.Equal(letGo(got), []string{"api"}) {
		t.Errorf("ended: %q", got)
	}
}

// Catches: a request for a node taken back, or what is remembered of it lost, in a round in which the Jobs can't be
// read, though a run may wait for that node.
func TestTheNodeRequestStaysWhenTheJobsCantBeRead(t *testing.T) {
	asked := strings.Replace(up, `"values":["a"]`, `"values":["b"]`, 1)
	for name, c := range map[string]struct {
		jobs      string
		workloads []string
		want      []string
	}{
		"nothing else queued": {"refused", []string{asked}, nil},
		"a workload queued":   {"refused", []string{asked, app("env0", "api", "08:30:00")}, []string{"api"}},
		"read: a run waits":   {runJob("env0", "run-a", true, `"ploceus.dev/wake-message":"x"`, ""), []string{asked}, nil},
	} {
		used := 100
		if c.want == nil {
			used = 700
		}
		patches := runClusterOf(t, used, "", c.jobs, "", c.workloads...)
		gave := unplaced{id: "env0/Job/run-z", pod: 5000, count: 1}
		since := start.Add(-2 * time.Minute)
		room := &NodeRequest{Max: 3, since: since, whom: "env0/Job/run-a", given: map[string]unplaced{gave.id: gave}, largest: 1000}
		err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, room)
		got := patches()
		if (err != nil) != (c.jobs == "refused") || !slices.Equal(letGo(got), c.want) || strings.Contains(strings.Join(got, "\n"), "Deployment node-request") {
			t.Errorf("%s: %v, patched %q", name, err, got)
		}
		if c.jobs == "refused" && (!room.since.Equal(since) || room.whom != "env0/Job/run-a" || room.given[gave.id] != gave) {
			t.Errorf("%s: remembered %+v", name, room)
		}
	}
}

// Catches: Jobs that stay unreadable and keep a workload from the node it waits for, or a request from being taken back
// when its node joined or a workload that fits waits; and one taken back because only what fits nowhere is seen.
func TestUnreadJobsDontStopTheNodeRequest(t *testing.T) {
	const on, off = `"replicas":1`, `"replicas":0`
	forB := strings.Replace(up, `"values":["a"]`, `"values":["b"]`, 1)
	large := strings.Replace(app("env0", "large", "08:30:00"), "300Mi", "2000Mi", 1)
	waits := app("env0", "api", "08:30:00")
	for name, c := range map[string]struct {
		workloads []string
		room      NodeRequest
		want      string // in the patch of the placeholder; empty for none
	}{
		"a workload waited its minute":      {[]string{idle, waits}, NodeRequest{since: start.Add(-roomWait), whom: "env0/Deployment/api"}, on},
		"its node joined, nothing queued":   {[]string{up}, NodeRequest{}, off},
		"its node joined, a workload waits": {[]string{up, waits}, NodeRequest{}, off},
		"only what fits nowhere is seen":    {[]string{forB, large}, NodeRequest{known: true, whom: "env0/Job/run-a"}, ""},
		"for nowhere, a workload waits":     {[]string{forB, waits}, NodeRequest{known: true, beyond: true}, off},
	} {
		patches := runClusterOf(t, 700, "", "refused", "", c.workloads...)
		c.room.Max = 3
		if err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, &c.room); err == nil || !strings.Contains(err.Error(), "jobs is forbidden") {
			t.Errorf("%s: %v", name, err)
		}
		got := slices.DeleteFunc(patches(), func(p string) bool { return !strings.Contains(p, "node-request") })
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
			t.Errorf("%s: patched %q, want %q", name, got, c.want)
		}
	}
}

// Catches: a run that isn't read taken for one that left the queue, so that the node that didn't help it is asked for
// again; and a workload that did leave remembered.
func TestWhatIsKnownOfAnUnreadRunStays(t *testing.T) {
	run, gone := unplaced{id: "env0/Job/run-a", pod: 5000, count: 1}, unplaced{id: "env0/Deployment/gone", pod: 6000, count: 1}
	joined := []node{{name: "b", host: "b", memTotal: 1000}}
	r := NodeRequest{Max: 3, asked: run, tried: request{up: true, excluded: []string{"a"}}, given: map[string]unplaced{gone.id: gone}, largest: 1000}
	r.next(request{}, wakePlan{unread: true}, start, []string{"a", "b"}, joined)
	if !r.tried.up || len(r.given) != 0 {
		t.Errorf("unread: tried %+v, given %v", r.tried, r.given)
	}
	r.next(request{}, wakePlan{nowhere: []unplaced{run}, queued: map[string]unplaced{run.id: run}}, start, []string{"a", "b"}, joined)
	if r.tried.up || r.given[run.id] != run {
		t.Errorf("read again: tried %+v, given %v", r.tried, r.given)
	}
	r.next(request{}, wakePlan{unread: true}, start, []string{"a", "b"}, joined)
	if r.given[run.id] != run {
		t.Errorf("unread again: given %v", r.given)
	}
}
