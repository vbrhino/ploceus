package mcp

import (
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a deploy that MCP says to run, and whose refusal only follow would tell; and one that is refused on this
// machine, without a record or in a pod.
func TestMCPRefusesADeployElsewhere(t *testing.T) {
	for name, c := range map[string]struct {
		server       string
		pod, refused bool
	}{
		"elsewhere":        {server: kubetest.ThereServer, refused: true},
		"on this machine":  {server: kubetest.HereServer},
		"without a record": {},
		"in a pod":         {server: kubetest.ThereServer, pod: true},
	} {
		t.Run(name, func(t *testing.T) {
			calls, untouched := kubetest.Recorded(t, c.server)
			if c.pod {
				t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
			}
			client := connect(t, false)
			// In a pod the deploy starts: the test binary stands in for it.
			r := client.call("deploy", `{"dir":"/shop","namespace":"alpha"}`)
			said := r.Result.Content[0].Text
			switch {
			case c.refused:
				if !r.Result.IsError || !strings.Contains(said, kubetest.Refusal("deploy")) || calls() != "" || !untouched() {
					t.Errorf("%s, called %q", said, calls())
				}
			case strings.Contains(said, "on this machine only") || r.Result.IsError && calls() == "":
				t.Errorf("didn't go ahead: %s", said)
			}
		})
	}
}

// Catches: a command that such a folder refuses, advised for an environment without a key.
func TestMCPAdvisesThePageOfTheServerElsewhere(t *testing.T) {
	for server, want := range map[string]string{kubetest.ThereServer: "on the page of the server", kubetest.HereServer: "ploceus env create delta"} {
		kubetest.Recorded(t, server)
		r := connect(t, false).call("status", `{"namespace":"delta"}`)
		said := r.Result.Content[0].Text
		if !r.Result.IsError || !strings.Contains(said, want) || server == kubetest.ThereServer && strings.Contains(said, "env create") {
			t.Errorf("%s: %s", server, said)
		}
	}
}
