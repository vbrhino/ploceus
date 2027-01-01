package runs_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

const (
	// shop is an ordinary Job whose UID begins like that of a run.
	shop     = `{"metadata":{"name":"seed","uid":"5eed0000-1","resourceVersion":"3"},"spec":{"suspend":true}}`
	waiting  = `{"metadata":{"name":"run-1","uid":"abcd1234-1","resourceVersion":"1"},"spec":{"suspend":true}}`
	released = `{"metadata":{"name":"run-1","uid":"abcd1234-1","resourceVersion":"2"},"spec":{"suspend":false}}`
	active   = `{"metadata":{"name":"run-1","uid":"abcd1234-1","resourceVersion":"2"},"status":{"active":1}}`
	ended    = `{"metadata":{"name":"run-1","uid":"abcd1234-1","resourceVersion":"4"},"status":{"failed":1}}`

	own = `{"metadata":{"name":"run-1-own","uid":"p-own","resourceVersion":"5","creationTimestamp":"2030-01-01T10:00:00Z","ownerReferences":[{"kind":"Job","name":"run-1","uid":"abcd1234-1"}]}}`
	// other is newer, has the same prefix and even the name of the Job as its owner, but not the UID.
	other = `{"metadata":{"name":"run-1-other","uid":"p-other","creationTimestamp":"2030-01-01T11:00:00Z","ownerReferences":[{"kind":"Job","name":"run-1","uid":"ffff0000-1"}]}}`
	// done is the pod of a command that ended, beside the container that goes on.
	done = `{"metadata":{"name":"run-1-own","uid":"p-own","resourceVersion":"6","ownerReferences":[{"kind":"Job","name":"run-1","uid":"abcd1234-1"}]},` +
		`"status":{"containerStatuses":[{"name":"io","state":{"running":{}}},{"name":"run","state":{"terminated":{"exitCode":1}}}]}}`
	ending = `{"metadata":{"name":"run-1-own","uid":"p-own","deletionTimestamp":"2030-01-01T12:00:00Z","ownerReferences":[{"kind":"Job","name":"run-1","uid":"abcd1234-1"}]}}`
)

// dying is the pod of a command that goes on, being deleted with a grace that ends now.
var dying = `{"metadata":{"name":"run-1-own","uid":"p-own","deletionTimestamp":"` + time.Now().UTC().Format(time.RFC3339) +
	`","ownerReferences":[{"kind":"Job","name":"run-1","uid":"abcd1234-1"}]},"status":{"containerStatuses":[{"name":"run","state":{"running":{}}}]}}`

// gone is the pod of a command that says it goes on, long past the end of its grace: its machine is away.
var gone = strings.Replace(dying, `"deletionTimestamp":"`, `"deletionTimestamp":"2020-01-01T00:00:00Z","was":"`, 1)

// cluster fakes one that answers the reads with these lists, the second time with those of later when there are any, and
// the first delete with refusal, or every one when it starts with "always". deletes gives each delete with its options.
func cluster(t *testing.T, jobs, pods string, later [2]string, refusal string) (deletes func() []string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
cd "` + dir + `"
case "$*" in
  *"get -o json jobs -l ploceus.dev/run") cat jobs; if [ -s jobs2 ]; then mv jobs2 jobs; fi;;
  *"get -o json jobs"*) echo '{"items":[` + shop + `]}';;
  *"get -o json pods") cat pods; if [ -s pods2 ]; then mv pods2 pods; fi;;
  *delete*) echo "$* $(cat)" >> deletes; if [ -s refusal ]; then cat refusal >&2; grep -q ^always refusal || rm refusal; exit 1; fi;;
  *) echo "unexpected: $*" >&2; exit 1;;
