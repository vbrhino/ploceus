package kubetest

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// at is the cluster of a test, in one namespace.
func at(ns string) kube.Cluster { return kube.Cluster{NS: ns} }

// aJob is a Job as `create -f -` gets it: one of a run, waiting to be released.
func aJob(name string, change ...func(map[string]any)) map[string]any {
	j := map[string]any{"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{"name": name, "labels": map[string]any{kube.RunLabel: "shop"}},
		"spec": map[string]any{"suspend": true, "template": map[string]any{
			"metadata": map[string]any{"labels": map[string]any{kube.RunLabel: "shop"}},
			"spec":     map[string]any{"containers": []any{map[string]any{"name": "run", "image": "ploceus"}}}}}}
	for _, f := range change {
		f(j)
	}
	return j
}

// released is what makes a Job let its pod go.
func released(j map[string]any) { above(j, "spec")["suspend"] = false }

// put makes a Job with `create -f -`.
func put(t *testing.T, ns string, j map[string]any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	return kube.Cluster{NS: ns}.Run(raw, "create", "-f", "-")
}

// oneJob reads one Job back as kubectl answers it.
func oneJob(t *testing.T, ns, name string) map[string]any {
	t.Helper()
	var j map[string]any
	if err := at(ns).Get(&j, "job", name); err != nil {
		t.Fatal(err)
	}
	return j
}

// podList are the pods of a namespace, as kubectl answers it.
func podList(t *testing.T, ns string) []map[string]any {
	t.Helper()
	var l struct{ Items []map[string]any }
	if err := at(ns).Get(&l, "pods"); err != nil {
		t.Fatal(err)
	}
	return l.Items
}

// aPod is the last pod of a Job, nil when it has none.
func aPod(t *testing.T, ns, job string) map[string]any {
	t.Helper()
	all := podList(t, ns)
	var found map[string]any
	for _, p := range all {
		if slices.ContainsFunc(owners(p), func(o map[string]any) bool { return said(o, "name") == job }) {
			found = p
		}
	}
	return found
}

// patchJob changes a Job the way the server does, and answers with what kubectl says.
func patchJob(t *testing.T, ns, name, change string) error {
	t.Helper()
	_, err := kube.Cluster{NS: ns}.Run(nil, "patch", "job", name, "--type=merge", "-p", change)
	return err
}

// remove deletes at that address, with these preconditions.
func remove(t *testing.T, ns, path, uid string) error {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"preconditions": map[string]string{"uid": uid}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = kube.Cluster{NS: ns}.Run(raw, "delete", "--raw", path, "-f", "-")
	return err
}

// Catches: a second Job of one name that is made anyway, and one in a namespace that isn't there or is going.
func TestAJobIsMadeOnceInANamespaceThatTakesIt(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	c.Environment("beta", time.Hour, nil)
	c.Change("beta", "", func(o *Object) { o.Deleting = true })
	c.Ahead(Day)
	if _, err := put(t, "alpha", aJob("run-1")); err != nil {
		t.Fatal(err)
	}
	_, err := put(t, "alpha", aJob("run-1"))
	if err == nil || !strings.Contains(err.Error(), `Error from server (AlreadyExists): jobs.batch "run-1" already exists`) {
		t.Errorf("a second Job of one name: %v", err)
	}
	if _, err := put(t, "gamma", aJob("run-2")); err == nil ||
		!strings.Contains(err.Error(), `Error from server (NotFound): namespaces "gamma" not found`) {
		t.Errorf("in a namespace that isn't there: %v", err)
	}
	if _, err := put(t, "beta", aJob("run-3")); err == nil ||
		!strings.Contains(err.Error(), `Error from server (Forbidden): jobs.batch "run-3" is forbidden: unable to create new content in namespace beta because it is being terminated`) {
		t.Errorf("in a namespace that is going: %v", err)
	}
	j := oneJob(t, "alpha", "run-1")
	if said(j, "metadata", "uid") == "" || said(j, "metadata", "resourceVersion") == "" {
		t.Errorf("what the cluster adds to a Job: %v", j["metadata"])
	}
	at, err := time.Parse(time.RFC3339, said(j, "metadata", "creationTimestamp"))
	if err != nil || at.Before(time.Now().Add(23*time.Hour)) {
		t.Errorf("the creation time of a Job by the clock of the fake: %q", said(j, "metadata", "creationTimestamp"))
	}
	if under(j, "spec", "template", "spec") == nil || under(j, "metadata", "labels") == nil {
		t.Errorf("a Job that didn't come as it came: %v", j)
	}
}

