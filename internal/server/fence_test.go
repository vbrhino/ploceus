package server

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: a server at work without its limits: it listens while a policy lets through, while the refusal is one for
// lack of rights or can't be read, or while only one of the two policies is at work.
func TestTheServerWaitsForItsFence(t *testing.T) {
	refuses := func(policy string) string {
		return `echo "Error from server (Forbidden): is forbidden: ValidatingAdmissionPolicy '` + policy + `' with binding 'b' denied request: no" >&2; exit 1`
	}
	namespaces, bindings := refuses("ploceus-server-namespaces"), refuses("ploceus-server-rolebindings")
	const first, second = "ploceus-server-namespaces", "ploceus-server-rolebindings"
	rights := `echo 'Error from server (Forbidden): User "x" cannot create resource' >&2; exit 1`
	for name, c := range map[string]struct {
		namespace, rolebinding string
		waits                  string // for this policy; empty when it serves
	}{
		"both allowed":               {"exit 0", "exit 0", first},
		"refused for want of rights": {rights, rights, first},
		"unreadable":                 {"echo boom >&2; exit 1", "echo boom >&2; exit 1", first},
		"namespaces only":            {namespaces, "exit 0", second},
		"rolebindings only":          {"exit 0", bindings, first},
		"the policy of the other":    {bindings, namespaces, first},
		"both refuse":                {namespaces, bindings, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			serves := c.waits == ""
			// Anything that isn't asked as a dry run succeeds, so that a fence that changes the cluster never opens.
			script := "#!/bin/sh\ncase \"$*\" in\n*--dry-run=server*) echo >> '" + dir + "/asked';;\n*) echo \"$*\" >> '" + dir + "/worked'; exit 0;;\nesac\ncase \"$*\" in\n*'create namespace'*) " +
				c.namespace + ";;\n*'-n kube-system create rolebinding'*'--clusterrole=admin --serviceaccount=ploceus-system:server'*) " + c.rolebinding + ";;\nesac\n"
			if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("KUBERNETES_SERVICE_HOST", "here")
			t.Setenv(kube.PodKubeconfig, "")
			free, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := free.Addr().String()
			if err := free.Close(); err != nil {
				t.Fatal(err)
			}
			said, err := os.Create(filepath.Join(dir, "said"))
			if err != nil {
				t.Fatal(err)
			}
			before := os.Stderr
			os.Stderr = said
			t.Cleanup(func() { os.Stderr = before })
			ctx, cancel := context.WithCancel(context.Background())
			ended := make(chan error, 1)
			web := &http.Server{Addr: addr, Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
			go func() { ended <- serve(ctx, web, audit.New(os.Stderr), 10*time.Millisecond) }()
			answers := false
			// One that waits has said so and asked several times again, however slow the machine is.
			asked := func() int {
				raw, _ := os.ReadFile(filepath.Join(dir, "asked"))
				return len(raw)
			}
			after := -1
			for end := time.Now().Add(10 * time.Second); !answers && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				if conn, err := net.Dial("tcp", addr); err == nil {
					answers = true
					_ = conn.Close()
				}
				if serves {
					continue
				}
				if log, _ := os.ReadFile(said.Name()); after < 0 && strings.Contains(string(log), "waiting for the admission policy "+c.waits+": ") {
					after = asked() + 5
				}
				if after >= 0 && asked() >= after {
					break
				}
			}
			cancel()
			select {
			case err := <-ended:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("doesn't end when told to")
			}
			if answers != serves {
				t.Errorf("answers %v, want %v", answers, serves)
			}
			log, err := os.ReadFile(said.Name())
			if err != nil {
				t.Fatal(err)
			}
			if serves {
				if strings.Contains(string(log), "waiting for") {
					t.Errorf("said %s", log)
				}
				return
			}
			if strings.Count(string(log), "waiting for the admission policy "+c.waits+": ") != 1 || strings.Count(string(log), "waiting for") > 2 {
				t.Errorf("said %s", log)
			}
			// Nor does it release a Job or write to its log without its limits.
			if worked, err := os.ReadFile(filepath.Join(dir, "worked")); err == nil {
				t.Errorf("at work: %s", worked)
			}
		})
	}
}
