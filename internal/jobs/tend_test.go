package jobs

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
)

var clock = time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)

func environments(uid string) []kube.Namespace {
	var n kube.Namespace
	n.Metadata.Name, n.Metadata.UID = "demo", uid
	return []kube.Namespace{n}
}

// job is a Job of the repository shop, d1-<n>: how is "waiting", "going", "done" or "failed".
func job(name, how string) (j Job) {
	j.Metadata.Name = name
	j.Metadata.Labels = map[string]string{keyLabel: name[:2], envLabel: "demo", uidLabel: newUID}
	j.Metadata.Annotations = map[string]string{kindNote: Deploy, repoNote: "shop"}
	j.Metadata.CreationTimestamp = "2030-01-01T11:00:0" + name[len(name)-1:] + "Z"
	j.Spec.Suspend = how == "waiting"
	condition := map[string]string{"done": "Complete", "failed": "Failed"}[how]
	if condition != "" {
		j.Status.Conditions = append(j.Status.Conditions, struct{ Type, Status, Reason string }{condition, "True", ""})
	}
	return j
}

func entry(job string, age time.Duration) map[string]map[string]kube.Attempt {
	return map[string]map[string]kube.Attempt{"demo": {"shop": {Job: job, Seen: clock.Add(-age).Format(time.RFC3339)}}}
}

// podOfJob has one container that ended, or one that runs.
func podOfJob(job, container, reason, message string, running bool) Pod {
	var p Pod
	p.Metadata.Labels = map[string]string{"job-name": job}
	c := containerStatus{Name: container}
	if running {
		c.State.Running = &struct{}{}
	} else {
		c.State.Terminated = &struct {
			Reason, Message string
			ExitCode        int
		}{reason, message, 1}
	}
	p.Status.InitContainerStatuses = []containerStatus{c}
	return p
}

func cancelled(j Job, age time.Duration) Job {
	j.Metadata.Annotations[cancelledNote] = "alice"
	j.Metadata.Annotations[cancelledAtNote] = clock.Add(-age).Format(time.RFC3339)
	return j
}

