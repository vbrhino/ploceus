package mcp

import (
	"errors"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a wake by an agent that goes on in an environment that is being deleted.
func TestAnAgentWakesNothingInAClaimedEnvironment(t *testing.T) {
	c := kubetest.Fake(t)
	c.Environment("alpha", time.Hour, map[string]string{"last": "2030-01-01T00:00:00Z", kube.DeletingKey: kube.Now()})
	var gone kube.Deleting
	if _, err := wakeUp(inWake{Namespace: "alpha"}); !errors.As(err, &gone) || len(c.Writes()) != 1 {
		t.Error(err, c.Writes())
	}
}
