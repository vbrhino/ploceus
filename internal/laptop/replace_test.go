package laptop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/relay"
	"github.com/vbrhino/ploceus/internal/wake"
)

// The test program also plays the other programs: kubectl, the guard, ploceus itself and the app on the laptop.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_SERVER") != "" {
		kubetest.EndsWithin(2 * time.Minute)
		playForLogin() // returns for what it doesn't play, such as the reaper
	}
	if filepath.Base(os.Args[0]) == "kubectl" {
		kubetest.EndsWithin(2 * time.Minute)
		os.Exit(kubectlMain(os.Args[1:]))
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "cli": // cli <port> <command>: run shop --replace --port 8080:<port>
			kubetest.EndsWithin(2 * time.Minute)
			port, _ := strconv.Atoi(os.Args[2])
			exit(Run(os.Stdout, "alpha", "shop", "", os.Args[3:], true, map[int]int{8080: port}))
		case "ide": // ide <port> <file>: run shop --replace --port 8080:<port> --env-file <file>
			kubetest.EndsWithin(2 * time.Minute)
			port, _ := strconv.Atoi(os.Args[2])
			exit(Run(os.Stdout, "alpha", "shop", os.Args[3], nil, true, map[int]int{8080: port}))
		case "guard":
			kubetest.EndsWithin(2 * time.Minute)
			exit(GuardMain(os.Args[3:]))
		case "reaper":
			kubetest.EndsWithin(2 * time.Minute)
			exit(ReaperMain(os.Stdin))
		case "testapp":
			kubetest.EndsWithin(2 * time.Minute)
			if slices.Contains(os.Args, "stubborn") {
				signal.Ignore(syscall.SIGTERM)
			}
			if slices.Contains(os.Args, "daemon") { // out of reach of the guard
				_, _ = syscall.Setsid()
				_ = os.WriteFile(os.Args[4], []byte(strconv.Itoa(os.Getpid())), 0o600)
			}
			testApp(os.Args[2])
		}
	}
	os.Exit(kubetest.Run(m))
}

// exit ends as the command line does.
func exit(err error) {
	if err == nil {
		os.Exit(0)
	}
	var ended *exec.ExitError
	if os.Args[1] == "guard" && errors.As(err, &ended) {
		os.Exit(max(ended.ExitCode(), 1))
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

// testApp answers with "local" and what it got, after the other side finished sending.
func testApp(port string) {
	l, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = kubetest.Accept(l, greets)
}

// greets is how the app of a session says that it is there: "local", the greeting of the environment, and what it got.
func greets(c net.Conn) {
	got, _ := io.ReadAll(c)
	fmt.Fprintf(c, "local %s %s", os.Getenv("GREETING"), got)
	c.Close()
}

// kubectlMain passes everything on to the fake cluster in the test; only port-forward does something itself.
func kubectlMain(args []string) int {
	in := []byte{}
	if slices.Contains(args, "-f") {
		in, _ = io.ReadAll(os.Stdin)
	}
	raw, _ := json.Marshal(map[string]any{"args": args, "in": in, "pid": os.Getpid()})
	res, err := http.Post(os.Getenv("FAKE_CLUSTER"), "application/json", bytes.NewReader(raw))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	text, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		fmt.Fprint(os.Stderr, string(text))
		return 1
	}
	if !slices.Contains(args, "port-forward") {
		fmt.Print(string(text))
		return 0
	}
	here, _, _ := strings.Cut(args[len(args)-1], ":") // none for the relay: any port
	l, err := net.Listen("tcp4", "127.0.0.1:"+here)
	if err != nil {
		return 1
	}
	fmt.Printf("Forwarding from %s -> 1\n", l.Addr())
	_ = kubetest.Accept(l, kubetest.CarryTo(string(text)))
	return 0
}

type fakePod struct {
	name, owner string
	labels      map[string]string
	created     time.Time
	gone        time.Time
	control     string
	ready       func() bool
	close       func()
}

// laptopCluster keeps objects like the API server does, and runs pods. The pods of dev-W are real relays.
type laptopCluster struct {
	t        *testing.T
	mu       sync.Mutex
	objects  map[string]map[string]any // "deployment/shop"
	version  int
	pods     []*fakePod
	forwards []int // process ids
	service  string
	linger   time.Duration // how long a pod takes to stop
	// noActivity, when set, is what the record of activity is refused with.
	noActivity string
	byHand     bool // somebody started the original, so two versions are expected for a moment
	calls      []string
	hang       chan bool // while set, a call about services waits until this is closed
	hung       chan bool // gets a value for each call that waits
}

func newFakeCluster(t *testing.T, kind string) *laptopCluster {
	t.Helper()
	f := &laptopCluster{t: t, objects: map[string]map[string]any{}, linger: 700 * time.Millisecond}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "kubectl")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"admin.yaml", "alpha.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{"PATH": dir + ":" + os.Getenv("PATH"), "PLOCEUS_HOME": dir, "KUBERNETES_SERVICE_HOST": "", "FAKE_CLUSTER": server.URL, "GORACE": "atexit_sleep_ms=0", "PLOCEUS_CONFIG": dir + "/none"} {
		t.Setenv(key, value)
	}
	f.add(kind, "shop", `{"metadata":{"generation":1},"spec":{"replicas":2,"selector":{"matchLabels":{"app":"shop"}},"template":{"metadata":{"labels":{"app":"shop","team":"a"}},
	  "spec":{"containers":[{"name":"app","env":[{"name":"GREETING","value":"hi"}],"ports":[{"name":"web","containerPort":8080}]}]}}},"status":{}}`)
	f.add("Deployment", "db", `{"metadata":{"generation":1,"annotations":{"meta.helm.sh/release-name":"infra"}},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"db"}},"template":{"metadata":{"labels":{"app":"db"}}}},"status":{}}`)
	f.add("Service", "shop", `{"metadata":{},"spec":{"selector":{"app":"shop"},"ports":[{"port":80,"targetPort":"web"}]}}`)
	f.add("ConfigMap", "ploceus-relay", `{"metadata":{},"data":{"image":"relay@sha256:1"}}`)
	f.add("ConfigMap", "ploceus-activity", `{"metadata":{},"data":{"last":""}}`)
	f.add("ConfigMap", "ploceus-repos", `{"metadata":{},"data":{"store":"{\"resources\":[\"deployment.apps/shop\",\"statefulset.apps/shop\"]}"}}`)
	stop, stopped := make(chan bool), make(chan bool)
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				f.controllers()
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
		for _, p := range f.pods {
			p.close()
		}
	})
	kubetest.Eventually(t, "running original", func() bool { return f.running("shop") == 2 })
	return f
}

func (f *laptopCluster) add(kind, name, raw string) {
	var o map[string]any
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		f.t.Fatal(err)
	}
	o["kind"] = kind
	fields(o["metadata"])["name"], fields(o["metadata"])["namespace"] = name, "alpha"
	f.mu.Lock()
	defer f.mu.Unlock()
	f.put(o)
}

