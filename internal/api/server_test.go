package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: a route that is served around allowed, or a list that shows what allowed refuses.
func TestEveryRowPassesAllowed(t *testing.T) {
	calls := cluster(t)
	was := allowed
	t.Cleanup(func() { allowed = was })
	var about []string
	allowed = func(_ Person, r Route, at where) error {
		about = []string{r.Method, r.Path, r.Action, at.ns}
		return Problem{http.StatusTeapot, "refused"}
	}
	s := &Service{Laptop: &laptop{}}
	paths := strings.NewReplacer("{ns}", "alpha", "{name}", "web", "{kind}", "Deployment", "{repo}", "shop", "{id}", "1", "{key}", bea, "{team}", "blue")
	for _, r := range s.Routes() {
		body := ""
		if r.Method == http.MethodPost {
			body = `{"action":"` + r.Action + `"`
			for name := range fields(r.in) { // input that passes: it is checked before the right
				value := "x"
				switch {
				case name == "deploy", name == "environments" || name == "memoryGi" || name == "shown" || name == "sleepAfter" || name == "deleteAfter" || name == "noLimit": // no text or a period, and each may be left out
					continue
				case name == "person":
					value = bea
				case name == "run":
					value = "abcd1234"
				case name == "challenge":
					value = strings.Repeat("A", 52)
				case name == "confirm" && (r.Action == "delete" || r.Action == "clean" || r.Action == "give"):
					value = "alpha"
				}
				body += `,"` + name + `":"` + value + `"`
			}
			body += "}"
		}
		if r.Path == "/api/policy" && r.Method == http.MethodPost || r.Action == people.Catalog {
			body = bodyOf(r)
		}
		ns := ""
		if strings.Contains(r.Path, "{ns}") {
			ns = "alpha"
		}
		res := ask(s, r.Method, paths.Replace(r.Path)+queries[r.Path], body)
		if res.Code != http.StatusTeapot || !slices.Equal(about, []string{r.Method, r.Path, r.Action, ns}) {
			t.Errorf("%s %s %s: %d %s, asked about %v", r.Method, r.Path, r.Action, res.Code, res.Body, about)
		}
	}
	if made := calls(); made != "" {
		t.Errorf("calls %s", made)
	}

	cluster(t, `*"get -o json namespaces"*) echo '{"items":[{"metadata":{"name":"alpha"}},{"metadata":{"name":"beta"}}]}';;`)
	allowed = func(_ Person, r Route, at where) error {
		if r.Path == "/api/environments" && at.ns == "beta" {
			return Problem{http.StatusForbidden, "not yours"}
		}
		return nil
	}
	for _, s := range []*Service{signed(signed(&Service{})), {Laptop: &laptop{}}} {
		if res := ask(s, "GET", "/api/environments", ""); !strings.Contains(res.Body.String(), "alpha") || strings.Contains(res.Body.String(), "beta") {
			t.Errorf("list: %d %s", res.Code, res.Body)
		}
	}
}

// Catches: the API of the server as a window on the rest of the cluster.
func TestAnotherNamespaceIsNoEnvironment(t *testing.T) {
	calls := cluster(t)
	s := signed(&Service{})
	for _, c := range [][3]string{{"GET", "", ""}, {"GET", "/logs/web", ""}, {"GET", "/yaml/Deployment/web", ""}, {"GET", "/deploylog/shop", ""},
		{"POST", "", `{"action":"sleep"}`}, {"POST", "", `{"action":"restart","workload":"web"}`},
		{"POST", "", `{"action":"persist"}`}, {"POST", "", `{"action":"delete","confirm":"kube-system"}`}} {
		res := ask(s, c[0], "/api/environments/kube-system"+c[1], c[2])
		made := calls()
		if res.Code != http.StatusNotFound || strings.Contains(made, "-n kube-system") {
			t.Errorf("%v: %d %s, calls %s", c, res.Code, res.Body, made)
		}
	}
}

