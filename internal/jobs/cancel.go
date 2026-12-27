package jobs

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	cancelledNote   = "ploceus.dev/cancelled-by"
	checkedNote     = "ploceus.dev/cancelled-by-checked" // "true": that name signed in
	cancelledAtNote = "ploceus.dev/cancelled-at"

	signalWithin = 10 * time.Second // one call that hangs must not hold up everything else
	// Then a cancelled Job that still goes on is deleted. Helm gets longer than it takes at most: a release that is cut off
	// halfway keeps the next deploy out.
	patience     = 3 * time.Minute
	patienceHelm = 12 * time.Minute
)

func (j Job) cancelledBy() string { return j.Metadata.Annotations[cancelledNote] }

// reason is what the record of a cancelled deploy says.
func (j Job) reason() string {
	said := "cancelled by " + j.cancelledBy()
	if j.Metadata.Annotations[checkedNote] != "true" {
		said += " (not checked)"
	}
	return said
}

// Cancel ends a Job gently: its program gets the signal of Ctrl-C, and ends after its step, with the lock released. One
// that waits is deleted, as nothing of it ran. Who cancelled is noted on the Job first: tend finishes what stops here.
// checked says that by is a name that somebody signed in with. uid is the UID of the Job that the caller was shown, so
// that a later one that got its name is left alone; empty when they don't know it, and then the name alone says which.
func Cancel(k kube.Cluster, j Job, by string, checked bool, uid string) error {
	if uid != "" && j.Metadata.UID != uid {
		return refused("it already ended")
	}
	j, err := note(k, j, by, checked)
	if err != nil {
		return err
	}
	if j.Spec.Suspend {
		return drop(k, j.claim(j.reason()))
	}
	// What fails here, or finds no container that runs, tend does again.
	if pods, err := podsOf(k, "job-name="+j.Metadata.Name); err == nil {
		if p := podOf(j, pods); p != nil && p.running() != "" {
			_ = signal(k, target{p.Metadata.Name, p.running()})
		}
	}
	return nil
}

// ended says of a Job that was deleted since it was read, such as by another cancel, what is said of one that ended.
func ended(err error) error {
	if strings.Contains(err.Error(), "NotFound") {
		return refused("it already ended")
	}
	return err
}

// note writes on the Job who cancelled it, and gives the Job as it is then. The first name stays. The write holds for the
// Job that was read only: after another change it is read and decided again.
func note(k kube.Cluster, j Job, by string, checked bool) (Job, error) {
	for range 5 {
		if !j.goesOn() {
			return j, refused("it already ended")
		}
		if j.cancelledBy() != "" {
			return j, nil
		}
		added := map[string]string{cancelledNote: by, cancelledAtNote: kube.Now()}
		if checked {
			added[checkedNote] = "true"
		}
		change, err := json.Marshal(object{"metadata": object{"resourceVersion": j.Metadata.ResourceVersion, "annotations": added}})
		if err != nil {
			return j, err
		}
		_, err = k.In(Namespace).Run(nil, "patch", "job", j.Metadata.Name, "--type=merge", "-p", string(change))
		if err == nil {
			maps.Copy(j.Metadata.Annotations, added)
			return j, nil
		}
		if !strings.Contains(err.Error(), "Conflict") {
			return j, ended(err)
		}
		now, err := Get(k, j.Metadata.Name)
		if err != nil {
			return j, ended(err)
		}
		if now.Metadata.UID != j.Metadata.UID { // a later Job that got the name
			return j, refused("it already ended")
		}
		j = now
	}
	return j, kube.ErrChanged
}

// target is the container of a pod that is asked to stop.
type target struct{ pod, container string }

func signal(k kube.Cluster, t target) error {
	ctx, done := context.WithTimeout(context.Background(), signalWithin)
	defer done()
	k.Context = ctx
	_, err := k.In(Namespace).Run(nil, "exec", t.pod, "-c", t.container, "--", "kill", "-TERM", "1")
	return err
}

// drop writes the end of the entry and then deletes the Job: afterwards nobody will write it. A later Job can have got
// the name meanwhile; neither its entry nor the Job is touched.
func drop(k kube.Cluster, c claim) error {
	// The Job of the shared infra has no environment, so no entry. Of a closed one nobody writes it; the Job goes all
	// the same.
	if c.ns != "" {
		if err := deploy.Cancelled(k.In(c.ns), c.repo, c.job, c.entry, c.reason); err != nil && !kube.RefusedAsClosed(err) {
			return err
		}
	}
	// Only "--raw" can say which Job is meant, and without a policy it would leave the pod running.
	options, err := json.Marshal(object{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Background",
		"preconditions": object{"uid": c.uid}})
	if err != nil {
		return err
	}
	_, err = k.In(Namespace).Run(options, "delete", "--raw", "/apis/batch/v1/namespaces/"+Namespace+"/jobs/"+c.job, "-f", "-")
	if err != nil && (strings.Contains(err.Error(), "NotFound") || strings.Contains(err.Error(), "Conflict")) {
		return nil
	}
	return err
}