func (f *laptopCluster) put(o map[string]any) {
	f.version++
	fields(o["metadata"])["resourceVersion"] = strconv.Itoa(f.version)
	f.objects[strings.ToLower(o["kind"].(string))+"/"+fields(o["metadata"])["name"].(string)] = o
}

func (f *laptopCluster) workload(name string) (w kube.Workload, found bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, kind := range []string{"deployment/", "statefulset/"} {
		if o := f.objects[kind+name]; o != nil {
			raw, _ := json.Marshal(o)
			if err := json.Unmarshal(raw, &w); err != nil {
				f.t.Error(err)
			}
			return w, true
		}
	}
	return w, false
}

// running counts pods, those that are stopping included.
func (f *laptopCluster) running(owner string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.pods {
		if p.owner == owner {
			n++
		}
	}
	return n
}

func (f *laptopCluster) controllers() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pods = slices.DeleteFunc(f.pods, func(p *fakePod) bool {
		gone := !p.gone.IsZero() && time.Now().After(p.gone)
		if gone {
			p.close()
		}
		return gone
	})
	for _, o := range f.objects {
		if o["kind"] != "Deployment" && o["kind"] != "StatefulSet" {
			continue
		}
		meta, spec := fields(o["metadata"]), fields(o["spec"])
		name, want := meta["name"].(string), int(spec["replicas"].(float64))
		active, ready := 0, 0
		for _, p := range f.pods {
			if p.owner == name && p.gone.IsZero() {
				if active++; active > want {
					p.gone = time.Now().Add(f.linger)
					active--
				} else if p.ready() {
					ready++
				}
			}
		}
		for ; active < want; active++ {
			f.version++
			p := &fakePod{name: fmt.Sprintf("%s-%d", name, f.version), owner: name, labels: map[string]string{}, created: time.Now(), ready: func() bool { return true }, close: func() {}}
			for key, v := range fields(fields(fields(spec["template"])["metadata"])["labels"]) {
				p.labels[key] = v.(string)
			}
			if p.labels[kube.DevLabel] != "" {
				f.relay(p)
			}
			f.pods = append(f.pods, p)
		}
		status := map[string]any{"observedGeneration": meta["generation"], "replicas": float64(active), "readyReplicas": float64(ready)}
		if fmt.Sprint(status) != fmt.Sprint(o["status"]) {
			o["status"] = status
			f.put(o)
		}
	}
}

func (f *laptopCluster) relay(p *fakePod) {
	r := relay.New(200*time.Millisecond, 2*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	control, _ := net.Listen("tcp4", "127.0.0.1:0")
	service, _ := net.Listen("tcp4", "127.0.0.1:0")
	go func() { _ = r.Run(ctx, control, map[int]net.Listener{8080: service}) }()
	p.control, p.ready, f.service = control.Addr().String(), r.Connected, service.Addr().String()
	p.close = func() { cancel(); control.Close(); service.Close() }
}

func (f *laptopCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Args []string
		In   []byte
		PID  int
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	if hang, hung := f.hang, f.hung; hang != nil && slices.Contains(in.Args, "services") {
		f.mu.Unlock()
		hung <- true
		select {
		case <-hang:
		case <-r.Context().Done():
		}
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	if f.noActivity != "" && slices.Contains(in.Args, "patch") && slices.Contains(in.Args, kube.Activity) {
		http.Error(w, f.noActivity, 500)
		return
	}
	out, err := f.answer(in.Args, in.In, in.PID)
	if err != nil {
		http.Error(w, "Error from server "+err.Error(), 500)
		return
	}
	fmt.Fprint(w, out)
}

func (f *laptopCluster) answer(args []string, in []byte, pid int) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	var rest []string
	flags := map[string]string{}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case slices.Contains([]string{"-n", "-o", "-l", "-p", "-f", "--address"}, a):
			flags[a] = args[i+1]
			i++
		case a == "-A" || strings.HasPrefix(a, "--"):
		default:
			rest = append(rest, a)
		}
	}
	key := func() string { return strings.ToLower(rest[1]) + "/" + rest[2] }
	switch rest[0] {
	case "config":
		return "https://127.0.0.1:1", nil
	case "get":
		if rest[1] == "namespaces" {
			return `{"items":[{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true"}}}]}`, nil
		}
		if rest[1] == "pods" {
			return f.listPods(flags["-l"]), nil
		}
		if len(rest) == 3 {
			if o := f.objects[key()]; o != nil {
				raw, err := json.Marshal(o)
				return string(raw), err
			}
			return "", fmt.Errorf("(NotFound)")
		}
		items := []any{}
		for _, name := range slices.Sorted(maps.Keys(f.objects)) {
			if kind, _, _ := strings.Cut(name, "/"); slices.Contains(strings.Split(rest[1], ","), kind+"s") {
				items = append(items, f.objects[name])
			}
		}
		raw, err := json.Marshal(map[string]any{"items": items})
		return string(raw), err
	case "patch":
		o := f.objects[key()]
		if o == nil {
			return "", fmt.Errorf("(NotFound)")
		}
		var p map[string]any
		if err := json.Unmarshal([]byte(flags["-p"]), &p); err != nil {
			return "", err
		}
		if v := fields(p["metadata"])["resourceVersion"]; v != nil && v != fields(o["metadata"])["resourceVersion"] {
			return "", fmt.Errorf("(Conflict)")
		}
		before := fmt.Sprint(o["spec"])
		merge(o, p)
		f.bump(o, before)
		if flags["-o"] == "json" {
			raw, err := json.Marshal(o)
			return string(raw), err
		}
		return "", nil
	case "create", "replace":
		if len(rest) == 3 && rest[2] == "ploceus-clock" {
			return clusterTime, nil
		}
		var o map[string]any
		if err := json.Unmarshal(in, &o); err != nil {
			return "", err
		}
		old := f.objects["deployment/"+fields(o["metadata"])["name"].(string)]
		fields(o["metadata"])["namespace"], fields(o["metadata"])["generation"], o["status"] = "alpha", 1.0, map[string]any{}
		switch {
		case rest[0] == "create" && old != nil:
			return "", fmt.Errorf("(AlreadyExists): already exists")
		case rest[0] == "replace" && old == nil:
			return "", fmt.Errorf("(NotFound)")
		case rest[0] == "replace" && fields(old["metadata"])["resourceVersion"] != fields(o["metadata"])["resourceVersion"]:
			return "", fmt.Errorf("(Conflict)")
		case rest[0] == "replace":
			fields(o["metadata"])["generation"] = fields(old["metadata"])["generation"].(float64) + 1
		}
		f.put(o)
		return "", nil
	case "delete":
		delete(f.objects, key())
		for _, p := range f.pods {
			if p.owner == rest[2] {
				p.gone = time.Now().Add(f.linger)
			}
		}
		return "", nil
	case "port-forward":
		for _, p := range f.pods {
			if "pod/"+p.name == rest[1] && p.control != "" {
				f.forwards = append(f.forwards, pid)
				return p.control, nil
			}
		}
		return "", fmt.Errorf("(NotFound)")
	}
	return "", fmt.Errorf("unknown call %v", args)
}

