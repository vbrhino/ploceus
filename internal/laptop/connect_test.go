package laptop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

func endpointList(t *testing.T, raw string) (all []endpoint) {
	t.Helper()
	var l []service
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		t.Fatal(err)
	}
	for _, s := range l {
		all = append(all, endpoint{name: s.Metadata.Name, service: s})
	}
	return all
}

func TestPortsAreStableAndLeaveRoomForTheLocalService(t *testing.T) {
	all := endpointList(t, `[{"metadata":{"name":"api"},"spec":{"ports":[{"port":8080}]}},{"metadata":{"name":"cache"},"spec":{"ports":[{"port":6379}]}},
	 {"metadata":{"name":"db"},"spec":{"ports":[{"port":5432}]}},{"metadata":{"name":"web"},"spec":{"ports":[{"port":80},{"port":8080}]}}]`)
	busy := map[int]bool{5432: true}
	free := func(p int) bool { return !busy[p] }
	first := assign(all, nil, free)
	if first["cache:6379"] != 6379 || first["db:5432"] == 5432 {
		t.Errorf("own port when free, another when not: %v", first)
	}
	used := map[int]bool{}
	for key, p := range first {
		if p == 8080 || p < 1024 || used[p] {
			t.Errorf("%s got port %d", key, p)
		}
		used[p] = true
	}
	delete(busy, 5432)
	if again := assign(all[1:], first, free); again["db:5432"] != first["db:5432"] || again["web:8080"] != first["web:8080"] {
		t.Errorf("ports moved: %v then %v", first, again)
	}
}

func TestLocalize(t *testing.T) {
	ports := map[string]int{"redis:6379": 6379, "db:1433": 18101, "api:8080": 18100, "my-api:8080": 18102, "web:80": 18103}
	for in, want := range map[string]string{
		"http://api:8080/x":                             "http://localhost:18100/x",
		"http://my-api:8080":                            "http://localhost:18102",
		"jdbc:sqlserver://db:1433;databaseName=api":     "jdbc:sqlserver://localhost:18101;databaseName=api",
		"redis.alpha.svc.cluster.local:6379,redis:6379": "localhost:6379,localhost:6379",
		"redis":                    "redis",
		"http://web/health":        "http://localhost:18103/health",
		"http://api:80801":         "http://api:80801",
		"https://api.example:8080": "https://api.example:8080",
		"other.api:8080":           "other.api:8080",
		"redis is fast":            "redis is fast",
	} {
		if got := localize(in, "alpha", ports); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}

func TestJavaOnlyLearnsNamesThatKeptTheirPort(t *testing.T) {
	options, moved := javaOptions("/a b/names.jar", map[string]int{"db:1433": 1433, "api:8080": 18100, "web:80": 18101, "web:9000": 9000})
	if options != `"-javaagent:/a b/names.jar" -Dploceus.names=db` || len(moved) != 2 {
		t.Errorf("%s, moved %v", options, moved)
	}
}

// varsOfWorkload reads what the container of "shop" gets from a cluster that answers with these variables; it gives
// back what was read and what reading it said.
func varsOfWorkload(t *testing.T, env string) (vars map[string]string, said string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *deployments,statefulsets*) echo '{"items":[{"metadata":{"name":"shop"},"spec":{"template":{"spec":{"containers":[{"env":[` + env + `]}]}}}}]}';;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	var out strings.Builder
	vars, _, err := environmentOf(&out, kube.Cluster{NS: "alpha"}, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return vars, out.String()
}

// A variable may refer to one that the container takes from a ConfigMap as a whole, so those come first.
func TestVariablesOfAWorkload(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *deployments,statefulsets*) echo '{"items":[{"metadata":{"name":"shop"},"spec":{"template":{"spec":{"containers":[{
    "envFrom":[{"prefix":"DB_","configMapRef":{"name":"db"}}],
    "env":[{"name":"URL","value":"http://$(DB_HOST)"},{"name":"POD","valueFrom":{"fieldRef":{}}}]}]}}}}]}';;
  *"configmap db"*) echo '{"data":{"HOST":"db"}}';;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	vars, skipped, err := environmentOf(io.Discard, kube.Cluster{NS: "alpha"}, "shop")
	if want := map[string]string{"DB_HOST": "db", "URL": "http://db"}; err != nil || !maps.Equal(vars, want) || !slices.Equal(skipped, []string{"POD"}) {
		t.Errorf("%v %v %v", vars, skipped, err)
	}
}

