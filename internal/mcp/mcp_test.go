package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/view"
)

// The test binary also plays the deploy that the server starts: it runs until a file appears.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "deploy" {
		_ = os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), fmt.Sprint("started-", os.Getpid())), nil, 0o600)
		for until := time.Now().Add(2 * time.Minute); time.Now().Before(until); {
			if _, err := os.Stat(filepath.Join(os.Getenv("PLOCEUS_HOME"), "go")); err == nil {
				long, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "output"))
				fmt.Println(string(long) + "error: " + awkward)
				os.Exit(1)
			}
			time.Sleep(5 * time.Millisecond)
		}
		os.Exit(2) // never the tests again, in a deploy
	}
	os.Exit(m.Run())
}

// awkward is text that must come through JSON as it is.
const awkward = `say "no" <b> & \n`

func cluster(t *testing.T) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	quoted, _ := json.Marshal(awkward)
	h := string(quoted)
	workloads := `
 {"kind":"Deployment","metadata":{"name":"shop","annotations":{}},"spec":{"replicas":1},"status":{}},
 {"kind":"Deployment","metadata":{"name":"web","annotations":{"ploceus.dev/replicas":"1","ploceus.dev/wake-requested":"x","ploceus.dev/wake-message":` + h + `}},"spec":{"replicas":0},"status":{}},
 {"kind":"Deployment","metadata":{"name":"api","annotations":{"ploceus.dev/replicas":"1"}},"spec":{"replicas":0},"status":{}}`
	files := map[string]string{
		"all": `{"items":[` + workloads + `,
 {"kind":"ConfigMap","metadata":{"name":"ploceus-repos"},"data":{"shop":` + mustJSON(`{"commit":"c1","ref":`+h+`,"resources":["deployment.apps/shop"]}`) + `}}]}`,
		"workloads":  `{"items":[` + workloads + `]}`,
		"jobs":       `{"items":[{"kind":"Job","metadata":{"name":"seed"}}]}`,
		"events":     `{"items":[{"type":"Warning","reason":"Failed","message":` + h + `,"involvedObject":{"kind":"Pod","name":"shop-1"},"eventTime":"2026-01-01T00:00:00Z"}]}`,
		"logs":       awkward + "\n",
		"namespaces": `{"items":[{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice"}}}]}`,
		"empty":      `{"items":[]}`,
		"cm":         `{"data":{}}`,
	}
	files["kubectl"] = `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"-n gamma "*) echo "connection refused" >&2; exit 1;;
  *"get -o json deployments,statefulsets,jobs"*) cat all;;
  *"get -o json deployments,statefulsets"*) cat workloads;;
  *"get -o json jobs"*) cat jobs;;
  *" logs deployment/gone "*) echo 'Error from server (NotFound): deployments.apps "gone" not found' >&2; exit 1;;
  *" logs deployment/early "*) echo "container is waiting to start" >&2; exit 1;;
  *"get -o json events"*) cat events;;
  *"get -o json namespaces"*) cat namespaces;;
  *"get -o json configmaps"*) cat empty;;
  *"get -o json configmap"*) cat cm;;
  *"get job"*) exit 1;;
  *" logs "*) cat logs;;
  *) :;;
esac`
	for _, name := range []string{"helm", "docker"} { // nothing is started for real
		files[name] = "#!/bin/sh\nexit 1\n"
	}
	files["valid/ploceus.yaml"] = "name: valid\n"
	files["admin.yaml"], files["alpha.yaml"], files["gamma.yaml"] = "", "", ""
	files["shop/ploceus.yaml"] = "name: shop\n" + `"section <b>": 1` + "\n"
	files["shop/catalog-info.yaml"] = "metadata: {description: " + h + "}\n"
	files["catalog.yaml"] = "repos: [{name: shop, path: shop}]\n"
	for name, text := range files {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("HOME", dir) // no logins of whoever runs the test
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	config.Current = config.Config{Catalogs: []string{filepath.Join(dir, "catalog.yaml")}}
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

type client struct {
	t     *testing.T
	in    io.WriteCloser
	limit func(time.Time) error
	r     *bufio.Reader
	n     int
}

type reply struct {
	ID     any
	Result struct {
		Tools []struct {
			Name                      string
			InputSchema, OutputSchema map[string]any
			Annotations               map[string]bool
		}
		IsError           bool
		StructuredContent any
		Content           []struct{ Text string }
		ProtocolVersion   string
		SupportedVersions []string
		ResultType        string
	}
	Error *protocolError
}

func connect(t *testing.T, readOnly bool) *client {
	t.Helper()
	in, toServer, err := os.Pipe() // with a buffer: a server that is busy must not block the test itself
	fromServer, out, wrong := os.Pipe()
	if err != nil || wrong != nil {
		t.Fatal(err, wrong)
	}
	go func() { _ = Serve(in, out, readOnly); out.Close() }()
	t.Cleanup(func() { toServer.Close(); _, _ = io.Copy(io.Discard, fromServer) })
	return &client{t: t, in: toServer, r: bufio.NewReader(fromServer), limit: fromServer.SetReadDeadline}
}

func (c *client) send(line string) { fmt.Fprintln(c.in, line) }

func (c *client) read() (r reply) {
	c.t.Helper()
	_ = c.limit(time.Now().Add(20 * time.Second)) // an answer that never comes is a failure, not a test that hangs
	line, err := c.r.ReadBytes('\n')
	if err != nil {
		c.t.Fatal(err)
	}
	if err := json.Unmarshal(line, &r); err != nil {
		c.t.Fatalf("not protocol: %s", line)
	}
	return r
}

func (c *client) call(name, arguments string) reply {
	c.t.Helper()
	c.n++
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, c.n, name, arguments))
	return c.read()
}