esac`
	list := func(items string) string {
		if items == "" {
			return ""
		}
		return `{"items":[` + items + `]}`
	}
	for name, text := range map[string]string{"kubectl": script, "jobs": `{"items":[` + jobs + `]}`, "pods": `{"items":[` + pods + `]}`,
		"jobs2": list(later[0]), "pods2": list(later[1]), "refusal": refusal} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() []string {
		b, _ := os.ReadFile(filepath.Join(dir, "deletes"))
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}
}

const (
	jobGone = `-n alpha delete --raw /apis/batch/v1/namespaces/alpha/jobs/run-1 -f - ` +
		`{"apiVersion":"v1","kind":"DeleteOptions","preconditions":{"resourceVersion":"1","uid":"abcd1234-1"},"propagationPolicy":"Background"}`
	podGone = `-n alpha delete --raw /api/v1/namespaces/alpha/pods/run-1-own -f - ` +
		`{"apiVersion":"v1","kind":"DeleteOptions","preconditions":{"resourceVersion":"5","uid":"p-own"}}`
	conflict = "Error from server (Conflict): the object has been modified"
)

// Catches: an ordinary Job deleted by its id; a Job deleted without its preconditions, or with a pod that runs; the pod
// of another Job; a run that ended and is deleted, also one whose command ended alone, or ends while it is looked at; and a pod that is gone or going, taken for an error or for none.
func TestStop(t *testing.T) {
	for name, c := range map[string]struct {
		run, jobs, pods, refusal string
		later                    [2]string
		deletes                  []string
		said                     string
	}{
		"waits":                  {jobs: waiting, deletes: []string{jobGone}, said: "run abcd1234 is stopped before it started"},
		"released without a pod": {jobs: released, pods: other, deletes: []string{strings.Replace(jobGone, `"resourceVersion":"1"`, `"resourceVersion":"2"`, 1)}, said: "run abcd1234 is stopped before it started"},
		"runs":                   {jobs: active, pods: own + "," + other, deletes: []string{podGone}, said: "run abcd1234 is being stopped"},
		"released while we look": {jobs: waiting, refusal: conflict, later: [2]string{active, own}, deletes: []string{jobGone, podGone}, said: "run abcd1234 is being stopped"},
		"ended":                  {jobs: ended, pods: own, said: "run abcd1234 has ended already"},
		"over, the command goes": {jobs: ended, pods: dying, said: "run abcd1234 is being stopped already"},
		"over, its machine gone": {jobs: ended, pods: gone, said: "run abcd1234 has ended already"},
		"over, not yet deleted":  {jobs: ended, pods: strings.Replace(dying, "deletionTimestamp", "was", 1), said: "run abcd1234 is being stopped already"},
		"the pod is going":       {jobs: active, pods: ending, said: "run abcd1234 is being stopped already"},
		"the status is behind":   {jobs: active, said: "run abcd1234 is being stopped already"},
		"the pod went":           {jobs: active, pods: own, refusal: "Error from server (NotFound): pods not found", deletes: []string{podGone}, said: "run abcd1234 is being stopped already"},
		"the pod changed":        {jobs: active, pods: own, refusal: conflict, deletes: []string{podGone, podGone}, said: "run abcd1234 is being stopped"},
		"the command ended":      {jobs: active, pods: done, said: "run abcd1234 has ended already"},
		"the command ends":       {jobs: active, pods: own, refusal: conflict, later: [2]string{"", done}, deletes: []string{podGone}, said: "run abcd1234 has ended already"},
		"an ordinary Job":        {run: "5eed0000", jobs: waiting, said: runs.ErrNone.Error()},
		"two of one id":          {jobs: waiting + "," + strings.Replace(waiting, "run-1", "run-2", 1), said: "2 runs have the id abcd1234, so none of them is stopped"},
		"refused":                {jobs: active, pods: own, refusal: "Error from server (Forbidden): no", deletes: []string{podGone}, said: "kubectl delete: Error from server (Forbidden): no"},
	} {
		deletes := cluster(t, c.jobs, c.pods, c.later, c.refusal)
		if c.run == "" {
			c.run = "abcd1234"
		}
		said, err := runs.Stop(kube.Cluster{NS: "alpha"}, c.run)
		if err != nil {
			said = err.Error()
		}
		if got := deletes(); said != c.said || strings.Join(got, "\n") != strings.Join(c.deletes, "\n") {
			t.Errorf("%s: said %q, deletes %q", name, said, got)
		}
	}
}

// Catches: a Job that changes at every look, tried for ever or said to be stopped.
func TestStopGivesUpOnAJobThatKeepsChanging(t *testing.T) {
	deletes := cluster(t, waiting, "", [2]string{}, "always: "+conflict)
	if said, err := runs.Stop(kube.Cluster{NS: "alpha"}, "abcd1234"); !errors.Is(err, kube.ErrChanged) || len(deletes()) != 5 {
		t.Errorf("%q, %v, %d deletes", said, err, len(deletes()))
	}
}