// Catches: the environment deciding which program and which libraries run on the machine of whoever works on it.
func TestACommandKeepsTheMachineOfTheLaptop(t *testing.T) {
	vars, _ := varsOfWorkload(t, `{"name":"PATH","value":"/from/the/workload"},{"name":"LD_PRELOAD","value":"/from/the/workload.so"},{"name":"DB_HOST","value":"db"}`)
	where := filepath.Join(t.TempDir(), "environ")
	if err := runWith(context.Background(), nil, []string{"sh", "-c", `env > "$0"`, where}, vars); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(where)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(string(raw), "\n")
	if !slices.Contains(got, "PATH="+os.Getenv("PATH")) || slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "LD_") }) {
		t.Errorf("the machine of the laptop:\n%s", raw)
	}
	if !slices.Contains(got, "DB_HOST=db") {
		t.Errorf("what the workload has on purpose:\n%s", raw)
	}
}

// Catches: the machine of the laptop standing in the file that an IDE reads.
func TestTheEnvFileKeepsTheMachineOfTheLaptop(t *testing.T) {
	vars, _ := varsOfWorkload(t, `{"name":"PATH","value":"/from/the/workload"},{"name":"LD_PRELOAD","value":"/evil.so"},{"name":"DYLD_INSERT_LIBRARIES","value":"/evil.dylib"},{"name":"DB_HOST","value":"db"}`)
	file := filepath.Join(t.TempDir(), "shop.env")
	if err := writeEnvFile(&strings.Builder{}, file, vars); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil || string(raw) != "DB_HOST=db\n" {
		t.Errorf("%q %v", raw, err)
	}
}

// Catches: a name or a prefix gone from the list.
func TestEveryVariableOfTheMachineIsLeftOut(t *testing.T) {
	for _, name := range []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "PWD", "TMPDIR", "IFS", "ENV", "BASH_ENV", "SHELLOPTS", "BASHOPTS",
		"LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "BASH_FUNC_ls%%"} {
		if !ofTheMachine(name) {
			t.Error(name)
		}
	}
}

// Catches: a name that only looks like one of the machine, and a word about nothing.
func TestVariablesThatOnlyLookLikeTheMachineStay(t *testing.T) {
	vars, said := varsOfWorkload(t, `{"name":"LDAP_URL","value":"ldap://here"},{"name":"PATH_PREFIX","value":"/p"},{"name":"HOMEPAGE","value":"http://h"},{"name":"JAVA_TOOL_OPTIONS","value":"-Dof.workload"}`)
	for _, name := range []string{"LDAP_URL", "PATH_PREFIX", "HOMEPAGE", "JAVA_TOOL_OPTIONS"} {
		if _, ok := vars[name]; !ok {
			t.Errorf("%s left out of %v", name, vars)
		}
	}
	if said != "" {
		t.Errorf("said %q", said)
	}
}

// Catches: a value of the environment in the terminal, and a name of the machine missed by its case.
func TestWhatIsLeftOutIsNamedWithoutItsValue(t *testing.T) {
	for _, of := range []struct{ env, want string }{
		{`{"name":"PATH","value":"/where/the/secrets/are"},{"name":"LD_PRELOAD","value":"/the/evil/so"},{"name":"DYLD_INSERT_LIBRARIES","value":"/the/other/so"}`,
			"left out, as they belong to this machine: DYLD_INSERT_LIBRARIES, LD_PRELOAD, PATH\n"},
		{`{"name":"home","value":"/here"},{"name":"Ld_Something","value":"/there"}`,
			"left out, as they belong to this machine: Ld_Something, home\n"},
	} {
		vars, said := varsOfWorkload(t, of.env)
		if said != of.want {
			t.Errorf("said %q, want %q", said, of.want)
		}
		if len(vars) != 0 {
			t.Errorf("left: %v", vars)
		}
	}
}

