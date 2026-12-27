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

	"github.com/vbrhino/ploceus/internal/kube"
)

func startShared(t *testing.T, version string) (string, error) {
	t.Helper()
	return StartShared(admin(), settings, "bea", version)
}

// Catches: a Job of the shared infra with the labels of an environment, so that tend deletes it, with the account or a
// key of a deploy, without the login that Helm reads the chart with, or with something else than the version in its
// arguments; a name that the server doesn't accept; and one that runs before tend releases it.
func TestTheJobOfTheSharedInfra(t *testing.T) {
	c := fake(t)
	name, err := startShared(t, "1.4.0")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(name, sharedKey+"-") || !strings.HasSuffix(name, "-1") || len(c.names("ServiceAccount", Namespace)) != 0 {
		t.Errorf("%s, %v", name, c.names("ServiceAccount", Namespace))
	}
	o := c.get("Job", Namespace, name)
	raw, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Metadata struct{ Labels, Annotations map[string]string }
		spec
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	pod := got.Spec.Template.Spec
	if len(got.Metadata.Labels) != 1 || got.Metadata.Labels[keyLabel] != sharedKey || got.Metadata.Annotations[byNote] != "bea" || !got.Spec.Suspend {
		t.Errorf("%v %v, suspended %t", got.Metadata.Labels, got.Metadata.Annotations, got.Spec.Suspend)
	}
	if pod.ServiceAccountName != "shared-infra" || len(pod.InitContainers) != 0 || len(pod.Containers) != 1 {
		t.Fatalf("%s %+v", pod.ServiceAccountName, pod)
	}
	deploy := pod.Containers[0]
	var mounts, volumes []string
	for _, m := range deploy.VolumeMounts {
		mounts = append(mounts, m.Name)
	}
	for _, v := range pod.Volumes {
		volumes = append(volumes, v["name"].(string))
	}
	if deploy.Name != "deploy" || !slices.Equal(deploy.Args, []string{"job", "shared", "1.4.0"}) ||
		!slices.Equal(mounts, []string{"environment", "config", "tmp-deploy", "registry-login"}) ||
		!slices.Equal(volumes, []string{"environment", "config", "tmp-deploy", "registry-login"}) {
		t.Errorf("%s %v %v %v", deploy.Name, deploy.Args, mounts, volumes)
	}
	if id, err := startShared(t, ""); err == nil || id != "" {
		t.Error("a second one:", id)
	}
}

// Catches: a deploy or a removal that runs as the account of the shared infra, by the names of its environment.
func TestNoDeployUsesTheAccountOfTheSharedInfra(t *testing.T) {
	for _, ns := range []string{"shared", "shared-infra", "infra", ""} {
		for _, uid := range []string{"shared-infra", "infra", ""} {
			for _, kind := range []string{Deploy, Destroy} {
				_, account := Request{NS: ns, Repo: "shared-infra", Kind: kind}.whose(uid)
				if account == sharedAccount {
					t.Errorf("%s of %q with UID %q", kind, ns, uid)
				}
			}
		}
	}
}

// Catches: two installs of the shared infra at a time, also by two who ask at the same moment, and a number that is used
// again after one that ended.
func TestOneInstallOfTheSharedInfraAtATime(t *testing.T) {
	c := fake(t)
	first, err := startShared(t, "")
	if err != nil {
		t.Fatal(err)
	}
	var no Refused
	if _, err := startShared(t, "1.4.0"); !errors.As(err, &no) || !strings.Contains(err.Error(), "shared infra is being installed by bea since 2") {
		t.Error(err)
	}
	// The other one isn't in the list yet: the name is the second lock.
	job := c.get("Job", Namespace, first)
	labels := meta(job)["labels"].(stored)
	labels[keyLabel] = "elsewhere"
	c.put("Job", Namespace, first, job)
	if _, err := startShared(t, ""); !errors.As(err, &no) || !strings.Contains(err.Error(), "being installed already") {
		t.Error(err)
	}
	labels[keyLabel] = sharedKey
	job["status"] = stored{"conditions": []any{stored{"type": "Complete", "status": "True"}}}
	c.put("Job", Namespace, first, job)
	if next, err := startShared(t, ""); err != nil || next != sharedKey+"-2" {
		t.Error(next, err)
	}
}

// Catches: the guard that keeps an account with "admin" from a namespace that is no environment, ploceus-system or
// ploceus-shared among them.
func TestNoJobForWhatIsNoEnvironment(t *testing.T) {
	c := fake(t)
	c.put("Namespace", "", "demo", stored{"metadata": stored{"uid": oldUID, "labels": stored{}}})
	var no Refused
	if _, err := start(t, asked); !errors.As(err, &no) || !strings.Contains(err.Error(), "demo is no environment") {
		t.Fatal(err)
	}
	if made := len(c.names("Job", Namespace)) + len(c.names("ServiceAccount", Namespace)) + len(c.names("RoleBinding", "demo")); made != 0 {
		t.Errorf("%d made", made)
	}
}