// Catches: a pod for a Job that waits to be released, and none or two for one that is released.
func TestAJobGetsOnePodWhenItIsReleased(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	if _, err := put(t, "alpha", aJob("run-1")); err != nil {
		t.Fatal(err)
	}
	if n := len(podList(t, "alpha")); n != 0 {
		t.Errorf("a suspended Job has %d pods", n)
	}
	if active := told(under(oneJob(t, "alpha", "run-1"), "status"), "active"); active != 0 {
		t.Errorf("a suspended Job has %d active", active)
	}
	for _, change := range []string{`{"spec":{"suspend":false}}`, `{"metadata":{"annotations":{"ploceus.dev/started":"now"}}}`} {
		if err := patchJob(t, "alpha", "run-1", change); err != nil {
			t.Fatal(err)
		}
	}
	pod := aPod(t, "alpha", "run-1")
	if pod == nil {
		t.Fatalf("a released Job has no pod: %v", podList(t, "alpha"))
	}
	name := said(pod, "metadata", "name")
	if !strings.HasPrefix(name, "run-1-") || len(name) != len("run-1-")+5 {
		t.Errorf("the name of the pod of a Job: %q", name)
	}
	if marks(under(pod, "metadata"), "labels")[kube.RunLabel] != "shop" {
		t.Errorf("the labels of the pod: %v", under(pod, "metadata"))
	}
	uid := said(oneJob(t, "alpha", "run-1"), "metadata", "uid")
	if !slices.ContainsFunc(owners(pod), func(o map[string]any) bool {
		return said(o, "uid") == uid && said(o, "kind") == "Job"
	}) {
		t.Errorf("the owner of the pod: %v", under(pod, "metadata"))
	}
	if said(pod, "status", "phase") != "Pending" {
		t.Errorf("the phase of a pod that was just made: %q", said(pod, "status", "phase"))
	}
	if active := told(under(oneJob(t, "alpha", "run-1"), "status"), "active"); active != 1 {
		t.Errorf("a Job with a pod has %d active", active)
	}
	if n := len(podList(t, "alpha")); n != 1 {
		t.Errorf("a Job released twice has %d pods", n)
	}
}