func (f *laptopCluster) bump(o map[string]any, before string) {
	if fmt.Sprint(o["spec"]) != before {
		fields(o["metadata"])["generation"] = fields(o["metadata"])["generation"].(float64) + 1
	}
	f.put(o)
}

func fields(v any) map[string]any { o, _ := v.(map[string]any); return o }

func merge(into, patch map[string]any) {
	for key, v := range patch {
		child, isMap := v.(map[string]any)
		if v == nil {
			delete(into, key)
		} else if !isMap {
			into[key] = v
		} else {
			if _, known := into[key].(map[string]any); !known {
				into[key] = map[string]any{}
			}
			merge(fields(into[key]), child)
		}
	}
}

func (f *laptopCluster) listPods(selector string) string {
	items := []any{}
	for _, p := range f.pods {
		matches := true
		for _, term := range strings.Split(selector, ",") {
			if key, no := strings.CutPrefix(term, "!"); no {
				matches = matches && p.labels[key] == ""
			} else if key, value, _ := strings.Cut(term, "="); term != "" {
				matches = matches && p.labels[key] == value
			}
		}
		if !matches {
			continue
		}
		meta := map[string]any{"name": p.name, "labels": p.labels, "creationTimestamp": p.created.UTC().Format(time.RFC3339)}
		if !p.gone.IsZero() {
			meta["deletionTimestamp"] = "2030-01-01T00:00:00Z"
		}
		status := map[string]any{"phase": "Running"}
		if p.ready() {
			status["conditions"] = []any{map[string]any{"type": "Ready", "status": "True"}}
		}
		items = append(items, map[string]any{"metadata": meta, "status": status})
	}
	raw, _ := json.Marshal(map[string]any{"items": items})
	return string(raw)
}

// The range freePort hands out, below the ephemeral range of the system: 32768-60999 on Linux, 49152-65535 on a Mac.
const portLow, portHigh = 20000, 31999

// portCursor is where freePort looks next. The first call picks a random place in the range, once per test program, so
// that two programs at the same time rarely try the same numbers; the mutex is for tests that run side by side.
var portCursor = struct {
	mu   sync.Mutex
	next int // 0 until the first call has picked a place
}{}

// portLocks is one file for every test program of this user, with a byte for each port. A lock on that byte keeps the
// port to one program until it ends: between the look of freePort and the app that listens there, another program that
// runs its tests would see it free too. The system gives the locks up with the program, however it ends.
var portLocks = sync.OnceValues(func() (*os.File, error) {
	return os.OpenFile(filepath.Join(os.TempDir(), "ploceus-test-ports-"+strconv.Itoa(os.Getuid())), os.O_RDWR|os.O_CREATE, 0o600)
})

// claimPort says whether this program has the port now; not when another one has it.
func claimPort(t *testing.T, port int) bool {
	t.Helper()
	file, err := portLocks()
	if err != nil {
		t.Fatal(err)
	}
	err = syscall.FcntlFlock(file.Fd(), syscall.F_SETLK, &syscall.Flock_t{Type: syscall.F_WRLCK, Start: int64(port), Len: 1})
	if err != nil && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EACCES) {
		t.Fatal(err)
	}
	return err == nil
}

// freePort gives a port for the app of a test, one that nothing listens on right now. It doesn't ask the system for one
// with port 0: the system gives numbers of its ephemeral range, and it can hand the same number to anything else that
// asks for port 0 or connects out in the seconds before the app of the test takes that port. So freePort goes over a
// range of its own, below that of Linux and of a Mac, and gives a number only where it can listen now and no other test
// program has it.
func freePort(t *testing.T) int {
	portCursor.mu.Lock()
	defer portCursor.mu.Unlock()
	if portCursor.next == 0 {
		portCursor.next = portLow + rand.IntN(portHigh-portLow+1)
	}
	for try := 0; try <= portHigh-portLow; try++ { // a whole round of the range
		port := portCursor.next
		portCursor.next = port + 1 // the next call goes on from the number after this one
		if portCursor.next > portHigh {
			portCursor.next = portLow
		}
		// The claim first: isFree listens for a moment, which the app of the program that has the port must not meet.
		if claimPort(t, port) && isFree(port) {
			return port
		}
	}
	t.Fatalf("no port in %d-%d is free to listen on", portLow, portHigh)
	return 0
}

// Catches: a port of the system, which it gives to somebody else before the app of the test takes it.
func TestAPortForTheAppOfATest(t *testing.T) {
	seen := map[int]bool{}
	for range 200 {
		port := freePort(t)
		if port < 20000 || port > 31999 {
			t.Fatalf("freePort gave %d, which is not in 20000-31999", port)
		}
		seen[port] = true
	}
	// Catches: the same number twice, so that two apps of one test want one port.
	if len(seen) != 200 {
		t.Errorf("200 calls gave %d different numbers, want 200", len(seen))
	}
	// Catches: a number that somebody already listens on, given to a session anyway.
	next := func(after int) int {
		if after == 31999 {
			return 20000
		}
		return after + 1
	}
	port := freePort(t)
	var l net.Listener
	for range 100 { // somebody else can have the number that comes next already
		port = next(port)
		if listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			l = listener
			break
		}
	}
	if l == nil {
		t.Fatal("no port in 20000-31999 to listen on")
	}
	defer l.Close()
	if got := freePort(t); got == port {
		t.Errorf("freePort gave %d, which this test listens on itself", port)
	}
}

