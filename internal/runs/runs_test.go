package runs

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const jobUID = "abcd1234ef5678"

// jobOf is a Job of a run made at that time, with what its annotations say and with this spec and status.
func jobOf(t *testing.T, name, uid, made, spec, status string) Job {
	t.Helper()
	raw := fmt.Sprintf(`{"metadata":{"name":%q,"uid":%q,"creationTimestamp":%q,"annotations":{
			%q:"shop",%q:"npm test",%q:"sam"}},
		"spec":{%s},"status":{%s}}`, name, uid, made, kube.RunRepoKey, kube.RunCommandKey, kube.RunByKey, spec, status)
	var j Job
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		t.Fatal(err)
	}
	return j
}

// podSpec is a pod of a run: its name, the UID of the Job that owns it, when it was made, its status, and whether it
// is being deleted.
type podSpec struct {
	name, uid, made, status string
	deleting                bool
}

func (p podSpec) at(t *testing.T) kube.Pod {
	t.Helper()
	deleting := ""
	if p.deleting {
		deleting = `"deletionTimestamp":"2030-01-01T10:00:30Z",`
	}
	raw := fmt.Sprintf(`{"metadata":{%s"name":%q,"creationTimestamp":%q,"ownerReferences":[{"kind":"Job","name":%q,"uid":%q}]},"status":{%s}}`,
		deleting, p.name, p.made, p.name, p.uid, p.status)
	var pod kube.Pod
	if err := json.Unmarshal([]byte(raw), &pod); err != nil {
		t.Fatal(err)
	}
	return pod
}

// owned is a pod of the Job of the run under test, and going one that Kubernetes is deleting.
func owned(status string) podSpec {
	return podSpec{"run-1-x9", jobUID, "2030-01-01T09:10:00Z", status, false}
}

func going(status string) podSpec {
	return podSpec{"run-1-x9", jobUID, "2030-01-01T09:10:00Z", status, true}
}

