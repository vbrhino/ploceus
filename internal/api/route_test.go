package api

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

var update = flag.Bool("update", false, "write docs/api.md")

func ask(s *Service, method, path, body string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	Mux(s.Routes()).ServeHTTP(res, httptest.NewRequest(method, path, strings.NewReader(body)))
	return res
}

// Catches: a route or a field that is added, removed or renamed, while docs/api.md says something else.
func TestTheDescriptionIsTheCode(t *testing.T) {
	const file, start, end = "../../docs/api.md", "<!-- generated from internal/api: don't edit below -->\n", "<!-- end of the generated part -->\n"
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	before, rest, started := strings.Cut(string(raw), start)
	written, after, ended := strings.Cut(rest, end)
	if !started || !ended {
		t.Fatalf("%s: the lines around the generated part are gone", file)
	}
	now := "\n" + Describe(New(t.Context(), "").Routes()) + "\n"
	if *update {
		if err := os.WriteFile(file, []byte(before+start+now+end+after), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if written != now {
		t.Errorf("%s differs from the code; write it with: go test ./internal/api -update", file)
	}
}

func page(t *testing.T) string {
	raw, err := os.ReadFile("../ui/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Catches: the page asks a path that nobody serves.
func TestEveryPathIsInTheTable(t *testing.T) {
	mux := Mux(New(t.Context(), "").Routes())
	// The first argument of api(...): a text, or nsPath(namespace, text). What is put into a text becomes x.
	call := regexp.MustCompile(`(function )?\bapi\(`)
	literal := regexp.MustCompile("(\"[^\"]*\"|`[^`]*`)(\\s*\\+)?")
	calls := 0
	app := page(t)
	for _, m := range call.FindAllStringSubmatchIndex(app, -1) {
		if m[2] >= 0 {
			continue
		}
		args, _, _ := strings.Cut(app[m[1]:], "\n")
		depth := 0
		end := strings.IndexFunc(args, func(r rune) bool {
			depth += strings.Count("([{", string(r)) - strings.Count(")]}", string(r))
			return depth < 0 || depth == 0 && r == ','
		})
		first, method, path := args[:end], http.MethodGet, ""
		if args[end] == ',' {
			method = http.MethodPost
		}
		if strings.HasPrefix(first, "nsPath(") {
			path = "environments/x"
		}
		for _, l := range literal.FindAllStringSubmatch(first, -1) {
			path += regexp.MustCompile(`\$\{[^}]*\}`).ReplaceAllString(l[1][1:len(l[1])-1], "x")
			if l[2] != "" {
				path += "x"
			}
		}
		if _, pattern := mux.Handler(httptest.NewRequest(method, "/api/"+path, nil)); pattern == "" {
			t.Errorf("api(%s: nothing serves %s /api/%s", args, method, path)
		}
		calls++
	}
	if calls < 10 {
		t.Errorf("found only %d calls in app.js", calls)
	}
}

// Catches: a body that sets what the path says, so a check on the path looks at another environment.
func TestInputComesFromWhereItSays(t *testing.T) {
	type in struct {
		inEnvironment
		From int    `query:"from" json:"-"`
		Repo string `json:"repo"`
	}
	var got []in
	mux := Mux([]Route{route(Route{Method: "POST", Path: "/x/{ns}", Action: "a"}, func(_ context.Context, i in) (Empty, error) {
		got = append(got, i)
		return Empty{}, nil
	})})
	for body, status := range map[string]int{`{"action":"a","repo":"r"}`: 200, `{"action":"a","repo":"r","NS":"other"}`: 400} {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest("POST", "/x/alpha?from=7", strings.NewReader(body)))
		if res.Code != status {
			t.Errorf("%s: %d %s", body, res.Code, res.Body)
		}
	}
	if want := (in{inEnvironment{"alpha"}, 7, "r"}); len(got) != 1 || got[0] != want {
		t.Errorf("%+v", got)
	}
}

// nothing gives the tests a machine without credentials and without tools that do anything.
func nothing(t *testing.T) {
	dir := t.TempDir()
	for _, tool := range []string{"kubectl", "helm", "docker"} {
		if err := os.WriteFile(filepath.Join(dir, tool), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
}

// Catches: a field of another action, or a misspelt one, that passes without notice.
func TestOneActionDoesNotAcceptTheInputOfAnother(t *testing.T) {
	nothing(t)
	res := ask(New(t.Context(), "false"), "POST", "/api/environments/alpha", `{"action":"sleep","confirm":"x"}`)
	if res.Code != 400 || !strings.Contains(res.Body.String(), "confirm") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: every refusal becomes 502, and nobody can tell a mistake from a broken cluster.
func TestAProblemKeepsItsStatus(t *testing.T) {
	nothing(t)
	s := New(t.Context(), "false")
	for _, c := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/api/environments/alpha", `{"action":"destroy","repo":"shop","confirm":"other"}`, 400},
		{"POST", "/api/environments/alpha", `{"action":"delete","confirm":"x"}`, 400},
		{"POST", "/api/environments/alpha", `{"action":"deploy","repo":"gone"}`, 404},
		{"POST", "/api/environments/Bad", `{"action":"sleep"}`, 400},
		{"POST", "/api/environments/alpha", `{"action":"fly"}`, 400},
		{"GET", "/api/jobs/one", "", 404},
		{"GET", "/api/environments/alpha", "", 502},
	} {
		if res := ask(s, c.method, c.path, c.body); res.Code != c.status {
			t.Errorf("%s %s %s: %d %s", c.method, c.path, c.body, res.Code, res.Body)
		}
	}
}

// Catches: a POST of the page or of test/e2e.sh refused: an action without a row, a field the row doesn't list, a deploy of
// the working copy called incomplete. Nothing runs: the input is only read.
func TestEveryActionOfThePageIsAccepted(t *testing.T) {
	var rows []Route
	for _, r := range New(t.Context(), "").Routes() {
		if r.Method == http.MethodPost {
			rows = append(rows, r)
		}
	}
	// What test/e2e.sh sends.
	sent := []string{`{"action":"create","owner":"alice"}`, `{"action":"restart","workload":"demo-api"}`, `{"action":"delete","confirm":"alpha"}`,
		`{"action":"destroy","repo":"shop","confirm":"shop"}`, `{"action":"deploy","repo":"shop","ref":"main"}`,
		`{"action":"deploy","repo":"shop","ref":""}`, `{"action":"deploy","repo":"shop"}`}
	// What app.js sends, with the fields it names: an object such as { action: "x", repo, ref: y }, or run("x").
	app := page(t)
	objects := regexp.MustCompile(`\{ action: "(\w+)"((?:, *\w+(?:: *[\w.]+)?)*) \}`).FindAllStringSubmatch(app, -1)
	if written := strings.Count(app, `action: "`); len(objects) != written {
		t.Fatalf("app.js has %d objects with an action, this test reads %d", written, len(objects))
	}
	objects = append(objects, regexp.MustCompile(`[^.\w](?:run|toggle)\("(\w+)"()`).FindAllStringSubmatch(app, -1)...)
	if len(objects) < 12 {
		t.Fatalf("found only %d actions in app.js", len(objects))
	}
	for _, m := range objects {
		body := `{"action":"` + m[1] + `"`
		for _, field := range strings.Split(m[2], ",")[1:] {
			name, _, _ := strings.Cut(field, ":")
			body += `,"` + strings.TrimSpace(name) + `":"x"`
		}
		sent = append(sent, body+"}")
	}
	for _, body := range sent {
		req := httptest.NewRequest("POST", "/api/environments/alpha", strings.NewReader(body))
		if _, err := read(rows, req); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// Catches: an action that no longer answers what the command prints, or a wake that leaves the environment idle, so it
// sleeps again at once.
func TestAnActionAnswersWhatTheCommandPrints(t *testing.T) {
	calls := cluster(t)
	s := New(t.Context(), "false")
	// Catches: a secret shown in the browser.
	if res := ask(s, "GET", "/api/environments/alpha/yaml/Secret/x", ""); res.Code != 400 {
		t.Errorf("secret: %d %s", res.Code, res.Body)
	}
	for action, line := range map[string]string{"sleep": `sleep alpha: 0 workloads`, "wake": `wake alpha: 0 workloads queued`} {
		if res := ask(s, "POST", "/api/environments/alpha", `{"action":"`+action+`"}`); res.Code != 200 || res.Body.String() != `{"output":"`+line+`\n"}`+"\n" {
			t.Errorf("%s: %d %s", action, res.Code, res.Body)
		}
	}
	if made := calls(); !strings.Contains(made, "patch configmap "+kube.Activity) {
		t.Errorf("calls %s", made)
	}
}

// cluster is a fake kubectl with one environment, alpha, and credentials for it and for the admin. It gives the calls.
func cluster(t *testing.T) (calls func() string) {
	nothing(t)
	dir := os.Getenv("PLOCEUS_HOME")
	script := `#!/bin/sh
echo "$*" >> "$PLOCEUS_HOME/calls"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json namespace alpha"*) echo '{"metadata":{"name":"alpha","labels":{"` + kube.EnvLabel + `":"true"}}}';;
  *) echo '{"items":[]}';;
esac`
	for name, text := range map[string]string{"kubectl": script, "alpha.yaml": "", "admin.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return func() string {
		raw, _ := os.ReadFile(filepath.Join(dir, "calls"))
		_ = os.Remove(filepath.Join(dir, "calls"))
		return string(raw)
	}
}

// Catches: "keep" and "let go" swapped, or an extend that does nothing, so an environment is deleted that should stay.
func TestKeepingAndExtendingReachTheEnvironment(t *testing.T) {
	calls := cluster(t)
	s := New(t.Context(), "false")
	for action, want := range map[string]string{
		"persist":   "label namespace alpha --overwrite " + kube.KeepLabel + "=true",
		"unpersist": "label namespace alpha --overwrite " + kube.KeepLabel + "-",
		"extend":    "patch configmap " + kube.Activity,
	} {
		res := ask(s, "POST", "/api/environments/alpha", `{"action":"`+action+`"}`)
		if made := calls(); res.Code != 200 || !strings.Contains(made, want) {
			t.Errorf("%s: %d %s, calls %s", action, res.Code, res.Body, made)
		}
	}
}

// Catches: a failed action that loses what was printed before its error.
func TestAFailedActionKeepsWhatItPrinted(t *testing.T) {
	cluster(t)
	res := ask(New(t.Context(), "false"), "POST", "/api/environments/alpha", `{"action":"wake","repo":"gone"}`)
	if want := "wake alpha: 0 workloads queued\n\"gone\" is not deployed in alpha\n"; res.Code != 502 || res.Body.String() != want {
		t.Errorf("%d %q", res.Code, res.Body)
	}
}

// Catches: connect and disconnect swapped, or a disconnect that leaves the connection open.
func TestDisconnectEndsWhatConnectKeeps(t *testing.T) {
	nothing(t)
	s := New(t.Context(), "false")
	ended := 0
	s.links["alpha"] = func() { ended++ }
	for i, action := range []string{"connect", "disconnect"} {
		res := ask(s, "POST", "/api/environments/alpha", `{"action":"`+action+`"}`)
		if res.Code != 200 || res.Body.String() != "{}\n" || ended != i {
			t.Errorf("%s: %d %s, ended %d times", action, res.Code, res.Body, ended)
		}
	}
}

// Catches: the list of branches of the deploy sheet empty, or of another repository.
func TestBranchesAreThoseOfTheRepository(t *testing.T) {
	nothing(t)
	dir := os.Getenv("PLOCEUS_HOME")
	for _, args := range [][]string{{"init", "-q", "-b", "main", "shop"}, {"-C", "shop", "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-qm", "x", "--allow-empty"}, {"-C", "shop", "branch", "other"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	file := filepath.Join(dir, "catalog.yaml")
	if err := os.WriteFile(file, []byte("repos: [{name: shop, path: shop}]"), 0o600); err != nil {
		t.Fatal(err)
	}
	saved := config.Current.Catalogs
	t.Cleanup(func() { config.Current.Catalogs = saved })
	config.Current.Catalogs = []string{file}
	res := ask(New(t.Context(), "false"), "GET", "/api/branches?repo=shop", "")
	var got []string
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || !slices.Equal(slices.Sorted(slices.Values(got)), []string{"main", "other"}) {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a position that is ignored, so the page repeats the whole log at every poll.
func TestAJobLogStartsWhereItIsAsked(t *testing.T) {
	j := &job{}
	_, _ = j.Write([]byte("abc"))
	res := ask(&Service{jobs: []*job{j}}, "GET", "/api/jobs/1?from=1", "")
	if want := `{"running":false,"failed":false,"next":3,"text":"bc"}` + "\n"; res.Body.String() != want {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}