// Catches: a port that two test programs hand to their apps, so that one of them can't listen.
func TestAPortOfATestBelongsToOneProgram(t *testing.T) {
	if other := os.Getenv("PORT_OF_ANOTHER"); other != "" {
		kubetest.EndsWithin(2 * time.Minute)
		port, err := strconv.Atoi(other)
		if err != nil || claimPort(t, port) {
			t.Error("claimed the port of another program:", other, err)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.v", "-test.run=^TestAPortOfATestBelongsToOneProgram$")
	cmd.Env = append(os.Environ(), "PORT_OF_ANOTHER="+strconv.Itoa(freePort(t)))
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS") {
		t.Errorf("%v: %s", err, out)
	}
}

// session is ploceus run --replace as a process of its own, with an app that is started by a shell.
type session struct {
	cmd  *exec.Cmd
	port int
	log  *bytes.Buffer
	mu   *sync.Mutex
	done chan error
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (s *session) text() string { s.mu.Lock(); defer s.mu.Unlock(); return s.log.String() }

// appRuns says whether the app of the session listens on its own port.
func (s *session) appRuns() bool { return appListens(strconv.Itoa(s.port)) }

// appListens asks a port whether the app of a session runs there. Ploceus takes that port for a moment to see whether it
// is free, and another program can get it as well: neither is the app.
func appListens(port string) bool { _, runs := appSays(port); return runs }

// appSays asks a port what runs there, and says what it found. The app answers with "local". A connection that stays
// open without an answer until the deadline counts as the app, so that a slow machine can't hide two versions; one that
// is refused, reset or closed without that answer isn't.
func appSays(port string) (said string, runs bool) {
	c, err := net.DialTimeout("tcp4", "127.0.0.1:"+port, time.Second)
	if err != nil {
		return "nothing there", false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	_ = c.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(c)
	switch answer := string(got); {
	case answer != "":
		return strconv.Quote(answer), strings.HasPrefix(answer, "local ")
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "no answer in time", true
	}
	return "no answer", false
}

func (f *laptopCluster) replace(t *testing.T, stubborn bool) *session {
	t.Helper()
	if stubborn { // the shell and the app both ignore TERM
		return f.replaceWith(t, `trap "" TERM; `, " stubborn")
	}
	return f.replaceWith(t, "", "")
}

func (f *laptopCluster) replaceWith(t *testing.T, trap, how string) *session {
	t.Helper()
	exe, _ := os.Executable()
	s := &session{port: freePort(t), log: &bytes.Buffer{}, mu: &sync.Mutex{}, done: make(chan error, 1)}
	port := strconv.Itoa(s.port)
	s.cmd = exec.Command(exe, "cli", port,
		"sh", "-c", trap+`"$0" testapp `+port+how+` & wait; wait`, exe)
	w := lockedWriter{s.mu, s.log}
	s.cmd.Stdout, s.cmd.Stderr, s.cmd.Dir = w, w, t.TempDir()
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.done <- s.cmd.Wait() }()
	t.Cleanup(func() {
		_ = s.cmd.Process.Kill()
		if t.Failed() {
			t.Log(s.text())
		}
	})
	f.neverTwo(t, s)
	return s
}

// neverTwo fails the test when the app listens here while pods of the original run.
func (f *laptopCluster) neverTwo(t *testing.T, s *session) {
	stop := make(chan bool)
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(30 * time.Millisecond):
			}
			f.mu.Lock()
			expected := f.byHand
			f.mu.Unlock()
			if expected {
				continue
			}
			if wrong := twoVersions(func() int { return f.running("shop") }, s); wrong != "" {
				t.Error(wrong)
				return
			}
		}
	}()
}

// twoVersions says what is wrong when the app of the session runs while pods of the original do, and nothing otherwise.
// The pods are counted on both sides of the question to the port, as they can go or come while it is asked.
func twoVersions(pods func() int, s *session) string {
	n := pods()
	if n == 0 {
		return ""
	}
	said, runs := appSays(strconv.Itoa(s.port))
	if !runs || pods() == 0 {
		return ""
	}
	return fmt.Sprintf("two versions: %d pods of the original while the command runs; the port says %s", n, said)
}

// onPort is a program that listens on a port of its own and answers as handle says, beside a session that never began.
func onPort(t *testing.T, handle func(net.Conn)) *session {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() { _ = kubetest.Accept(l, handle) }()
	return &session{port: l.Addr().(*net.TCPAddr).Port}
}

// Catches: any connection on the port of the session taken for its app, as Ploceus itself takes that port for a moment.
func TestWhatRunsOnThePortOfTheSession(t *testing.T) {
	// Catches: a port that was only taken to see whether it is free, or by another program, counted as the app.
	if s := onPort(t, func(c net.Conn) { c.Close() }); s.appRuns() {
		t.Error("a connection that is closed at once counts as the app")
	}
	// Catches: an app that hasn't answered in time taken for gone, which hides two versions on a slow machine.
	if s := onPort(t, func(c net.Conn) { time.Sleep(2 * time.Second); c.Close() }); !s.appRuns() {
		t.Error("a connection that stays open without an answer counts as gone")
	}
	// Catches: the app of the session itself not seen, so two versions go by unnoticed.
	if s := onPort(t, greets); !s.appRuns() {
		t.Error("the app on its own port isn't seen")
	}
	if (&session{port: freePort(t)}).appRuns() {
		t.Error("nothing on the port counts as the app")
	}
}

func TestTwoVersionsAreReportedWithWhatThePortSaid(t *testing.T) {
	one := func() int { return 1 }
	closes := func(c net.Conn) { c.Close() }
	silent := func(c net.Conn) { time.Sleep(2 * time.Second); c.Close() }
	var asked atomic.Int32
	once := func(c net.Conn) { // gone after the first question
		if asked.Add(1) == 1 {
			greets(c)
			return
		}
		c.Close()
	}
	// Catches: two versions that go by unnoticed, or a failure that doesn't say what answered on the port.
	for said, handle := range map[string]func(net.Conn){`"local `: greets, "no answer in time": silent} {
		if got := twoVersions(one, onPort(t, handle)); !strings.Contains(got, "1 pods") || !strings.Contains(got, "the port says "+said) {
			t.Errorf("want %s in %q", said, got)
		}
	}
	// Catches: a port that is asked again for the message, and by then says something else than what failed the test.
	if got := twoVersions(one, onPort(t, once)); !strings.Contains(got, `the port says "local `) {
		t.Errorf("the message doesn't give the answer that was found: %q", got)
	}
	// Catches: a port that only takes the connection, reported as a second version.
	if got := twoVersions(one, onPort(t, closes)); got != "" {
		t.Error(got)
	}
	// Catches: the app alone reported, when the original had no pods as the port was asked, or has none after.
	for _, counts := range [][]int{{0, 1}, {1, 0}} {
		pods := func() (n int) { n, counts = counts[0], counts[1:]; return n }
		if got := twoVersions(pods, onPort(t, greets)); got != "" {
			t.Error(got)
		}
	}
}

