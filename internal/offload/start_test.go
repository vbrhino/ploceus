package offload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/runs"
)

const envNS = "team"

type heard []string

func (s *heard) say(line string) { *s = append(*s, line) }

// aCluster has an environment and a Ploceus that runs builds, and no test waits for real times.
func aCluster(t *testing.T) *kubetest.Cluster {
	t.Helper()
	was := []time.Duration{startLook, unplacedLimit, pullLimit, unreadLimit}
	startLook, unplacedLimit, pullLimit, unreadLimit = 5*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, time.Minute
	t.Cleanup(func() { startLook, unplacedLimit, pullLimit, unreadLimit = was[0], was[1], was[2], was[3] })
	c := kubetest.Fake(t)
	c.Environment(envNS, time.Hour, map[string]string{"last": kube.Now()})
	c.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1", "runs": "3"})
	c.Put(envNS, kube.ReposState, nil)
	return c
}

func env() kube.Cluster { return kube.Cluster{NS: envNS} }

func aStart(repo string) Settings {
	return Settings{Repo: repo, Command: []string{"make", "test"}, Image: "golang:1", Who: "ada"}
}

func start(t *testing.T, ctx context.Context, s Settings, lines *heard) (Started, error) {
	t.Helper()
	ctx, done := context.WithTimeout(ctx, 30*time.Second) // a broken wait ends the test
	t.Cleanup(done)
	return Start(ctx, env(), s, lines.say)
}

// onLook has do run ahead of every look of a wait at the pod.
func onLook(c *kubetest.Cluster, do func(n int)) {
	n := 0
	c.Before(func(args string) string {
		if strings.Contains(args, "get -o json pods -l") {
			n++
			do(n)
		}
		return ""
	})
}

func jobs(t *testing.T) []map[string]any {
	t.Helper()
	var l struct{ Items []map[string]any }
	if err := env().Get(&l, "jobs"); err != nil {
		t.Fatal(err)
	}
	return l.Items
}

func meta(o map[string]any) map[string]any { return o["metadata"].(map[string]any) }

func onlyJob(t *testing.T) (name, uid string) {
	t.Helper()
	all := jobs(t)
	if len(all) != 1 {
		t.Fatal("jobs:", len(all))
	}
	return meta(all[0])["name"].(string), meta(all[0])["uid"].(string)
}

func patch(t *testing.T, job, change string) {
	t.Helper()
	if _, err := env().Run(nil, "patch", "job", job, "--type=merge", "-p", change); err != nil {
		t.Error(err)
	}
}

// release is what the waker does.
func release(t *testing.T, job string) { patch(t, job, `{"spec":{"suspend":false}}`) }

type status = map[string]any

func running(name string) status { return status{"name": name, "state": status{"running": status{}}} }

func waits(name, reason, message string) status {
	return status{"name": name, "state": status{"waiting": status{"reason": reason, "message": message}}}
}

func stopped(name, reason string, exit int, message string) status {
	return status{"name": name, "state": status{"terminated": status{"reason": reason, "exitCode": exit, "message": message}}}
}

func podIs(c *kubetest.Cluster, job string, is status) {
	c.Pod(envNS, job, func(pod map[string]any) { pod["status"] = is })
}

func containers(all ...status) status { return status{"phase": "Pending", "containerStatuses": all} }

// readyHook releases the next suspended Job and makes its pod ready.
func readyHook(t *testing.T, c *kubetest.Cluster) func(string) string {
	return func(args string) string {
		if strings.Contains(args, "get -o json pods -l") {
			for _, j := range jobs(t) {
				if name := meta(j)["name"].(string); j["spec"].(map[string]any)["suspend"] == true {
					release(t, name)
					podIs(c, name, containers(running("run"), running("io")))
				}
			}
		}
		return ""
	}
}

// getsReady lets the next run that waits get as far as it can.
func getsReady(t *testing.T, c *kubetest.Cluster) { c.Before(readyHook(t, c)) }

// Catches: a start that returns before both containers run, and a reason said
// over and over.
func TestAStartComesBackWhenThePodTakesTheSource(t *testing.T) {
	c := aCluster(t)
	looks := 0
	onLook(c, func(n int) {
		looks = n
		name, _ := onlyJob(t)
		switch n {
		case 1:
			patch(t, name, `{"metadata":{"annotations":{"`+kube.MessageKey+`":"no node has 4Gi free"}}}`)
		case 4:
			release(t, name)
			podIs(c, name, containers(running("run"), waits("io", "PodInitializing", "")))
		case 6:
			podIs(c, name, containers(running("run"), running("io")))
		}
	})
	var lines heard
	run, err := start(t, context.Background(), aStart("shop"), &lines)
	if err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	if looks < 6 {
		t.Error("back at look", looks, "while the part that takes the source waited")
	}
	name, uid := onlyJob(t)
	if run.Job != name || run.UID != uid || run.ID != runs.ID(uid) || !strings.HasPrefix(run.Pod, name+"-") {
		t.Errorf("%+v of job %s %s", run, name, uid)
	}
	if !slices.Equal(lines, heard{"waits its turn: no node has 4Gi free"}) {
		t.Errorf("said %q", lines)
	}
	if c.Record(envNS).Data["last"] == "" {
		t.Error("the start doesn't count as use")
	}
}

