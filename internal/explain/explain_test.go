package explain

import (
	"fmt"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/view"
)

// Catches: a service told before the database that it lacks.
func TestTheCauseComesBeforeWhatItCauses(t *testing.T) {
	all := []Problem{{Cause: "asleep", Of: "a"}, {Cause: "crash", Of: "shop"}, {Cause: "image", Of: "web"}, {Cause: "crash", Of: "postgres", forInfra: true}, {Cause: "missing_infra", Of: "shop"}}
	rank(all, Words{Logs: "the tool logs", Status: "status"})
	got := ""
	for _, p := range all {
		got += p.Of + ":" + p.Cause + " "
	}
	if got != "postgres:crash shop:missing_infra web:image shop:crash a:asleep " {
		t.Error(got)
	}
}

// Catches: advice that points at nothing, because the list and Words name the way to look further differently.
func TestTheAdvicePointsAtWordsThatExist(t *testing.T) {
	for _, r := range Advice {
		if got := (Words{}).Do(r.Cause); strings.Contains(got, "{{") {
			t.Errorf("%s: %q names a tool or command that Words hasn't", r.Cause, got)
		}
	}
}

// Catches: a pod that waits for its disk told as one that waits for a probe, nodes that carry no more disks told as
// nodes unfit for the pod, and a cause without advice, which panics the Words below.
func TestTheCauseNamesWhatThePodWaitsFor(t *testing.T) {
	for name, c := range map[string]struct {
		trouble kube.Trouble
		want    string
	}{
		"disks full":       {kube.Trouble{State: "No node", Why: kube.Shortage}, "no_room"},
		"selector, no fit": {kube.Trouble{State: "No node"}, "no_node"},
		"disk waits":       {kube.Trouble{State: "Not ready", Why: "FailedAttachVolume"}, "disk"},
		"probe fails":      {kube.Trouble{State: "Not ready"}, "not_ready"},
	} {
		if got := causeOf(view.Workload{Trouble: c.trouble}); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
		Words{}.Do(c.want)
	}
}

// Catches: a job that still runs told as a failed one, and the failure of one that Kubernetes gave up on told as
// nothing, which hides the deploy that fails beside it.
func TestOnlyAJobThatFailedIsToldAsFailed(t *testing.T) {
	for name, c := range map[string]struct {
		kind, phase, want string
	}{
		"a job that failed": {"Job", "Failed", "job_failed"},
		"a job that runs":   {"Job", "Running", ""},
		"a job that waits":  {"Job", "", ""},
		"no job":            {"Deployment", "Failed", ""},
	} {
		if got := causeOf(view.Workload{Kind: c.kind, Phase: c.phase}); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Catches: an early "Caused by" lost in a long log, and one line or many failures that fill the answer.
func TestTellingLines(t *testing.T) {
	log := "start\nerror 0 " + strings.Repeat("x", 500) + "\nCaused by: no such host db\n"
	for i := range 20 {
		log += fmt.Sprintf("error %d\n", i+1)
	}
	got := strings.Split(tellingLines(log+strings.Repeat("a\nb\n", 200)+"bye "+strings.Repeat("y", 500)), "\n")
	if len(got) != 24 || got[0] != "error 9" || got[11] != "error 20" || len(got[23]) != 243 {
		t.Errorf("%d lines, %q", len(got), got)
	}
	if got := tellingLines("Caused by: no such host db\n" + strings.Repeat("a\nb\n", 200)); !strings.HasPrefix(got, "Caused by: no such host db\n") {
		t.Errorf("%q", got)
	}
}