// Catches: a Job that a test gave without a UID or a version and that gets a pod with every patch.
func TestAGivenJobGetsOnePod(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	c.Jobs("alpha", aJob("given"), aJob("kept", func(j map[string]any) {
		above(j, "metadata")["uid"], above(j, "metadata")["resourceVersion"] = "mine", "7000"
	}))
	if said(oneJob(t, "alpha", "given"), "metadata", "resourceVersion") == "" {
		t.Error("a given Job has no version to patch against")
	}
	for _, change := range []string{`{"spec":{"suspend":false}}`, `{"metadata":{"annotations":{"ploceus.dev/started":"now"}}}`} {
		if err := patchJob(t, "alpha", "given", change); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(podList(t, "alpha")); n != 1 {
		t.Errorf("a given Job released once has %d pods", n)
	}
	moved := false
	c.Pod("alpha", "given", func(map[string]any) { moved = true })
	if !moved {
		t.Error("the pod of a given Job can't be moved on")
	}
	kept := oneJob(t, "alpha", "kept")
	if said(kept, "metadata", "uid") != "mine" || said(kept, "metadata", "resourceVersion") != "7000" {
		t.Errorf("what the test gave: %v", under(kept, "metadata"))
	}
}

// Catches: a patch with a resourceVersion that the Job isn't on any more.
func TestAPatchOfAJobChecksItsVersion(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	if _, err := put(t, "alpha", aJob("run-1")); err != nil {
		t.Fatal(err)
	}
	before := said(oneJob(t, "alpha", "run-1"), "metadata", "resourceVersion")
	change := `{"metadata":{"resourceVersion":"` + before + `","labels":{"ploceus.dev/run":"other"},"annotations":{"ploceus.dev/by":"me"}}}`
	if err := patchJob(t, "alpha", "run-1", change); err != nil {
		t.Fatal(err)
	}
	if err := patchJob(t, "alpha", "run-1", `{"metadata":{"resourceVersion":"`+before+`","annotations":{"ploceus.dev/by":"nobody"}}}`); err == nil ||
		!strings.Contains(err.Error(), "Error from server (Conflict)") {
		t.Errorf("a patch on the version before: %v", err)
	}
	j := oneJob(t, "alpha", "run-1")
	if marks(under(j, "metadata"), "annotations")["ploceus.dev/by"] != "me" ||
		marks(under(j, "metadata"), "labels")[kube.RunLabel] != "other" {
		t.Errorf("what the patch that went through changed: %v", under(j, "metadata"))
	}
	if said(j, "metadata", "name") != "run-1" || said(j, "metadata", "uid") == "" {
		t.Errorf("what a patch took away: %v", j)
	}
}

// Catches: a pod that is deleted under another UID, a Job that its deletion doesn't fail, and one that gets a second pod.
func TestADeletedPodLeavesItsJobFailed(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	if _, err := put(t, "alpha", aJob("run-1", released)); err != nil {
		t.Fatal(err)
	}
	pod := aPod(t, "alpha", "run-1")
	if pod == nil {
		t.Fatal("a Job that isn't suspended has no pod")
	}
	path := "/api/v1/namespaces/alpha/pods/" + said(pod, "metadata", "name")
	if err := remove(t, "alpha", path, "p0"); err == nil || !strings.Contains(err.Error(), "(Conflict)") {
		t.Errorf("a pod deleted under another UID: %v", err)
	}
	if aPod(t, "alpha", "run-1") == nil {
		t.Error("the refused deletion took the pod")
	}
	if err := remove(t, "alpha", path, said(pod, "metadata", "uid")); err != nil {
		t.Fatal(err)
	}
	j := oneJob(t, "alpha", "run-1")
	status := under(j, "status")
	if told(status, "active") != 0 || told(status, "failed") != 1 {
		t.Errorf("the Job of a pod that was deleted: %v", status)
	}
	came, _ := status["conditions"].([]any)
	if !slices.ContainsFunc(came, func(o any) bool {
		m, ok := o.(map[string]any)
		return ok && said(m, "type") == "Failed" && said(m, "status") == "True"
	}) {
		t.Errorf("the condition of the Job of a pod that was deleted: %v", status)
	}
	if err := patchJob(t, "alpha", "run-1", `{"metadata":{"annotations":{"ploceus.dev/closed":"true"}}}`); err != nil {
		t.Fatal(err)
	}
	if n := len(podList(t, "alpha")); n != 0 {
		t.Errorf("a Job whose pod was deleted got %d pods again", n)
	}
	// A Job takes its pod with it.
	if _, err := put(t, "alpha", aJob("run-2", released)); err != nil {
		t.Fatal(err)
	}
	if aPod(t, "alpha", "run-2") == nil {
		t.Fatal("a Job that isn't suspended has no pod")
	}
	if err := remove(t, "alpha", "/apis/batch/v1/namespaces/alpha/jobs/run-2", said(oneJob(t, "alpha", "run-2"), "metadata", "uid")); err != nil {
		t.Fatal(err)
	}
	if aPod(t, "alpha", "run-2") != nil {
		t.Error("the Job went and its pod stayed")
	}
}

// Catches: Jobs and pods that stay behind when their namespace goes.
func TestADeletedNamespaceTakesItsJobsAndPods(t *testing.T) {
	c := Fake(t)
	c.Environment("delta", time.Hour, nil)
	if _, err := put(t, "delta", aJob("run-1", released)); err != nil {
		t.Fatal(err)
	}
	if _, err := at("delta").Run(nil, "delete", "--raw", "/api/v1/namespaces/delta"); err != nil {
		t.Fatal(err)
	}
	var l struct{ Items []map[string]any }
	if err := at("delta").Get(&l, "jobs,pods"); err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 0 {
		t.Errorf("a namespace that went left %d Jobs and pods", len(l.Items))
	}
}

// Catches: a pod that is made although the test refused them, and a Job that says one runs.
func TestRefusedPodsLeaveAJobWaiting(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	c.RefusePods(`Error from server (Forbidden): pods is forbidden: exceeded quota: requests.pods=1, requested: pods=1`)
	if _, err := put(t, "alpha", aJob("run-1", released)); err != nil {
		t.Fatal(err)
	}
	if n := len(podList(t, "alpha")); n != 0 {
		t.Errorf("a quota refused the pod and %d came", n)
	}
	if active := told(under(oneJob(t, "alpha", "run-1"), "status"), "active"); active != 0 {
		t.Errorf("a Job with no pod has %d active", active)
	}
	_, err := put(t, "alpha", map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "run-1-x9"}})
	if err == nil || !strings.Contains(err.Error(), "exceeded quota") {
		t.Errorf("what a pod that is asked for by hand is answered with: %v", err)
	}
}

