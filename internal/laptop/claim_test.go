package laptop

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/wake"
)

// Catches: a connection, or the wake before it, that goes on in an environment that is being deleted.
func TestNothingConnectsToAClaimedEnvironment(t *testing.T) {
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	claimed := func() *kubetest.Cluster {
		c := kubetest.Fake(t)
		c.Environment("alpha", time.Hour, map[string]string{"last": "2030-01-01T00:00:00Z", kube.DeletingKey: kube.Now()})
		c.Workloads(`{"items":[{"kind":"Deployment","metadata":{"name":"web","annotations":{"ploceus.dev/replicas":"1"}},"spec":{"replicas":0}}]}`)
		return c
	}
	var gone kube.Deleting
	c := claimed()
	if _, _, err := Open(kube.Cluster{NS: "alpha"}, context.Background(), io.Discard, nil); !errors.As(err, &gone) || len(c.Writes()) != 1 {
		t.Error("connect:", err, c.Writes())
	}
	c = claimed()
	if err := wake.All(kube.Cluster{NS: "alpha"}, io.Discard); !errors.As(err, &gone) || len(c.Writes()) != 1 {
		t.Error("wake:", err, c.Writes())
	}
}
