package jobs

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/kube"
)

const oldUID, newUID = "11111111-aaaa", "22222222-bbbb"

var (
	settings = Settings{Image: "platform:1", Builder: "buildkit:1", Login: "registry-login"}
	asked    = Request{NS: "demo", Repo: "shop", Kind: Deploy, By: "alice", Ref: "main", Entry: catalog.Entry{Name: "shop", Repository: "https://git.example/shop"}}
)

func admin() kube.Cluster { return kube.Cluster{Steady: true, OwnClock: true} }

func start(t *testing.T, r Request) (string, error) {
	t.Helper()
	return Start(admin(), settings, r)
}

func subjects(c cluster) string {
	o := c.get("RoleBinding", "demo", "ploceus-job")
	all, _ := o["subjects"].([]any)
	if len(all) != 1 {
		return ""
	}
	name, _ := all[0].(stored)["name"].(string)
	return name
}

// Catches: an account or a key by the name of the environment, so that the token of an old Job is admin in the one that
// was made again, and an old Job holds up or numbers the new ones.
func TestAnEnvironmentThatIsMadeAgainStartsAfresh(t *testing.T) {
	c := fake(t)
	c.environment(oldUID)
	first, err := start(t, asked)
	if err != nil || subjects(c) != "env-demo-11111111" {
		t.Fatalf("%v, bound to %q", err, subjects(c))
	}
	// Deleted and made again: its binding and records went with it, the Job and the account are still there.
	for _, name := range []string{"RoleBinding_demo_ploceus-job", "ConfigMap_demo_ploceus-deploys"} {
		if err := os.Remove(filepath.Join(c.dir, "objects", name)); err != nil {
			t.Fatal(err)
		}
	}
	c.environment(newUID)
	second, err := start(t, asked)
	if err != nil || subjects(c) != "env-demo-22222222" || !strings.HasSuffix(second, "-1") || strings.TrimSuffix(second, "-1") == strings.TrimSuffix(first, "-1") {
		t.Errorf("%v, bound to %q, jobs %s and %s", err, subjects(c), first, second)
	}
	job := c.get("Job", Namespace, second)
	if labels, _ := meta(job)["labels"].(stored); labels[uidLabel] != newUID || labels[envLabel] != "demo" {
		t.Errorf("labels %v", labels)
	}
}