// Catches: a list of Jobs and pods that doesn't say which is which, or that lets in what the label is not on.
func TestJobsAndPodsAreListedByLabel(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	c.Jobs("alpha", aJob("given", func(j map[string]any) { delete(j, "kind") }), // what a test gives needn't say what it is
		aJob("other", func(j map[string]any) { delete(j["metadata"].(map[string]any), "labels") }))
	if _, err := put(t, "alpha", aJob("made", released)); err != nil {
		t.Fatal(err)
	}
	var l struct{ Items []map[string]any }
	if err := at("alpha").Get(&l, "jobs,pods", "-l", kube.RunLabel); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, item := range l.Items {
		kinds[said(item, "kind")]++
	}
	if kinds["Job"] != 2 || kinds["Pod"] != 1 {
		t.Errorf("jobs,pods by label: %v", kinds)
	}
	if err := at("alpha").Get(&l, "jobs", "-l", kube.RunLabel+"=shop"); err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 2 {
		t.Errorf("jobs by name=value: %d", len(l.Items))
	}
	if err := at("alpha").Get(&l, "jobs", "-l", kube.RunLabel+"=nothing"); err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 0 {
		t.Errorf("jobs of another value: %d", len(l.Items))
	}
}

// Catches: logs that aren't what the test wrote, and a pod that isn't there answered as if it were.
func TestLogsAreWhatTheTestWrote(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	if _, err := put(t, "alpha", aJob("run-1", released)); err != nil {
		t.Fatal(err)
	}
	pod := said(aPod(t, "alpha", "run-1"), "metadata", "name")
	c.Log("alpha", pod, "run", "here\n")
	out, err := kube.Cluster{NS: "alpha"}.Run(nil, "logs", pod, "-c", "run")
	if err != nil || out != "here\n" {
		t.Errorf("%v: %q", err, out)
	}
	if _, err := at("alpha").Run(nil, "logs", "there-is-no-such", "-c", "run"); err == nil ||
		!strings.Contains(err.Error(), `Error from server (NotFound): pods "there-is-no-such" not found`) {
		t.Errorf("logs of a pod that isn't there: %v", err)
	}
}

// Catches: a patch by manifest, as the waker sends for a run, that changes nothing and says that it did; and a list over
// all namespaces that leaves some out.
func TestTheCallsOfTheWakerReachAJob(t *testing.T) {
	c := Fake(t)
	for _, ns := range []string{"alpha", "beta"} {
		c.Environment(ns, time.Hour, nil)
		if _, err := put(t, ns, aJob("run-1")); err != nil {
			t.Fatal(err)
		}
	}
	var l struct{ Items []kube.Workload }
	if err := at("").Get(&l, "jobs", "-A", "-l", kube.RunLabel); err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 2 || l.Items[0].Metadata.Namespace != "alpha" || l.Items[1].Metadata.Namespace != "beta" {
		t.Fatalf("the Jobs of all namespaces: %+v", l.Items)
	}
	run := l.Items[1]
	run.Kind = "Job"
	change := map[string]any{"metadata": map[string]any{"resourceVersion": run.Metadata.ResourceVersion}, "spec": map[string]any{"suspend": false}}
	if err := at("").Patch(run, "merge", change); err != nil {
		t.Fatal(err)
	}
	if aPod(t, "beta", "run-1") == nil || aPod(t, "alpha", "run-1") != nil {
		t.Errorf("pods after the release of the one in beta: %v, %v", podList(t, "alpha"), podList(t, "beta"))
	}
	if err := at("").Patch(run, "merge", change); !errors.Is(err, kube.ErrChanged) {
		t.Errorf("a patch on the version before: %v", err)
	}
	run.Metadata.Name = "gone"
	if err := at("").Patch(run, "merge", change); err == nil || !strings.Contains(err.Error(), "NotFound") {
		t.Errorf("a patch of a Job that isn't there: %v", err)
	}
}

