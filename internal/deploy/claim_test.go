package deploy

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a deploy or a removal that goes on to build or to install infra in an environment that is being deleted.
func TestNothingIsDeployedOrRemovedInAClaimedEnvironment(t *testing.T) {
	claimed := func() *kubetest.Cluster {
		c := kubetest.Fake(t)
		c.Environment("alpha", time.Hour, map[string]string{"last": "2030-01-01T00:00:00Z", kube.DeletingKey: kube.Now()})
		return c
	}
	var gone kube.Deleting
	c := claimed()
	if _, _, err := (&manifest{}).prepare(kube.Cluster{NS: "alpha"}, Source{}, &attempt{}); !errors.As(err, &gone) || len(c.Writes()) != 1 || !strings.Contains(c.Writes()[0], "patch configmap ploceus-activity") {
		t.Error("deploy:", err, c.Writes())
	}
	c = claimed()
	if _, err := (kube.Cluster{NS: "alpha"}).Run(nil, "create", "configmap", kube.ReposState, `--from-literal=shop={}`); err != nil {
		t.Fatal(err)
	}
	err := Destroy(io.Discard, "shop", "alpha")
	// Nothing follows the look at the clock that says that the use came too late.
	if calls := c.Calls(); !errors.As(err, &gone) || !strings.Contains(calls[len(calls)-1], "--dry-run=server") {
		t.Error("removal:", err, calls)
	}
}

// Catches: a removal that deletes the workloads and the record before the use is refused in an environment that is being deleted.
func TestARemovalInAClaimedEnvironmentLeavesWorkloadsAndRecord(t *testing.T) {
	f := removable(t)
	now := kube.Now()
	f.clock(now)
	f.put(kube.Activity, kube.DeletingKey, now)
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	var gone kube.Deleting
	err := Destroy(io.Discard, "shop", "alpha")
	calls := f.calls()
	record := f.recorded("shop")
	if !errors.As(err, &gone) || strings.Contains(calls, "delete ") || len(record) != 1 || record[0] != "deployment.apps/shop" {
		t.Errorf("%v, record %q\n%s", err, record, calls)
	}
}

// Catches: a repository that isn't deployed counting as a use, which writes before it is refused.
func TestARemovalOfARepositoryThatIsNotDeployedWritesNothing(t *testing.T) {
	c := kubetest.Fake(t)
	c.Environment("alpha", time.Hour, map[string]string{"last": "2030-01-01T00:00:00Z", kube.DeletingKey: kube.Now()})
	c.Put("alpha", kube.ReposState, map[string]string{"other": "{}"})
	var gone kube.Deleting
	err := Destroy(io.Discard, "shop", "alpha")
	if err == nil || errors.As(err, &gone) || len(c.Writes()) != 0 {
		t.Errorf("%v, writes %q", err, c.Writes())
	}
}

// Catches: a removal that doesn't go on without an activity record, or checks its use after the delete.
func TestARemovalGoesOnWhenWritingItsUseFails(t *testing.T) {
	f := removable(t)
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	if _, err := f.k.Run(nil, "delete", "configmap", kube.Activity); err != nil {
		t.Fatal(err)
	}
	var gone kube.Deleting
	err := Destroy(io.Discard, "shop", "alpha")
	calls := f.calls()
	atUse := strings.Index(calls, "patch configmap ploceus-activity")
	atDelete := strings.Index(calls, "delete --ignore-not-found deployment.apps/shop")
	record := f.recorded("shop")
	if err == nil || errors.As(err, &gone) || atUse < 0 || atDelete < 0 || atUse > atDelete || len(record) != 0 {
		t.Errorf("%v, use at %d, delete at %d, record %q\n%s", err, atUse, atDelete, record, calls)
	}
}

// Catches: the use of a removal written after the first delete.
func TestARemovalWritesItsUseBeforeTheFirstDelete(t *testing.T) {
	f := removable(t)
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	if _, err := destroyed(t); err != nil {
		t.Fatal(err)
	}
	calls := f.calls()
	atUse := strings.Index(calls, "patch configmap ploceus-activity")
	atDelete := strings.Index(calls, "delete --ignore-not-found deployment.apps/shop")
	if atUse < 0 || atDelete < 0 || atUse > atDelete {
		t.Errorf("use at %d, first delete at %d\n%s", atUse, atDelete, calls)
	}
}

