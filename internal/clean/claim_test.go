package clean

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a clean-up that makes the record anew and takes the claim of the janitor away with it, also one that comes
// between its look and its deletion.
func TestACleanUpLeavesAClaimedRecord(t *testing.T) {
	c := kubetest.Fake(t)
	c.Environment("alpha", time.Hour, map[string]string{"last": kube.Now(), kube.DeletingKey: kube.Now()})
	var gone kube.Deleting
	if err := renewActivity(kube.Cluster{NS: "alpha"}, kube.Now()); !errors.As(err, &gone) || len(c.Writes()) != 0 {
		t.Error(err, c.Writes())
	}
}

func TestACleanUpDeletesOnlyTheRecordThatItRead(t *testing.T) {
	c := kubetest.Fake(t)
	c.Environment("alpha", time.Hour, map[string]string{"last": kube.Now()})
	c.Before = func(args string) string {
		if strings.Contains(args, "delete --raw") {
			c.Before = nil
			c.Change("alpha", kube.Activity, func(o *kubetest.Object) { o.Data[kube.DeletingKey] = kube.Now() })
		}
		return ""
	}
	err := renewActivity(kube.Cluster{NS: "alpha"}, kube.Now())
	if r := c.Record("alpha"); err == nil || r == nil || r.Data[kube.DeletingKey] == "" {
		t.Error(err, r)
	}
}