// Catches: a fake that tells nothing of what it made or of events, or that drops
// the call whose answer gets lost.
func TestWhatAStartReadsBack(t *testing.T) {
	c := Fake(t)
	c.Environment("shop", time.Hour, nil)
	raw, err := json.Marshal(aJob("one"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := at("shop").Run(raw, "create", "-f", "-", "-o", "json")
	if err != nil || !strings.Contains(out, said(oneJob(t, "shop", "one"), "metadata", "uid")) {
		t.Error(out, err)
	}
	c.After(func(string) string { return "lost" })
	_, err = put(t, "shop", aJob("two"))
	c.After(nil)
	if err == nil || oneJob(t, "shop", "two") == nil {
		t.Error("the call that lost its answer:", err)
	}
	c.Events("shop", map[string]any{"reason": "FailedCreate"})
	all, err := at("shop").Events()
	if err != nil || len(all) != 1 || all[0].Reason != "FailedCreate" {
		t.Error(all, err)
	}
}

func aClaim(name, owner string) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": name,
		"labels":          map[string]any{kube.RunLabel: "shop"},
		"ownerReferences": []any{map[string]any{"kind": "ConfigMap", "name": kube.ReposState, "uid": owner}}}}
}

func claimNames(t *testing.T, selector ...string) string {
	t.Helper()
	var l struct {
		Items []struct{ Metadata struct{ Name string } }
	}
	if err := at("alpha").Get(&l, append([]string{"persistentvolumeclaims"}, selector...)...); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, i := range l.Items {
		names = append(names, i.Metadata.Name)
	}
	return strings.Join(names, " ")
}

// Catches: a volume claim that isn't made, read, listed by label or deleted as the API server does it.
func TestAClaimIsMadeReadListedAndDeleted(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	raw, err := json.Marshal(aClaim("exec-shop-1", "u1"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := at("alpha").Run(raw, "create", "-f", "-", "-o", "json")
	var made struct{ Metadata struct{ UID string } }
	if err != nil || json.Unmarshal([]byte(out), &made) != nil || made.Metadata.UID == "" {
		t.Fatal(out, err)
	}
	if _, err := at("alpha").Run(raw, "create", "-f", "-"); err == nil || !strings.Contains(err.Error(), "(AlreadyExists)") {
		t.Error("twice:", err)
	}
	c.Claims("beta", aClaim("elsewhere", "u1"))
	if got := claimNames(t, "-l", kube.RunLabel+"=shop"); got != "exec-shop-1" {
		t.Error("listed:", got)
	}
	if got := claimNames(t, "-l", kube.RunLabel+"=other"); got != "" {
		t.Error("another label:", got)
	}
	var one struct{ Metadata struct{ UID string } }
	if err := at("alpha").Get(&one, "persistentvolumeclaim", "exec-shop-1"); err != nil || one.Metadata.UID != made.Metadata.UID {
		t.Error(one, err)
	}
	path := "/api/v1/namespaces/alpha/persistentvolumeclaims/exec-shop-1"
	if err := remove(t, "alpha", path, "another"); err == nil || claimNames(t) != "exec-shop-1" {
		t.Error("deleted with another UID:", err)
	}
	if err := remove(t, "alpha", path, made.Metadata.UID); err != nil || claimNames(t) != "" {
		t.Error("not deleted:", err)
	}
}

// Catches: a claim that stays when its owner is gone, and one that goes although another object has the name.
func TestAClaimGoesWithItsOwner(t *testing.T) {
	c := Fake(t)
	c.Environment("alpha", time.Hour, nil)
	c.Put("alpha", kube.ReposState, nil)
	c.Claims("alpha", aClaim("mine", c.ConfigMap("alpha", kube.ReposState).UID), aClaim("foreign", "u9"))
	if err := at("alpha").Drop(kube.ReposState); err != nil {
		t.Fatal(err)
	}
	if got := claimNames(t); got != "foreign" {
		t.Error("left:", got)
	}
}
