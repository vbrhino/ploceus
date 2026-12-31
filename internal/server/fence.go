package server

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// fences are the admission policies that the server relies on, each with a request that it has to refuse: two keep the
// server to environments, one keeps it to the accounts of people, three keep what is made in an environment with a
// person, one keeps a closed environment as it is, two keep the Services and the Ingresses of every environment to
// their environment, one keeps NET_RAW from its pods, one keeps the policy that closes addresses to them.
var fences = []struct {
	policy string
	args   []string
	stdin  string
}{
	{"ploceus-server-namespaces", []string{"create", "namespace", "ploceus-fence", "--dry-run=server"}, ""},
	{"ploceus-server-rolebindings", []string{"-n", "kube-system", "create", "rolebinding", "ploceus-fence", "--clusterrole=admin", "--serviceaccount=ploceus-system:server", "--dry-run=server"}, ""},
	// Not a token: of an account that isn't there, the API server says NotFound before it asks the policy.
	{"ploceus-server-accounts", []string{"-n", "ploceus-people", "create", "serviceaccount", "ploceus-fence", "--dry-run=server"}, ""},
	// A token has no dry run. Without the policy this gives one, of an account without rights; it is thrown away.
	{"ploceus-person-keys", []string{"-n", "ploceus-probe", "create", "token", "default"}, ""},
	{"ploceus-person-rolebindings", []string{"-n", "ploceus-probe", "delete", "rolebinding", "ploceus-server", "--dry-run=server"}, ""},
	// Its schema is checked before the policies, so it is a valid one.
	{sources, []string{"-n", "ploceus-probe", "create", "-f", "-", "--dry-run=server"}, `apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata: {name: ploceus-fence}
spec:
  secretStoreRef: {kind: SecretStore, name: ploceus-fence}
  data: [{secretKey: fence, remoteRef: {key: fence}}]
`},
	// A namespace of its own: in the other one two policies would refuse, and the API server names one.
	{"ploceus-closed", []string{"-n", "ploceus-probe-closed", "create", "configmap", "ploceus-fence", "--dry-run=server"}, ""},
	{"ploceus-services", []string{"-n", "ploceus-probe", "create", "service", "loadbalancer", "ploceus-fence", "--tcp=80", "--dry-run=server"}, ""},
	{"ploceus-ingresses", []string{"-n", "ploceus-probe", "create", "ingress", "ploceus-fence", "--rule=ploceus-fence.invalid/=ploceus-fence:80", "--dry-run=server"}, ""},
	// A valid pod that keeps NET_RAW, in a namespace of its own: in the others Pod Security would refuse it first.
	{"ploceus-pods", []string{"-n", "ploceus-probe-pods", "create", "-f", "-", "--dry-run=server"}, `apiVersion: v1
kind: Pod
metadata: {name: ploceus-fence}
spec:
  automountServiceAccountToken: false
  containers: [{name: fence, image: "registry.k8s.io/pause:3.10"}]
`},
	{"ploceus-machine", []string{"-n", "ploceus-probe", "delete", "networkpolicy", "ploceus-machine", "--dry-run=server"}, ""},
}

// Policies are the names of the admission policies that the server relies on.
func Policies() []string {
	names := make([]string, len(fences))
	for i, f := range fences {
		names[i] = f.policy
	}
	return names
}

// sources is the policy on External Secrets, which a cluster need not have.
const sources = "ploceus-person-sources"

// passedOver tells whether there is nothing for the policy to guard: no External Secrets, and no store in the settings.
func passedOver(policy string, err error) bool {
	return policy == sources && config.Current.SecretStore == "" && err != nil && strings.Contains(err.Error(), "no matches for kind")
}

// fence waits until the API server refuses each request, and says whether it does; not when ctx ends first. The server
// can be installed before its policies, or in a cluster that doesn't enforce them: its rights are then those of an
// admin, and who is admin in an environment can make any key there. Nothing is changed.
func fence(ctx context.Context, k kube.Cluster, every time.Duration, out io.Writer) bool {
	k.Context, k.Steady = ctx, true
	for _, f := range fences {
		for told := false; ; {
			_, err := k.Run([]byte(f.stdin), f.args...)
			// Only a refusal by this policy counts: one for lack of rights says nothing about it.
			if err != nil && strings.Contains(err.Error(), "ValidatingAdmissionPolicy '"+f.policy+"'") && strings.Contains(err.Error(), "denied request") {
				break
			}
			if passedOver(f.policy, err) {
				fmt.Fprintf(out, "no External Secrets and no secretStore in the settings: the admission policy %s is passed over\n", f.policy)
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
