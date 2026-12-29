package kube_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

const gone = "environment alpha is being deleted; make a new one once it is gone"

func used(t *testing.T, deleting string) *kubetest.Cluster {
	t.Helper()
	c := kubetest.Fake(t)
	data := map[string]string{"last": "2030-01-01T00:00:00Z"}
	if deleting != "" {
		data[kube.DeletingKey] = deleting
	}
	c.Environment("alpha", time.Hour, data)
	return c
}

var alpha = kube.Cluster{NS: "alpha"}

func late(err error) bool {
	var is kube.Deleting
	return errors.As(err, &is) && err.Error() == gone
}

// Catches: a claim that lets people in while the deletion can still be on its way, or one that keeps them out for ever.
func TestAClaimCountsForAnHour(t *testing.T) {
	ago := func(d time.Duration) string { return kubetest.Stamp(time.Now().Add(-d)) }
	for name, c := range map[string]struct {
		deleting string
		counts   bool
	}{
		"now":        {ago(0), true},
		"59 minutes": {ago(59 * time.Minute), true},
		"61 minutes": {ago(61 * time.Minute), false},
		"ahead":      {ago(-59 * time.Minute), true},
		"far ahead":  {ago(-61 * time.Minute), false},
		"nonsense":   {"soon", false},
		"empty":      {" ", false},
	} {
		for _, fixed := range []bool{false, true} {
			fake := used(t, c.deleting)
			fake.Change("alpha", kube.Activity, func(o *kubetest.Object) { o.Immutable = fixed })
			err := alpha.Touch()
			_, stays := fake.Record("alpha").Data[kube.DeletingKey]
			switch {
			case c.counts && !late(err):
				t.Errorf("%s, fixed %t: %v", name, fixed, err)
			// One that can't be changed takes no use, as without a claim.
			case !c.counts && fixed && (err == nil || late(err)):
				t.Errorf("%s, fixed: %v", name, err)
			case !c.counts && !fixed && (err != nil || stays):
				t.Errorf("%s: %v, the key stays: %t", name, err, stays)
			}
		}
	}
}

// Catches: a claim written before the write of a use, or right after it, that the use doesn't see, and a claim written
// since the answer taken away. Somebody writes it at every call of a use.
func TestAUseAndAClaimInEveryOrder(t *testing.T) {
	for name, before := range map[string]string{"none before": "", "an old one before": kubetest.Stamp(time.Now().Add(-2 * time.Hour))} {
		for at := 1; ; at++ {
			c := used(t, before)
			calls, claimed := 0, false
			c.Before(func(string) string {
				if calls++; calls == at {
					// As the janitor: one patch on the version that it read.
					claimed = true
					c.Change("alpha", kube.Activity, func(o *kubetest.Object) { o.Data[kube.DeletingKey] = kube.Now() })
				}
				return ""
			})
			err := alpha.Touch()
			c.Before(nil)
			if !claimed {
				break
			}
			if _, stays := c.Record("alpha").Data[kube.DeletingKey]; !late(err) || !stays {
				t.Errorf("%s, claim before call %d: %v, stays %t\n%s", name, at, err, stays, strings.Join(c.Calls(), "\n"))
			}
		}
	}
}

// Catches: a use that looks at the record apart from its write, where a claim can come in between.
func TestAUseReadsTheAnswerToItsWrite(t *testing.T) {
	c := used(t, "")
	if err := alpha.Touch(); err != nil || len(c.Calls()) != 1 || !strings.Contains(c.Calls()[0], "patch configmap ploceus-activity --type=merge -o json ") {
		t.Error(err, c.Calls())
	}
}

// Catches: a clock of a laptop that is off and takes away a claim that counts by that of the cluster.
func TestTheClockOfTheClusterJudgesAClaim(t *testing.T) {
	c := used(t, kube.Now())
	c.Before(func(args string) string {
		if strings.Contains(args, "--dry-run=server") {
			return "Error from server (InternalError): the server is away"
		}
		return ""
	})
	if err := alpha.Touch(); err == nil || c.Record("alpha").Data[kube.DeletingKey] == "" {
		t.Error("without the clock:", err, c.Record("alpha"))
	}
	c.Before(nil)
	// By our own clock: no question to the cluster.
	if err := (kube.Cluster{NS: "alpha", OwnClock: true}).Touch(); !late(err) {
		t.Error(err)
	}
}

// Catches: a claim judged by the clock of the machine that uses, which can be hours off.
func TestAClockThatIsOffChangesNoAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		written time.Duration // by the clock of the cluster, which is three hours ahead of ours
		counts  bool
	}{"just written": {0, true}, "two hours old": {-2 * time.Hour, false}} {
		fake := used(t, kubetest.Stamp(time.Now().Add(3*time.Hour+c.written)))
		fake.Ahead(3 * time.Hour)
		if err := alpha.Touch(); late(err) != c.counts || !c.counts && err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// refusedAsTerminating answers every create as the API server does in a namespace that is being deleted.
func refusedAsTerminating(args string) string {
	if strings.Contains(args, "create configmap") {
		return `Error from server (Forbidden): configmaps is forbidden: unable to create new content in namespace alpha because it is being terminated`
	}
	return ""
}

// Catches: a use of an environment that is going told by kubectl that something isn't found or forbidden, without the
// record that goes first, or with a claim that can't be judged there.
func TestAUseOfAnEnvironmentThatIsGoingIsTold(t *testing.T) {
	for name, c := range map[string]struct {
		going, record, late bool
	}{
		"going, no record":      {going: true, late: true},
		"going, claimed":        {going: true, record: true, late: true},
		"there, without record": {},
	} {
		fake := used(t, kube.Now())
		if !c.record {
			fake.Environment("alpha", time.Hour, nil)
		}
		fake.Change("alpha", "", func(o *kubetest.Object) { o.Deleting = c.going })
		if c.going {
			fake.Before(refusedAsTerminating)
		}
		if err := alpha.Touch(); err == nil || late(err) != c.late {
			t.Errorf("%s: %v", name, err)
		}
	}
}
