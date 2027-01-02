package main

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// TestAsMain is ploceus itself in a process of its own, as only there main can be called.
func TestAsMain(*testing.T) {
	if os.Getenv("AS_MAIN") == "" {
		return
	}
	kubetest.EndsWithin(2 * time.Minute)
	os.Args = append([]string{"ploceus"}, flag.Args()...)
	main()
}

// shell is a shell in a pod: the variable is set, a kubectl records its calls, and the folder of ploceus is empty.
type shell struct {
	home, record string
	env          []string
}

func podShell(t *testing.T) shell {
	t.Helper()
	bin, home := t.TempDir(), t.TempDir()
	s := shell{home: home, record: filepath.Join(bin, "calls")}
	script := `#!/bin/sh
echo "$KUBECONFIG|$*" >> "` + s.record + `"
case "$*" in
  *jsonpath=*server*) printf https://10.0.0.5:6443;;
  *) echo '{"items":[]}';;
esac`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s.env = append(os.Environ(), "AS_MAIN=1", "PATH="+bin+":"+os.Getenv("PATH"), "HOME="+t.TempDir(), "PLOCEUS_HOME="+home,
		"PLOCEUS_CONFIG="+filepath.Join(home, "config.yaml"), "KUBERNETES_SERVICE_HOST=10.0.0.1", "PLOCEUS_KUBECONFIG=")
	return s
}

func (s shell) run(t *testing.T, stdin string, args []string, env ...string) (said, calls string) {
	t.Helper()
	ctx, done := context.WithTimeout(context.Background(), time.Minute) // some go on for ever when they reach a cluster
	defer done()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestAsMain$", "--"}, args...)...)
	cmd.WaitDelay = time.Second
	cmd.Env, cmd.Stdin = append(append([]string{}, s.env...), env...), strings.NewReader(stdin)
	out, _ := cmd.CombinedOutput() // every one of these ends with an error, but mcp
	recorded, _ := os.ReadFile(s.record)
	return string(out), string(recorded)
}

// commandsOfUsage are the names that the usage text starts a line with, two words for those that have two.
func commandsOfUsage() (names []string) {
	line := regexp.MustCompile(`(?m)^  ([a-z]+(?: [a-z]+)?(?: +\| +[a-z]+)*)`)
	for _, m := range line.FindAllStringSubmatch(usage, -1) {
		for _, name := range strings.Split(m[1], "|") {
			names = append(names, strings.TrimSpace(name))
		}
	}
	return names
}

