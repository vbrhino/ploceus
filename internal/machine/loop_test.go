package machine

import (
	"context"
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
// finds that somebody else wrote.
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
  *'"namespace":"raced"'*) echo 'Error from server (AlreadyExists): there' >&2; exit 1;; esac;;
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
	at, err := Parse(address)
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
	lines := round(k, at)
	want := []string{"broken: kubectl create: Error from server (Forbidden): no", "networkpolicy ploceus-machine of missing written",
		"networkpolicy ploceus-machine of changed written"}
	if len(lines) != 3 || !slices.Equal([]string{lines[0][:len(want[0])], lines[1], lines[2]}, want) {
		t.Errorf("said %q", lines)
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
	for _, bad := range []string{"host.docker.internal:18088", "192.168.65.254", "192.168.65.254:0", "192.168.65.254:70000", "[::1]:18088"} {
		t.Setenv(Setting, bad)
		if at, err := Address(); err == nil || at.IsValid() || !strings.Contains(err.Error(), "network.machine") {
			t.Errorf("%s: %v %v", bad, at, err)
		}
	}
	t.Setenv(Setting, "")
	if at, err := Address(); err != nil || at.IsValid() {
		t.Errorf("none: %v %v", at, err)
	}
}

// Catches: a failure that is printed every round.
func TestWhatIsSaidOnce(t *testing.T) {
	var log strings.Builder
	said := say(&log, nil, []string{"a", "a"})
	say(&log, said, []string{"a", "b"})
	if log.String() != "machine: a\nmachine: b\n" {
		t.Errorf("%q", log.String())
	}
}

// Catches: a cluster without a way by the machine that gets a policy of no address.
func TestWithoutAWayNothingIsWritten(t *testing.T) {
	writes := cluster(t, environments("missing"), `{"items":[]}`)
	ctx, stop := context.WithCancel(context.Background())
	stop()
	Tend(ctx, io.Discard, netip.AddrPort{})
	if got := writes(); got != "" {
		t.Error(got)
	}
}
