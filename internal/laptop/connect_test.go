package laptop

import (
	"context"
	"encoding/json"
	"errors"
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
	vars, skipped, err := environmentOf(kube.Cluster{NS: "alpha"}, "shop")
	if want := map[string]string{"DB_HOST": "db", "URL": "http://db"}; err != nil || !maps.Equal(vars, want) || !slices.Equal(skipped, []string{"POD"}) {
		t.Errorf("%v %v %v", vars, skipped, err)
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
