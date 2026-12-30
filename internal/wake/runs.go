package wake

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

// How long a released run may have no active pod. After that its quota refuses the pod, and it holds nothing.
const noPod = 30 * time.Second

// readRuns gives the runs that wait, start or just became ready in these environments, each as a workload of kind Job,
// so that the plan counts them as any other. Such a workload lives in memory alone.
func readRuns(k kube.Cluster, managed map[string]bool, now time.Time) ([]kube.Workload, error) {
	var l struct{ Items []json.RawMessage }
	if err := k.Get(&l, "jobs", "-A", "-l", kube.RunLabel); err != nil {
		return nil, err
	}
	var found []kube.Workload
	var failures []error
	for _, raw := range l.Items {
		var w kube.Workload
		var j runs.Job
		if err := errors.Join(json.Unmarshal(raw, &w), json.Unmarshal(raw, &j)); err != nil {
			failures = append(failures, err)
			continue
		}
		if !managed[w.Metadata.Namespace] {
			continue
		}
		if run, ok := asWorkload(w, j, now); ok {
			found = append(found, run)
		}
	}
	return found, errors.Join(failures...)
}

// asWorkload says what a run is to the plan; not ok for one that is nothing to it.
func asWorkload(w kube.Workload, j runs.Job, now time.Time) (kube.Workload, bool) {
	had := w.Metadata.Annotations
	// Only what is set here: what else a Job says would make it infra, replaced or measured.
	is := map[string]string{kube.MessageKey: had[kube.MessageKey]}
	w.Kind, w.Metadata.Annotations = "Job", is
	// A Job has a generation and nobody observes it, so as a workload it would never be ready.
	w.Metadata.Generation = 0
	switch {
	case j.Over():
		return w, false
	case j.Spec.Suspend != nil && *j.Spec.Suspend:
		asked := had[kube.QueuedKey]
		if _, err := time.Parse(time.RFC3339, asked); err != nil {
			asked = j.Metadata.CreationTimestamp
		}
		// No replicas of its own: with none it would be a workload that has to stop first.
		is[kube.ReplicasKey], is[kube.QueuedKey], is[kube.NeedsKey] = "1", asked, asked
		return w, true
	}
	released, err := time.Parse(time.RFC3339, had[kube.WakingKey])
	if err != nil {
		return w, false
	}
	is[kube.WakingKey] = had[kube.WakingKey]
	// Settled, so the mark goes: when the command ends the pod goes on and is no longer ready.
	if j.Status.Ready > 0 {
		w.Status.ReadyReplicas = 1
		return w, true
	}
	return w, j.Status.Active > 0 || now.Sub(released) < noPod
}
