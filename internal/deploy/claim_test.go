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