// Catches: a run still shown as running because another container of its pod goes on, its state taken from its Job
// instead of from its container, a pod of another Job with its name taken for its own, and its exit code, start or end
// invented, left out, or kept out when the command ended with 0.
func TestARunStandsAsItsContainerSays(t *testing.T) {
	const (
		suspended = `"suspend":true`
		failed    = `"failed":1`
		done      = `"succeeded":1`
		// what Kubernetes says of the container "run" of the pod
		waiting = `"containerStatuses":[{"name":"run","state":{"waiting":{"reason":"ContainerCreating"}}}]`
		running = `"containerStatuses":[{"name":"run","state":{"running":{"startedAt":"2030-01-01T10:00:00Z"}}}]`
		ended   = `"containerStatuses":[{"name":"run","state":{"terminated":{"reason":"Error","exitCode":3,"startedAt":"2030-01-01T10:00:00Z","finishedAt":"2030-01-01T10:01:00Z"}}}]`
		well    = `"containerStatuses":[{"name":"run","state":{"terminated":{"exitCode":0,"startedAt":"2030-01-01T10:00:00Z","finishedAt":"2030-01-01T10:01:00Z"}}}]`
		oom     = `"containerStatuses":[{"name":"run","state":{"terminated":{"reason":"OOMKilled","exitCode":137,"startedAt":"2030-01-01T10:00:00Z","finishedAt":"2030-01-01T10:01:00Z"}}}]`
		another = `"containerStatuses":[{"name":"io","state":{"running":{"startedAt":"2030-01-01T10:00:00Z"}}}]`
		both    = `"containerStatuses":[{"name":"run","state":{"terminated":{"exitCode":3,"startedAt":"2030-01-01T10:00:00Z","finishedAt":"2030-01-01T10:01:00Z"}}},{"name":"io","state":{"running":{"startedAt":"2030-01-01T10:01:30Z"}}}]`
	)
	for name, c := range map[string]struct {
		spec, status     string
		pods             []podSpec
		state            string
		exit             *int
		started, endedAt string
	}{
		"suspended, no pod":                               {spec: suspended, state: Queued},
		"suspended, no room yet":                          {spec: suspended, pods: []podSpec{owned(waiting)}, state: Queued},
		"no pod yet":                                      {state: Starting},
		"a pod without the container":                     {pods: []podSpec{owned(another)}, state: Starting},
		"the command runs":                                {pods: []podSpec{owned(running)}, state: Running, started: "2030-01-01T10:00:00Z"},
		"and the pod is being deleted":                    {pods: []podSpec{going(running)}, state: Running, started: "2030-01-01T10:00:00Z"},
		"the command ended":                               {pods: []podSpec{owned(ended)}, state: Ended, exit: ptr(3), started: "2030-01-01T10:00:00Z", endedAt: "2030-01-01T10:01:00Z"},
		"and ended well":                                  {pods: []podSpec{owned(well)}, state: Ended, exit: ptr(0), started: "2030-01-01T10:00:00Z", endedAt: "2030-01-01T10:01:00Z"},
		"out of memory":                                   {pods: []podSpec{owned(oom)}, state: OutOfMemory, exit: ptr(137), started: "2030-01-01T10:00:00Z", endedAt: "2030-01-01T10:01:00Z"},
		"ended, and a second container goes on":           {pods: []podSpec{owned(both)}, state: Ended, exit: ptr(3), started: "2030-01-01T10:00:00Z", endedAt: "2030-01-01T10:01:00Z"},
		"ended, and the Job failed as well":               {status: failed, pods: []podSpec{owned(ended)}, state: Ended, exit: ptr(3), started: "2030-01-01T10:00:00Z", endedAt: "2030-01-01T10:01:00Z"},
		"the Job failed, no pod":                          {status: failed, state: Lost},
		"the Job failed and never had a pod":              {status: `"conditions":[{"type":"Failed","status":"True"}]`, state: Lost},
		"the Job ended, its pod is gone":                  {status: done, pods: []podSpec{owned(waiting)}, state: Lost},
		"a pod with the name of this Job, of another one": {status: failed, pods: []podSpec{{name: "run-1-x9", uid: "other0000000", made: "2030-01-01T09:10:00Z", status: ended}}, state: Lost},
		"of two pods the newest": {pods: []podSpec{
			{name: "run-1-old", uid: jobUID, made: "2030-01-01T09:00:00Z", status: ended},
			{name: "run-1-new", uid: jobUID, made: "2030-01-01T09:30:00Z", status: running}}, state: Running, started: "2030-01-01T10:00:00Z"},
	} {
		jobs := []Job{jobOf(t, "run-1", jobUID, "2030-01-01T09:00:00Z", c.spec, c.status)}
		var pods []kube.Pod
		for _, p := range c.pods {
			pods = append(pods, p.at(t))
		}
		got := From(jobs, pods, time.Now())
		if len(got) != 1 {
			t.Fatalf("%s: %+v", name, got)
		}
		r := got[0]
		if r.State != c.state || (c.exit == nil) != (r.Exit == nil) || r.Exit != nil && *r.Exit != *c.exit || r.Started != c.started || r.Ended != c.endedAt {
			t.Errorf("%s: %+v", name, r)
		}
		if name == "the command runs" && (r.ID != "abcd1234" || r.Job != "run-1" || r.Repo != "shop" || r.Command != "npm test" || r.By != "sam") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// Catches: six runs that ended all still listed, the newest of them left out, the ones that run cut along with the
// rest, and two of the same moment out of order.
func TestTheListIsNewestFirstAndKeepsFiveRunsThatEnded(t *testing.T) {
	made := []string{"10:00", "10:01", "10:02", "10:03", "10:04", "10:05", "10:05", "11:00", "11:01"}
	var jobs []Job
	var pods []kube.Pod
	for i, at := range made {
		uid := fmt.Sprintf("uid%02d000000", i+1)
		status := ""
		if i < 7 { // the seven that are over, of which five are still shown
			status = `"succeeded":1`
		} else { // and the two that run now
			pods = append(pods, podSpec{name: fmt.Sprintf("run-%02d-x", i+1), uid: uid, made: "2030-01-01T" + at + ":30Z",
				status: fmt.Sprintf(`"containerStatuses":[{"name":"run","state":{"running":{"startedAt":"2030-01-01T%s:30Z"}}}]`, at)}.at(t))
		}
		jobs = append(jobs, jobOf(t, fmt.Sprintf("run-%02d", i+1), uid, "2030-01-01T"+at+":00Z", "", status))
	}
	list := From(jobs, pods, time.Now())
	want := []string{"run-09", "run-08", "run-06", "run-07", "run-05", "run-04", "run-03"}
	var got []string
	for _, r := range list {
		got = append(got, r.Job)
	}
	if len(got) != len(want) {
		t.Fatalf("%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v, want %v", got, want)
		}
	}
	if list[0].State != Running || list[2].State != Lost {
		t.Errorf("%+v", list)
	}
}

func ptr(n int) *int { return &n }

// Catches: a run of a Job that is over forgotten while its command goes on, one counted for ever when its machine is
// gone, one counted without a command that runs, and any of them taken for a run that only holds its log.
func TestAJobThatIsOverCountsWhileItsCommandRuns(t *testing.T) {
	const (
		running = `"containerStatuses":[{"name":"run","state":{"running":{}}}]`
		ended   = `"containerStatuses":[{"name":"run","state":{"terminated":{"exitCode":0}}},{"name":"io","state":{"running":{}}}]`
	)
	grace := time.Date(2030, 1, 1, 10, 0, 30, 0, time.UTC) // the deletionTimestamp of going
	unreadable := going(running).at(t)
	unreadable.Metadata.DeletionTimestamp = new(string)
	*unreadable.Metadata.DeletionTimestamp = "soon"
	for name, c := range map[string]struct {
		pods  []kube.Pod
		after time.Duration // of the end of the grace
		want  bool
	}{
		"being deleted":                   {pods: []kube.Pod{going(running).at(t)}, after: -20 * time.Second, want: true},
		"not yet being deleted":           {pods: []kube.Pod{owned(running).at(t)}, after: time.Hour, want: true},
		"4m59s past its grace":            {pods: []kube.Pod{going(running).at(t)}, after: 4*time.Minute + 59*time.Second, want: true},
		"5m1s past its grace":             {pods: []kube.Pod{going(running).at(t)}, after: 5*time.Minute + time.Second},
		"a time that can't be read":       {pods: []kube.Pod{unreadable}, after: time.Hour, want: true},
		"the command ended":               {pods: []kube.Pod{going(ended).at(t)}},
		"no pod":                          {},
		"a pod of another Job, same name": {pods: []kube.Pod{podSpec{name: "run-1-x9", uid: "other0000000", status: running}.at(t)}},
	} {
		now := grace.Add(c.after)
		job := jobOf(t, "run-1", jobUID, "2030-01-01T09:00:00Z", "", `"conditions":[{"type":"Failed","status":"True"}]`)
		unfinished, held := Open([]Job{job}, c.pods, now)
		if len(held) != 0 || (len(unfinished) == 1) != c.want || c.want && (unfinished[0].ID != "abcd1234" || unfinished[0].State != Running) {
			t.Errorf("%s: unfinished %+v, held %+v", name, unfinished, held)
		}
	}
}

// Catches: a run that is said to run while its machine is gone, which a new start and "exec stop" have as over.
func TestARunLongPastItsGraceIsLost(t *testing.T) {
	grace := time.Date(2030, 1, 1, 10, 0, 30, 0, time.UTC) // the deletionTimestamp of going
	pods := []kube.Pod{going(`"containerStatuses":[{"name":"run","state":{"running":{}}}]`).at(t)}
	job := jobOf(t, "run-1", jobUID, "2030-01-01T09:00:00Z", "", `"conditions":[{"type":"Failed","status":"True"}]`)
	for after, want := range map[time.Duration]string{4 * time.Minute: Running, 6 * time.Minute: Lost} {
		if got := From([]Job{job}, pods, grace.Add(after)); got[0].State != want {
			t.Errorf("%s past its grace: %s, want %s", after, got[0].State, want)
		}
	}
}

// Catches: a queued run that doesn't say why it waits, control characters or lines of the message kept, and a message
// that was left on a run that no longer waits.
func TestAQueuedRunSaysWhyItWaits(t *testing.T) {
	for name, c := range map[string]struct{ spec, status, want string }{
		"queued":  {`"suspend":true`, "", "no node [31mhas room"},
		"started": {`"suspend":false`, `"active":1`, ""},
		"ended":   {`"suspend":true`, `"failed":1`, ""},
	} {
		j := jobOf(t, "run-1", jobUID, "2030-01-01T09:00:00Z", c.spec, c.status)
		j.Metadata.Annotations[kube.MessageKey] = "no node \x1b[31mhas\nroom"
		if got := From([]Job{j}, nil, time.Now()); got[0].Why != c.want {
			t.Errorf("%s: %q", name, got[0].Why)
		}
	}
}

// Catches: the mark of an agent not read back, by the list or by the runs that are counted, or another value taken for it.
func TestARunSaysThatAnAgentStartedIt(t *testing.T) {
	for value, want := range map[string]bool{"true": true, "1": false, "": false} {
		job := jobOf(t, "run-1", jobUID, "2030-01-01T09:00:00Z", `"suspend":true`, "")
		if value != "" {
			job.Metadata.Annotations[kube.RunAgentKey] = value
		}
		now := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
		if got := From([]Job{job}, nil, now)[0].Agent; got != want {
			t.Errorf("From with %q: %t", value, got)
		}
		unfinished, _ := Open([]Job{job}, nil, now)
		if got := unfinished[0].Agent; got != want {
			t.Errorf("Open with %q: %t", value, got)
		}
	}
}