// Catches: a secret that a repository filled into its workload, shown in the browser.
func TestYAMLOnTheServerHidesValues(t *testing.T) {
	const object = `{"kind":"Deployment","metadata":{"name":"web","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{\"v\":\"s3cret-applied\"}"}},
"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"s3cret-template"}},"spec":{
"initContainers":[{"name":"seed","env":[{"name":"TOKEN","value":"s3cret-init"}]}],
"containers":[{"name":"app","env":[{"name":"TOKEN","value":"s3cret-app"},{"name":"FROM","valueFrom":{"secretKeyRef":{"name":"vars","key":"k"}}}]}]}}}}`
	cluster(t, `*"get deployment.apps/web -o json"*) cat "$PLOCEUS_HOME/web";;`)
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "web"), []byte(object), 0o600); err != nil {
		t.Fatal(err)
	}
	res := ask(signed(&Service{}), "GET", "/api/environments/alpha/yaml/Deployment/web", "")
	got := res.Body.String()
	if res.Code != 200 || strings.Contains(got, "s3cret") || !strings.Contains(got, "name: TOKEN") || !strings.Contains(got, "key: k") {
		t.Errorf("%d %s", res.Code, got)
	}
}

// Catches: every open page starts kubectl processes of its own, or an answer of before a change is shown after it.
func TestOneQuestionForManyPeople(t *testing.T) {
	calls := cluster(t, `*"get -o json deployments,statefulsets,jobs"*) sleep 0.3; echo '{"items":[]}';;`)
	s := served()
	s.recent.kept = time.Hour // a slow machine must not turn the second read into a new question
	mux := Mux(s.Routes())
	read := func() {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, request("GET", "/api/environments/alpha", nil))
		if res.Code != 200 {
			t.Errorf("%d %s", res.Code, res.Body)
		}
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(read)
	}
	wg.Wait()
	if n := strings.Count(calls(), "deployments,statefulsets,jobs"); n != 1 {
		t.Errorf("twenty asked, %d questions", n)
	}
	read()
	if made := calls(); made != "" {
		t.Errorf("asked again at once: %s", made)
	}
	if res := ask(s, "POST", "/api/environments/alpha", `{"action":"sleep"}`); res.Code != 200 {
		t.Fatalf("sleep: %d %s", res.Code, res.Body)
	}
	calls()
	read()
	if n := strings.Count(calls(), "deployments,statefulsets,jobs"); n != 1 {
		t.Errorf("after a change: %d questions", n)
	}
}

// Catches: a page that is closed leaves kubectl running, or takes the answer of others along.
func TestAQuestionEndsWithTheLastWhoWaits(t *testing.T) {
	cluster(t, `*"get -o json deployments,statefulsets,jobs"*) echo $$ > "$PLOCEUS_HOME/pid"; exec sleep 60;;`)
	s := signed(&Service{})
	mux := Mux(s.Routes())
	var done [2]chan struct{}
	var leave [2]context.CancelFunc
	for i := range done {
		ctx, cancel := context.WithCancel(context.Background())
		leave[i], done[i] = cancel, make(chan struct{})
		defer cancel()
		go func() {
			defer close(done[i])
			mux.ServeHTTP(httptest.NewRecorder(), request("GET", "/api/environments/alpha", nil).WithContext(ctx))
		}()
	}
	pid := 0
	kubetest.Eventually(t, "kubectl", func() bool {
		raw, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid > 0
	})
	kubetest.Eventually(t, "second who waits", func() bool {
		s.recent.mu.Lock()
		defer s.recent.mu.Unlock()
		f := s.recent.flights["environment/alpha"]
		return f != nil && f.waiting == 2
	})
	leave[0]()
	<-done[0]
	time.Sleep(300 * time.Millisecond) // time to be killed, would that happen
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatal("ended while somebody still waits")
	}
	leave[1]()
	<-done[1]
	// Well within askLimit, which would end it too.
	for deadline := time.Now().Add(askLimit / 3); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("kubectl goes on")
		}
	}
}

// Catches: questions that start without any limit.
func TestOnlyAFewQuestionsAtATime(t *testing.T) {
	var c recent
	var now, most atomic.Int32
	var wg sync.WaitGroup
	for i := range 3 * atOnce {
		wg.Go(func() {
			_, _ = c.get(context.Background(), strconv.Itoa(i), func(context.Context) (any, error) {
				n := now.Add(1)
				for seen := most.Load(); n > seen && !most.CompareAndSwap(seen, n); seen = most.Load() {
				}
				time.Sleep(50 * time.Millisecond)
				now.Add(-1)
				return nil, nil
			})
		})
	}
	wg.Wait()
	if most.Load() > atOnce {
		t.Errorf("%d at once", most.Load())
	}
}

