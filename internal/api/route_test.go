package api

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

var update = flag.Bool("update", false, "write docs/api.md")

func ask(s *Service, method, path, body string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	Mux(s.Routes()).ServeHTTP(res, request(method, path, strings.NewReader(body)))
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
	now := "\n" + Describe((signed(&Service{})).Routes()) + "\n"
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
	mux := Mux((signed(&Service{})).Routes())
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
		if _, pattern := mux.Handler(request(method, "/api/"+path, nil)); pattern == "" {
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
	row := route(Route{Method: "POST", Path: "/x/{ns}", Action: "a"}, func(_ context.Context, i in) (Empty, error) {
		got = append(got, i)
		return Empty{}, nil
	})
	row.door = func(*http.Request, Access) (Person, error) { return Person{}, nil }
	row.Right = people.RightOpen
	mux := Mux([]Route{row})
	for body, status := range map[string]int{`{"action":"a","repo":"r"}`: 200, `{"action":"a","repo":"r","NS":"other"}`: 400} {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, request("POST", "/x/alpha?from=7", strings.NewReader(body)))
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
	res := ask(&Service{Laptop: &laptop{}}, "POST", "/api/environments/alpha", `{"action":"sleep","confirm":"x"}`)
	if res.Code != 400 || !strings.Contains(res.Body.String(), "confirm") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: every refusal becomes 502, and nobody can tell a mistake from a broken cluster.
func TestAProblemKeepsItsStatus(t *testing.T) {
	nothing(t)
	s := &Service{Laptop: &laptop{}}
	for _, c := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/api/environments/alpha", `{"action":"destroy","repo":"shop","confirm":"other"}`, 400},
		{"POST", "/api/environments/alpha", `{"action":"delete","confirm":"x"}`, 400},
		{"POST", "/api/environments/alpha", `{"action":"deploy","repo":"gone"}`, 404},
		{"POST", "/api/environments/Bad", `{"action":"sleep"}`, 400},
		{"POST", "/api/environments/alpha", `{"action":"fly"}`, 400},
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
	for _, r := range (&Service{Laptop: &laptop{}}).Routes() {
		if r.Method == http.MethodPost {
			rows = append(rows, r)
		}
	}
	// What test/e2e.sh sends.
	sent := []string{`{"action":"create","owner":"alice"}`, `{"action":"create","team":"blue"}`, `{"action":"restart","workload":"demo-api"}`, `{"action":"delete","confirm":"alpha"}`,
		`{"action":"destroy","repo":"shop","confirm":"shop"}`, `{"action":"deploy","repo":"shop","ref":"main"}`,
		`{"action":"deploy","repo":"shop","ref":""}`, `{"action":"deploy","repo":"shop"}`,
		`{"action":"deploy","repo":"shop","repository":"http://git.example/shop"}`, `{"action":"catalog","repositories":[],"shown":["example"]}`,
		// What the forms of the page send, with every field that they can fill in.
		`{"action":"limit","environments":1,"memoryGi":4,"sleepAfter":"8h","deleteAfter":"1d","shown":{"unreadable":true}}`,
		`{"action":"limit","noLimit":["environments"],"shown":{"fromValues":["memoryGi"],"noLimit":["sleepAfter"],"why":"x"}}`,
		`{"action":"times","sleepAfter":"8h","deleteAfter":"1d","shown":{"sleepAfter":"1h","deleteAfter":"1d"}}`}
	// What app.js sends, with the fields it names: an object such as { action: "x", repo, ref: y }, or run("x"). What is
	// spread into one is in the list above.
	app := page(t)
	objects := regexp.MustCompile(`\{ action: "(\w+)"((?:, *(?:\.\.\.[\w.()]+|\w+(?:: *[\w.]+)?))*) \}`).FindAllStringSubmatch(app, -1)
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
			switch name = strings.TrimSpace(name); {
			case strings.HasPrefix(name, "..."):
			case name == "shown" && m[1] == "catalog":
				body += `,"shown":[]`
			case name == "shown": // what a form was filled with is an object
				body += `,"shown":{}`
			case name == "repositories":
				body += `,"repositories":["x"]`
			default:
				body += `,"` + name + `":"x"`
			}
		}
		sent = append(sent, body+"}")
	}
	for _, body := range sent {
		req := request("POST", "/api/environments/alpha", strings.NewReader(body))
		if _, _, err := read(rows, req); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// Catches: an action that no longer answers what the command prints, or a wake that leaves the environment idle, so it
// sleeps again at once.
func TestAnActionAnswersWhatTheCommandPrints(t *testing.T) {
	calls := cluster(t)
	s := &Service{Laptop: &laptop{}}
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
// The first of the cases of a shell "case" that fits a call answers it.
func cluster(t *testing.T, cases ...string) (calls func() string) {
	nothing(t)
	dir := os.Getenv("PLOCEUS_HOME")
	script := `#!/bin/sh
# A patch on stdin is logged as if it were an argument. Unquoted, as a test adds its cases to the quoted one below.
case $* in
  *--patch-file=/dev/stdin*) said="$*"; echo "${said%--patch-file=*}-p $(cat)${said#*--patch-file=/dev/stdin}" >> "$PLOCEUS_HOME/calls";;
  *) echo "$*" >> "$PLOCEUS_HOME/calls";;
esac
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  ` + strings.Join(cases, "\n") + `
  *"get -o json configmap ploceus-defaults"*) cat "$PLOCEUS_HOME/defaults" 2>/dev/null || { echo 'Error from server (NotFound): configmaps "ploceus-defaults" not found' >&2; exit 1; };;
  *"get -o json namespace alpha"*) echo '{"metadata":{"name":"alpha","uid":"1234abcd-0000","labels":{"` + kube.EnvLabel + `":"true"}}}';;
  *"patch configmap ploceus-activity"*) echo '{}';;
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
	s := &Service{Laptop: &laptop{}}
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
	res := ask(&Service{Laptop: &laptop{}}, "POST", "/api/environments/alpha", `{"action":"wake","repo":"gone"}`)
	if want := "wake alpha: 0 workloads queued\n\"gone\" is not deployed in alpha\n"; res.Code != 502 || res.Body.String() != want {
		t.Errorf("%d %q", res.Code, res.Body)
	}
}

// laptop notes what the API asks of one, and has an empty catalog.
type laptop struct{ asked []string }

func (l *laptop) Catalog() ([]Item, error) {
	return []Item{{Name: "shop"}, {Name: "stuck", Blocker: "Not checked out locally"}}, nil
}
func (l *laptop) KnowsRef(_, ref string) error {
	if ref == "main" || ref == "feature/x" {
		return nil
	}
	return errors.New("unknown ref " + ref)
}
func (l *laptop) Local(ns string) Local {
	return Local{On: true, Ports: map[string]int{ns + ":6379": 4}}
}
func (l *laptop) Jobs() []Job { return []Job{} }
func (l *laptop) JobLog(string, int) (JobLog, error) {
	return JobLog{}, Problem{http.StatusNotFound, "404 page not found"}
}
func (l *laptop) DeployLog(string, string) string { return "" }
func (l *laptop) Cancel(ns, id string) error {
	l.asked = append(l.asked, fmt.Sprint(ns, " cancel ", id))
	return nil
}
func (l *laptop) Connect(ns string, on bool) error {
	l.asked = append(l.asked, fmt.Sprint(ns, " ", on))
	return nil
}
func (l *laptop) Start(ns, repo, kind string, extra ...string) (string, error) {
	l.asked = append(l.asked, fmt.Sprint(ns, " ", repo, " ", kind, extra))
	return "1", nil
}

// Catches: connect and disconnect swapped, a branch that gets lost so the working copy goes out, a removal that the
// laptop is told wrong, or a deleted environment that stays connected.
func TestTheLaptopIsAskedWhatTheActionSays(t *testing.T) {
	cluster(t)
	l := &laptop{}
	for _, body := range []string{`{"action":"connect"}`, `{"action":"disconnect"}`, `{"action":"destroy","repo":"shop","confirm":"shop"}`,
		`{"action":"deploy","repo":"shop","ref":"main"}`, `{"action":"delete","confirm":"alpha"}`} {
		if res := ask(&Service{Laptop: l}, "POST", "/api/environments/alpha", body); res.Code != 200 {
			t.Errorf("%s: %d %s", body, res.Code, res.Body)
		}
	}
	// Catches: a branch that git doesn't know, or a repository that can't be deployed, reaching the laptop: no job starts,
	// and what is said names what was typed.
	for _, c := range []struct {
		body   string
		status int
		said   string
	}{{`{"action":"deploy","repo":"shop","ref":"other"}`, 400, "unknown ref other"},
		{`{"action":"deploy","repo":"stuck"}`, 409, "Not checked out locally"}} {
		if res := ask(&Service{Laptop: l}, "POST", "/api/environments/alpha", c.body); res.Code != c.status || !strings.Contains(res.Body.String(), c.said) {
			t.Errorf("%s: %d %s", c.body, res.Code, res.Body)
		}
	}
	if want := []string{"alpha true", "alpha false", "alpha shop destroy[]", "alpha shop deploy[--ref main]", "alpha false"}; !slices.Equal(l.asked, want) {
		t.Errorf("%v", l.asked)
	}
}

// Catches: the page not told what is on localhost, or told that nothing is where nothing can be.
func TestAnEnvironmentSaysWhatIsOnLocalhost(t *testing.T) {
	cluster(t)
	for _, c := range []struct {
		s    *Service
		want string
	}{{&Service{Laptop: &laptop{}}, `"local":{"on":true,"here":false,"ports":{"alpha:6379":4}}`}, {signed(&Service{}), ""}} {
		res := ask(c.s, "GET", "/api/environments/alpha", "")
		if got := res.Body.String(); res.Code != 200 || !strings.Contains(got, c.want) || c.want == "" && strings.Contains(got, `"local"`) {
			t.Errorf("laptop %v: %d %s", c.s.Laptop != nil, res.Code, got)
		}
	}
}

// Catches: a route that needs a laptop without saying so, or one that says so and still needs one for its input. In the
// server either is a crash at the first click.
func TestWithoutALaptopItSaysWhereItWorks(t *testing.T) {
	cluster(t)
	// Catches: a route of the server that starts a build tool, which the server doesn't have.
	started := filepath.Join(os.Getenv("PLOCEUS_HOME"), "started")
	for _, tool := range []string{"docker", "helm"} {
		if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), tool), []byte("#!/bin/sh\ntouch "+started+"\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s := signed(&Service{})
	paths := strings.NewReplacer("{ns}", "alpha", "{name}", "web", "{kind}", "Deployment", "{repo}", "shop", "{id}", "1", "{team}", "blue")
	for _, r := range s.Routes() {
		body := ""
		if r.Method == http.MethodPost {
			body = `{"action":"` + r.Action + `"}`
			if r.Action == "restart" {
				body = `{"action":"restart","workload":"web"}`
			}
		}
		res := ask(s, r.Method, paths.Replace(r.Path), body)
		if (res.Code == 409) != r.Laptop || r.Laptop && !strings.Contains(res.Body.String(), "own machine: ploceus ") {
			t.Errorf("%s %s %s: %d %s", r.Method, r.Path, r.Action, res.Code, res.Body)
		}
	}
	// Catches: the page of the server told that it is on a laptop, so that it offers what only works there.
	for _, c := range []struct {
		s    *Service
		want string
	}{{s, `{"cluster":true,"deploys":false}`}, {&Service{Laptop: &laptop{}}, `{"cluster":false,"deploys":true}`}} {
		if res := ask(c.s, "GET", "/api/place", ""); strings.TrimSpace(res.Body.String()) != c.want {
			t.Errorf("place: %s", res.Body)
		}
	}
	if _, err := os.Stat(started); err == nil {
		t.Error("docker or helm was started")
	}
}

// Catches: "admin" taken for an environment, so that its requests run with the credentials of the admin.
func TestAdminIsNeverAnEnvironment(t *testing.T) {
	calls := cluster(t)
	s := &Service{Laptop: &laptop{}}
	for _, c := range [][2]string{{"GET", ""}, {"GET", "/logs/web"}, {"GET", "/yaml/Deployment/web"}, {"GET", "/deploylog/shop"},
		{"POST", `{"action":"sleep"}`}, {"POST", `{"action":"persist"}`}, {"POST", `{"action":"delete","confirm":"admin"}`}} {
		path, body := "/api/environments/admin", c[1]
		if c[0] == "GET" {
			path, body = path+c[1], ""
		}
		res := ask(s, c[0], path, body)
		if made := calls(); res.Code < 400 || made != "" {
			t.Errorf("%s %s %s: %d %s, calls %s", c[0], path, body, res.Code, res.Body, made)
		}
	}
}

// Catches: a catalog of the server that stays empty, an entry that is wrong without its reason, a password of an address
// on the page, or one misspelled entry that hides the others.
func TestTheServerListsItsCatalog(t *testing.T) {
	calls := cluster(t, `*"get -o json configmap ploceus-catalog"*) printf '%s' '{"data":{`+
		`"shop":"repository: https://git.example/team/shop\nbranch: main\ncredential: git-shop\ndescription: Web shop\nteams: [blue]\n",`+
		`"leak":"repository: https://bea:pw@git.example/team/leak\nbranch: main\n",`+
		`"typo":"repositry: https://git.example/team/typo\n"}}';;`)
	res := ask(signed(&Service{}), "GET", "/api/catalog", "")
	want := `[{"name":"leak","description":"","owner":"","repository":"","needs":[],"version":"","blocker":"the address of the repository holds no user or password: a key goes in a Secret"},` +
		`{"name":"shop","description":"Web shop","owner":"","repository":"https://git.example/team/shop","needs":[],"version":"","branch":"main","blocker":"","teams":["blue"]},` +
		`{"name":"typo","description":"","owner":"","repository":"","needs":[],"version":"","blocker":"the entry can't be read: it takes repository, branch, credential, description, insecure and teams, a list"}]`
	if got := strings.TrimSpace(res.Body.String()); res.Code != 200 || got != want {
		t.Errorf("%d %s", res.Code, got)
	}
	if made := calls(); !strings.Contains(made, "-n ploceus-system get -o json configmap ploceus-catalog") {
		t.Errorf("calls %s", made)
	}
}

// Catches: a server that is newer than what is installed, without the ConfigMap, showing an error for an empty catalog.
func TestTheServerHasAnEmptyCatalogWithoutOne(t *testing.T) {
	cluster(t, `*"get -o json configmap ploceus-catalog"*) echo 'Error from server (NotFound): configmaps "ploceus-catalog" not found' >&2; exit 1;;`)
	if res := ask(signed(&Service{}), "GET", "/api/catalog", ""); res.Code != 200 || strings.TrimSpace(res.Body.String()) != "[]" {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}