// cantBeMade is a command that the node can't make, and then "io" leaving without a source.
func cantBeMade(reason string) func(*testing.T, *kubetest.Cluster, string, string, int) {
	return func(t *testing.T, c *kubetest.Cluster, job, _ string, n int) {
		taking := running("io")
		if n == 1 {
			release(t, job)
		} else {
			taking = stopped("io", "Completed", 0, "")
		}
		podIs(c, job, containers(waits("run", reason, "no user app"), taking))
	}
}

// Catches: each way a run can't start, going on for ever, and leaving the Job.
func TestARunThatCantStartSaysWhyAndLeavesNothing(t *testing.T) {
	released := func(t *testing.T, c *kubetest.Cluster, job string, is status) {
		release(t, job)
		podIs(c, job, is)
	}
	change := func(t *testing.T, c *kubetest.Cluster, edit func(map[string]any)) {
		all := jobs(t)
		edit(all[0])
		c.Jobs(envNS, all...)
	}
	for _, row := range []struct {
		name  string
		pods  string // why pods are refused
		limit bool   // the limit of the pull is far away
		act   func(t *testing.T, c *kubetest.Cluster, job, uid string, n int)
		want  []string
		quiet bool // nothing is said meanwhile
	}{
		{name: "no pod", pods: "exceeded quota", quiet: true, act: func(t *testing.T, _ *kubetest.Cluster, job, _ string, _ int) {
			release(t, job)
		}, want: []string{"it has no pod yet"}},
		{name: "stopped", act: func(t *testing.T, c *kubetest.Cluster, job, _ string, _ int) {
			released(t, c, job, containers(stopped("run", "Error", 143, ""), running("io")))
			c.Pod(envNS, job, func(pod map[string]any) { meta(pod)["deletionTimestamp"] = kube.Now() })
		}, want: []string{"its pod is being taken away"}},
		{name: "quota", pods: "exceeded quota", act: func(t *testing.T, c *kubetest.Cluster, job, uid string, _ int) {
			c.Events(envNS,
				status{"type": "Normal", "reason": "Resumed", "message": "Job resumed", "involvedObject": status{"uid": uid}, "lastTimestamp": "2030-01-02T00:00:00Z"},
				status{"type": "Warning", "reason": "FailedCreate", "message": "of another", "involvedObject": status{"uid": "other"}, "lastTimestamp": "2030-01-03T00:00:00Z"},
				status{"type": "Warning", "reason": "FailedCreate", "message": "exceeded quota: ceiling", "involvedObject": status{"uid": uid}, "lastTimestamp": "2030-01-01T00:00:00Z"})
			release(t, job)
		}, want: []string{"it has no pod: FailedCreate: exceeded quota: ceiling", "after "}},
		{name: "no node", act: func(t *testing.T, c *kubetest.Cluster, job, _ string, _ int) {
			released(t, c, job, status{"phase": "Pending", "conditions": []status{{"type": "PodScheduled", "status": "False", "message": "0/1 nodes:\n\x1b[31mInsufficient memory"}}})
		}, want: []string{"no node takes its pod: 0/1 nodes: [31mInsufficient memory", "after "}},
		{name: "invalid image", limit: true, act: func(t *testing.T, c *kubetest.Cluster, job, _ string, _ int) {
			released(t, c, job, containers(waits("run", "InvalidImageName", "couldn't parse")))
		}, want: []string{"can't be pulled: InvalidImageName: couldn't parse"}},
		{name: "pull", act: func(t *testing.T, c *kubetest.Cluster, job, _ string, n int) {
			if n == 1 {
				released(t, c, job, containers(waits("run", "ErrImagePull", "manifest unknown")))
			} else {
				podIs(c, job, containers(waits("run", "ImagePullBackOff", "Back-off pulling")))
			}
		}, want: []string{"can't be pulled: ErrImagePull: manifest unknown"}},
		{name: "prepare", act: func(t *testing.T, c *kubetest.Cluster, job, _ string, _ int) {
			released(t, c, job, status{"phase": "Pending", "initContainerStatuses": []status{stopped("prepare", "Error", 1, "read-only file system")}})
		}, want: []string{"couldn't be prepared: exit code 1: read-only file system"}},
		{name: "memory", act: func(t *testing.T, c *kubetest.Cluster, job, _ string, _ int) {
			released(t, c, job, containers(stopped("run", "OOMKilled", 137, ""), running("io")))
		}, want: []string{"the command couldn't start: out of memory"}},
		{name: "no program", act: func(t *testing.T, c *kubetest.Cluster, job, _ string, _ int) {
			released(t, c, job, containers(stopped("run", "StartError", 127, ""), running("io")))
		}, want: []string{"the image has no program that could start there, exit code 127"}},
		{name: "no source", act: func(t *testing.T, c *kubetest.Cluster, job, _ string, _ int) {
			released(t, c, job, containers(waits("run", "ContainerCreating", ""), stopped("io", "Completed", 0, "")))
		}, want: []string{"the part that takes the source ended: no source came in time"}},
		{name: "no configuration", act: cantBeMade("CreateContainerConfigError"),
			want: []string{"the command couldn't start: CreateContainerConfigError: no user app"}},
		{name: "no container", act: cantBeMade("CreateContainerError"),
			want: []string{"the command couldn't start: CreateContainerError: no user app"}},
		{name: "no run", act: cantBeMade("RunContainerError"),
			want: []string{"the command couldn't start: RunContainerError: no user app"}},
		{name: "evicted", act: func(t *testing.T, c *kubetest.Cluster, job, _ string, _ int) {
			released(t, c, job, status{"phase": "Failed", "reason": "Evicted", "message": "the node was low on memory"})
		}, want: []string{"Evicted: the node was low on memory"}},
		{name: "job over", act: func(t *testing.T, c *kubetest.Cluster, _, _ string, _ int) {
			change(t, c, func(j map[string]any) {
				j["status"] = status{"conditions": []status{{"type": "Failed", "status": "True", "reason": "DeadlineExceeded", "message": "too long"}}}
			})
		}, want: []string{"DeadlineExceeded: too long"}},
		{name: "job gone", act: func(_ *testing.T, c *kubetest.Cluster, _, _ string, _ int) {
			c.Jobs(envNS)
		}, want: []string{"its Job is gone: somebody stopped or removed it"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := aCluster(t)
			if row.limit {
				pullLimit = time.Hour
			}
			c.RefusePods(row.pods)
			onLook(c, func(n int) {
				if all := jobs(t); len(all) == 1 {
					row.act(t, c, meta(all[0])["name"].(string), meta(all[0])["uid"].(string), n)
				}
			})
			var lines heard
			_, err := start(t, context.Background(), aStart("shop"), &lines)
			c.Before(nil)
			if err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("err:", err)
			}
			all := err.Error() + "\n" + strings.Join(lines, "\n")
			for _, want := range row.want {
				if !strings.Contains(all, want) {
					t.Errorf("no %q in %q", want, all)
				}
			}
			if row.quiet && len(lines) > 0 {
				t.Errorf("said %q", lines)
			}
			if strings.ContainsAny(err.Error(), "\n\x1b") {
				t.Errorf("not one line: %q", err)
			}
			for i := 1; i < len(lines); i++ {
				if lines[i] == lines[i-1] {
					t.Error("said twice", lines[i])
				}
			}
			if left := jobs(t); len(left) != 0 {
				t.Error("the Job stays")
			}
		})
	}
}