// Catches: one environment from before the server breaks the list of all, or its page doesn't say what to do.
func TestAnEnvironmentWithoutTheRoleBinding(t *testing.T) {
	kubetest.Expiring(t, kubetest.Aged(nil, nil), "true", map[string]string{
		"last": kubetest.Stamp(time.Now().Add(-16 * kubetest.Day)), "delete-at": kubetest.Stamp(time.Now().Add(2 * kubetest.Day))})
	refuse := `#!/bin/sh
case "$*" in
  *"-n alpha get"*) echo 'Error from server (Forbidden): persistentvolumeclaims is forbidden' >&2; exit 1;;
esac
exec "$KUBECTL" "$@"`
	dir := t.TempDir()
	path := os.Getenv("PATH")
	fake, _, _ := strings.Cut(path, ":")
	t.Setenv("KUBECTL", filepath.Join(fake, "kubectl"))
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(refuse), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+path)
	s := signed(&Service{})
	if res := ask(s, "GET", "/api/environments", ""); res.Code != 200 || !strings.Contains(res.Body.String(), `"alpha"`) {
		t.Errorf("list: %d %s", res.Code, res.Body)
	}
	res := ask(s, "GET", "/api/environments/alpha", "")
	if res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), "kubectl -n alpha create rolebinding ploceus-server --clusterrole=ploceus-server-environment") {
		t.Errorf("one: %d %s", res.Code, res.Body)
	}
}

// Catches: the server asks what it may not: for the time, by a trial create, so every deploy that runs reads "unfinished",
// or for the list of all ConfigMaps.
func TestTheServerTellsTheTimeItself(t *testing.T) {
	calls := cluster(t, `*"get -o json configmaps ploceus-"*) echo '{"items":[{"kind":"ConfigMap","metadata":{"name":"ploceus-deploys"},"data":{"shop":"{\\"seen\\":\\"'"$(date -u +%Y-%m-%dT%H:%M:%SZ)"'\\"}"}}]}';;`)
	res := ask(signed(&Service{}), "GET", "/api/environments/alpha", "")
	if made := calls(); !strings.Contains(res.Body.String(), `"state":"running"`) || strings.Contains(made, "create") || strings.Contains(made, ",configmaps") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: everybody who presses Sleep at once starts kubectl processes at once, until the pod is out of memory.
func TestOnlyAFewChangesAtATime(t *testing.T) {
	cluster(t, `*"get -o json deployments,statefulsets") echo start >> "$PLOCEUS_HOME/changes"; sleep 0.3; echo end >> "$PLOCEUS_HOME/changes"; echo '{"items":[]}';;`)
	mux := Mux((served()).Routes())
	var wg sync.WaitGroup
	for range 2 * atOnce {
		wg.Go(func() {
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, request("POST", "/api/environments/alpha", strings.NewReader(`{"action":"sleep"}`)))
			if res.Code != 200 {
				t.Errorf("%d %s", res.Code, res.Body)
			}
		})
	}
	wg.Wait()
	raw, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "changes"))
	now, most := 0, 0
	for _, line := range strings.Fields(string(raw)) {
		if line == "start" {
			now++
		} else {
			now--
		}
		most = max(most, now)
	}
	if most > atOnce || strings.Count(string(raw), "end") != 2*atOnce {
		t.Errorf("%d at once", most)
	}
}

// Catches: a closed page leaves half an environment asleep, or a call that hangs holds a change for ever.
func TestAChangeGoesOnAndItsCallsEndInTime(t *testing.T) {
	const workloads = `{"items":[{"kind":"Deployment","metadata":{"name":"web"},"spec":{"replicas":1}}]}`
	for action, change := range map[string]string{"sleep": "patch Deployment web", "wake": "patch configmap " + kube.Activity,
		"restart": "rollout restart deployment/web", "extend": "patch configmap " + kube.Activity,
		"persist": "patch namespace alpha", "delete": "delete namespace alpha"} {
		calls := cluster(t, `*"get -o json deployments,statefulsets") : > "$PLOCEUS_HOME/began"; sleep 0.3; echo '`+workloads+`';;`,
			`*"patch configmap"*) : > "$PLOCEUS_HOME/began"; sleep 0.3; echo '{}';;`, `*"delete namespace"*) : > "$PLOCEUS_HOME/began"; sleep 0.3;;`,
			`*"get -o json configmaps -l ploceus.dev/people"*) echo '`+blueList("bea", "approved", "")+`';;`)
		body := `{"action":"` + action + `"}`
		if action == "delete" {
			body = `{"action":"delete","confirm":"alpha"}`
		}
		if action == "restart" {
			body = `{"action":"restart","workload":"web"}`
		}
		ctx, leave := context.WithCancel(context.Background())
		res, done := httptest.NewRecorder(), make(chan struct{})
		go func() {
			defer close(done)
			s := served()
			s.People.K.Steady = true // as the server reads them under the lock
			Mux(s.Routes()).ServeHTTP(res, request("POST", "/api/environments/alpha", strings.NewReader(body)).WithContext(ctx))
		}()
		kubetest.Eventually(t, "start of "+action, func() bool {
			_, err := os.Stat(filepath.Join(os.Getenv("PLOCEUS_HOME"), "began"))
			return err == nil
		})
		leave()
		<-done
		made := calls()
		if res.Code != 200 || !strings.Contains(made, change) {
			t.Errorf("%s: %d %s, calls %s", action, res.Code, res.Body, made)
		}
		for _, call := range strings.Split(strings.TrimSpace(made), "\n") {
			// "config view" only reads the kubeconfig of a laptop; a pod has none.
			if !strings.HasPrefix(call, "--request-timeout=") && !strings.Contains(call, "config view") {
				t.Errorf("%s: without a time limit: %s", action, call)
			}
		}
	}
}

