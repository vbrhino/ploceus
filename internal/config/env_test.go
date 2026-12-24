package config

import "testing"

// Catches: an ingress controller on port 80 that is shown with the port of the local cluster.
func TestAnEmptyPortIsNoPort(t *testing.T) {
	t.Setenv("PLOCEUS_HTTP_PORT", "")
	if got := set("PLOCEUS_HTTP_PORT", ":18088"); got != "" {
		t.Errorf("port %q", got)
	}
}
