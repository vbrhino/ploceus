package server

import (
	"strings"
	"testing"
)

// Catches: a server that starts with a setting by which it can't make an environment, and says so only then.
func TestItDoesntStartWithAWrongIngressSetting(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("PLOCEUS_KUBECONFIG", "/nowhere") // so that a server which goes on ends too, for another reason
	t.Setenv("PLOCEUS_PODS", "")
	t.Setenv("PLOCEUS_MACHINE", "")
	t.Setenv("PLOCEUS_INGRESS", `{"namespace":"ploceus-shared","labels":{"app":"door"}}`)
	if err := Run(); err == nil || !strings.Contains(err.Error(), "ingress.namespace") {
		t.Error(err)
	}
}