// Catches: a delete that asks the laptop that the server doesn't have, or that waits for the namespace to go, which the
// server may not watch and which takes longer than its calls.
func TestTheServerDeletesWithoutALaptop(t *testing.T) {
	calls := cluster(t)
	res := ask(served(), "POST", "/api/environments/alpha", `{"action":"delete","confirm":"alpha"}`)
	if made := calls(); res.Code != 200 || !strings.Contains(made, "delete namespace alpha --wait=false") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: a new environment answered with "there is none", also from what was kept before it was made; one held up
// because others already wait for the cluster; or calls without a time limit that keep its place for ever.
func TestTheServerMakesAnEnvironmentBesideTheQuestions(t *testing.T) {
	calls := cluster(t, noBeta...)
	s := inBlue()
	s.recent.kept = time.Hour
	ask(s, "GET", "/api/environments/beta", "")
	calls()
	var release []func()
	for range atOnce {
		free, err := s.recent.slot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		release = append(release, free)
	}
	res := create(s, 20*time.Second)
	if made := calls(); res.Code != 200 || !strings.Contains(made, "--request-timeout=8s apply -f -") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
	for _, free := range release {
		free()
	}
	ask(s, "GET", "/api/environments/beta", "")
	if made := calls(); !strings.Contains(made, "get -o json namespace beta") {
		t.Errorf("answered from before it was made: %s", made)
	}
}

// Catches: new environments without a limit, each with kubectl processes that may wait for minutes.
func TestOnlyAFewEnvironmentsAreMadeAtATime(t *testing.T) {
	calls := cluster(t, noBeta...)
	s := inBlue()
	for range atOnce {
		free, err := s.making.slot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer free()
	}
	res := create(s, 200*time.Millisecond)
	if made := calls(); res.Code == 200 || strings.Contains(made, "apply") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// noBeta are the cases of a cluster where the environment beta can be made: by bea, the admin, in team blue, which the
// lock reads from the cluster.
var noBeta = []string{`*"get -o json namespace beta"*) echo 'Error from server (NotFound): namespaces "beta" not found' >&2; exit 1;;`,
	`*"get -o json configmap ploceus-policy"*) echo '{"data":{}}';;`,
	`*"get -o json configmaps -l ploceus.dev/people"*) echo '` + blueList("bea", "approved", "") + `';;`}

// blueList is what the lock reads: bea with that name and state, who is no global admin when she has a role of her own.
func blueList(login, state, role string) string {
	object := func(name, kind, data string) string {
		return `{"metadata":{"name":"` + name + `","resourceVersion":"1","labels":{"ploceus.dev/people":"` + kind + `"}},"data":{` + data + `}}`
	}
	admins, entry := `"`+bea+`":"{}"`, ""
	if role != "" {
		admins = ""
		if role != "none" {
			entry = `"` + bea + `":"{\"role\":\"` + role + `\"}"`
		}
	}
	return `{"items":[` + object("person-"+bea, "person", `"issuer":"`+issuer+`","subject":"1","login":"`+login+`","state":"`+state+`"`) + `,` +
		object("admins", "admins", admins) + `,` + object("team-blue", "team", entry) + `]}`
}

// inBlue is a server that sees team blue at the door too.
func inBlue() *Service {
	return with(func(d *people.Directory) { d.Teams = map[string]people.Team{"blue": {}} }, &notes{})
}

// create asks for the environment beta and waits no longer than told.
func create(s *Service, within time.Duration) *httptest.ResponseRecorder {
	ctx, leave := context.WithTimeout(context.Background(), within)
	defer leave()
	res := httptest.NewRecorder()
	Mux(s.Routes()).ServeHTTP(res, request("POST", "/api/environments/beta", strings.NewReader(`{"action":"create","team":"blue"}`)).WithContext(ctx))
	return res
}

// Catches: a server that deletes the environment first, so that its Jobs and their account live on until somebody looks.
func TestDeletingAnEnvironmentEndsItsJobsFirst(t *testing.T) {
	calls := cluster(t)
	t.Setenv("PLOCEUS_JOB_IMAGE", "platform")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "buildkit")
	res := ask(served(), "POST", "/api/environments/alpha", `{"action":"delete","confirm":"alpha"}`)
	made := calls()
	jobs := strings.Index(made, "delete jobs -l ploceus.dev/environment-uid=1234abcd-0000")
	accounts := strings.Index(made, "delete serviceaccounts -l ploceus.dev/environment-uid=1234abcd-0000")
	if res.Code != 200 || jobs < 0 || accounts < jobs || strings.Index(made, "delete namespace alpha") < accounts {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: another branch deployed than was asked for, an entry or a ref that must not reach git, and a Job that doesn't
// say who started it.
func TestTheServerDeploysWhatWasAskedFor(t *testing.T) {
	for name, c := range map[string]struct {
		entry, body string
		code        int
		ref         string
	}{
		"a ref":               {"{repository: https://git.example/team/shop, branch: main, teams: [blue]}", `,"ref":"feature"`, 200, "feature"},
		"the catalog's":       {"{repository: https://git.example/team/shop, branch: main, teams: [blue]}", "", 200, "main"},
		"no branch":           {"{repository: https://git.example/team/shop, teams: [blue]}", "", 400, ""},
		"a ref git would run": {"{repository: https://git.example/team/shop, branch: main, teams: [blue]}", `,"ref":"--upload-pack=x"`, 400, ""},
		"a wrong entry":       {"{repository: http://git.example/team/shop, branch: main, teams: [blue]}", "", 409, ""},
	} {
		t.Run(name, func(t *testing.T) {
			calls := cluster(t, `*"create -f -"*) cat >> "$PLOCEUS_HOME/made";;`,
				`*"get -o json namespace alpha"*) echo '{"metadata":{"name":"alpha","uid":"1234abcd-0000","labels":{"ploceus.dev/env":"true","ploceus.dev/team":"blue"}}}';;`,
				`*"get -o json configmap ploceus-catalog"*) printf '%s' '{"data":{"shop":"`+c.entry+`"}}';;`,
				`*"get -o json configmap ploceus-deploys"*) echo '{"metadata":{"resourceVersion":"1"}}';;`,
				`*"--dry-run=server"*) printf 2030-01-01T00:00:00Z;;`)
			t.Setenv("PLOCEUS_JOB_IMAGE", "platform")
			t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "buildkit")
			res := post(served(), "alpha", `{"action":"deploy","repo":"shop"`+c.body+`}`)
			made, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "made"))
			if res.Code != c.code || c.ref == "" && strings.Contains(string(made), `"kind":"Job"`) {
				t.Fatalf("%d %s, made %s, calls %s", res.Code, res.Body, made, calls())
			}
			if want := `"args":["fetch","shop","https://git.example/team/shop","` + c.ref + `"]`; c.ref != "" && (!strings.Contains(string(made), want) || !strings.Contains(string(made), `"ploceus.dev/by":"bea"`)) {
				t.Errorf("no %s by bea: %s", want, made)
			}
		})
	}
}

// Catches: an environment deleted although its Jobs could not be ended.
func TestAnEnvironmentStaysWhenItsJobsDoNotEnd(t *testing.T) {
	calls := cluster(t, `*"delete jobs"*) exit 1;;`)
	t.Setenv("PLOCEUS_JOB_IMAGE", "platform")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "buildkit")
	res := ask(served(), "POST", "/api/environments/alpha", `{"action":"delete","confirm":"alpha"}`)
	if made := calls(); res.Code == 200 || strings.Contains(made, "delete namespace") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}
