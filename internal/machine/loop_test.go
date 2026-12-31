package machine

import (
	"context"
	"encoding/json"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

func TestMain(m *testing.M) { os.Exit(kubetest.Run(m)) }

const address = "192.168.65.254:18088"

// cluster is a kubectl with the environments of a list and these policies. A write to "broken" fails, one to "raced"
// finds that somebody else wrote it already, and one to "lost" that somebody wrote it at the same moment.
func cluster(t *testing.T, environments, policies string) (calls func() string) {
	t.Helper()
	kubetest.Kubectl(t, "false")
	dir := os.Getenv("PLOCEUS_HOME")
	script := `#!/bin/sh
cd "` + dir + `"
case "$*" in
*jsonpath=*server*) printf https://127.0.0.1:1;;
*'get -o json namespaces'*) cat environments;;
*'get -o json networkpolicies'*) cat policies;;
*'create -f -') made=$(cat); echo "create $made" >> writes
  case $made in *'"namespace":"broken"'*) echo 'Error from server (Forbidden): no' >&2; exit 1;;
  *'"namespace":"raced"'*) echo 'Error from server (AlreadyExists): there' >&2; exit 1;;
  *'"namespace":"lost"'*) echo 'Error from server (Conflict): someone' >&2; exit 1;; esac;;
*'patch networkpolicy'*) echo "$*" >> writes;;
*) exit 1;;
esac
`
	for file, text := range map[string]string{"kubectl": script, "environments": environments, "policies": policies} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return func() string { raw, _ := os.ReadFile(filepath.Join(dir, "writes")); return string(raw) }
}

func environments(names ...string) string {
	var all []string
	for _, n := range names {
		going := ""
		if n == "going" {
			going = `,"deletionTimestamp":"2030-01-01T00:00:00Z"`
		}
		all = append(all, `{"metadata":{"name":"`+n+`","labels":{"ploceus.dev/env":"true"}`+going+`}}`)
	}
	return `{"items":[` + strings.Join(all, ",") + `]}`
}

// Catches: only new environments safe; one that somebody changed staying open; a write for each environment at every
// round; and one failure that keeps the others from the policy.
func TestARoundWritesWhereItIsMissingOrDiffers(t *testing.T) {
	at, err := Parse(address, "")
	if err != nil {
		t.Fatal(err)
	}
	object := func(ns string) string {
		raw, err := Object(ns, at)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Replace(string(raw), `"name":"ploceus-machine"`, `"name":"ploceus-machine","resourceVersion":"7"`, 1)
	}
	changed := strings.Replace(object("changed"), `"podSelector":{}`, `"podSelector":{"matchLabels":{"a":"b"}}`, 1)
	writes := cluster(t, environments("broken", "raced", "missing", "right", "changed", "going"),
		`{"items":[`+object("right")+","+changed+`]}`)
	k, err := kube.Admin()
	if err != nil {
		t.Fatal(err)
	}
	written, failed := round(k, at)
	const broken = "broken: kubectl create: Error from server (Forbidden): no"
	if !slices.Equal(written, []string{"networkpolicy ploceus-machine of missing written", "networkpolicy ploceus-machine of changed written"}) ||
		len(failed) != 1 || !strings.HasPrefix(failed[0], broken) {
		t.Errorf("said %q %q", written, failed)
	}
	got := writes()
	var to []string
	for _, m := range regexp.MustCompile(`"namespace":"(\w+)"|-n (\w+) patch`).FindAllStringSubmatch(got, -1) {
		to = append(to, m[1]+m[2])
	}
	if !slices.Equal(to, []string{"broken", "raced", "missing", "changed"}) {
		t.Errorf("wrote to %q:\n%s", to, got)
	}
	// The whole spec, as it was read: a merge would leave the selector that was added.
	if !strings.Contains(got, `-n changed patch networkpolicy ploceus-machine --type=json -p [{"op":"replace","path":"/metadata/resourceVersion","value":"7"},{"op":"replace","path":"/spec",`) {
		t.Errorf("patch:\n%s", got)
	}
}

// Catches: a setting that is read as another address, or one that silently closes nothing.
func TestTheSetting(t *testing.T) {
	for _, bad := range []string{"host.docker.internal:18088", "192.168.65.254", "192.168.65.254:0", "192.168.65.254:70000", "[::1]:18088", "169.254.1.2:18088", "168.63.129.16:80"} {
		t.Setenv(Setting, bad)
		if s, err := Here(); err == nil || s.At.IsValid() || !strings.Contains(err.Error(), "network.machine") {
			t.Errorf("%s: %v %v", bad, s, err)
		}
	}
	t.Setenv(Setting, "")
	for _, bad := range []string{"node.local", "169.254.10.11:53", "169.254.10.11/32", "fd00::a", "::ffff:169.254.10.11", "169.254.10.11,", "169.254.10.11, 169.254.10.12"} {
		t.Setenv(DNSSetting, bad)
		if s, err := Here(); err == nil || s.DNS != nil || !strings.Contains(err.Error(), "network.dns") {
			t.Errorf("%s: %v %v", bad, s, err)
		}
	}
	t.Setenv(DNSSetting, "169.254.10.11,10.0.0.53")
	if s, err := Here(); err != nil || s.At.IsValid() || !slices.Equal(s.DNS, []netip.Addr{netip.MustParseAddr("169.254.10.11"), netip.MustParseAddr("10.0.0.53")}) {
		t.Errorf("two: %v %v", s, err)
	}
	t.Setenv(DNSSetting, "")
	if s, err := Here(); err != nil || s.At.IsValid() || s.DNS != nil {
		t.Errorf("none: %v %v", s, err)
	}
}

// Catches: a failure that is printed every round, and a policy that is written over and over without the log showing it.
func TestWhatIsSaidOnce(t *testing.T) {
	var log strings.Builder
	said := say(&log, nil, []string{"w"}, []string{"a", "a"})
	say(&log, said, []string{"w"}, []string{"a", "b"})
	if log.String() != "machine: w\nmachine: a\nmachine: w\nmachine: b\n" {
		t.Errorf("%q", log.String())
	}
}

// Catches: a write that somebody else was just ahead of told as a fault, or keeping the others from theirs.
func TestAConflictIsNoFault(t *testing.T) {
	at, err := Parse(address, "")
	if err != nil {
		t.Fatal(err)
	}
	cluster(t, environments("lost", "missing"), `{"items":[]}`)
	k, err := kube.Admin()
	if err != nil {
		t.Fatal(err)
	}
	written, failed := round(k, at)
	if !slices.Equal(written, []string{"networkpolicy ploceus-machine of missing written"}) || len(failed) != 0 {
		t.Errorf("said %q %q", written, failed)
	}
}

// Catches: the policy written into an environment that bears no ploceus label, which is not a ploceus environment.
func TestAnEnvironmentWithoutTheLabelIsLeft(t *testing.T) {
	var list struct{ Items []kube.Namespace }
	raw := `{"items":[{"metadata":{"name":"other"}},{"metadata":{"name":"demo","labels":{` + `"` + kube.EnvLabel + `":"true"}}}]}`
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatal(err)
	}
	if got := plan(list.Items, nil, Settings{}); len(got) != 1 || got[0].ns != "demo" {
		t.Errorf("%v", got)
	}
}

// Catches: a cluster without a way by the machine whose environments get no policy.
func TestWithoutAWayByTheMachineThePolicyIsWritten(t *testing.T) {
	writes := cluster(t, environments("missing"), `{"items":[]}`)
	ctx, stop := context.WithCancel(context.Background())
	stop()
	Tend(ctx, io.Discard, Settings{})
	if got := writes(); !strings.Contains(got, `"namespace":"missing"`) || !strings.Contains(got, "169.254.0.0/16") {
		t.Errorf("wrote %q", got)
	}
}