// Catches, by row: an end written over a newer deploy, or none at all, so that it stays "unfinished"; a message that the
// files or commands of a repository wrote, kept as the reason; an entry renewed that its own container looks after, or one
// that nobody renews while it waits; more than four at a time, or the newest first; an account or Job of an environment
// that is gone; and anything done where the entries can't be read. Of a cancel: one that is released still; one that is
// not asked again in its next container, or waits for ever; a Helm release cut off halfway, or a removal whose step
// nobody knows; a success called cancelled; and the end of the program left without who cancelled.
func TestPlan(t *testing.T) {
	reason := func(why string) todo { return todo{end: []claim{{"demo", "shop", "d1-1", why, "", ""}}} }
	renew := todo{renew: []claim{{ns: "demo", repo: "shop", job: "d1-1"}}}
	nothing := todo{}
	release := func(names ...string) todo { return todo{release: names} }
	deadline := job("d1-1", "failed")
	deadline.Status.Conditions[0].Reason = "DeadlineExceeded"
	closed := job("d1-1", "failed")
	closed.Metadata.Annotations[closedNote] = "true"
	destroy := job("d1-1", "failed")
	destroy.Metadata.Annotations[kindNote] = Destroy
	old := job("d1-1", "going")
	old.Metadata.Labels[uidLabel] = oldUID
	ended := entry("d1-1", 0)
	e := ended["demo"]["shop"]
	e.Ended = e.Seen
	ended["demo"]["shop"] = e
	var accounts [2]account
	accounts[0].Metadata.Name, accounts[0].Metadata.Labels = "env-demo-11111111", map[string]string{uidLabel: oldUID}
	accounts[1].Metadata.Name, accounts[1].Metadata.Labels = "env-demo-22222222", map[string]string{uidLabel: newUID}
	said := "cancelled by alice (not checked)"
	mine := claim{"demo", "shop", "d1-1", said, "", ""}
	drop := func(why string) todo { return todo{dropped: []claim{{"demo", "shop", "d1-1", why, "", ""}}} }
	late := drop(said + "; its last step didn't end")
	runs := []Pod{podOfJob("d1-1", "deploy", "", "", true)}
	signalled := todo{signal: []target{{"", "deploy"}}}
	done := func(ago time.Duration) map[string]map[string]kube.Attempt {
		e := entry("d1-1", 0)
		a := e["demo"]["shop"]
		a.Rolled = clock.Add(-ago).Format(time.RFC3339)
		e["demo"]["shop"] = a
		return e
	}
	helm := entry("d1-1", 0)
	at := helm["demo"]["shop"]
	at.Step = kube.StepInfra
	helm["demo"]["shop"] = at
	withReason := func(reason string) map[string]map[string]kube.Attempt {
		all := entry("d1-1", 0)
		e := all["demo"]["shop"]
		e.Ended, e.Reason = e.Seen, reason
		all["demo"]["shop"] = e
		return all
	}
	removing := func(age time.Duration) Job {
		j := cancelled(job("d1-1", "going"), age)
		j.Metadata.Annotations[kindNote] = Destroy
		return j
	}
	going := func(age time.Duration, entries map[string]map[string]kube.Attempt) seen {
		return seen{jobs: []Job{cancelled(job("d1-1", "going"), age)}, entries: entries, pods: runs}
	}
	for name, c := range map[string]struct {
		s    seen
		want todo
	}{
		"cancelled, helm just done":          {going(5*time.Minute, done(5*time.Second)), signalled},
		"cancelled, helm long done":          {going(8*time.Minute, done(4*time.Minute)), late},
		"cancelled, done far ahead":          {going(16*time.Minute, done(-time.Hour)), late},
		"cancelled, counts as running":       {seen{jobs: []Job{cancelled(job("d1-1", "going"), 0), job("a-2", "going"), job("b-3", "going"), job("c-4", "going"), job("e-5", "waiting")}, envs: nil}, nothing},
		"cancelled, its container looks":     {seen{jobs: []Job{cancelled(job("d1-1", "going"), time.Minute)}, entries: entry("d1-1", time.Hour), pods: []Pod{podOfJob("d1-1", "build", "", "", true)}}, todo{signal: []target{{"", "build"}}}},
		"cancelled, waits":                   {seen{jobs: []Job{cancelled(job("d1-1", "waiting"), 0)}, entries: entry("d1-1", 0)}, drop(said)},
		"cancelled, asked again":             {going(time.Minute, entry("d1-1", 0)), signalled},
		"cancelled, between containers":      {seen{jobs: []Job{cancelled(job("d1-1", "going"), time.Minute)}, entries: entry("d1-1", 0), pods: []Pod{podOfJob("d1-1", "build", "", "", false)}}, nothing},
		"goes on for too long":               {going(4*time.Minute, entry("d1-1", 0)), late},
		"helm is at work":                    {going(4*time.Minute, helm), signalled},
		"helm is at work for too long":       {going(13*time.Minute, helm), late},
		"a removal":                          {seen{jobs: []Job{removing(4 * time.Minute)}, entries: entry("d1-2", 0), pods: runs}, signalled},
		"a removal for too long":             {seen{jobs: []Job{removing(13 * time.Minute)}, entries: entry("d1-2", 0), pods: runs}, late},
		"cancelled, entries unreadable":      {going(4*time.Minute, nil), signalled},
		"cancelled and failed":               {seen{jobs: []Job{cancelled(job("d1-1", "failed"), 0)}, entries: entry("d1-1", 0)}, todo{cancelled: []claim{mine}}},
		"cancelled, the program said so":     {seen{jobs: []Job{cancelled(job("d1-1", "failed"), 0)}, entries: withReason(deploy.StoppedEarly)}, todo{cancelled: []claim{mine}}},
		"cancelled, failed by itself":        {seen{jobs: []Job{cancelled(job("d1-1", "failed"), 0)}, entries: withReason("out of memory")}, todo{closed: []string{"d1-1"}}},
		"cancelled too late":                 {seen{jobs: []Job{cancelled(job("d1-1", "done"), 0)}, entries: entry("d1-1", 0)}, reason("")},
		"waits, renewed lately":              {seen{jobs: []Job{job("d1-1", "waiting")}, entries: entry("d1-1", time.Second)}, release("d1-1")},
		"waits":                              {seen{jobs: []Job{job("d1-1", "waiting")}, entries: entry("d1-1", time.Minute)}, todo{release: []string{"d1-1"}, renew: renew.renew}},
		"fetches":                            {seen{jobs: []Job{job("d1-1", "going")}, entries: entry("d1-1", time.Minute), pods: []Pod{podOfJob("d1-1", "fetch", "", "", true)}}, renew},
		"builds":                             {seen{jobs: []Job{job("d1-1", "going")}, entries: entry("d1-1", time.Minute), pods: []Pod{podOfJob("d1-1", "build", "", "", true)}}, nothing},
		"waits, entry of another":            {seen{jobs: []Job{job("d1-1", "waiting")}, entries: entry("d1-2", time.Minute)}, release("d1-1")},
		"succeeded, end missing":             {seen{jobs: []Job{job("d1-1", "done")}, entries: entry("d1-1", time.Minute)}, reason("")},
		"out of memory":                      {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-1", 0), pods: []Pod{podOfJob("d1-1", "build", "OOMKilled", "", false)}}, reason("out of memory")},
		"fetch says why":                     {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-1", 0), pods: []Pod{podOfJob("d1-1", "fetch", "Error", "branch x doesn't exist", false)}}, reason("branch x doesn't exist")},
		"build says something":               {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-1", 0), pods: []Pod{podOfJob("d1-1", "build", "Error", "all is well", false)}}, reason("its job failed; the log of job d1-1 says why")},
		"took too long":                      {seen{jobs: []Job{deadline}, entries: entry("d1-1", 0)}, reason("it took longer than an hour")},
		"pod gone":                           {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-1", 0)}, reason("the pod disappeared")},
		"ended, a newer deploy":              {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-2", 0)}, todo{closed: []string{"d1-1"}}},
		"ended, end written":                 {seen{jobs: []Job{job("d1-1", "done")}, entries: ended}, todo{closed: []string{"d1-1"}}},
		"ended and looked after":             {seen{jobs: []Job{closed}, entries: entry("d1-1", 0)}, nothing},
		"a destroy":                          {seen{jobs: []Job{destroy}, entries: entry("d1-1", 0)}, nothing},
		"unreadable entries":                 {seen{jobs: []Job{job("d1-1", "failed")}}, nothing},
		"of an environment before":           {seen{jobs: []Job{old}, accounts: accounts[:], entries: entry("d1-1", time.Minute)}, todo{delete: []string{"d1-1"}, accounts: []string{"env-demo-11111111"}}},
		"cancelled, waits and holds no slot": {seen{jobs: []Job{cancelled(job("d1-1", "waiting"), 0), job("a-2", "going"), job("b-3", "going"), job("c-4", "going"), job("e-5", "waiting")}, envs: nil}, todo{release: []string{"e-5"}, dropped: []claim{{"demo", "shop", "d1-1", said, "", ""}}}},
		"four at a time, oldest":             {seen{jobs: []Job{job("d1-6", "waiting"), job("d2-5", "waiting"), job("d3-4", "waiting"), job("d4-1", "going"), job("d5-2", "going")}}, release("d3-4", "d2-5")},
		"three ended are kept":               {seen{jobs: []Job{job("d1-9", "done"), job("d1-10", "done"), job("d1-11", "done"), job("d1-12", "done")}, entries: ended}, todo{closed: []string{"d1-9", "d1-10", "d1-11", "d1-12"}}},
		"and the oldest is then gone":        {seen{jobs: []Job{closedJob("d1-9"), closedJob("d1-10"), closedJob("d1-11"), closedJob("d1-12")}}, todo{delete: []string{"d1-9"}}},
	} {
		t.Run(name, func(t *testing.T) {
			c.s.envs = environments(newUID)
			got := plan(c.s, clock)
			slices.Sort(got.closed)
			slices.Sort(c.want.closed)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func closedJob(name string) Job {
	j := job(name, "done")
	j.Metadata.Annotations[closedNote] = "true"
	return j
}

// Catches: a Job of a closed environment that is released, or one whose entry is written although the server may not.
func TestPlanEndsJobsOfAClosedEnvironment(t *testing.T) {
	envs := environments(newUID)
	envs[0].Metadata.Labels = map[string]string{kube.ClosedLabel: ""}
	ended := job("d1-3", "failed")
	s := seen{envs: envs, entries: entry("d1-1", time.Hour),
		jobs: []Job{job("d1-1", "waiting"), job("d1-2", "going"), ended, cancelled(job("d1-4", "waiting"), time.Second)}}
	if got, want := plan(s, clock), (todo{delete: []string{"d1-1", "d1-2", "d1-3", "d1-4"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}
