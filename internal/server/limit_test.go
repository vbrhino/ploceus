package server

import (
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: a server whose changes, or what it asks and writes of the people, wait for ever on the cluster.
func TestTheServerLimitsItsCalls(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv(kube.PodKubeconfig, "")
	s, err := service(nil)
	if err != nil || s.Limit != kube.RunLimit || s.People.K.Limit != kube.RunLimit {
		t.Error(err, s.Limit, s.People.K.Limit)
	}
}