// A script that runs a failed command through "ploceus run" must see it fail; stopping it with Ctrl-C is no failure.
func TestRunningACommandPassesOnItsFailureUnlessItWasStopped(t *testing.T) {
	vars := map[string]string{"DB_HOST": "localhost"}
	var exit *exec.ExitError
	err := runWith(context.Background(), nil, []string{"sh", "-c", `[ "$DB_HOST" = localhost ] && exit 3`}, vars)
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Errorf("want exit status 3, got %v", err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runWith(ctx, nil, []string{"sh", "-c", `touch "$0" && exec sleep 30`, ready}, vars) }()
	kubetest.Eventually(t, "the command to run", func() bool { _, err := os.Stat(ready); return err == nil })
	cancel()
	if err := <-done; err != nil {
		t.Errorf("stopped on request: %v", err)
	}
}

// The file can hold secrets, and a line break in a value would start another variable.
func TestTheEnvFileIsPrivateAndHasOneLinePerVariable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "shop.env")
	var said strings.Builder
	if err := writeEnvFile(&said, file, map[string]string{"B": "2", "KEY": "one\ntwo", "A": "1"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil || string(raw) != "A=1\nB=2\n" {
		t.Errorf("%q %v", raw, err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", info.Mode(), err)
	}
	if !strings.Contains(said.String(), "KEY has several lines") {
		t.Errorf("said %q", said.String())
	}
}

// What the shell of this machine passes to Java is for a command it starts, not for a file that an IDE reads.
func TestVariablesArePointedAtThisMachine(t *testing.T) {
	home, checkout := t.TempDir(), t.TempDir()
	resources := filepath.Join(checkout, "src", "main", "resources")
	for _, dir := range []string{filepath.Join(home, "connect"), resources} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(resources, "application.yaml"), []byte("cache.url: redis:6379\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_HOME", home)
	t.Setenv("JAVA_TOOL_OPTIONS", "-Dof.laptop")
	t.Chdir(checkout)
	for forCommand, start := range map[bool]string{false: `-Dof.workload "-javaagent:`, true: `-Dof.laptop -Dof.workload "-javaagent:`} {
		vars := map[string]string{"REDIS": "redis:6379", "JAVA_TOOL_OPTIONS": "-Dof.workload"}
		set, moved, err := localVariables(vars, "alpha", map[string]int{"redis:6379": 16379}, forCommand)
		if err != nil || !slices.Equal(set, []string{"REDIS", "cache.url"}) || !slices.Equal(moved, []string{"redis"}) {
			t.Errorf("set %v, moved %v, err %v", set, moved, err)
		}
		if vars["REDIS"] != "localhost:16379" || vars[springKey] != `{"cache.url":"localhost:16379"}` || !strings.HasPrefix(vars["JAVA_TOOL_OPTIONS"], start) {
			t.Errorf("for a command %v: %v", forCommand, vars)
		}
	}
}

// Catches: a service of an environment on the port of the page, which could read the session from the browser.
func TestConnectKeepsOffThePage(t *testing.T) {
	all := endpointList(t, `[{"metadata":{"name":"a"},"spec":{"ports":[{"port":18090}]}},{"metadata":{"name":"b"},"spec":{"ports":[{"port":18091}]}}]`)
	always := func(int) bool { return true }
	// Also when an earlier connect gave them that port.
	got := assign(all, map[string]int{"a:18090": 18091, "b:18091": 18090}, always)
	for key, port := range got {
		if port == 18090 || port == 18091 {
			t.Errorf("%s on %d", key, port)
		}
	}
	if len(got) != 2 {
		t.Error(got)
	}
}