// Catches: two deploys of a repository at a time, by two Jobs, by a Job beside a laptop, or by a number that is used
// again while the old one goes on; and a destroy that claims the entry, or starts during a deploy.
func TestOneAtATime(t *testing.T) {
	c := fake(t)
	c.environment(oldUID)
	name, err := start(t, asked)
	if err != nil || kube.ParseAttempt(c.entry("shop")).Job != name {
		t.Fatalf("%v: %s", err, c.entry("shop"))
	}
	var no Refused
	destroy := asked
	destroy.Kind = Destroy
	for _, r := range []Request{asked, destroy} {
		if _, err := start(t, r); !errors.As(err, &no) || !strings.Contains(err.Error(), "shop is being deployed in demo by alice since 2") {
			t.Errorf("%s: %v", r.Kind, err)
		}
	}
	// The Job ended: the next one has the next number.
	job := c.get("Job", Namespace, name)
	job["status"] = stored{"conditions": []any{stored{"type": "Complete", "status": "True"}}}
	c.put("Job", Namespace, name, job)
	c.put("ConfigMap", "demo", "ploceus-deploys", stored{"metadata": stored{"resourceVersion": "1"}})
	next, err := start(t, asked)
	if err != nil || next != strings.TrimSuffix(name, "-1")+"-2" {
		t.Errorf("%v: %s after %s", err, next, name)
	}
	// Another repository goes on beside it, and one that a laptop deploys is refused.
	other := asked
	other.Repo = "other"
	if _, err := start(t, other); err != nil {
		t.Errorf("another repository: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	c.put("ConfigMap", "demo", "ploceus-deploys", stored{"metadata": stored{"resourceVersion": "1"}, "data": stored{"web": `{"id":"one","started":"` + now + `","seen":"` + now + `"}`}})
	c.put("ConfigMap", "demo", "ploceus-repos", stored{"data": stored{"web": "{}"}})
	web := asked
	web.Repo = "web"
	for _, kind := range []string{Deploy, Destroy} {
		web.Kind = kind
		if got, err := start(t, web); !errors.As(err, &no) || got != "" {
			t.Errorf("%s beside a laptop: %q %v", kind, got, err)
		}
	}
	// A destroy looks, and leaves the entry to Destroy.
	c.put("ConfigMap", "demo", "ploceus-deploys", stored{"metadata": stored{"resourceVersion": "1"}})
	if _, err := start(t, web); err != nil || c.entry("web") != "" {
		t.Errorf("destroy: %v %s", err, c.entry("web"))
	}
	// While that one goes on, no deploy starts beside it.
	web.Kind = Deploy
	if _, err := start(t, web); !errors.As(err, &no) || !strings.Contains(err.Error(), "web is being removed from demo") {
		t.Errorf("deploy beside a destroy: %v", err)
	}
}

// Catches: a removal whose Job doesn't know which deploy was on record, so that it refuses, or takes a later one.
func TestARemovalCarriesTheDeployItWasAskedFor(t *testing.T) {
	c := fake(t)
	c.environment(oldUID)
	c.put("ConfigMap", "demo", "ploceus-repos", stored{"data": stored{"shop": "{}"}})
	c.put("ConfigMap", "demo", "ploceus-deploys", stored{"metadata": stored{"resourceVersion": "1"},
		"data": stored{"shop": `{"id":"seen-one","started":"2030-01-01T00:00:00Z","ended":"2030-01-01T00:00:00Z"}`}})
	destroy := asked
	destroy.Kind = Destroy
	name, err := start(t, destroy)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(c.get("Job", Namespace, name)); !strings.Contains(string(raw), `["job","destroy","demo","shop","seen-one"]`) {
		t.Errorf("%s", raw)
	}
}

// Catches: a Job and an account made in an environment whose Jobs have just been removed, because it is going.
func TestNoJobForAnEnvironmentThatIsBeingDeleted(t *testing.T) {
	c := fake(t)
	c.environment(oldUID)
	c.put("Namespace", "", "demo", stored{"metadata": stored{"uid": oldUID, "deletionTimestamp": "2030-01-01T00:00:00Z", "labels": stored{"ploceus.dev/env": "true"}}})
	var no Refused
	if _, err := start(t, asked); !errors.As(err, &no) || len(c.names("Job", Namespace))+len(c.names("ServiceAccount", Namespace)) != 0 {
		t.Errorf("%v: %v %v", err, c.names("Job", Namespace), c.names("ServiceAccount", Namespace))
	}
}

// Catches: a refusal that comes only from the Job, minutes later and only in its log, and a caller told that a Job failed
// which is there, when only the reply got lost.
func TestWhatCanBeToldAtOnce(t *testing.T) {
	c := fake(t)
	c.environment(oldUID)
	var no Refused
	destroy := asked
	destroy.Kind = Destroy
	if _, err := start(t, destroy); !errors.As(err, &no) || !strings.Contains(err.Error(), "not deployed") {
		t.Errorf("destroy of what isn't there: %v", err)
	}
	c.put("ConfigMap", "demo", "ploceus-repos", stored{"data": stored{"shop": `{"resources":["deployment.apps/web"]}`}})
	c.put("Deployment", "demo", "web", stored{"metadata": stored{"annotations": stored{"ploceus.dev/replaced-by": "bob"}}})
	if _, err := start(t, asked); !errors.As(err, &no) || c.entry("shop") != "" {
		t.Errorf("a replaced service: %v %s", err, c.entry("shop"))
	}
	if err := os.Remove(file(c.dir, "Deployment", "demo", "web")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JOBS_LOSE", "create -f - #job")
	name, err := start(t, asked)
	if err != nil || c.get("Job", Namespace, name) == nil {
		t.Errorf("a lost reply: %q %v", name, err)
	}
}

// Catches: an entry of a queued Job that nobody renews, so that a laptop deploys beside it, an end that is never written,
// and an ended Job that is looked at for ever.
func TestARoundLooksAfterTheEntryOfAJob(t *testing.T) {
	c := fake(t)
	c.environment(oldUID)
	name, err := start(t, asked)
	if err != nil {
		t.Fatal(err)
	}
	old := kube.ParseAttempt(c.entry("shop"))
	old.Seen = "2001-01-01T00:00:00Z"
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	c.put("ConfigMap", "demo", "ploceus-deploys", stored{"metadata": stored{"resourceVersion": "1"}, "data": stored{"shop": string(raw)}})
	do := func() kube.Attempt {
		t.Helper()
		if err := round(admin()); err != nil {
			t.Fatal(err)
		}
		return kube.ParseAttempt(c.entry("shop"))
	}
	if got := do(); got.Seen == old.Seen || got.Ended != "" {
		t.Errorf("while it waits: %+v", got)
	}
	job := c.get("Job", Namespace, name)
	if spec, _ := job["spec"].(stored); spec["suspend"] != false {
		t.Errorf("not released: %v", spec["suspend"])
	}
	job["status"] = stored{"conditions": []any{stored{"type": "Failed", "status": "True"}}}
	c.put("Job", Namespace, name, job)
	if got := do(); got.Ended == "" || got.Reason == "" {
		t.Errorf("after it failed: %+v", got)
	}
	do()
	if notes, _ := meta(c.get("Job", Namespace, name))["annotations"].(stored); notes[closedNote] != "true" || notes[repoNote] != "shop" {
		t.Errorf("%v", notes)
	}
}

// Catches: a second Job beside one that is silent but runs, because the taken name was not noticed, and an entry that
// stays "running" for a Job that was never made.
func TestTheNameOfTheJobIsTheSecondLock(t *testing.T) {
	c := fake(t)
	c.environment(oldUID)
	name := key(oldUID, "shop") + "-1"
	c.put("Job", Namespace, name, stored{}) // without labels: the list of before didn't have it
	var no Refused
	_, err := start(t, asked)
	entry := kube.ParseAttempt(c.entry("shop"))
	if !errors.As(err, &no) || entry.Ended == "" || entry.Reason == "" {
		t.Errorf("%v: %+v", err, entry)
	}
	if made := c.calls(); strings.Contains(made, ": apply ") {
		t.Errorf("apply replaces what is there: %s", made)
	}
}

// Catches: a delete of an environment that ends the Jobs or removes the account of another with its name.
func TestRemoveEndsOnlyWhatIsOfThisEnvironment(t *testing.T) {
	c := fake(t)
	c.environment(newUID)
	for uid, name := range map[string]string{oldUID: "old", newUID: "new"} {
		labels := stored{"metadata": stored{"labels": stored{uidLabel: uid}}}
		c.put("Job", Namespace, name, labels)
		c.put("ServiceAccount", Namespace, name, labels)
	}
	if err := Remove(admin(), "demo"); err != nil {
		t.Fatal(err)
	}
	if jobs, accounts := c.names("Job", Namespace), c.names("ServiceAccount", Namespace); !slices.Equal(jobs, []string{"old"}) || !slices.Equal(accounts, []string{"old"}) {
		t.Errorf("left: %v %v", jobs, accounts)
	}
}

// Catches: a round that lists environments before the Jobs, so that one made in between loses its Job, and one that acts
// although a list could not be read.
func TestARoundReadsEnvironmentsAfterWhatItMayRemove(t *testing.T) {
	c := fake(t)
	c.environment(newUID)
	of := stored{"metadata": stored{"labels": stored{keyLabel: "d1", envLabel: "demo", uidLabel: oldUID}}}
	c.put("Job", Namespace, "d1-1", of)
	c.put("ServiceAccount", Namespace, "env-demo-11111111", of)
	for _, broken := range []string{"jobs", "serviceaccounts", "namespaces", "pods"} {
		t.Setenv("JOBS_BROKEN", "get -o json "+broken)
		if err := round(admin()); err == nil || len(c.names("Job", Namespace)) != 1 || len(c.names("ServiceAccount", Namespace)) != 1 {
			t.Errorf("%s: %v, %v", broken, err, c.names("Job", Namespace))
		}
	}
	t.Setenv("JOBS_BROKEN", "")
	c.calls()
	if err := round(admin()); err != nil {
		t.Fatal(err)
	}
	made := c.calls()
	environments := strings.Index(made, "get -o json namespaces")
	if environments < strings.Index(made, "get -o json jobs") || environments < strings.Index(made, "get -o json serviceaccounts") {
		t.Errorf("calls %s", made)
	}
	if len(c.names("Job", Namespace)) != 0 || len(c.names("ServiceAccount", Namespace)) != 0 {
		t.Errorf("of the environment that is gone: %v %v", c.names("Job", Namespace), c.names("ServiceAccount", Namespace))
	}
}

// Catches: a plain kubectl of a repository that lands in the namespace of the builds, or a kubeconfig that uses another
// token than that of the environment.
func TestTheKubeconfigOfAJobIsForItsEnvironment(t *testing.T) {
	dir := t.TempDir()
	f := Folders{Source: dir, State: dir, Token: "/var/run/ploceus", Kubeconfig: filepath.Join(dir, "kubeconfig")}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("PLOCEUS_KUBECONFIG", f.Kubeconfig)
	if err := f.Run(os.Stdout, []string{"apply", "demo", "shop"}); err == nil {
		t.Fatal("applied without what prepare leaves")
	}
	raw, err := os.ReadFile(f.Kubeconfig)
	for _, want := range []string{`"namespace":"demo"`, `"tokenFile":"/var/run/ploceus/token"`, `"certificate-authority":"/var/run/ploceus/ca.crt"`} {
		if err != nil || !strings.Contains(string(raw), want) {
			t.Errorf("no %s: %v %s", want, err, raw)
		}
	}
}

// running is the pod of a Job with one container that runs, or one that ended.
func (c cluster) running(name, job, container string, over bool) {
	state := stored{"running": stored{}}
	if over {
		state = stored{"terminated": stored{"exitCode": 0}}
	}
	c.put("Pod", Namespace, name, stored{"metadata": stored{"labels": stored{"job-name": job, keyLabel: "x"}},
		"status": stored{"initContainerStatuses": []any{stored{"name": container, "state": state}}}})
}

// Catches: a cancel that says yes and does nothing, per place where a Job can be; one of a Job that ended; and a second
// person who takes the name of the first.
func TestCancel(t *testing.T) {
	for name, c := range map[string]struct {
		container string
		over      bool
		signals   string
	}{
		"waits":                  {},
		"fetches":                {"fetch", false, "exec shop-pod -c fetch -- kill -TERM 1"},
		"between two containers": {"build", true, ""},
		"deploys":                {"deploy", false, "exec shop-pod -c deploy -- kill -TERM 1"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fake(t)
			f.environment(oldUID)
			id, err := start(t, asked)
			if err != nil {
				t.Fatal(err)
			}
			if c.container != "" {
				f.put("Job", Namespace, id, merged(f.get("Job", Namespace, id), stored{"spec": stored{"suspend": false}}))
				f.running("shop-pod", id, c.container, c.over)
			}
			j, err := Get(admin(), id)
			if err != nil {
				t.Fatal(err)
			}
			other, err := Get(admin(), id) // read before the first cancel, as by a second person at the same moment
			if err != nil {
				t.Fatal(err)
			}
			f.calls()
			if err := Cancel(admin(), j, "alice", false, ""); err != nil {
				t.Fatal(err)
			}
			calls := f.calls()
			if got := strings.Contains(calls, "exec "); got != (c.signals != "") || !strings.Contains(calls, c.signals) {
				t.Errorf("calls:\n%s", calls)
			}
			if c.container == "" {
				if e := kube.ParseAttempt(f.entry("shop")); f.get("Job", Namespace, id) != nil || e.Ended == "" || e.Reason != "cancelled by alice (not checked)" {
					t.Errorf("job %v, entry %+v", f.get("Job", Namespace, id), e)
				}
				return
			}
			if err := Cancel(admin(), other, "bea", false, ""); err != nil {
				t.Fatal(err)
			}
			// Without the time, the server never drops one whose step hangs.
			if again, _ := Get(admin(), id); again.cancelledBy() != "alice" || again.Metadata.Annotations[cancelledAtNote] == "" {
				t.Errorf("noted %v", again.Metadata.Annotations)
			}
			f.put("Job", Namespace, id, merged(f.get("Job", Namespace, id), stored{"status": stored{"conditions": []any{stored{"type": "Complete", "status": "True"}}}}))
			done, err := Get(admin(), id)
			f.calls()
			var no Refused
			if got := Cancel(admin(), done, "bea", false, ""); err != nil || !errors.As(got, &no) || got.Error() != "it already ended" || f.calls() != "" {
				t.Errorf("%v %v", err, got)
			}
		})
	}
}

func merged(into, from stored) stored {
	merge(into, from)
	return into
}

// Catches: a name that somebody signed in with, recorded as one that nobody checked.
func TestACancelBySomebodyWhoSignedIn(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	id, err := start(t, asked)
	if err != nil {
		t.Fatal(err)
	}
	j, err := Get(admin(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := Cancel(admin(), j, "alice", true, ""); err != nil {
		t.Fatal(err)
	}
	if e := kube.ParseAttempt(f.entry("shop")); e.Reason != "cancelled by alice" {
		t.Errorf("%q", e.Reason)
	}
}

// Catches: the reason why a removal failed staying in the pod, where the page can't read it.
func TestARemovalSaysWhyItFailedWhereKubernetesReadsIt(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	t.Setenv("KUBERNETES_SERVICE_HOST", "test")
	dir := t.TempDir()
	in := Folders{Token: dir, Kubeconfig: filepath.Join(dir, "kubeconfig"), Log: filepath.Join(dir, "termination-log")}
	err := in.Run(io.Discard, []string{"destroy", "demo", "shop"})
	raw, read := os.ReadFile(in.Log)
	if err == nil || read != nil || !strings.Contains(string(raw), `"shop" is not deployed`) {
		t.Errorf("%v %v: %s", err, read, raw)
	}
}

// Catches: a cancel that a round of the server only plans: a program that is not asked again, an end that doesn't say who
// cancelled, and a Job whose step doesn't end staying for ever.
func TestARoundCarriesOutACancel(t *testing.T) {
	const who = "cancelled by alice (not checked)"
	for name, c := range map[string]struct {
		since   string
		build   bool // its container looks after the entry
		failed  bool
		reason  string
		signals bool
		gone    bool
	}{
		"goes on":          {since: kube.Now(), signals: true},
		"ended":            {since: kube.Now(), failed: true, reason: who},
		"goes on too long": {since: "2001-01-01T00:00:00Z", reason: who + "; its last step didn't end", gone: true},
		"a build that hangs": {since: time.Now().Add(-4 * time.Minute).UTC().Format(time.RFC3339), build: true,
			reason: who + "; its last step didn't end", gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := fake(t)
			f.environment(oldUID)
			id, err := start(t, asked)
			if err != nil {
				t.Fatal(err)
			}
			change := stored{"spec": stored{"suspend": false}, "metadata": stored{"annotations": stored{cancelledNote: "alice", cancelledAtNote: c.since}}}
			if c.failed {
				change["status"] = stored{"conditions": []any{stored{"type": "Failed", "status": "True"}}}
			}
			f.put("Job", Namespace, id, merged(f.get("Job", Namespace, id), change))
			container := "deploy"
			if c.build {
				container = "build"
			}
			if !c.failed {
				f.running("shop-pod", id, container, false)
			}
			f.calls()
			if err := round(admin()); err != nil {
				t.Fatal(err)
			}
			calls := f.calls()
			if got := strings.Contains(calls, "exec shop-pod -c deploy -- kill -TERM 1"); got != c.signals {
				t.Errorf("signalled %t:\n%s", got, calls)
			}
			if e := kube.ParseAttempt(f.entry("shop")); e.Reason != c.reason || (e.Ended != "") != (c.reason != "") {
				t.Errorf("entry %+v", e)
			}
			if gone := f.get("Job", Namespace, id) == nil; gone != c.gone {
				t.Errorf("deleted %t", gone)
			}
		})
	}
}

// Catches: a Job that was released and finds no node, listed as a deploy that is at work.
func TestAJobThatCantStartSaysWhy(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	id, err := start(t, asked)
	if err != nil {
		t.Fatal(err)
	}
	f.put("Job", Namespace, id, merged(f.get("Job", Namespace, id), stored{"spec": stored{"suspend": false}}))
	f.put("Pod", Namespace, "shop-pod", stored{"metadata": stored{"name": "shop-pod", "namespace": Namespace, "labels": stored{"job-name": id, keyLabel: key(oldUID, "shop")}},
		"status": stored{"phase": "Pending", "conditions": []any{stored{"type": "PodScheduled", "status": "False", "reason": "Unschedulable", "message": "Insufficient cpu"}}}})
	envs, err := admin().Environments()
	if err != nil {
		t.Fatal(err)
	}
	states, err := States(admin(), envs)
	if err != nil || len(states) != 1 || !strings.Contains(states[0].Waiting, "Insufficient cpu") {
		t.Errorf("%v %+v", err, states)
	}
}

// Catches: a round that read a Job before a cancel deleted it, and then ends or deletes the next one, which got its name.
func TestACancelLeavesALaterJobOfTheNameAlone(t *testing.T) {
	for _, kind := range []string{Deploy, Destroy} {
		t.Run(kind, func(t *testing.T) {
			f := fake(t)
			f.environment(oldUID)
			f.put("ConfigMap", "demo", "ploceus-repos", stored{"data": stored{"shop": "{}"}})
			r := asked
			r.Kind = kind
			first, err := start(t, r)
			if err != nil {
				t.Fatal(err)
			}
			j, err := Get(admin(), first)
			if err != nil {
				t.Fatal(err)
			}
			stale, err := Get(admin(), first)
			if err != nil {
				t.Fatal(err)
			}
			if j, err = note(admin(), j, "alice", false); err != nil {
				t.Fatal(err)
			}
			round, err := look(admin())
			if err != nil {
				t.Fatal(err)
			}
			if err := Cancel(admin(), j, "alice", false, ""); err != nil || f.get("Job", Namespace, first) != nil {
				t.Fatalf("%v: %v", err, f.get("Job", Namespace, first))
			}
			var no Refused
			if err := Cancel(admin(), stale, "bea", false, ""); !errors.As(err, &no) {
				t.Errorf("a second cancel at the same moment: %v", err)
			}
			second, err := start(t, r)
			if err != nil || second != first {
				t.Fatalf("%v: %s after %s", err, second, first)
			}
			entry := f.entry("shop")
			if err := act(admin(), plan(round, time.Now().UTC())); err != nil {
				t.Error(err)
			}
			if err := Cancel(admin(), stale, "bea", false, ""); !errors.As(err, &no) {
				t.Errorf("a cancel of the first: %v", err)
			}
			if now, err := Get(admin(), second); err != nil || now.cancelledBy() != "" || f.entry("shop") != entry {
				t.Errorf("%v %v\n%s", err, now.Metadata.Annotations, f.entry("shop"))
			}
		})
	}
}

// Catches: a page that ends a later Job because it has its name, when it saw the one before: the UID it sends says
// which one it means. A request that says no UID goes on being answered as before.
func TestACancelOfANameThePageSawAnotherJobUnder(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	f.put("ConfigMap", "demo", "ploceus-repos", stored{"data": stored{"shop": "{}"}})
	first, err := start(t, asked)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := Get(admin(), first) // what a page lists: the name of the Job and its UID
	if err != nil {
		t.Fatal(err)
	}
	if err := Cancel(admin(), seen, "alice", false, seen.Metadata.UID); err != nil { // one that waits is deleted
		t.Fatal(err)
	}
	second, err := start(t, asked) // a later deploy that got the same name
	if err != nil || second != first {
		t.Fatalf("%v: %s after %s", err, second, first)
	}
	now, err := Get(admin(), second)
	if err != nil || now.Metadata.UID == seen.Metadata.UID {
		t.Fatalf("%v: %v after %v", err, now.Metadata.UID, seen.Metadata.UID)
	}
	var no Refused
	if err := Cancel(admin(), now, "bea", false, seen.Metadata.UID); !errors.As(err, &no) || err.Error() != "it already ended" {
		t.Errorf("a cancel of the Job that is gone: %v", err)
	}
	if after, _ := Get(admin(), second); after.cancelledBy() != "" {
		t.Errorf("the later Job was cancelled too: %v", after.Metadata.Annotations)
	}
	if err := Cancel(admin(), now, "bea", false, now.Metadata.UID); err != nil {
		t.Errorf("the UID that fits: %v", err)
	}
	third, err := start(t, asked) // and again the same name
	if err != nil || third != first {
		t.Fatalf("%v: %s after %s", err, third, first)
	}
	latest, err := Get(admin(), third)
	if err != nil {
		t.Fatal(err)
	}
	if err := Cancel(admin(), latest, "bea", false, ""); err != nil || f.get("Job", Namespace, third) != nil {
		t.Errorf("without a UID: %v, job %v", err, f.get("Job", Namespace, third))
	}
}

// Catches: a cancel given up because the status of the Job changed since it was read.
func TestACancelOfAJobThatChangedIsDecidedAgain(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	id, err := start(t, asked)
	if err != nil {
		t.Fatal(err)
	}
	f.put("Job", Namespace, id, merged(f.get("Job", Namespace, id), stored{"spec": stored{"suspend": false}}))
	j, err := Get(admin(), id)
	if err != nil {
		t.Fatal(err)
	}
	f.put("Job", Namespace, id, merged(f.get("Job", Namespace, id), stored{"metadata": stored{"resourceVersion": "9"}}))
	if err := Cancel(admin(), j, "alice", false, ""); err != nil {
		t.Fatal(err)
	}
	if now, _ := Get(admin(), id); now.cancelledBy() != "alice" {
		t.Errorf("noted %v", now.Metadata.Annotations)
	}
}

// Catches: the pod of a deleted Job of the same name, which lives on for a while, signalled or read for the new one.
func TestThePodOfAnEarlierJobOfTheNameIsNotTaken(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	id, err := start(t, asked)
	if err != nil {
		t.Fatal(err)
	}
	f.put("Job", Namespace, id, merged(f.get("Job", Namespace, id), stored{"spec": stored{"suspend": false}}))
	j, err := Get(admin(), id)
	if err != nil {
		t.Fatal(err)
	}
	for name, uid := range map[string]string{"a-earlier": "gone", "b-now": j.Metadata.UID} {
		f.running(name, id, "deploy", false)
		f.put("Pod", Namespace, name, merged(f.get("Pod", Namespace, name), stored{"metadata": stored{"name": name,
			"labels": stored{"batch.kubernetes.io/controller-uid": uid}}}))
	}
	f.calls()
	var logs Logs
	text, _, _, err := logs.Read(admin(), id)
	if err != nil || text != "of b-now\n" {
		t.Errorf("%v: %q", err, text)
	}
	if err := Cancel(admin(), j, "alice", false, ""); err != nil {
		t.Fatal(err)
	}
	if calls := f.calls(); strings.Contains(calls, "exec a-earlier") || !strings.Contains(calls, "exec b-now") {
		t.Errorf("calls:\n%s", calls)
	}
}

// Catches: kept logs that grow past their bound, a count of bytes that drifts, or the wrong pod let go.
func TestKeptLogsAreBounded(t *testing.T) {
	quarter := strings.Repeat("-", logsBytes/4) // one string for all, so this takes no memory
	var l Logs
	// keep adds a log and compares the pods that are kept, the next to go first, and the count with what is there.
	keep := func(pod, container, text, want string) {
		t.Helper()
		l.keep(pod, container, text)
		sum := 0
		for _, p := range l.order {
			for _, part := range l.ended[p] {
				sum += len(part)
			}
		}
		if got := strings.Join(l.order, " "); got != want || len(l.ended) != len(l.order) || l.bytes != sum {
			t.Fatalf("after %s of %s: kept %q, not %q; %d pods; counted %d of %d bytes", container, pod, got, want, len(l.ended), l.bytes, sum)
		}
	}
	keep("a", "fetch", quarter, "a")
	keep("b", "deploy", quarter, "a b")
	keep("b", "deploy", quarter, "a b") // two requests read it at once
	keep("c", "deploy", quarter, "a b c")
	keep("d", "deploy", quarter, "a b c d") // exactly the bound
	keep("a", "deploy", "-", "c d a")       // the oldest is the one read: the next goes, and a stays whole
	if len(l.ended["a"]) != 2 {
		t.Error("a log of the pod is gone:", len(l.ended["a"]))
	}
	keep("e", "deploy", strings.Repeat("-", logsBytes+1), "e")
	if len(l.ended["e"]["deploy"]) != logsBytes+1 {
		t.Error("cut:", len(l.ended["e"]["deploy"]))
	}
	keep("f", "deploy", "-", "f")
	var both sync.WaitGroup // under -race: the two requests of above, truly at once
	for range 2 {
		both.Go(func() { l.keep("f", "deploy", "--") })
	}
	both.Wait()
	keep("f", "deploy", "--", "f")

	l = Logs{}
	var names []string
	for i := range logsKept + 2 {
		names = append(names, strconv.Itoa(i))
		keep(names[i], "deploy", "-", strings.Join(names[max(0, i+1-logsKept):], " "))
	}
}

// Catches: the log of an ended container asked for again and again, or that of one that still prints kept as if it were
// all of it.
func TestOnlyTheLogOfAnEndedContainerIsKept(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	for name, over := range map[string]bool{"shop-ended": true, "shop-runs": false} {
		f.put("Job", Namespace, name, stored{"metadata": stored{"uid": name}})
		f.running(name+"-pod", name, "deploy", over)
		var logs Logs
		for range 2 {
			if text, _, _, err := logs.Read(admin(), name); err != nil || text != "of "+name+"-pod\n" {
				t.Fatal(name, text, err)
			}
		}
		want := 2
		if over {
			want = 1
		}
		if asked := strings.Count(f.calls(), "logs "+name+"-pod"); asked != want {
			t.Errorf("%s: asked %d times", name, asked)
		}
	}
}

// shut closes the environment demo of the fake, after what was made there.
func (c cluster) shut() {
	n := c.get("Namespace", "", "demo")
	meta(n)["labels"] = stored{"ploceus.dev/env": "true", kube.ClosedLabel: ""}
	c.put("Namespace", "", "demo", n)
}

// Catches: a Job that starts in an environment that was closed after who asked was let through.
func TestAClosedEnvironmentStartsNoJob(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	f.shut()
	_, err := start(t, asked)
	var no Refused
	if !errors.As(err, &no) || !strings.Contains(err.Error(), "environment demo is closed") {
		t.Errorf("%v", err)
	}
	if made := f.names("ServiceAccount", Namespace); len(made) != 0 || len(f.names("Job", Namespace)) != 0 {
		t.Errorf("made %v", made)
	}
}

// Catches: a cancel in a closed environment that fails, as the entry of its deploy can't be written there; and a Job
// that goes although the entry of an open one couldn't be written for another reason.
func TestACancelInAClosedEnvironment(t *testing.T) {
	f := fake(t)
	f.environment(oldUID)
	id, err := start(t, asked)
	if err != nil {
		t.Fatal(err)
	}
	j, err := Get(admin(), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("JOBS_BROKEN", "patch configmap ploceus-deploys")
	if err := Cancel(admin(), j, "alice", true, ""); err == nil || len(f.names("Job", Namespace)) != 1 {
		t.Errorf("open: %v, jobs %v", err, f.names("Job", Namespace))
	}
	t.Setenv("JOBS_BROKEN", "")
	f.shut()
	if err := Cancel(admin(), j, "alice", true, ""); err != nil || len(f.names("Job", Namespace)) != 0 {
		t.Errorf("%v, jobs %v", err, f.names("Job", Namespace))
	}
}
