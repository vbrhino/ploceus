package server

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/limits"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/machine"
	"github.com/vbrhino/ploceus/internal/people"
	repair "github.com/vbrhino/ploceus/internal/rights"
)

// Catches: a server at work without its limits: it listens while a policy lets through, while the refusal is one for
// lack of rights or can't be read, or while only one of eleven policies is missing; one that never answers in a cluster
// without External Secrets, or answers there although the settings name a store; a token that reaches the log; and a
// server that never repairs the rights in Kubernetes, or does before its fence stands.
func TestTheServerWaitsForItsFence(t *testing.T) {
	refuses := func(policy string) string {
		return `echo "Error from server (Forbidden): is forbidden: ValidatingAdmissionPolicy '` + policy + `' with binding 'b' denied request: no" >&2; exit 1`
	}
	rights := `echo 'Error from server (Forbidden): User "x" cannot create resource' >&2; exit 1`
	const (
		namespaces = "ploceus-server-namespaces"
		bindings   = "ploceus-server-rolebindings"
		keys       = "ploceus-person-keys"
		own        = "ploceus-person-rolebindings"
		from       = "ploceus-person-sources"
		accounts   = "ploceus-server-accounts"
		closed     = "ploceus-closed"
		services   = "ploceus-services"
		ingresses  = "ploceus-ingresses"
		pods       = "ploceus-pods"
		stays      = "ploceus-machine"
		lets       = "echo MARK-TOKEN; exit 0"
		noOperator = `cat >/dev/null; echo 'error: resource mapping not found: no matches for kind "ExternalSecret"' >&2; exit 1`
	)
	all := []string{namespaces, bindings, accounts, keys, own, from, closed, services, ingresses, pods, stays}
	type row struct {
		replies map[string]string // of the policies that don't refuse, what is said instead
		store   string
		waits   string // for this policy; empty when it serves
	}
	cases := map[string]row{
		"all refuse":                 {nil, "vault", ""},
		"all allowed":                {map[string]string{namespaces: lets, bindings: lets, accounts: lets, keys: lets, own: lets, from: lets, closed: lets}, "", namespaces},
		"refused for want of rights": {map[string]string{namespaces: rights, bindings: rights}, "", namespaces},
		"unreadable":                 {map[string]string{namespaces: "echo boom >&2; exit 1"}, "", namespaces},
		"the policy of the other":    {map[string]string{namespaces: refuses(bindings), bindings: refuses(namespaces)}, "", namespaces},
		"no External Secrets":        {map[string]string{from: noOperator}, "", ""},
		"a store and no operator":    {map[string]string{from: noOperator}, "vault", from},
		"no store, but no rights":    {map[string]string{from: rights}, "", from},
		"no store, and lets through": {map[string]string{from: lets}, "", from},
		"no operator for another":    {map[string]string{own: noOperator}, "", own},
	}
	for _, policy := range all {
		cases[policy+" lets through"] = row{map[string]string{policy: lets}, "vault", policy}
	}
	// Those that serve come last: what a server at work started can still ask something after its case, and a case that
	// waits would take that for its own.
	names := slices.Collect(maps.Keys(cases))
	slices.SortFunc(names, func(a, b string) int {
		if serves := cases[a].waits == ""; serves != (cases[b].waits == "") {
			if serves {
				return 1
			}
			return -1
		}
		return strings.Compare(a, b)
	})
	for _, name := range names {
		c := cases[name]
		t.Run(name, func(t *testing.T) {
			reply := func(policy string) string {
				if said, other := c.replies[policy]; other {
					return said
				}
				return refuses(policy)
			}
			was := config.Current
			t.Cleanup(func() { config.Current = was })
			config.Current = config.Config{SecretStore: c.store}
			dir := t.TempDir()
			serves := c.waits == ""
			// Anything that isn't asked as a dry run succeeds, so that a fence that changes the cluster never opens. A token
			// has none: the one of the probe is the only call that may go without.
			const token = "-n ploceus-probe create token default"
			// Only for one that waits: what a server at work starts can outlast the test, and would write in a folder that goes.
			note := "echo \"$*\" >> '" + dir + "/worked'; "
			if serves {
				note = ""
			}
			script := "#!/bin/sh\ncase \"$*\" in\n*--dry-run=server*|*'" + token + "') echo >> '" + dir + "/asked';;\n*) " + note + "exit 0;;\nesac\ncase \"$*\" in\n" +
				"*'create namespace'*) " + reply(namespaces) + ";;\n" +
				"*'-n kube-system create rolebinding'*'--clusterrole=admin --serviceaccount=ploceus-system:server'*) " + reply(bindings) + ";;\n" +
				"*'-n ploceus-people create serviceaccount ploceus-fence --dry-run=server') " + reply(accounts) + ";;\n" +
				"*'" + token + "') " + reply(keys) + ";;\n" +
				"*'-n ploceus-probe delete rolebinding ploceus-server --dry-run=server') " + reply(own) + ";;\n" +
				"*'-n ploceus-probe delete networkpolicy ploceus-machine --dry-run=server') " + reply(stays) + ";;\n" +
				"*'-n ploceus-probe-closed create configmap ploceus-fence --dry-run=server') " + reply(closed) + ";;\n" +
				"*'-n ploceus-probe create service loadbalancer ploceus-fence --tcp=80 --dry-run=server') " + reply(services) + ";;\n" +
				"*'-n ploceus-probe create ingress ploceus-fence --rule=ploceus-fence.invalid/=ploceus-fence:80 --dry-run=server') " + reply(ingresses) + ";;\n" +
				// Only with a whole ExternalSecret on its input, one that names no store of the whole cluster.
				"*'-n ploceus-probe create -f - --dry-run=server') doc=$(cat); case $doc in *'kind: ExternalSecret'*'kind: SecretStore'*) " + reply(from) + ";; esac;;\n" +
				// Only with a pod that asks for nothing and drops nothing, or the refusal proves nothing.
				"*'-n ploceus-probe-pods create -f - --dry-run=server') doc=$(cat); case $doc in *securityContext*) ;; *'kind: Pod'*'automountServiceAccountToken: false'*) " + reply(pods) + ";; esac;;\nesac\n"
			if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("KUBERNETES_SERVICE_HOST", "here")
			t.Setenv(kube.PodKubeconfig, "")
			addr, probe := freeAddr(t), freeAddr(t)
			said, err := os.Create(filepath.Join(dir, "said"))
			if err != nil {
				t.Fatal(err)
			}
			before := os.Stderr
			os.Stderr = said
			t.Cleanup(func() { os.Stderr = before })
			ctx, cancel := context.WithCancel(context.Background())
			ended := make(chan error, 1)
			at := doorsOf(http.NotFoundHandler())
			at.web.Addr, at.probe.Addr = addr, probe
			repairs := make(chan struct{}, 1) // a round of the repair asks for the provider first
			writer := &repair.Writer{Issuer: func() (string, error) {
				select {
				case repairs <- struct{}{}:
				default:
				}
				return "", errors.New("no provider here")
			}}
			caps := make(peopleAsked, 1)     // as does a round of the memory limits
			looked := make(chan struct{}, 1) // and a look for the first admin, for the settings
			admin := &first{settings: func() (login.Settings, error) {
				select {
				case looked <- struct{}{}:
				default:
				}
				return login.Settings{}, errors.New("sign-in is off")
			}}
			go func() {
				ended <- serve(ctx, at, audit.New(os.Stderr), nil, writer, &limits.Writer{People: caps}, nil, machine.Settings{}, admin, 10*time.Millisecond)
			}()
			ports := map[string]bool{} // that answered
			// One that waits has said so and asked several times again, however slow the machine is.
			asked := func() int {
				raw, _ := os.ReadFile(filepath.Join(dir, "asked"))
				return len(raw)
			}
			after := -1
			// No time limit: a busy machine takes long to start a shell for every policy. One that hangs, "go test" ends.
			var over error
			stopped := false
			for !stopped && (!serves && len(ports) == 0 || serves && len(ports) < 2) {
				select {
				case over = <-ended:
					stopped = true
					continue
				case <-time.After(10 * time.Millisecond):
				}
				// Both answer a server at work, and neither before: the probe would say ready.
				for _, port := range []string{addr, probe} {
					if conn, err := net.Dial("tcp", port); err == nil {
						ports[port] = true
						_ = conn.Close()
					}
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
			if serves {
				select {
				case <-repairs:
				case <-time.After(30 * time.Second):
					t.Error("the repair isn't started")
				}
				select {
				case <-caps:
				case <-time.After(30 * time.Second):
					t.Error("the loop of the memory limits isn't started")
				}
				select {
				case <-looked:
				case <-time.After(30 * time.Second):
					t.Error("the loop of the first admin isn't started")
				}
			} else if len(repairs)+len(caps)+len(looked) != 0 {
				t.Error("the repair works without the fence")
			}
			cancel()
			if !stopped {
				over = <-ended
			}
			if over != nil {
				t.Error(over)
			}
			if answers := len(ports) > 0; answers != serves {
				t.Errorf("answers %v, want %v", ports, serves)
			}
			log, err := os.ReadFile(said.Name())
			if err != nil {
				t.Fatal(err)
			}
			// What the API server gives when it lets a token through.
			if strings.Contains(string(log), "MARK-TOKEN") {
				t.Errorf("said %s", log)
			}
			if passes := strings.Contains(string(log), "the admission policy "+from+" is passed over"); passes != (name == "no External Secrets") {
				t.Errorf("said %s", log)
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

func freeAddr(t *testing.T) string {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// peopleAsked are people that nobody can read; it tells that it was asked.
type peopleAsked chan struct{}

func (p peopleAsked) Read() (people.Directory, error) {
	select {
	case p <- struct{}{}:
	default:
	}
	return people.Directory{}, errors.New("no people here")
}