// ask goes through the service, the relay and the tunnel to the app on this machine.
func (f *laptopCluster) ask(text string) string {
	f.mu.Lock()
	service := f.service
	f.mu.Unlock()
	c, err := net.Dial("tcp4", service)
	if err != nil {
		return err.Error()
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprint(c, text)
	_ = c.(*net.TCPConn).CloseWrite()
	got, _ := io.ReadAll(c)
	return string(got)
}

func (f *laptopCluster) replacedAndServed(t *testing.T, s *session) {
	t.Helper()
	kubetest.Eventually(t, "answer from the laptop", func() bool { return f.ask("you") == "local hi you" })
	w, _ := f.workload("shop")
	d, _ := f.workload("dev-shop")
	if w.Replicas() != 0 || w.Metadata.Annotations[kube.ReplicasKey] != "2" || w.ReplacedBy() == "" || w.ReplacedBy() != d.Session() || f.running("shop") != 0 {
		t.Fatalf("not replaced: %d replicas, %v", w.Replicas(), w.Metadata.Annotations)
	}
}

const clusterTime = "2001-01-01T00:00:00Z" // far from the clock of this machine

func (f *laptopCluster) returned(t *testing.T, queued bool) {
	t.Helper()
	w, _ := f.workload("shop")
	if w.ReplacedBy() != "" || w.Metadata.Annotations[kube.ReplicasKey] != "2" || w.Queued() != queued || w.Replicas() != 0 {
		t.Errorf("not given back: %d replicas, %v", w.Replicas(), w.Metadata.Annotations)
	}
}

// Two tests, so that they can run side by side.
func TestReplaceAndGiveBackADeployment(t *testing.T)  { replaceAndGiveBack(t, "Deployment") }
func TestReplaceAndGiveBackAStatefulSet(t *testing.T) { replaceAndGiveBack(t, "StatefulSet") }

func replaceAndGiveBack(t *testing.T, kind string) {
	f := newFakeCluster(t, kind)
	s := f.replace(t, kind == "Deployment")
	f.replacedAndServed(t, s)

	if kind == "Deployment" {
		f.mu.Lock() // another pod for the relay
		for _, p := range f.pods {
			if p.owner == "dev-shop" {
				p.gone = time.Now()
			}
		}
		f.mu.Unlock()
		time.Sleep(100 * time.Millisecond)
		kubetest.Eventually(t, "answer through a new pod", func() bool { return f.ask("again") == "local hi again" })
		f.mu.Lock()
		for _, pid := range f.forwards {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		f.mu.Unlock()
		kubetest.Eventually(t, "answer through a new port-forward", func() bool { return f.ask("still") == "local hi still" })

		k := kube.Cluster{Config: "x", NS: "alpha"}
		if _, err := prepareReplace(k, io.Discard, "shop", []string{"sh"}, nil); err == nil || !strings.Contains(err.Error(), "since 20") {
			t.Errorf("a second session: %v", err)
		}
		state := kube.State{}
		state.Workloads, _ = k.Workloads()
		state.Repos, _ = k.Repos()
		if err := lease.RefuseReplaced(state, "store"); err == nil || !strings.Contains(err.Error(), "shop runs on laptop") {
			t.Errorf("deploy over a replaced workload: %v", err)
		}
		if err := lease.RefuseReplaced(state, "other"); err != nil {
			t.Errorf("deploy of another repo: %v", err)
		}
	}
	_ = s.cmd.Process.Signal(os.Interrupt)
	select {
	case err := <-s.done:
		if err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("it doesn't end")
	}
	if s.appRuns() {
		t.Error("the app outlived its session")
	}
	f.returned(t, true)
	// Catches: the wait in the queue counted from the clock of the laptop.
	if w, _ := f.workload("shop"); w.Metadata.Annotations[kube.QueuedKey] != clusterTime {
		t.Errorf("queued at %q", w.Metadata.Annotations[kube.QueuedKey])
	}
	if _, there := f.workload("dev-shop"); there {
		t.Error("dev-shop is still there")
	}
}

// Catches: the command of a session started while pods of the original are still stopping, so two versions take the same traffic.
func TestReplaceWaitsUntilNoPodOfTheOriginalIsLeft(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	f.mu.Lock()
	f.linger = 4 * time.Second // the pods of the original outlive the steady rounds of the wait, so a wait that gives up early is seen
	f.mu.Unlock()
	s := f.replace(t, false)
	kubetest.Eventually(t, "answer from the laptop", func() bool { return f.ask("you") == "local hi you" })
	if n := f.running("shop"); n != 0 {
		t.Errorf("two versions: the command runs while %d pods of the original are left", n)
	}
	_ = s.cmd.Process.Signal(os.Interrupt)
	select {
	case err := <-s.done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("it doesn't end")
	}
}

func TestAKilledSessionStopsItsCommandAndTheWakerGivesBack(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	s := f.replace(t, false)
	f.replacedAndServed(t, s)
	_ = s.cmd.Process.Kill()
	kubetest.Eventually(t, "end of the command", func() bool { return !s.appRuns() })
	kubectl, _ := exec.LookPath("kubectl")
	kubetest.Eventually(t, "end of its port-forwards", func() bool { return exec.Command("pgrep", "-f", kubectl+" .*port-forward").Run() != nil })

	k, seen := kube.Cluster{Config: "x", NS: "alpha"}, lease.Sightings{}
	round := func() {
		if err := wake.Round(k, 4, time.Now(), seen, nil); err != nil && !strings.Contains(err.Error(), "unknown call") { // no metrics here
			t.Error(err)
		}
	}
	round()
	round()
	if d, _ := f.workload("dev-shop"); d.Session() == "" {
		t.Fatal("taken away before the lease ended")
	}
	for id, s := range seen {
		s.Since = s.Since.Add(-lease.Duration)
		seen[id] = s
	}
	kubetest.Eventually(t, "original in the queue or running", func() bool { round(); w, _ := f.workload("shop"); return w.ReplacedBy() == "" })
	kubetest.Eventually(t, "original", func() bool { round(); return f.running("shop") == 2 })
}

func TestTheOriginalWaitsForAProgramThatEscaped(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	file := filepath.Join(t.TempDir(), "pid")
	s := f.replaceWith(t, "", " daemon "+file)
	f.replacedAndServed(t, s)
	_ = s.cmd.Process.Signal(os.Interrupt)
	kubetest.Eventually(t, "explanation", func() bool { return strings.Contains(s.text(), "still listens on") })
	time.Sleep(2 * time.Second)
	if w, _ := f.workload("shop"); w.ReplacedBy() == "" || !s.appRuns() {
		t.Errorf("given back while the program runs: %v", w.Metadata.Annotations)
	}
	raw, _ := os.ReadFile(file)
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	if err := <-s.done; err != nil {
		t.Error(err)
	}
	f.returned(t, true)
}

func TestACommandStopsWhenTheOriginalIsStartedByHand(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a heartbeat")
	}
	f := newFakeCluster(t, "Deployment")
	s := f.replace(t, false)
	f.replacedAndServed(t, s)
	f.mu.Lock()
	f.byHand = true
	o := f.objects["deployment/shop"]
	before := fmt.Sprint(o["spec"])
	fields(o["spec"])["replicas"] = 1.0
	f.bump(o, before)
	f.mu.Unlock()
	select {
	case err := <-s.done:
		if err == nil {
			t.Error("it ended without saying why")
		}
		if w, _ := f.workload("shop"); s.appRuns() || w.ReplacedBy() != "" || w.Replicas() != 1 || w.Metadata.Annotations[kube.ReplicasKey] != "" {
			t.Errorf("app runs %t, %d replicas, %v", s.appRuns(), w.Replicas(), w.Metadata.Annotations)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("the command goes on")
	}
}

func TestSleepAndWakeAroundAReplacedWorkload(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	k := kube.Cluster{Config: "x", NS: "alpha"}
	r := &replacement{Cluster: k, Holder: lease.Holder{Name: "shop", Session: lease.NewSession(time.Now(), "here", "1")}, out: io.Discard}
	if err := k.Get(&r.original, "deployment", "shop"); err != nil {
		t.Fatal(err)
	}
	if err := r.advance(context.Background(), lease.Holds); err != nil {
		t.Fatal(err)
	}
	if n, err := lifetime.Sleep(k, nil); n != 2 || err != nil { // db and dev-shop
		t.Errorf("sleep: %d, %v", n, err)
	}
	if w, _ := f.workload("shop"); w.ReplacedBy() == "" || w.Metadata.Annotations[kube.StayKey] == "" {
		t.Errorf("asleep: %v", w.Metadata.Annotations)
	}
	if n, err := wake.Request(k, "store"); n != 2 || err != nil {
		t.Errorf("waking the repo of the original wakes its stand-in and infra: %d, %v", n, err)
	}
	if d, _ := f.workload("dev-shop"); !d.Queued() {
		t.Errorf("dev-shop: %v", d.Metadata.Annotations)
	}
	if w, _ := f.workload("shop"); w.Queued() || w.Metadata.Annotations[kube.QueuedKey] != "" || w.Metadata.Annotations[kube.StayKey] != "" {
		t.Errorf("woken: %v", w.Metadata.Annotations)
	}
	if _, err := lifetime.Sleep(k, nil); err != nil {
		t.Error(err)
	}
	if err := r.end(); err != nil {
		t.Error(err)
	}
	f.returned(t, false)
	if _, err := wake.Request(k, ""); err != nil {
		t.Error(err)
	}
	f.returned(t, true)
}

func TestReplaceRefusesBeforeItChangesAnything(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	k := kube.Cluster{Config: "x", NS: "alpha"}
	f.add("Deployment", strings.Repeat("a", 60), `{"metadata":{"generation":1},"spec":{"replicas":0},"status":{}}`)
	taken, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	f.add("Deployment", "worker", `{"metadata":{"generation":1},"spec":{"replicas":0},"status":{}}`)
	sh := []string{"sh"}
	page := freePort(t)
	keep(t, config.Home(), signedIn{Session: "s", Server: "http://127.0.0.1:" + strconv.Itoa(page)})
	for name, c := range map[string]struct {
		workload string
		command  []string // none: an IDE starts the program
		ports    map[int]int
		says     string
	}{
		"infra":           {"db", sh, nil, "is infra"},
		"unknown":         {"nope", sh, nil, "choose one of"},
		"a long name":     {strings.Repeat("a", 60), sh, nil, "too long"},
		"no such command": {"shop", []string{"no-such-command"}, nil, "not found"},
		// Catches: a program in the place of a service on the port of the page, which reads the session from the browser.
		"the port of the page": {"shop", sh, map[int]int{8080: page}, "the port of the address of the server"},
		"a port in use":        {"shop", sh, map[int]int{8080: taken.Addr().(*net.TCPAddr).Port}, "in use"},
		"a port it has not":    {"shop", sh, map[int]int{8080: freePort(t), 9999: 1}, "no port 9999"},
		// Catches: a session whose connection belongs to another process, so it can't be cut.
		"already connected": {"shop", nil, nil, "is connected by process"},
		// Catches: a session that can never see its program end.
		"nothing to watch": {"worker", nil, nil, "has no TCP port"},
	} {
		connection := Connection{}
		if name == "already connected" {
			connection.PID = os.Getpid()
		}
		if err := connection.write("alpha"); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareReplace(k, io.Discard, c.workload, c.command, c.ports); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Run(io.Discard, "alpha", "shop", "", nil, true, nil); err == nil {
		t.Error("without a command nobody can say when the original may return")
	}
	// Catches: a file that can't be written, noticed only after the original has stopped.
	if err := (Connection{}).write("alpha"); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing", "env")
	if err := Run(io.Discard, "alpha", "shop", missing, nil, true, map[int]int{8080: freePort(t)}); err == nil || !strings.Contains(err.Error(), "can't write") {
		t.Errorf("a file in a folder that isn't there: %v", err)
	}
	// Catches: --port without --replace, ignored without a word.
	if err := Run(io.Discard, "alpha", "shop", "", sh, false, map[int]int{8080: 9090}); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Errorf("--port alone: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if strings.Contains(call, "patch") || strings.Contains(call, "create") {
			t.Errorf("changed something: %s", call)
		}
	}
}

// database gives the infra of the fake cluster a service, with a pod that echoes, and returns its port.
func (f *laptopCluster) database(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		_ = kubetest.Accept(l, func(c net.Conn) { _, _ = io.Copy(c, c); c.Close() })
	}()
	port := freePort(t)
	f.mu.Lock()
	shop := f.objects["deployment/shop"]
	container := fields(fields(fields(fields(shop["spec"])["template"])["spec"])["containers"].([]any)[0])
	container["env"] = append(container["env"].([]any), map[string]any{"name": "DATABASE", "value": fmt.Sprintf("db:%d", port)})
	f.mu.Unlock()
	f.add("Service", "db", fmt.Sprintf(`{"metadata":{},"spec":{"selector":{"app":"db"},"ports":[{"port":%d,"targetPort":5432}]}}`, port))
	kubetest.Eventually(t, "pod of the database", func() bool { return f.running("db") == 1 })
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.pods {
		if p.owner == "db" {
			p.control = l.Addr().String()
		}
	}
	return port
}

func echoes(port int) bool {
	c, err := net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	fmt.Fprint(c, "ping")
	_ = c.(*net.TCPConn).CloseWrite()
	got, _ := io.ReadAll(c)
	return string(got) == "ping"
}

// launchIDE is ploceus run --replace without a command, as a process of its own.
func (f *laptopCluster) launchIDE(t *testing.T) (s *session, file string) {
	t.Helper()
	exe, _ := os.Executable()
	s = &session{port: freePort(t), log: &bytes.Buffer{}, mu: &sync.Mutex{}, done: make(chan error, 1)}
	dir := t.TempDir()
	file = filepath.Join(dir, "env")
	s.cmd = exec.Command(exe, "ide", strconv.Itoa(s.port), file)
	w := lockedWriter{s.mu, s.log}
	s.cmd.Stdout, s.cmd.Stderr, s.cmd.Dir = w, w, dir
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // Ctrl-Z does nothing in an orphaned group
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.done <- s.cmd.Wait() }()
	t.Cleanup(func() {
		_ = s.cmd.Process.Kill()
		if t.Failed() {
			t.Log(s.text())
		}
	})
	f.neverTwo(t, s)
	return s, file
}