// infraJob is one of the shared infra: how is as for job.
func infraJob(number, how string) Job {
	j := job("d9-"+number, how)
	j.Metadata.Labels = map[string]string{keyLabel: sharedKey}
	j.Metadata.Annotations = map[string]string{kindNote: Shared}
	return j
}

// Catches: the Job of the shared infra deleted as one of an environment that is gone, ended ones that pile up, one that
// doesn't count in the four slots or takes one out of turn, and a cancelled one that waits for ever or is cut off while
// Helm may still work.
func TestPlanOfTheSharedInfra(t *testing.T) {
	envs := environments(newUID)
	plans := func(jobs ...Job) todo { return plan(seen{jobs: jobs, envs: envs}, clock) }
	if got := plan(seen{jobs: []Job{infraJob("1", "waiting")}}, clock); len(got.delete) != 0 || !slices.Equal(got.release, []string{"d9-1"}) {
		t.Errorf("without environments: %+v", got)
	}
	ended := []Job{infraJob("1", "done"), infraJob("2", "failed"), infraJob("3", "done"), infraJob("4", "done")}
	if got := plans(ended...); !slices.Equal(got.delete, []string{"d9-1"}) {
		t.Errorf("ended: %+v", got.delete)
	}
	four := []Job{job("d1-1", "going"), job("d2-1", "going"), job("d3-1", "going"), job("d4-1", "going")}
	if got := plans(append(four, infraJob("5", "waiting"))...); len(got.release) != 0 {
		t.Errorf("behind four: %+v", got.release)
	}
	if got := plans(append(four[:3], infraJob("5", "going"), job("d5-6", "waiting"))...); len(got.release) != 0 {
		t.Errorf("a deploy behind it: %+v", got.release)
	}
	waiting := cancelled(infraJob("1", "waiting"), 0)
	if got := plans(waiting); len(got.dropped) != 1 || got.dropped[0].ns != "" || len(got.release) != 0 {
		t.Errorf("cancelled while it waits: %+v", got)
	}
	// As long as Helm takes at most, not as long as a step of a deploy.
	for age, dropped := range map[int]int{5: 0, 13: 1} {
		j := cancelled(infraJob("1", "going"), 0)
		j.Metadata.Annotations[cancelledAtNote] = clock.Add(-time.Duration(age) * time.Minute).Format(time.RFC3339)
		if got := plans(j); len(got.dropped) != dropped {
			t.Errorf("after %d minutes: %+v", age, got)
		}
	}
}

// Catches: a cancel of a waiting install that looks for its entry in an environment, or changes one, and one that
// leaves it there.
func TestACancelOfAWaitingSharedInstall(t *testing.T) {
	c := fake(t)
	name, err := startShared(t, "")
	if err != nil {
		t.Fatal(err)
	}
	j, err := Get(admin(), name)
	if err != nil {
		t.Fatal(err)
	}
	c.calls()
	if err := Cancel(admin(), j, "bea", true, ""); err != nil {
		t.Fatal(err)
	}
	if made := c.calls(); strings.Contains(made, "configmap") || len(c.names("Job", Namespace)) != 0 {
		t.Errorf("%v\n%s", c.names("Job", Namespace), made)
	}
}

// Catches: a list without the installs of the shared infra, where there is no environment, and a failure without the
// reason that its container gave.
func TestTheStateOfASharedInstall(t *testing.T) {
	c := fake(t)
	name, err := startShared(t, "")
	if err != nil {
		t.Fatal(err)
	}
	c.put("Job", Namespace, name, merged(c.get("Job", Namespace, name), stored{"spec": stored{"suspend": false},
		"status": stored{"conditions": []any{stored{"type": "Failed", "status": "True"}}}}))
	c.put("Pod", Namespace, "infra-pod", stored{"metadata": stored{"labels": stored{"job-name": name, keyLabel: sharedKey}},
		"status": stored{"containerStatuses": []any{stored{"name": "deploy", "state": stored{"terminated": stored{"exitCode": 1, "message": "no infra version satisfies it"}}}}}})
	got, err := States(admin(), []kube.Namespace{})
	if err != nil || len(got) != 1 || got[0].Kind != Shared || got[0].NS != "" || !got[0].Failed || got[0].Reason != "no infra version satisfies it" {
		t.Errorf("%v %+v", err, got)
	}
}

// Catches: a pod that runs something else than the install, without the version, or in another namespace than that of the
// shared infra, and a failure that doesn't reach where Kubernetes reads why.
func TestThePodOfTheSharedInfra(t *testing.T) {
	dir := t.TempDir()
	f := Folders{Source: dir, State: dir, Token: "/var/run/ploceus", Kubeconfig: filepath.Join(dir, "kubeconfig"), Log: filepath.Join(dir, "why")}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("PLOCEUS_KUBECONFIG", f.Kubeconfig)
	err := f.Run(os.Stdout, []string{"shared", "-h"})
	why, _ := os.ReadFile(f.Log)
	if err == nil || !strings.Contains(string(why), "invalid version") {
		t.Fatal(err, string(why))
	}
	if raw, err := os.ReadFile(f.Kubeconfig); err != nil || !strings.Contains(string(raw), `"namespace":"ploceus-shared"`) {
		t.Errorf("%v %s", err, raw)
	}
}