func fits(schema map[string]any, v any) error {
	kind := schema["type"]
	switch v := v.(type) {
	case map[string]any:
		if kind != "object" {
			return fmt.Errorf("object, want %v", kind)
		}
		properties := schema["properties"].(map[string]any)
		for _, name := range schema["required"].([]any) {
			if _, ok := v[name.(string)]; !ok {
				return fmt.Errorf("%s is missing", name)
			}
		}
		for name, value := range v {
			p, ok := properties[name].(map[string]any)
			if !ok {
				return fmt.Errorf("%s is not in the schema", name)
			}
			if err := fits(p, value); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	case []any:
		if kind != "array" {
			return fmt.Errorf("array, want %v", kind)
		}
		for _, value := range v {
			if err := fits(schema["items"].(map[string]any), value); err != nil {
				return err
			}
		}
	case string:
		if enum, ok := schema["enum"].([]any); kind != "string" || ok && !slices.Contains(enum, any(v)) {
			return fmt.Errorf("string %q, want %v %v", v, kind, enum)
		}
	case float64:
		if kind != "integer" || v != float64(int(v)) {
			return fmt.Errorf("number, want %v", kind)
		}
	case bool:
		if kind != "boolean" {
			return fmt.Errorf("bool, want %v", kind)
		}
	default:
		return fmt.Errorf("%v, want %v", v, kind)
	}
	return nil
}

// examples has arguments for every tool.
func examples() map[string][]string {
	home := os.Getenv("PLOCEUS_HOME")
	return map[string][]string{
		"catalog": {`{}`, `{"search":"zz"}`}, "check": {`{"dir":"` + home + `/shop"}`, `{"dir":"` + home + `/valid"}`}, "environments": {`{}`}, "status": {`{"namespace":"alpha"}`},
		"events": {`{"namespace":"alpha"}`, `{"namespace":"alpha","workload":"none"}`}, "logs": {`{"namespace":"alpha","workload":"shop","lines":5}`},
		"restart": {`{"namespace":"alpha","workload":"shop"}`}, "wake": {`{"namespace":"alpha"}`}, "sleep": {`{"namespace":"alpha"}`},
		"deploy": {`{"dir":"` + home + `/shop","namespace":"alpha"}`},
	}
}

// Catches: a tool that a client gets no schema of, a nil list, a renamed or forgotten field, and a tool without an
// example here.
func TestEveryAnswerFitsItsSchema(t *testing.T) {
	cluster(t)
	allow(t)
	c := connect(t, false)
	c.send(`{"jsonrpc":"2.0","id":"list","method":"tools/list"}`)
	listed := c.read().Result.Tools
	if len(listed) != len(examples()) {
		t.Errorf("%d tools listed, %d with an example", len(listed), len(examples()))
	}
	for _, tool := range listed {
		if tool.InputSchema["type"] != "object" || tool.OutputSchema["type"] != "object" {
			t.Errorf("%s: no schema: %v %v", tool.Name, tool.InputSchema, tool.OutputSchema)
			continue
		}
		if len(examples()[tool.Name]) == 0 {
			t.Errorf("%s has no example here", tool.Name)
		}
		for _, a := range examples()[tool.Name] {
			var given any
			if err := json.Unmarshal([]byte(a), &given); err != nil {
				t.Fatal(err)
			}
			if err := fits(tool.InputSchema, given); err != nil {
				t.Errorf("%s %s: %v", tool.Name, a, err)
			}
			r := c.call(tool.Name, a)
			if r.Error != nil || r.Result.IsError {
				t.Errorf("%s %s: %+v", tool.Name, a, r)
				continue
			}
			if err := fits(tool.OutputSchema, r.Result.StructuredContent); err != nil {
				t.Errorf("%s %s: %v", tool.Name, a, err)
			}
			var same any
			if json.Unmarshal([]byte(r.Result.Content[0].Text), &same) != nil || mustJSON(same) != mustJSON(r.Result.StructuredContent) {
				t.Errorf("%s: text and data differ", tool.Name)
			}
		}
	}
}

// allow lets the deploy of TestMain end.
func allow(t *testing.T) {
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Catches: in read-only mode, a changing tool that is listed or still runs, and a reading tool that writes.
func TestReadOnlyChangesNothing(t *testing.T) {
	calls := cluster(t)
	allow(t) // a deploy that wrongly runs ends at once
	c := connect(t, true)
	c.send(`{"jsonrpc":"2.0","id":"l","method":"tools/list"}`)
	var listed []string
	for _, l := range c.read().Result.Tools {
		listed = append(listed, l.Name)
	}
	reading := strings.Fields("catalog check environments status events logs")
	if !slices.Equal(listed, reading) {
		t.Errorf("listed %v", listed)
	}
	for name, all := range examples() {
		for _, a := range all {
			r := c.call(name, a)
			if slices.Contains(reading, name) == r.Result.IsError || r.Result.IsError && !strings.Contains(r.Result.Content[0].Text, "only reads") {
				t.Errorf("%s %s: %+v", name, a, r)
			}
		}
	}
	for line := range strings.Lines(calls()) {
		if !strings.Contains(line, " get ") && !strings.Contains(line, " logs ") && !strings.Contains(line, "config view ") {
			t.Errorf("not a read: %s", line)
		}
	}
	if started, _ := filepath.Glob(filepath.Join(os.Getenv("PLOCEUS_HOME"), "started-*")); len(started) != 0 {
		t.Error("a deploy ran")
	}
}

// Catches: a hint that is wrong or missing, which a client reads as destructive or not idempotent.
func TestEveryToolSaysWhatItChanges(t *testing.T) {
	cluster(t)
	c := connect(t, false)
	c.send(`{"jsonrpc":"2.0","id":"l","method":"tools/list"}`)
	read := map[string]bool{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true}
	change := func(destructive, idempotent bool) map[string]bool {
		return map[string]bool{"readOnlyHint": false, "destructiveHint": destructive, "idempotentHint": idempotent}
	}
	want := map[string]map[string]bool{
		"catalog": read, "check": read, "environments": read, "status": read, "events": read, "logs": read,
		"wake": change(false, true), "deploy": change(true, false), "restart": change(true, false), "sleep": change(true, true),
	}
	got := map[string]map[string]bool{}
	for _, l := range c.read().Result.Tools {
		got[l.Name] = l.Annotations
	}
	if !maps.EqualFunc(got, want, maps.Equal) {
		t.Errorf("%v", got)
	}
}

// Catches: calls that run one after another, and an answer to a cancelled request.
func TestASlowCallHoldsUpNothing(t *testing.T) {
	cluster(t)
	c := connect(t, false)
	slow := `{"jsonrpc":"2.0","id":%q,"method":"tools/call","params":{"name":"deploy","arguments":` + examples()["deploy"][0] + `}}`
	c.send(fmt.Sprintf(slow, "slow"))
	c.send(fmt.Sprintf(slow, "dropped"))
	kubetest.Eventually(t, "both deploys run", func() bool {
		started, _ := filepath.Glob(filepath.Join(os.Getenv("PLOCEUS_HOME"), "started-*"))
		return len(started) == 2
	})
	c.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"dropped"}}`)
	c.send(`{"jsonrpc":"2.0","id":"p","method":"ping"}`)
	if r := c.read(); r.ID != "p" {
		t.Fatalf("got %+v", r)
	}
	allow(t)
	c.in.Close() // both deploys still end, and one of them answers
	if r := c.read(); r.ID != "slow" {
		t.Errorf("got %+v", r)
	}
	if line, err := c.r.ReadString('\n'); err != io.EOF {
		t.Errorf("an answer to a cancelled request: %s", line)
	}
}

// Catches: an echoed version, a method of one era answered in the other, wrong error codes, and a wrong argument that
// reaches the cluster or gets an error that says nothing.
func TestProtocol(t *testing.T) {
	cluster(t)
	c := connect(t, false)
	meta := func(version string) string {
		return `{"_meta":{"io.modelcontextprotocol/protocolVersion":"` + version + `","io.modelcontextprotocol/clientCapabilities":{}}}`
	}
	for _, x := range []struct {
		method, params string
		code           int
		version        string
	}{
		{"initialize", `{"protocolVersion":"2025-06-18"}`, 0, "2025-06-18"},
		{"initialize", `{"protocolVersion":"2030-01-01"}`, 0, "2025-11-25"},
		{"server/discover", meta(modern), 0, ""},
		{"tools/list", meta("1900-01-01"), unsupportedVersion, ""},
		{"tools/list", `{"_meta":{"io.modelcontextprotocol/protocolVersion":"` + modern + `"}}`, invalidParams, ""},
		{"resources/list", `{}`, unknownMethod, ""},
		{"tools/call", `{"name":"env_delete","arguments":{}}`, invalidParams, ""},
	} {
		c.send(`{"jsonrpc":"2.0","id":9007199254740993,"method":"` + x.method + `","params":` + x.params + `}`)
		r := c.read()
		if code := 0; r.Error != nil {
			code = r.Error.Code
			if code != x.code {
				t.Errorf("%s %s: %+v", x.method, x.params, r.Error)
			}
		} else if x.code != 0 || r.Result.ProtocolVersion != x.version || (x.params == meta(modern)) != (r.Result.ResultType == "complete") {
			t.Errorf("%s %s: %+v", x.method, x.params, r)
		}
	}
	for arguments, want := range map[string]string{
		`{"namespace":"--all-namespaces"}`: "invalid namespace", `{"namespace":"admin"}`: "invalid namespace", `{"namespace":"beta"}`: "a person creates one",
		`{}`: "missing argument: namespace", `{"namespace":3}`: "namespace must be string", `{"namespace":"alpha","x":1}`: "unknown field",
	} {
		if r := c.call("status", arguments); !r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, want) {
			t.Errorf("%s: %+v", arguments, r)
		}
	}
}

// Catches: an error of a package or of the file system passed on as it is, which leaves an agent with nothing to do next.
func TestAFailureSaysWhatToDo(t *testing.T) {
	calls := cluster(t)
	c := connect(t, false)
	home := os.Getenv("PLOCEUS_HOME")
	says := func(tool, arguments, want string) {
		t.Helper()
		if r := c.call(tool, arguments); !r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, want) {
			t.Errorf("%s %s: %+v", tool, arguments, r)
		}
	}
	says("check", `{"dir":"`+home+`"}`, "catalog lists")
	says("check", `{"dir":"shop"}`, "absolute")
	says("deploy", `{"dir":"shop","namespace":"alpha"}`, "absolute")
	says("restart", `{"namespace":"alpha","workload":"seed"}`, "is a job")
	says("logs", `{"namespace":"alpha","workload":"gone"}`, "status lists them")
	says("logs", `{"namespace":"alpha","workload":"early"}`, "events says why")
	says("status", `{"namespace":"gamma"}`, "environments lists")
	says("sleep", `{"namespace":"gamma"}`, "environments lists")
	says("restart", `{"namespace":"alpha","workload":"none"}`, "status lists them")
	says("logs", `{"namespace":"alpha","workload":"--all"}`, "status lists them")
	says("wake", `{"namespace":"alpha","repository":"none"}`, "status lists the repositories")
	if err := os.Remove(filepath.Join(home, "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	says("environments", `{}`, "ask a person")
	if strings.Contains(calls(), "--all ") {
		t.Errorf("an argument reached kubectl: %s", calls())
	}
}

// data is the answer of a call that must succeed.
func data[T any](c *client, name, arguments string) (a T) {
	c.t.Helper()
	r := c.call(name, arguments)
	if r.Result.IsError || json.Unmarshal([]byte(r.Result.Content[0].Text), &a) != nil {
		c.t.Fatalf("%s %s: %+v", name, arguments, r)
	}
	return a
}

func put(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Catches: a failed deploy told as done, and output cut at the wrong end, which hides the error.
func TestAFailedDeployIsToldAsOne(t *testing.T) {
	cluster(t)
	allow(t)
	put(t, "output", strings.Repeat("a line of the build\n", 2000))
	a := data[deployAnswer](connect(t, false), "deploy", examples()["deploy"][0])
	if a.State != "failed" || !strings.HasSuffix(string(a.Output), "error: "+awkward+"\n") || len(a.Output) > maxText || a.Skipped == 0 {
		t.Errorf("%s, %d skipped: %.100q", a.State, a.Skipped, a.Output)
	}
}

// Catches: restart, wake or sleep that answers without changing anything, or counts wrong.
func TestAChangeReachesTheCluster(t *testing.T) {
	calls := cluster(t)
	c := connect(t, false)
	data[restartAnswer](c, "restart", `{"namespace":"alpha","workload":"shop"}`)
	woken := data[changedAnswer](c, "wake", `{"namespace":"alpha"}`).Workloads
	slept := data[changedAnswer](c, "sleep", `{"namespace":"alpha"}`).Workloads
	if woken != 1 || slept != 2 { // api wakes; shop and the queued web go to sleep
		t.Errorf("woken %d, slept %d", woken, slept)
	}
	for _, want := range []string{"rollout restart deployment/shop", "patch Deployment api", "patch Deployment shop", "patch Deployment web"} {
		if !strings.Contains(calls(), want) {
			t.Errorf("no %q in %s", want, calls())
		}
	}
}

// Catches: events of other workloads in the answer, and the oldest first.
func TestEventsOfAWorkloadComeNewestFirst(t *testing.T) {
	cluster(t)
	at := func(object, day string) string {
		return `{"involvedObject":{"kind":"Pod","name":"` + object + `"},"eventTime":"2026-01-` + day + `T00:00:00Z"}`
	}
	put(t, "events", `{"items":[`+at("shop-1", "01")+`,`+at("web-1", "02")+`,`+at("shop-2", "03")+`]}`)
	c := connect(t, false)
	for workload, want := range map[string]string{"": "Pod/shop-2 Pod/web-1 Pod/shop-1", "shop": "Pod/shop-2 Pod/shop-1", "none": ""} {
		var objects []string
		for _, e := range data[eventsAnswer](c, "events", `{"namespace":"alpha","workload":"`+workload+`"}`).Events {
			objects = append(objects, e.Object)
		}
		if got := strings.Join(objects, " "); got != want {
			t.Errorf("%q: %s", workload, got)
		}
	}
}

// Catches: an answer that grows without limit, a cut that keeps the wrong end or says nothing, and lines ignored.
func TestALongAnswerIsCut(t *testing.T) {
	calls := cluster(t)
	c := connect(t, false)
	put(t, "logs", strings.Repeat("old\n", 10_000)+"last\n")
	for lines, tail := range map[string]string{"": "100", `,"lines":5`: "5", `,"lines":9999`: "500"} {
		a := data[logsAnswer](c, "logs", `{"namespace":"alpha","workload":"shop"`+lines+`}`)
		if !a.Cut || len(a.Log) > maxText || !strings.HasSuffix(string(a.Log), "old\nlast\n") || !strings.Contains(calls(), "--tail="+tail+" ") {
			t.Errorf("%q: cut %v, %d bytes, calls %s", lines, a.Cut, len(a.Log), calls())
		}
	}
	put(t, "logs", strings.Repeat(`"`, 30_000)) // escaping doubles it
	if r := c.call("logs", `{"namespace":"alpha","workload":"shop"}`); !r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, "too large") {
		t.Errorf("%.200v", r)
	}
	put(t, "catalog.yaml", "repos: ["+strings.Repeat("{name: shop, path: shop},", maxItems+1)+"]")
	put(t, "shop/catalog-info.yaml", "metadata: {description: "+strings.Repeat("é", 400)+"}")
	a := data[catalogAnswer](c, "catalog", `{}`)
	if len(a.Repositories) != maxItems || a.More != 1 || len(a.Repositories[0].Description) > 303 || !strings.HasSuffix(string(a.Repositories[0].Description), "é...") {
		t.Errorf("%d repositories, %d more, %q", len(a.Repositories), a.More, a.Repositories[0].Description)
	}
}

// Catches: a replaced service told as asleep, or what sleeps or waits told as starting or running.
func TestTheStateOfAWorkload(t *testing.T) {
	for want, w := range map[string]view.Workload{
		"on_laptop": {Kind: "Deployment", Laptop: "host"},
		"completed": {Kind: "Job", Phase: "Completed"},
		"failed":    {Kind: "Job", Phase: "Failed"},
		"running":   {Kind: "Job", Phase: "Running", Wanted: 1},
		"queued":    {Kind: "Deployment", Asleep: true, Queued: "waits"},
		"asleep":    {Kind: "Deployment", Asleep: true},
		"off":       {Kind: "Deployment"},
		"starting":  {Kind: "Deployment", Wanted: 2, Ready: 1},
	} {
		if state, _ := stateOf(w); state != want {
			t.Errorf("%+v: %s, want %s", w, state, want)
		}
	}
}
