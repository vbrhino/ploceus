package runs

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// ErrNone says that the environment has no run with that id.
var ErrNone = errors.New("there is no such run")

// deletion is the one object that stopping a run takes away.
type deletion struct {
	job  bool // else a pod
	path string
	// The object is deleted only while it has this UID and this resourceVersion.
	uid, version string
}

// decide says what stops the run with this id, and what to tell who asked; without a deletion nothing is to be done.
// jobs are those with the label kube.RunLabel, pods those of the environment ns. Of a Job that is over while its command
// still runs, Kubernetes takes the pod itself.
//
// A run that never got a pod loses its Job. One with a pod loses that alone, so the Job stays as failed and the run in
// the list. With held, a run whose command ended loses the pod that only holds its log.
func decide(ns, run string, held bool, jobs []Job, pods []kube.Pod, now time.Time) (*deletion, string, error) {
	found := withID(jobs, run)
	switch {
	case len(found) == 0:
		return nil, "", ErrNone
	case len(found) > 1:
		return nil, "", fmt.Errorf("%d runs have the id %s, so none of them is stopped", len(found), run)
	}
	j := found[0]
	p := newest(j.Metadata.UID, pods)
	// The command can have ended long before the Job: its pod still holds the log and the results.
	state, _, _, _ := stand(j, p, now)
	switch {
	case j.Over() && state == Running:
		return nil, "run " + run + " is being stopped already", nil
	case j.Over() || over(state) && !held:
		return nil, "run " + run + " has ended already", nil
	}
	suspended := j.Spec.Suspend != nil && *j.Spec.Suspend
	switch {
	case !suspended && p != nil && p.Metadata.DeletionTimestamp == nil:
		return &deletion{path: "/api/v1/namespaces/" + ns + "/pods/" + p.Metadata.Name, uid: p.Metadata.UID, version: p.Metadata.ResourceVersion},
			"run " + run + " is being stopped", nil
	// An active pod that isn't listed has just gone, and the status of the Job is behind.
	case !suspended && (p != nil || j.Status.Active > 0):
		return nil, "run " + run + " is being stopped already", nil
	}
	return &deletion{job: true, path: "/apis/batch/v1/namespaces/" + ns + "/jobs/" + j.Metadata.Name,
		uid: j.Metadata.UID, version: j.Metadata.ResourceVersion}, "run " + run + " is stopped before it started", nil
}

// Stop ends the run with this id in the environment of k, and says in one sentence what it did.
func Stop(k kube.Cluster, run string) (string, error) { return stop(k, run, false) }

// Release is Stop that also takes away the pod of a run whose command ended, and with it the log.
func Release(k kube.Cluster, run string) (string, error) { return stop(k, run, true) }

func stop(k kube.Cluster, run string, held bool) (string, error) {
	for range 5 {
		// The Jobs first: a pod that is made between the two reads is then seen.
		var jobs struct{ Items []Job }
		if err := k.Get(&jobs, "jobs", "-l", kube.RunLabel); err != nil {
			return "", err
		}
		var pods struct{ Items []kube.Pod }
		if err := k.Get(&pods, "pods"); err != nil {
			return "", err
		}
		d, said, err := decide(k.NS, run, held, jobs.Items, pods.Items, time.Now())
		if err != nil || d == nil {
			return said, err
		}
		err = remove(k, *d)
		switch {
		case err == nil:
			return said, nil
		case !d.job && strings.Contains(err.Error(), "(NotFound)"):
			return "run " + run + " is being stopped already", nil
		case !strings.Contains(err.Error(), "(NotFound)") && !strings.Contains(err.Error(), "(Conflict)"):
			return "", err
		}
	}
	return "", kube.ErrChanged
}

// remove deletes with "--raw", which alone can say which object is meant. A Job takes its pods along; a pod ends within
// the grace of its own spec.
func remove(k kube.Cluster, d deletion) error {
	options := map[string]any{"apiVersion": "v1", "kind": "DeleteOptions"}
	if d.job {
		options["propagationPolicy"] = "Background"
	}
	preconditions := map[string]string{"uid": d.uid}
	if d.version != "" {
		preconditions["resourceVersion"] = d.version
	}
	options["preconditions"] = preconditions
	raw, err := json.Marshal(options)
	if err != nil {
		return err
	}
	_, err = k.Run(raw, "delete", "--raw", d.path, "-f", "-")
	return err
}

// Discard takes away the Job of this name, and its pods, while it has this UID, however it changed meanwhile.
func Discard(k kube.Cluster, job, uid string) error {
	return remove(k, deletion{job: true, path: "/apis/batch/v1/namespaces/" + k.NS + "/jobs/" + job, uid: uid})
}