// Catches: taking away a Job that this call didn't make.
func TestALaterJobOfTheNameStays(t *testing.T) {
	c := aCluster(t)
	onLook(c, func(n int) {
		if n == 1 {
			all := jobs(t)
			meta(all[0])["uid"] = "later"
			c.Jobs(envNS, all...)
		}
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if err == nil || !strings.Contains(err.Error(), "another one has its name") {
		t.Fatal(err)
	}
	if _, uid := onlyJob(t); uid != "later" {
		t.Error("uid", uid)
	}
}

// Catches: a Job that stays when whoever asked is gone.
func TestTheEndOfTheContextTakesTheJobAway(t *testing.T) {
	for _, starts := range []bool{false, true} {
		c := aCluster(t)
		ctx, cancel := context.WithCancel(context.Background())
		onLook(c, func(n int) {
			name, _ := onlyJob(t)
			if starts && n == 1 {
				release(t, name)
				podIs(c, name, containers(waits("run", "ContainerCreating", "")))
			}
			if n == 3 {
				cancel()
			}
		})
		_, err := start(t, ctx, aStart("shop"), &heard{})
		c.Before(nil)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatal(starts, err)
		}
		if len(jobs(t)) != 0 {
			t.Error("the Job stays, started:", starts)
		}
	}
}

// Catches: a moment without the API server ending a start, and a wait that never
// ends without it.
func TestReadsThatFail(t *testing.T) {
	c := aCluster(t)
	failed := 0
	c.Before(func(args string) string {
		if !strings.Contains(args, "get -o json job ") {
			return ""
		}
		if failed++; failed <= 3 {
			return "Unable to connect to the server"
		}
		name, _ := onlyJob(t)
		release(t, name)
		podIs(c, name, containers(running("run"), running("io")))
		return ""
	})
	if _, err := start(t, context.Background(), aStart("shop"), &heard{}); err != nil {
		t.Fatal(err)
	}

	c = aCluster(t)
	unreadLimit = 50 * time.Millisecond
	c.Before(func(args string) string {
		if strings.Contains(args, "get -o json job ") {
			return "Unable to connect to the server"
		}
		return ""
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if err == nil || !strings.Contains(err.Error(), "can't be followed") || len(jobs(t)) != 0 {
		t.Error(err, len(jobs(t)))
	}
}

// Catches: a Job that stays because the answer to its making got lost, and a
// deletion that fails in silence.
func TestWhatCantBeTakenAwayIsNamed(t *testing.T) {
	c := aCluster(t)
	c.After(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			return "error: unexpected EOF"
		}
		return ""
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.After(nil)
	if err == nil || !strings.Contains(err.Error(), "couldn't be made") || len(jobs(t)) != 0 {
		t.Error(err, len(jobs(t)))
	}

	c = aCluster(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Before(func(args string) string {
		if strings.Contains(args, "get -o json pods -l") {
			cancel()
		}
		if strings.Contains(args, "delete --raw") {
			return "Error from server (Forbidden): no"
		}
		return ""
	})
	_, err = start(t, ctx, aStart("shop"), &heard{})
	c.Before(nil)
	_, uid := onlyJob(t)
	if err == nil || !strings.Contains(err.Error(), "run "+runs.ID(uid)+" couldn't be taken away") || !strings.Contains(err.Error(), "may go on") {
		t.Error(err)
	}
}

// Catches: two starts at once that make two Jobs, or both fail.
func TestTwoStartsAtOnceMakeOneRun(t *testing.T) {
	c := aCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var both sync.WaitGroup
	both.Add(2)
	all := make(chan struct{})
	go func() { both.Wait(); close(all) }()
	var mu sync.Mutex
	creates := 0
	stuck := false
	c.Before(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			mu.Lock()
			creates++
			first := creates <= 2
			mu.Unlock()
			if first { // both have read before either writes
				both.Done()
				select {
				case <-all:
				case <-ctx.Done():
					mu.Lock()
					stuck = true
					mu.Unlock()
				}
			}
		}
		return ""
	})
	ends := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := Start(ctx, env(), aStart("shop"), nil)
			ends <- err
		}()
	}
	refused := <-ends
	_, uid := onlyJob(t)
	if refused == nil || !strings.Contains(refused.Error(), "shop has a run already: "+runs.ID(uid)+", started by ada") {
		t.Error(refused)
	}
	cancel()
	if err := <-ends; !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	mu.Lock()
	held := stuck
	mu.Unlock()
	if held {
		t.Error("the starts weren't held at the same point")
	}
}