// Catches: a command that a person types in a shell of a pod taking the cluster of a file in a home folder, or the
// account of the pod; and a role of a pod taken for such a command. A command without a row fails.
func TestEveryTypedCommandNeedsCredentialsInAPodToo(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "ploceus.yaml"), []byte("deploy: [kubectl apply -f .]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", project).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	backup := filepath.Join(project, "backup.yaml")
	text := "backup: {list: 6f0c, made: \"2026-12-29T10:00:00Z\", version: 1}\npeople: []\n# end of the backup\n"
	if err := os.WriteFile(backup, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	type row struct {
		args        []string
		stdin, says string
		role        bool // runs in a pod
		none        bool // asks no cluster
	}
	asks := func(args string) row { return row{args: strings.Fields(args), says: "no credentials"} }
	forwards := func(args string) row { return row{args: strings.Fields(args), says: "no admin.yaml"} }
	role, none := func(args string) row { return row{args: strings.Fields(args), role: true} }, func(args string) row { return row{args: strings.Fields(args), none: true} }
	rows := map[string]row{
		"env create": asks("env create alpha --owner bea"), "env delete": asks("env delete alpha --yes"),
		"env persist": asks("env persist alpha"), "env extend": asks("env extend alpha"), "env list": asks("env list"),
		"policy": asks("policy"), "policy set": asks("policy set --sleep-after 1h"),
		"check": none("check ."), "deploy": asks("deploy " + project + " -n alpha"), "push": asks("push " + project + " -n alpha"),
		"connect": asks("connect -n alpha"), "run": asks("run web -n alpha -- true"),
		"exec": asks("exec -n alpha --image img -- true"), "exec list": asks("exec list -n alpha"),
		"exec stop": asks("exec stop abcd1234 -n alpha"), "exec follow": asks("exec follow abcd1234 -n alpha"), "shared install": asks("shared install"),
		"ui": forwards("ui --cluster"), "server check": asks("server check http://ui.example"),
		"server secrets": asks("server secrets"),
		"login":          forwards("login --addr 127.0.0.1:0 --no-browser"), "logout": none("logout"), "credentials": none("credentials"),
		"audit": asks("audit"), "people": asks("people"), "people add": asks("people add bea --id 7 --issuer https://id.example"),
		"backup": asks("backup"), "backup list": asks("backup list"),
		"backup get": asks("backup get 2026-12-29T10-00-00Z.yaml"), "copies": role("copies"), "restore": asks("restore " + backup), "status": asks("status -n alpha"),
		"sleep": asks("sleep -n alpha"), "explain": asks("explain -n alpha"), "compare": asks("compare alpha beta"),
		"wake": asks("wake -n alpha"), "logs": asks("logs web -n alpha"), "restart": asks("restart web -n alpha"),
		"destroy": asks("destroy shop -n alpha"),
		"mcp": {args: []string{"mcp"}, says: "no credentials",
			stdin: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"status","arguments":{"namespace":"alpha"}}}` + "\n"},
		"server": role("server"), "janitor": role("janitor"), "waker": role("waker"), "webhook": role("webhook"),
		"door":  role("door"),
		"relay": role("relay 1"), "fetch": role("fetch shop address main"), "job prepare": role("job prepare alpha shop main"),
		"version": none("version"), "cluster": none("cluster"), "cluster forget": none("cluster forget"),
		"cluster use": none("cluster use"), "cluster check": asks("cluster check -f " + backup),
	}
	names := commandsOfUsage()
	if len(names) != len(rows) {
		t.Errorf("%d commands in the usage text, %d rows: %q", len(names), len(rows), names)
	}
	for _, name := range names {
		r, ok := rows[name]
		if !ok {
			t.Errorf("%q has no row", name)
			continue
		}
		if got := inAPod(r.args); got != r.role {
			t.Errorf("%q runs in a pod: %v", name, got)
		}
		if r.role || r.none {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			said, calls := podShell(t).run(t, r.stdin, r.args)
			if !strings.Contains(said, r.says) || calls != "" {
				t.Errorf("said %s\ncalled %s", said, calls)
			}
		})
	}
}

// Catches: a file in the folder of ploceus that names another cluster taken in a shell of a pod.
func TestAFileOfAnotherHostIsRefusedInAPodToo(t *testing.T) {
	for _, args := range [][]string{{"env", "list"}, {"status", "-n", "alpha"}} {
		s := podShell(t)
		for _, name := range []string{"admin.yaml", "alpha.yaml"} {
			if err := os.WriteFile(filepath.Join(s.home, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		said, calls := s.run(t, "", args)
		if !strings.Contains(said, `refusing non-local API server "https://10.0.0.5:6443"`) || strings.Count(calls, "\n") != 1 || !strings.Contains(calls, "config view") {
			t.Errorf("%v said %s\ncalled %s", args, said, calls)
		}
	}
}

// Catches: a role that is taken out of the cluster. Only there a pod has a setting for its file, and a server starts.
func TestARoleStaysInTheCluster(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone")
	for _, role := range []string{"janitor", "waker", "door"} {
		said, _ := podShell(t).run(t, "", []string{role}, "PLOCEUS_KUBECONFIG="+gone)
		if !strings.Contains(said, "no kubeconfig at "+gone) {
			t.Errorf("%s said %s", role, said)
		}
	}
	said, _ := podShell(t).run(t, "", []string{"server"}, "PLOCEUS_PODS=wrong")
	if !strings.Contains(said, "PLOCEUS_PODS") {
		t.Errorf("server said %s", said)
	}
	// Without a file kubectl gets an empty one, so that it takes the account of its pod.
	_, calls := podShell(t).run(t, "", []string{"janitor"})
	for _, call := range strings.Split(strings.TrimSpace(calls), "\n") {
		if !strings.HasPrefix(call, os.DevNull+"|") {
			t.Errorf("janitor called %q", call)
		}
	}
}

// Catches: words or flags after "server secrets" passed over, as if they chose something, and --yes taken without
// --make; --make that isn't for cluster admins.
func TestWhatServerSecretsTakes(t *testing.T) {
	const others = "server secrets takes no words, and no flags but --make and --yes"
	for args, want := range map[string]string{
		"server secrets webhook-tls":        others,
		"server secrets -n alpha":           others,
		"server secrets --make --yes -n a":  others,
		"server secrets --make webhook-tls": others,
		"server secrets --yes":              "server secrets takes --yes with --make only",
		"server secrets --yes --make=false": "server secrets takes --yes with --make only",
		"server secrets --make":             "server secrets is for cluster admins",
		"server secrets --make --yes":       "server secrets is for cluster admins",
	} {
		said, calls := podShell(t).run(t, "", strings.Fields(args))
		if !strings.Contains(said, want) || calls != "" {
			t.Errorf("%s said %s\ncalled %s", args, said, calls)
		}
	}
}
