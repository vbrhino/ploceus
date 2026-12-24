package server

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// fences are the admission policies that keep the server to environments, each with a change that it has to refuse.
var fences = []struct {
	policy string
	change []string
}{
	{"ploceus-server-namespaces", []string{"create", "namespace", "ploceus-fence"}},
	{"ploceus-server-rolebindings", []string{"-n", "kube-system", "create", "rolebinding", "ploceus-fence", "--clusterrole=admin", "--serviceaccount=ploceus-system:server"}},
}

// fence waits until the API server refuses both, and says whether it does; not when ctx ends first. The server can be
// installed before its policies, or in a cluster that doesn't enforce them, and its rights are then those of an admin.
// Nothing is changed: the API server only says what it would do.
func fence(ctx context.Context, k kube.Cluster, every time.Duration, out io.Writer) bool {
	k.Context, k.Steady = ctx, true
	for _, f := range fences {
		for told := false; ; {
			_, err := k.Run(nil, append(f.change, "--dry-run=server")...)
			// Only a refusal by this policy counts: one for lack of rights says nothing about it.
			if err != nil && strings.Contains(err.Error(), "ValidatingAdmissionPolicy '"+f.policy+"'") && strings.Contains(err.Error(), "denied request") {
				break
			}
			if !told && ctx.Err() == nil {
				said := "the API server accepts what it has to refuse"
				if err != nil {
					said = err.Error()
				}
				fmt.Fprintf(out, "waiting for the admission policy %s: %s\n", f.policy, said)
				told = true
			}
			select {
			case <-ctx.Done():
				return false
			case <-time.After(every):
			}
		}
	}
	return ctx.Err() == nil
}