// aRun makes a Job of a run as another start left it: queued, going on, or with
// its command ended and the pod still there.
func aRun(t *testing.T, c *kubetest.Cluster, name, repo, state string) {
	t.Helper()
	raw, err := json.Marshal(status{"apiVersion": "batch/v1", "kind": "Job",
		"metadata": status{"name": name, "labels": status{kube.RunLabel: shortRepo(repo)},
			"annotations": status{kube.RunRepoKey: repo, kube.RunByKey: "bob"}},
		"spec": status{"suspend": true, "template": status{"metadata": status{"labels": status{kube.RunLabel: shortRepo(repo)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env().Run(raw, "create", "-f", "-"); err != nil {
		t.Fatal(err)
	}
	if state == "queued" {
		return
	}
	release(t, name)
	run := running("run")
	if state != "running" {
		run = stopped("run", "Completed", 0, "")
	}
	podIs(c, name, status{"phase": "Running", "containerStatuses": []status{run, running("io")}})
	if state == "over" {
		all := jobs(t)
		for _, j := range all {
			if meta(j)["name"] == name {
				j["status"] = status{"succeeded": 1}
			}
		}
		c.Jobs(envNS, all...)
	}
}

// dying has Kubernetes give up on the Job of a run while its command goes on in a pod that is being deleted, and gives
// the id of the run.
func dying(t *testing.T, c *kubetest.Cluster, job string) (id string) {
	t.Helper()
	all := jobs(t)
	for _, j := range all {
		if meta(j)["name"] == job {
			j["status"] = status{"conditions": []status{{"type": "Failed", "status": "True"}}}
			id = runs.ID(meta(j)["uid"].(string))
		}
	}
	c.Jobs(envNS, all...)
	c.Pod(envNS, job, func(pod map[string]any) {
		meta(pod)["deletionTimestamp"] = time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339)
		pod["status"] = containers(running("run"), running("io"))
	})
	return id
}

// Catches: a start beside a command that still goes on as its Job is over already, at the first count and at the second.
func TestAStartIsRefusedWhileTheCommandOfAJobThatIsOverRuns(t *testing.T) {
	for _, between := range []bool{false, true} {
		t.Run(fmt.Sprintf("between the counts %t", between), func(t *testing.T) {
			c := aCluster(t)
			old := jobName(shortRepo("shop"), 7)
			aRun(t, c, old, "shop", "running")
			var id string
			since := len(c.Calls())
			if between {
				// Over with its command ended, so the first count finds room.
				aRunEnds(t, c, old)
				added := false
				c.After(func(args string) string {
					if strings.Contains(args, "create -f - -o json") && !added {
						added = true
						id = dying(t, c, old)
					}
					return ""
				})
			} else {
				id = dying(t, c, old)
			}
			getsReady(t, c)
			_, err := start(t, context.Background(), aStart("shop"), &heard{})
			c.Before(nil)
			c.After(nil)
			if err == nil || !strings.Contains(err.Error(), "shop has a run already: "+id+", started by bob") {
				t.Fatal(err)
			}
			want := 0
			if between {
				want = 1
			}
			if n := made(c, since); n != want {
				t.Error("made", n, "Jobs")
			}
			if name, _ := onlyJob(t); name != old {
				t.Error("left", name)
			}
		})
	}
}

// aRunEnds makes the run of this Job over, its command ended and its pod still there.
func aRunEnds(t *testing.T, c *kubetest.Cluster, job string) {
	t.Helper()
	all := jobs(t)
	for _, j := range all {
		if meta(j)["name"] == job {
			j["status"] = status{"succeeded": 1}
		}
	}
	c.Jobs(envNS, all...)
	podIs(c, job, containers(stopped("run", "Completed", 0, ""), running("io")))
}

func pods(t *testing.T) (names []string) {
	t.Helper()
	var l struct{ Items []kube.Pod }
	if err := env().Get(&l, "pods"); err != nil {
		t.Fatal(err)
	}
	for _, p := range l.Items {
		names = append(names, p.Metadata.OwnerReferences[0].Name)
	}
	return names
}

func made(c *kubetest.Cluster, since int) int {
	n := 0
	for _, call := range c.Calls()[since:] {
		if strings.Contains(call, "create -f - -o json") {
			n++
		}
	}
	return n
}

// Catches: a second run of a repository, a fourth in the environment, a run that
// only holds its log counting as one, and a refusal that costs that log.
func TestRoomForARun(t *testing.T) {
	old := jobName(shortRepo("shop"), 7)
	for _, row := range []struct {
		name  string
		there [][3]string // job, repository, state
		want  string      // in the refusal; empty when it starts
		keeps bool        // the pod of the old run
	}{
		{name: "second of a repository", there: [][3]string{{old, "shop", "queued"}}, want: "shop has a run already: j"},
		{name: "one that runs", there: [][3]string{{old, "shop", "running"}}, want: "a repository has one at a time", keeps: true},
		{name: "fourth", there: [][3]string{{"a", "a", "queued"}, {"b", "b", "running"}, {"c", "c", "queued"}},
			want: "team has 3 runs already: j"},
		{name: "after one that holds its log", there: [][3]string{{old, "shop", "ended"}, {"a", "a", "ended"}, {"b", "b", "running"}, {"c", "c", "queued"}}},
		{name: "after one that is over", there: [][3]string{{old, "shop", "over"}}, keeps: true},
		{name: "refused with a log held", there: [][3]string{{old, "shop", "ended"}, {"a", "a", "queued"}, {"b", "b", "running"}, {"c", "c", "queued"}},
			want: "3 runs already", keeps: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := aCluster(t)
			for _, r := range row.there {
				aRun(t, c, r[0], r[1], r[2])
			}
			since := len(c.Calls())
			getsReady(t, c)
			var lines heard
			run, err := start(t, context.Background(), aStart("shop"), &lines)
			c.Before(nil)
			if row.want != "" {
				if err == nil || !strings.Contains(err.Error(), row.want) || made(c, since) != 0 {
					t.Fatal(err, made(c, since))
				}
			} else if err != nil {
				t.Fatal(err)
			} else if want := jobName(shortRepo("shop"), 8); run.Job != want {
				t.Error("job", run.Job, "not", want)
			}
			if row.keeps && !slices.Contains(pods(t), old) {
				t.Error("the pod of the old run is gone")
			}
			if row.name == "after one that holds its log" {
				if now := pods(t); slices.Contains(now, old) || !slices.Contains(now, "a") {
					t.Error("pods", now)
				}
				var oldID string
				for _, j := range jobs(t) {
					if meta(j)["name"] == old {
						oldID = runs.ID(meta(j)["uid"].(string))
					}
				}
				want := "stops run " + oldID + ", whose command has ended; its log goes with it"
				if !slices.Contains(lines, want) {
					t.Errorf("said %q, want %q", lines, want)
				}
			}
		})
	}
}

// Catches: a start that is alone being refused by the ended run whose Job still says active after its pod is gone.
func TestAnEndedRunWhoseJobIsBehindDoesNotRefuseTheStart(t *testing.T) {
	c := aCluster(t)
	old := jobName(shortRepo("shop"), 7)
	aRun(t, c, old, "shop", "ended")
	getsReady(t, c)
	c.After(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			all := jobs(t)
			for _, j := range all {
				if meta(j)["name"] == old {
					j["status"] = status{"active": 1}
				}
			}
			c.Jobs(envNS, all...)
		}
		return ""
	})
	run, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	c.After(nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := jobName(shortRepo("shop"), 8); run.Job != want {
		t.Error("job", run.Job, "not", want)
	}
	if slices.Contains(pods(t), old) {
		t.Error("the pod of the old run stays")
	}
}

// Catches: a second refusal releasing the log of an ended run that it found room for before another start came in.
func TestSecondRefusalKeepsTheLogOfAnEndedRun(t *testing.T) {
	c := aCluster(t)
	old := jobName(shortRepo("shop"), 7)
	aRun(t, c, old, "shop", "ended")
	aRun(t, c, "a", "a", "queued")
	aRun(t, c, "b", "b", "running")
	ready := readyHook(t, c)
	c.Before(ready)
	added := false
	c.After(func(args string) string {
		if !strings.Contains(args, "create -f - -o json") || added {
			return ""
		}
		added = true
		all := jobs(t)
		all = append(all, status{"apiVersion": "batch/v1", "kind": "Job",
			"metadata": status{"name": "c", "labels": status{kube.RunLabel: shortRepo("c")},
				"annotations": status{kube.RunRepoKey: "c"}},
			"spec": status{"suspend": true}})
		c.Jobs(envNS, all...)
		return ""
	})
	var lines heard
	_, err := start(t, context.Background(), aStart("shop"), &lines)
	c.Before(nil)
	c.After(nil)
	if err == nil || !strings.Contains(err.Error(), "team has 3 runs already") {
		t.Fatal(err)
	}
	if !slices.Contains(pods(t), old) {
		t.Error("the pod of the old run is gone")
	}
	for _, line := range lines {
		if strings.Contains(line, "stops run") {
			t.Error("said", line)
		}
	}
}

// Catches: a new Job staying when releasing the old pod that it had counted on fails.
func TestAJobIsGoneWhenReleasingTheOldPodFails(t *testing.T) {
	c := aCluster(t)
	old := jobName(shortRepo("shop"), 7)
	aRun(t, c, old, "shop", "ended")
	c.Before(func(args string) string {
		if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
			return "Error from server (Forbidden): no"
		}
		return ""
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if err == nil || !strings.Contains(err.Error(), "couldn't be stopped") {
		t.Fatal(err)
	}
	if now := jobs(t); len(now) != 1 || meta(now[0])["name"] != old {
		t.Errorf("jobs %v", now)
	}
	if !slices.Contains(pods(t), old) {
		t.Error("the pod of the old run is gone")
	}
}

// Catches: a second count that can't be read releasing the log of an ended run before it gives way.
func TestWhenTheSecondCountFailsTheLogStays(t *testing.T) {
	c := aCluster(t)
	old := jobName(shortRepo("shop"), 7)
	aRun(t, c, old, "shop", "ended")
	created := false
	c.Before(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			created = true
		}
		if created && strings.Contains(args, "get -o json jobs -l") {
			return "Unable to connect to the server"
		}
		return ""
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if err == nil || !strings.Contains(err.Error(), "counted again") || !strings.Contains(err.Error(), "Unable to connect to the server") {
		t.Fatal(err)
	}
	if !slices.Contains(pods(t), old) {
		t.Error("the pod of the old run is gone")
	}
	if all := jobs(t); len(all) != 1 || meta(all[0])["name"] != old {
		t.Error("jobs", all)
	}
}

// Catches: taking a pod away before saying that its log goes.
func TestTheLogIsAnnouncedBeforeItGoes(t *testing.T) {
	c := aCluster(t)
	old := jobName(shortRepo("shop"), 7)
	aRun(t, c, old, "shop", "ended")
	var oldID string
	for _, j := range jobs(t) {
		if meta(j)["name"] == old {
			oldID = runs.ID(meta(j)["uid"].(string))
		}
	}
	want := "stops run " + oldID + ", whose command has ended; its log goes with it"
	var mu sync.Mutex
	var lines heard
	say := func(line string) {
		mu.Lock()
		defer mu.Unlock()
		lines.say(line)
	}
	ready := readyHook(t, c)
	c.Before(func(args string) string {
		if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
			mu.Lock()
			said := slices.Contains(lines, want)
			mu.Unlock()
			if !said {
				t.Error("the pod was deleted before the line was said")
			}
		}
		return ready(args)
	})
	ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
	defer done()
	if _, err := Start(ctx, env(), aStart("shop"), say); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(lines, want) {
		t.Errorf("said %q, want %q", lines, want)
	}
}

// Catches: the second count accepting a run of the same repository when the environment still has room.
func TestSecondCountChecksTheRepository(t *testing.T) {
	c := aCluster(t)
	aRun(t, c, "other", "shop", "queued")
	var id string
	for _, j := range jobs(t) {
		if meta(j)["name"] == "other" {
			id = runs.ID(meta(j)["uid"].(string))
		}
	}
	err := countAgain(env(), "shop", Started{Job: "new", UID: "new"})
	want := "shop has a run already: " + id + ", started by bob; a repository has one at a time. Start again when it has ended"
	if err == nil || err.Error() != want {
		t.Fatalf("%v, want %q", err, want)
	}
}

// Catches: a refusal that doesn't say what to do next, and an environment's refusal in other words.
func TestRefusalSaysWhatToDo(t *testing.T) {
	run := func(id, repo, by string) runs.Run { return runs.Run{ID: id, Repo: repo, By: by} }
	for _, row := range []struct {
		name string
		runs []runs.Run
		want string
	}{
		{name: "room"},
		{name: "one of the repository", runs: []runs.Run{run("1a2b3c4d", "shop", "ann")},
			want: "shop has a run already: 1a2b3c4d, started by ann; a repository has one at a time. Start again when it has ended"},
		{name: "three in the environment", runs: []runs.Run{run("1a2b3c4d", "a", "ann"), run("2b3c4d5e", "b", "bob"), run("3c4d5e6f", "c", "cy")},
			want: "team has 3 runs already: 1a2b3c4d, 2b3c4d5e, 3c4d5e6f; an environment has 3 at a time. Start again when one has ended"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var got string
			if err := refusal(envNS, "shop", row.runs); err != nil {
				got = err.Error()
			}
			if got != row.want {
				t.Errorf("%q, want %q", got, row.want)
			}
		})
	}
}

// Catches: the second count counting the start's own Job, and a start that skips the second count.
func TestAStartAloneIsNotCountedAgainstItself(t *testing.T) {
	c := aCluster(t)
	getsReady(t, c)
	run, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, uid := onlyJob(t); uid != run.UID {
		t.Error("uid", uid, "not", run.UID)
	}
	reads := 0
	for _, call := range c.Calls() {
		if strings.Contains(call, "get -o json jobs -l") {
			reads++
		}
	}
	if reads < 2 {
		t.Errorf("the runs were counted %d times", reads)
	}
}

// Catches: an ended run, whose pod only holds its log, counted as unfinished in the second count.
func TestEndedRunsDontCountInTheSecondCount(t *testing.T) {
	c := aCluster(t)
	for i, repo := range []string{"a", "b", "c"} {
		aRun(t, c, string(rune('a'+i)), repo, "ended")
	}
	getsReady(t, c)
	if _, err := start(t, context.Background(), aStart("shop"), &heard{}); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	reads := 0
	for _, call := range c.Calls() {
		if strings.Contains(call, "get -o json jobs -l") {
			reads++
		}
	}
	if reads < 2 {
		t.Errorf("the runs were counted %d times", reads)
	}
}

// Catches: a second count that can't be read leaving the Job behind.
func TestWhenTheSecondCountFailsTheJobIsGone(t *testing.T) {
	c := aCluster(t)
	ready := readyHook(t, c)
	counts := 0
	c.Before(func(args string) string {
		if strings.Contains(args, "get -o json jobs -l") {
			counts++
			if counts == 2 {
				return "Unable to connect to the server"
			}
		}
		return ready(args)
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if err == nil || !strings.Contains(err.Error(), "Unable to connect to the server") {
		t.Fatal(err)
	}
	if left := jobs(t); len(left) != 0 {
		t.Errorf("%d Jobs stay", len(left))
	}
}

// Catches: giving way taking away another run's Job of the same name, not only the UID this start made.
func TestGivingWayTakesAwayOnlyItsOwnJob(t *testing.T) {
	c := aCluster(t)
	aRun(t, c, "a", "a", "queued")
	aRun(t, c, "b", "b", "queued")
	name := jobName(shortRepo("shop"), 1)
	c.After(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			all := jobs(t)
			for _, j := range all {
				if meta(j)["name"] == name {
					meta(j)["uid"] = "another"
				}
			}
			c.Jobs(envNS, all...)
		}
		return ""
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.After(nil)
	if err == nil || !strings.Contains(err.Error(), "shop has a run already") || !strings.Contains(err.Error(), "Start again when it has ended") {
		t.Fatal(err)
	}
	found := false
	for _, j := range jobs(t) {
		if meta(j)["name"] == name {
			found = true
			if meta(j)["uid"] != "another" {
				t.Error("uid", meta(j)["uid"])
			}
		}
	}
	if !found {
		t.Error("the Job of another run was taken away")
	}
}

func unfinished(t *testing.T) int {
	t.Helper()
	var jl struct{ Items []runs.Job }
	if err := env().Get(&jl, "jobs", "-l", kube.RunLabel); err != nil {
		t.Fatal(err)
	}
	var pl struct{ Items []kube.Pod }
	if err := env().Get(&pl, "pods"); err != nil {
		t.Fatal(err)
	}
	open, _ := runs.Open(jl.Items, pl.Items, time.Now())
	return len(open)
}

// Catches: two starts of other repositories that both saw room in an environment with two runs making four.
func TestTwoStartsAtOnceKeepTheEnvironmentWithinItsRuns(t *testing.T) {
	c := aCluster(t)
	aRun(t, c, "a", "a", "queued")
	aRun(t, c, "b", "b", "running")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var pre, post sync.WaitGroup
	pre.Add(2)
	post.Add(2)
	preAll, postAll := make(chan struct{}), make(chan struct{})
	go func() { pre.Wait(); close(preAll) }()
	go func() { post.Wait(); close(postAll) }()
	var mu sync.Mutex
	preN, postN := 0, 0
	stuck := false
	wait := func(all <-chan struct{}) {
		select {
		case <-all:
		case <-ctx.Done():
			mu.Lock()
			stuck = true
			mu.Unlock()
		}
	}
	ready := readyHook(t, c)
	c.Before(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			mu.Lock()
			preN++
			n := preN
			mu.Unlock()
			if n <= 2 {
				pre.Done()
				wait(preAll)
			}
		}
		return ready(args)
	})
	c.After(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			mu.Lock()
			postN++
			n := postN
			mu.Unlock()
			if n <= 2 {
				post.Done()
				wait(postAll)
			}
		}
		return ""
	})
	ends := make(chan error, 2)
	for _, repo := range []string{"shop", "shoe"} {
		go func(repo string) {
			_, err := Start(ctx, env(), aStart(repo), nil)
			ends <- err
		}(repo)
	}
	var errs []error
	for range 2 {
		errs = append(errs, <-ends)
	}
	c.Before(nil)
	c.After(nil)
	mu.Lock()
	held := stuck
	mu.Unlock()
	if held {
		t.Error("the starts weren't held at the same point")
	}
	refused := 0
	for _, err := range errs {
		if err == nil {
			continue
		}
		refused++
		if !strings.Contains(err.Error(), "an environment has 3 at a time. Start again when one has ended") {
			t.Error("err:", err)
		}
	}
	if refused == 0 {
		t.Error("neither start was refused")
	}
	if n := unfinished(t); n > runsPerEnv {
		t.Errorf("%d unfinished runs", n)
	}
}