// fromIDE returns once the file is there.
func (f *laptopCluster) fromIDE(t *testing.T) (s *session, file string) {
	t.Helper()
	s, file = f.launchIDE(t)
	kubetest.Eventually(t, "the env file", func() bool { _, err := os.Stat(file); return err == nil })
	if n := f.running("shop"); n != 0 {
		t.Fatalf("the file is there while %d pods of the original run", n)
	}
	kubetest.Eventually(t, "the word to start", func() bool { return strings.Contains(s.text(), "start shop now") })
	return s, file
}

// startByHand is the IDE: it starts the app with the variables of the file, and returns how to stop it.
func startByHand(t *testing.T, s *session, file string) (kill func()) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	app := exec.Command(exe, "testapp", strconv.Itoa(s.port))
	app.Env = append(os.Environ(), strings.Split(strings.TrimSpace(string(raw)), "\n")...)
	if err := app.Start(); err != nil {
		t.Fatal(err)
	}
	kill = sync.OnceFunc(func() { _ = app.Process.Kill(); _ = app.Wait() })
	t.Cleanup(kill)
	kubetest.Eventually(t, "app", s.appRuns)
	return kill
}

// Catches: the file written before the original stopped, a session ended by a closed port, and the original given back
// beside a program that still listens.
func TestReplaceFromAnIDE(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	db := f.database(t)
	s, file := f.fromIDE(t)
	if !echoes(db) {
		t.Fatal("the database isn't reachable")
	}
	// Catches: the addresses of the cluster in the file.
	if raw, _ := os.ReadFile(file); !strings.Contains(string(raw), fmt.Sprintf("DATABASE=localhost:%d\n", db)) {
		t.Errorf("the file doesn't point here:\n%s", raw)
	}
	// Catches: a suspended ploceus, which can't close the connection.
	_ = s.cmd.Process.Signal(syscall.SIGTSTP)
	time.Sleep(300 * time.Millisecond)
	if state, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(s.cmd.Process.Pid)).Output(); strings.HasPrefix(string(state), "T") {
		t.Fatal("Ctrl-Z suspends it")
	}
	kill := startByHand(t, s, file)
	f.replacedAndServed(t, s)
	time.Sleep(1500 * time.Millisecond) // long enough to be seen listening
	kill()
	time.Sleep(1500 * time.Millisecond) // the debugger takes a moment to start the program again
	kill = startByHand(t, s, file)
	f.replacedAndServed(t, s)

	_ = s.cmd.Process.Signal(os.Interrupt)
	// Catches: a ploceus that seems to hang after Ctrl-C, without saying why.
	kubetest.Eventually(t, "what to do", func() bool { return strings.Contains(s.text(), "stop the program in your IDE") })
	select {
	case err := <-s.done:
		t.Fatalf("ended while the program listens: %v", err)
	case <-time.After(2 * time.Second):
	}
	if w, _ := f.workload("shop"); w.ReplacedBy() == "" || !echoes(db) {
		t.Errorf("given back or cut off while the program listens: %v", w.Metadata.Annotations)
	}
	kill()
	select {
	case err := <-s.done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("it doesn't end")
	}
	if echoes(db) {
		t.Error("the connection outlived its session")
	}
	f.returned(t, true)
	if _, there := f.workload("dev-shop"); there {
		t.Error("dev-shop is still there")
	}
}

