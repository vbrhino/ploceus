package jobs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/kube"
)

const oldUID, newUID = "11111111-aaaa", "22222222-bbbb"

var (
	settings = Settings{Image: "platform:1", Builder: "buildkit:1"}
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