// Catches: a cluster that can't bring reports back taking a run with patterns, or an old one refused without them.
func TestReportsNeedAClusterThatBringsThemBack(t *testing.T) {
	for _, c := range []struct {
		name    string
		runs    string
		reports bool
		ok      bool
		want    string
	}{
		{"1 without patterns", "1", false, true, ""},
		{"1 with patterns", "1", true, false, "this cluster can't bring reports back yet: upgrade Ploceus there"},
		{"3 without patterns", "3", false, true, ""},
		{"3 with patterns", "3", true, true, ""},
		{"x without patterns", "x", false, false, "this cluster can't run builds and tests yet: upgrade Ploceus there"},
		{"x with patterns", "x", true, false, "this cluster can't bring reports back yet: upgrade Ploceus there"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cluster := aCluster(t)
			cluster.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1", "runs": c.runs})
			if c.ok {
				getsReady(t, cluster)
			}
			s := aStart("shop")
			if c.reports {
				s.Reports = []string{"**/*.xml"}
			}
			ctx, done := context.WithTimeout(context.Background(), 2*time.Second)
			defer done()
			_, err := Start(ctx, env(), s, nil)
			if c.ok {
				if err != nil {
					t.Fatal(err)
				}
				if len(jobs(t)) != 1 {
					t.Errorf("%d jobs", len(jobs(t)))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err %v, want %q", err, c.want)
			}
			if len(jobs(t)) != 0 {
				t.Error("a Job was made")
			}
		})
	}
}

