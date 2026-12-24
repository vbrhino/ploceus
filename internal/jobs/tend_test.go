package jobs

import (
	"reflect"
	"slices"
	"testing"
	"time"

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

// Catches, by row: an end written over a newer deploy, or none at all, so that it stays "unfinished"; a message that the
// files or commands of a repository wrote, kept as the reason; an entry renewed that its own container looks after, or one
// that nobody renews while it waits; more than four at a time, or the newest first; an account or Job of an environment
// that is gone; and anything done where the entries can't be read.
func TestPlan(t *testing.T) {
	reason := func(why string) todo { return todo{end: []claim{{"demo", "shop", "d1-1", why}}} }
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
	for name, c := range map[string]struct {
		s    seen
		want todo
	}{
		"waits, renewed lately":       {seen{jobs: []Job{job("d1-1", "waiting")}, entries: entry("d1-1", time.Second)}, release("d1-1")},
		"waits":                       {seen{jobs: []Job{job("d1-1", "waiting")}, entries: entry("d1-1", time.Minute)}, todo{release: []string{"d1-1"}, renew: renew.renew}},
		"fetches":                     {seen{jobs: []Job{job("d1-1", "going")}, entries: entry("d1-1", time.Minute), pods: []Pod{podOfJob("d1-1", "fetch", "", "", true)}}, renew},
		"builds":                      {seen{jobs: []Job{job("d1-1", "going")}, entries: entry("d1-1", time.Minute), pods: []Pod{podOfJob("d1-1", "build", "", "", true)}}, nothing},
		"waits, entry of another":     {seen{jobs: []Job{job("d1-1", "waiting")}, entries: entry("d1-2", time.Minute)}, release("d1-1")},
		"succeeded, end missing":      {seen{jobs: []Job{job("d1-1", "done")}, entries: entry("d1-1", time.Minute)}, reason("")},
		"out of memory":               {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-1", 0), pods: []Pod{podOfJob("d1-1", "build", "OOMKilled", "", false)}}, reason("out of memory")},
		"fetch says why":              {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-1", 0), pods: []Pod{podOfJob("d1-1", "fetch", "Error", "branch x doesn't exist", false)}}, reason("branch x doesn't exist")},
		"build says something":        {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-1", 0), pods: []Pod{podOfJob("d1-1", "build", "Error", "all is well", false)}}, reason("its job failed; the log of job d1-1 says why")},
		"took too long":               {seen{jobs: []Job{deadline}, entries: entry("d1-1", 0)}, reason("it took longer than an hour")},
		"pod gone":                    {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-1", 0)}, reason("the pod disappeared")},
		"ended, a newer deploy":       {seen{jobs: []Job{job("d1-1", "failed")}, entries: entry("d1-2", 0)}, todo{closed: []string{"d1-1"}}},
		"ended, end written":          {seen{jobs: []Job{job("d1-1", "done")}, entries: ended}, todo{closed: []string{"d1-1"}}},
		"ended and looked after":      {seen{jobs: []Job{closed}, entries: entry("d1-1", 0)}, nothing},
		"a destroy":                   {seen{jobs: []Job{destroy}, entries: entry("d1-1", 0)}, nothing},
		"unreadable entries":          {seen{jobs: []Job{job("d1-1", "failed")}}, nothing},
		"of an environment before":    {seen{jobs: []Job{old}, accounts: accounts[:], entries: entry("d1-1", time.Minute)}, todo{delete: []string{"d1-1"}, accounts: []string{"env-demo-11111111"}}},
		"four at a time, oldest":      {seen{jobs: []Job{job("d1-6", "waiting"), job("d2-5", "waiting"), job("d3-4", "waiting"), job("d4-1", "going"), job("d5-2", "going")}}, release("d3-4", "d2-5")},
		"three ended are kept":        {seen{jobs: []Job{job("d1-9", "done"), job("d1-10", "done"), job("d1-11", "done"), job("d1-12", "done")}, entries: ended}, todo{closed: []string{"d1-9", "d1-10", "d1-11", "d1-12"}}},
		"and the oldest is then gone": {seen{jobs: []Job{closedJob("d1-9"), closedJob("d1-10"), closedJob("d1-11"), closedJob("d1-12")}}, todo{delete: []string{"d1-9"}}},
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