// Catches: a removal that deletes when the clock cannot judge a claim.
func TestARemovalStopsWhenTheClaimCantBeJudged(t *testing.T) {
	f := removable(t)
	f.put(kube.Activity, kube.DeletingKey, kube.Now())
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	f.clock("Error: server away")
	err := Destroy(io.Discard, "shop", "alpha")
	record := f.recorded("shop")
	if err == nil || strings.Contains(f.calls(), "delete --ignore-not-found") || len(record) != 1 || record[0] != "deployment.apps/shop" {
		t.Errorf("%v, record %q\n%s", err, record, f.calls())
	}
}

// Catches: a removal that deletes after its use could not be written.
func TestARemovalStopsWhenItsUseCantBeWritten(t *testing.T) {
	c := kubetest.Fake(t)
	c.Environment("alpha", time.Hour, map[string]string{"last": "2030-01-01T00:00:00Z"})
	c.Put("alpha", kube.ReposState, map[string]string{"shop": `{"resources":["deployment.apps/shop"]}`})
	failed := false
	c.Before(func(args string) string {
		if !failed && strings.Contains(args, "patch configmap "+kube.Activity) {
			failed = true
			return "Error from server (InternalError): the server is away"
		}
		return ""
	})
	err := Destroy(io.Discard, "shop", "alpha")
	record := c.ConfigMap("alpha", kube.ReposState)
	calls := strings.Join(c.Calls(), "\n")
	if err == nil || !failed || !strings.Contains(err.Error(), "claimed for deletion") ||
		strings.Contains(calls, "delete --ignore-not-found") || strings.Contains(calls, "get -o json --ignore-not-found") ||
		record == nil || !strings.Contains(record.Data["shop"], "deployment.apps/shop") {
		t.Errorf("%v, record %+v, calls %q", err, record, c.Calls())
	}
}

// Catches: a removal in an environment that is going told NotFound of its record, not that it is being deleted.
func TestARemovalInAGoingEnvironmentWithoutARecordIsTold(t *testing.T) {
	c := kubetest.Fake(t)
	c.Environment("alpha", time.Hour, map[string]string{"last": "2030-01-01T00:00:00Z"})
	c.Change("alpha", "", func(o *kubetest.Object) { o.Deleting = true })
	var gone kube.Deleting
	err := Destroy(io.Discard, "shop", "alpha")
	if !errors.As(err, &gone) || err == nil || err.Error() != gone.Error() || len(c.Writes()) != 0 {
		t.Errorf("%v, writes %q", err, c.Writes())
	}
}

// Catches: a removal that prints what it keeps before the claim refuses it, or reads after writing its use.
func TestARemovalWritesItsUseBeforeLookingAtWhatItKeeps(t *testing.T) {
	f := removable(t)
	now := kube.Now()
	f.clock(now)
	f.put(kube.Activity, kube.DeletingKey, now)
	f.put(kube.ReposState, "shop", `{"resources":["persistentvolumeclaim/data"]}`)
	var out strings.Builder
	var gone kube.Deleting
	err := Destroy(&out, "shop", "alpha")
	if !errors.As(err, &gone) || strings.Contains(out.String(), "kept") || strings.Contains(f.calls(), "get -o json --ignore-not-found") {
		t.Errorf("%v %q\n%s", err, out.String(), f.calls())
	}
}

// Catches: a removal that misses a later deploy's entry because it looked before writing its use.
func TestARemovalLooksAtTheEntryAgainAfterWritingItsUse(t *testing.T) {
	f := removable(t)
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	f.meanwhile(`{"id":"b","started":"2001-01-01T00:00:00Z","seen":"2001-01-01T00:00:00Z"}`)
	seen := ""
	err := destroy(io.Discard, "shop", "alpha", &seen)
	if err == nil || strings.Contains(f.calls(), "delete --ignore-not-found") || len(f.recorded("shop")) != 1 {
		t.Errorf("%v, record %q\n%s", err, f.recorded("shop"), f.calls())
	}
}

// Catches: a removal that writes its use again although it changes no infra there, or forgets it when it does.
func TestARemovalWritesItsUseAgainOnlyForInfraItChanges(t *testing.T) {
	plain := removable(t)
	plain.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	if _, err := destroyed(t); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(plain.calls(), "patch configmap ploceus-activity"); n != 1 {
		t.Errorf("without infra: %d uses\n%s", n, plain.calls())
	}
	f := fakeCluster(t)
	running(t, f)
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	if _, err := destroyed(t); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(f.calls(), "patch configmap ploceus-activity"); n != 2 {
		t.Errorf("with infra: %d uses\n%s", n, f.calls())
	}
}