// Catches: a Job on a cluster whose Ploceus would leave it waiting for ever, or
// in an environment that takes none, or of settings that can't work.
func TestNothingIsMade(t *testing.T) {
	for name, row := range map[string]struct {
		cluster func(c *kubetest.Cluster)
		change  func(s *Settings)
		want    string
	}{
		"older cluster": {cluster: func(c *kubetest.Cluster) {
			c.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1"})
		},
			want: "this cluster can't run builds and tests yet: upgrade Ploceus there"},
		"no ConfigMap": {cluster: func(c *kubetest.Cluster) {
			c.Before(func(args string) string {
				if strings.Contains(args, kube.RelayState) {
					return `Error from server (NotFound): configmaps "ploceus-relay" not found`
				}
				return ""
			})
		}, want: "upgrade Ploceus"},
		"closed": {cluster: func(c *kubetest.Cluster) {
			c.Change(envNS, "", func(o *kubetest.Object) { o.Labels[kube.ClosedLabel] = "true" })
		}, want: "environment team is closed"},
		"being deleted": {cluster: func(c *kubetest.Cluster) {
			c.Change(envNS, kube.Activity, func(o *kubetest.Object) { o.Data[kube.DeletingKey] = kube.Now() })
		}, want: "is being deleted"},
		"no image":      {change: func(s *Settings) { s.Image = "" }, want: "name the image"},
		"no command":    {change: func(s *Settings) { s.Command = nil }, want: "no command"},
		"no repository": {change: func(s *Settings) { s.Repo = "" }, want: "repository"},
		"long command":  {change: func(s *Settings) { s.Command = []string{"echo", strings.Repeat("x", 100<<10)} }, want: "longer than 100 KiB"},
		"bad report":    {change: func(s *Settings) { s.Reports = []string{"../x"} }, want: ".."},
		"little volume": {change: func(s *Settings) { s.CacheSize = "500Mi" }, want: "the size of the volume"},
		"little memory": {change: func(s *Settings) { s.Memory = "127Mi" }, want: "at least 128Mi"},
		"no quantity":   {change: func(s *Settings) { s.Memory = "infG" }, want: "memory"},
		"no cpu":        {change: func(s *Settings) { s.CPU = "0" }, want: "cpu"},
		"word for cpu":  {change: func(s *Settings) { s.CPU = "two" }, want: "cpu"},
		"long timeout":  {change: func(s *Settings) { s.Timeout = 7 * time.Hour }, want: "at most 6h"},
		"timeout below": {change: func(s *Settings) { s.Timeout = -time.Second }, want: "more than 0"},
	} {
		t.Run(name, func(t *testing.T) {
			c := aCluster(t)
			s := aStart("shop")
			if row.cluster != nil {
				row.cluster(c)
			}
			if row.change != nil {
				row.change(&s)
			}
			ctx, done := context.WithTimeout(context.Background(), 2*time.Second)
			defer done()
			_, err := Start(ctx, env(), s, nil)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Error(err)
			}
			if made(c, 0) != 0 {
				t.Error("a Job was made")
			}
		})
	}
}

// Catches: text of the cluster that moves a terminal or breaks a line, and an end
// of the context that reads as a failed cluster.
func TestAnErrorOfTheClusterIsOneLine(t *testing.T) {
	c := aCluster(t)
	c.Before(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			return "Error from server (Forbidden): denied:\n\x1b[31mpolicy"
		}
		return ""
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if err == nil || strings.ContainsAny(err.Error(), "\n\x1b") || !strings.Contains(err.Error(), "denied: [31mpolicy") || !kube.Forbidden(err) {
		t.Errorf("%q", err)
	}

	c = aCluster(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Before(func(args string) string {
		if strings.Contains(args, "get -o json jobs") {
			cancel()
			return "Unable to connect to the server"
		}
		return ""
	})
	_, err = start(t, ctx, aStart("shop"), &heard{})
	c.Before(nil)
	if !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

// Catches: the refusal of a second run not saying that an agent started the first.
func TestTheRefusalNamesAnAgent(t *testing.T) {
	for by, want := range map[string]string{"bob": "started by bob, through an agent;", "": "started by an agent;"} {
		err := refusal("ns", "shop", []runs.Run{{ID: "abcd1234", Repo: "shop", By: by, Agent: true}})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", by, err, want)
		}
	}
}