// duringTakeover starts a program on the port while ploceus is taking over, as with the file of an earlier session.
func (f *laptopCluster) duringTakeover(t *testing.T) (s *session, file string, kill func()) {
	t.Helper()
	f.mu.Lock()
	// The program listens while the original is still stopping, and there is time to act before ploceus connects.
	f.byHand, f.linger = true, 3*time.Second
	f.mu.Unlock()
	s, file = f.launchIDE(t)
	kubetest.Eventually(t, "the stand-in", func() bool { _, there := f.workload("dev-shop"); return there })
	older := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(older, []byte("GREETING=hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	return s, file, startByHand(t, s, older)
}

// waitsForTheProgram checks that nothing is given back while the program listens, and everything once it is gone.
func (f *laptopCluster) waitsForTheProgram(t *testing.T, s *session, file string, kill func()) error {
	t.Helper()
	kubetest.Eventually(t, "what to do", func() bool { return strings.Contains(s.text(), "something still listens") })
	if w, _ := f.workload("shop"); w.ReplacedBy() == "" {
		t.Errorf("given back while the program listens: %v", w.Metadata.Annotations)
	}
	if _, err := os.Stat(file); err == nil || strings.Contains(s.text(), "start shop now") {
		t.Error("it says to start")
	}
	kill()
	select {
	case err := <-s.done:
		f.returned(t, true)
		return err
	case <-time.After(40 * time.Second):
		t.Fatal("it doesn't end")
		return nil
	}
}

// Catches: the original given back beside a program that reaches the environment through somebody else's connection.
func TestAnIDESessionThatSomebodyElseConnectedWaitsForTheProgram(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	s, file, kill := f.duringTakeover(t)
	if err := (Connection{PID: os.Getpid()}).write("alpha"); err != nil {
		t.Fatal(err)
	}
	if err := f.waitsForTheProgram(t, s, file, kill); err == nil || !strings.Contains(s.text(), "connected by process") {
		t.Errorf("it doesn't say why: %v", err)
	}
}

// Catches: Ctrl-C while connecting that writes the file anyway, or gives back beside a program that listens already.
func TestCtrlCWhileConnectingWaitsForTheProgram(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	s, file, kill := f.duringTakeover(t)
	hang := make(chan bool)
	release := sync.OnceFunc(func() { close(hang) })
	t.Cleanup(release)
	f.mu.Lock() // the next call about services is that of the connection
	f.hang, f.hung = hang, make(chan bool, 100)
	f.mu.Unlock()
	<-f.hung
	_ = s.cmd.Process.Signal(os.Interrupt)
	time.Sleep(500 * time.Millisecond) // nothing shows that the signal arrived
	release()
	if err := f.waitsForTheProgram(t, s, file, kill); err != nil {
		t.Error(err)
	}
}

// Catches: a lost lease that leaves the environment connected to a program that ploceus can't stop.
func TestAnIDESessionLosesItsConnectionWithItsLease(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a heartbeat")
	}
	f := newFakeCluster(t, "Deployment")
	db := f.database(t)
	s, file := f.fromIDE(t)
	startByHand(t, s, file)
	f.replacedAndServed(t, s)
	if !echoes(db) {
		t.Fatal("the database isn't reachable")
	}
	f.mu.Lock()
	f.byHand = true
	o := f.objects["deployment/shop"]
	before := fmt.Sprint(o["spec"])
	fields(o["spec"])["replicas"] = 1.0
	f.bump(o, before)
	f.mu.Unlock()
	select {
	case err := <-s.done:
		if err == nil || !strings.Contains(s.text(), "stop the program in your IDE") {
			t.Errorf("it ended without saying what to do: %v", err)
		}
		if echoes(db) || !s.appRuns() {
			t.Errorf("database reachable %t, app runs %t", echoes(db), s.appRuns())
		}
	case <-time.After(40 * time.Second):
		t.Fatal("the session goes on")
	}
}

// Catches: no limit of its own on a session without contact, as there is no guard to apply it.
func TestAnIDESessionIsCutOffBeforeTheLeaseEnds(t *testing.T) {
	now := time.Now()
	for name, last := range map[string]renewal{
		"long ago": {now.Add(-46 * time.Second).UnixMilli(), now.Add(-46 * time.Second)},
		// Catches: only the wall clock looked at, which somebody can set back.
		"clock set back": {now.Add(time.Hour).UnixMilli(), now.Add(-46 * time.Second)},
		// Catches: only the monotonic clock looked at, which stands still while a laptop sleeps.
		"slept": {now.Add(-46 * time.Second).UnixMilli(), now},
	} {
		r := &replacement{out: io.Discard, renewed: last}
		cut := false
		ended := make(chan error, 1)
		go func() { ended <- r.attend(context.Background(), nil, func() { cut = true }) }()
		select {
		case err := <-ended:
			if err == nil || !cut {
				t.Errorf("%s: cut %t: %v", name, cut, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: still connected", name)
		}
	}
}

// Catches: a closed environment that can't be connected to, as it takes no record of activity; and a connection that
// goes on after another failure of that record.
func TestOpenInAClosedEnvironment(t *testing.T) {
	const closed = "The configmaps \"ploceus-activity\" is invalid: : ValidatingAdmissionPolicy 'ploceus-closed' with binding 'ploceus-closed' denied request: the environment is closed"
	for refusal, goesOn := range map[string]bool{closed: true, "Error from server (Forbidden)": false} {
		f := newFakeCluster(t, "Deployment")
		f.mu.Lock()
		f.noActivity = refusal
		f.mu.Unlock()
		_, closeAll, err := Open(kube.Cluster{Config: "x", NS: "alpha"}, context.Background(), io.Discard, nil)
		if (err == nil) != goesOn {
			t.Errorf("%s: %v", refusal, err)
		}
		if err == nil {
			closeAll()
		}
	}
}

// Catches: a connection that stays open as long as a kubectl of it hangs, which is when contact is lost.
func TestClosingTheConnectionDoesNotWaitForAHungKubectl(t *testing.T) {
	f := newFakeCluster(t, "Deployment")
	db := f.database(t)
	_, closeAll, err := Open(kube.Cluster{Config: "x", NS: "alpha"}, context.Background(), io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	kubetest.Eventually(t, "the database", func() bool { return echoes(db) })
	hang := make(chan bool)
	release := sync.OnceFunc(func() { close(hang) })
	t.Cleanup(release)
	f.mu.Lock()
	f.hang, f.hung = hang, make(chan bool, 100)
	f.mu.Unlock()
	<-f.hung
	closed := make(chan bool)
	go func() { closeAll(); close(closed) }()
	select {
	case <-closed:
		if echoes(db) {
			t.Error("still connected")
		}
	case <-time.After(5 * time.Second):
		t.Error("closing waits for the call")
		release()
		<-closed
	}
}

func TestStandIn(t *testing.T) {
	r := &replacement{Holder: lease.Holder{Name: "shop", Session: "s"}, image: "relay@sha256:1"}
	if err := json.Unmarshal([]byte(`{"spec":{"selector":{"matchLabels":{"app":"shop"},"matchExpressions":[{"key":"tier","operator":"NotIn","values":["x","y"]}]},"template":{"metadata":{"labels":{"app":"shop","team":"a"}},
	 "spec":{"containers":[{"ports":[{"name":"web","containerPort":80},{"containerPort":53,"protocol":"UDP"}]},{"ports":[{"name":"web","containerPort":39517}]}]}}}}`), &r.original); err != nil {
		t.Fatal(err)
	}
	var services []service
	if err := json.Unmarshal([]byte(`[{"metadata":{"name":"shop"},"spec":{"selector":{"app":"shop"},"ports":[{"port":8080,"targetPort":"web"},{"port":7000},{"port":53,"protocol":"UDP"}]}},
	 {"metadata":{"name":"other"},"spec":{"selector":{"app":"other"},"ports":[{"port":1234}]}},{"metadata":{"name":"outside"},"spec":{"ports":[{"port":99}]}}]`), &services); err != nil {
		t.Fatal(err)
	}
	r.listen = r.ports(services)
	if err := r.assignPorts(services, map[int]int{80: 9080}, func(int) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(r.listen) != "[{web 80 } { 39517 } { 7000 }]" || r.control != 39518 {
		t.Errorf("listens on %v, control %d", r.listen, r.control)
	}
	if fmt.Sprint(r.here) != "map[shop:7000:7000 shop:8080:9080]" {
		t.Errorf("services here: %v", r.here)
	}
	if got := r.selector(); got != "!ploceus.dev/dev,app=shop,tier notin (x,y)" {
		t.Errorf("selector %q", got)
	}
	raw, _ := json.Marshal(r.standIn(kube.Workload{}, "7"))
	for _, want := range []string{`"resourceVersion":"7"`, `"matchLabels":{"ploceus.dev/dev":"shop"}`, `"labels":{"app":"shop","ploceus.dev/dev":"shop","team":"a"}`,
		`{"containerPort":80,"name":"web"}`, `"automountServiceAccountToken":false`, `"runAsNonRoot":true`, `"drop":["ALL"]`, `ip_unprivileged_port_start`, `"type":"Recreate"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
	if err := r.assignPorts(services, map[int]int{80: 7000}, func(int) bool { return true }); err == nil {
		t.Error("two ports on one")
	}
}

func TestTheReplacedServiceDoesNotTakeThePortOfTheCommand(t *testing.T) {
	all := endpointList(t, `[{"metadata":{"name":"shop"},"spec":{"ports":[{"port":9090}]}},{"metadata":{"name":"cache"},"spec":{"ports":[{"port":9090}]}}]`)
	here := map[string]int{"shop:9090": 9090}
	left := elsewhere(all, here)
	ports := assign(left, map[string]int{"cache:9090": 9090}, func(p int) bool { return !uses(here, p) })
	if len(ports) != 1 || ports["cache:9090"] == 9090 {
		t.Errorf("%v", ports)
	}
}

func TestGuardStopsLateCommands(t *testing.T) {
	exe, _ := os.Executable()
	begin := func(age time.Duration) (*guarded, string) {
		port := strconv.Itoa(freePort(t))
		g, err := startGuarded([]string{"sh", "-c", `trap "" TERM; (trap "" TERM; "$0" testapp ` + port + ` stubborn) & wait; wait`, exe}, os.Environ(), time.Now().Add(-age))
		if err != nil {
			t.Fatal(err)
		}
		return g, port
	}
	if g, port := begin(lease.StopAfter); g.wait() == nil || appListens(port) {
		t.Error("started without recent contact")
	}
	g, port := begin(0)
	kubetest.Eventually(t, "app", func() bool { return appListens(port) })
	g.renew(time.Now().Add(-time.Hour)) // the laptop slept
	began := time.Now()
	_ = g.wait()
	if appListens(port) || time.Since(began) > 3*time.Second {
		t.Errorf("after a long sleep the command has to go at once, not after %s", time.Since(began))
	}
	g, port = begin(0)
	kubetest.Eventually(t, "app", func() bool { return appListens(port) })
	_ = g.cmd.Process.Kill()
	if _ = g.wait(); appListens(port) {
		t.Error("the command outlived its guard")
	}
}

func TestRenewalAgeUsesBothClocks(t *testing.T) {
	now := time.Now()
	if a := (renewal{now.Add(-50 * time.Second).UnixMilli(), now}).age(now); a < 50*time.Second {
		t.Errorf("monotonic time stood still: %s", a)
	}
	if a := (renewal{now.Add(time.Hour).UnixMilli(), now}).age(now.Add(50 * time.Second)); a < 50*time.Second {
		t.Errorf("the clock was set back: %s", a)
	}
	if stop, kill := lease.Overdue(45 * time.Second); !stop || kill {
		t.Error("45s asks, it doesn't kill")
	}
}
