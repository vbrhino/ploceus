package deploy

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// The test binary is the fake kubectl as well: it keeps ConfigMaps and refuses a patch as the API server does.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "kubectl" {
		kubetest.EndsWithin(2 * time.Minute)
		fake{dir: os.Getenv("FAKE_KUBECTL")}.kubectl(os.Args[1:])
		os.Exit(0)
	}
	os.Exit(kubetest.Run(m))
}

type fake struct {
	dir string
	k   kube.Cluster
}

type configMap struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

// fakeCluster's clock stands in 2001, until a test sets another.
func fakeCluster(t *testing.T) fake {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(dir, "kubectl")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_KUBECTL", dir)
	t.Setenv("GORACE", "atexit_sleep_ms=0") // a second on every call otherwise
	was := output
	output = io.Discard
	t.Cleanup(func() { output = was })
	config.Current = config.Config{}
	return fake{dir: dir, k: kube.Cluster{NS: "alpha"}}
}

// stops replaces the stop flag, which can't be reset.
func stops(t *testing.T) *atomic.Bool {
	asked := &atomic.Bool{}
	ask, isAsked, overtake := askToStop, stopAsked, askOvertaken
	askToStop, stopAsked = func() { asked.Store(true) }, asked.Load
	askOvertaken = askToStop
	t.Cleanup(func() { askToStop, stopAsked, askOvertaken = ask, isAsked, overtake })
	return asked
}

func beatFast(t *testing.T) {
	was := beatEvery
	beatEvery = 10 * time.Millisecond
	t.Cleanup(func() { beatEvery = was })
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened")
		}
	}
}

func (f fake) clock(now string)        { _ = os.WriteFile(f.path("now"), []byte(now), 0o600) }
func (f fake) path(name string) string { return filepath.Join(f.dir, name) }
func (f fake) flag(name string)        { _ = os.WriteFile(f.path(name), nil, 0o600) }
func (f fake) unflag(name string)      { _ = os.Remove(f.path(name)) }
func (f fake) flagged(name string) bool {
	_, err := os.Stat(f.path(name))
	return err == nil
}

func (f fake) calls() string {
	b, _ := os.ReadFile(f.path("calls"))
	return string(b)
}

// read gives what a test wrote in a file of the fake, nothing when it didn't.
func (f fake) read(name string) string {
	b, _ := os.ReadFile(f.path(name))
	return string(b)
}

// write puts a file in the fake. What it writes as a ploceus.yaml must be one that can be deployed: a rule that
// refuses such a file is wrong, and the tests are what says so.
func (f fake) write(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(f.path(name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(name) == "ploceus.yaml" {
		if issues, err := Issues(filepath.Dir(f.path(name))); err != nil || len(issues) > 0 {
			t.Fatalf("%s: %v %v", name, issues, err)
		}
	}
}

// live answers for the objects that are asked for: what a test wrote in "live", else one of each name.
func (f fake) live(names []string) {
	if f.flagged("live") {
		fmt.Print(f.read("live"))
		return
	}
	var items []string
	for _, name := range names {
		kind, short, _ := strings.Cut(name, "/")
		kind, group, grouped := strings.Cut(kind, ".")
		version := "v1"
		if grouped {
			version = group + "/v1"
		}
		items = append(items, fmt.Sprintf(`{"apiVersion":%q,"kind":%q,"metadata":{"name":%q}}`, version, kind, short))
	}
	fmt.Printf(`{"kind":"List","items":[%s]}`, strings.Join(items, ","))
}

// list is every ConfigMap, followed by the workloads.
func (f fake) list() {
	var items []string
	files, _ := filepath.Glob(f.path("cm-*"))
	for _, file := range files {
		name := strings.TrimPrefix(filepath.Base(file), "cm-")
		cm, _ := f.load(name)
		raw, _ := json.Marshal(map[string]any{"kind": "ConfigMap", "metadata": map[string]string{"name": name}, "data": cm.Data})
		items = append(items, string(raw))
	}
	if workloads := f.read("workloads"); workloads != "" {
		items = append(items, workloads)
	}
	fmt.Printf(`{"items":[%s]}`, strings.Join(items, ","))
}

func (f fake) load(name string) (cm configMap, ok bool) {
	raw, err := os.ReadFile(f.path("cm-" + name))
	return cm, err == nil && json.Unmarshal(raw, &cm) == nil
}

func (f fake) store(name string, cm configMap) {
	n, _ := strconv.Atoi(cm.Metadata.ResourceVersion)
	cm.Metadata.ResourceVersion = strconv.Itoa(n + 1)
	raw, _ := json.Marshal(cm)
	_ = os.WriteFile(f.path("new-"+name), raw, 0o600)
	_ = os.Rename(f.path("new-"+name), f.path("cm-"+name)) // a reader never sees half of it
}

// lock lets one write at a time through, as the API server does, until the function it gives is called.
func (f fake) lock() (unlock func()) {
	lock, err := os.OpenFile(f.path("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil || syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		fail("no lock")
	}
	return func() { _ = lock.Close() }
}

// put is the write of a test, which a call of kubectl beside it must not undo.
func (f fake) put(name, key, value string) {
	defer f.lock()()
	f.change(name, key, value)
}

// change is put for who holds the lock.
func (f fake) change(name, key, value string) {
	cm, _ := f.load(name)
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data[key] = value
	f.store(name, cm)
}

func (f fake) set(repo, entry string) { f.put(kube.DeploysState, repo, entry) }

func (f fake) entry(repo string) string {
	cm, _ := f.load(kube.DeploysState)
	return cm.Data[repo]
}

// meanwhile is written by somebody else when destroy records its activity.
func (f fake) meanwhile(entry string) {
	if entry != "" {
		_ = os.WriteFile(f.path("meanwhile"), []byte(entry), 0o600)
	}
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}

func (f fake) kubectl(args []string) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") { // --request-timeout and -n
		if args[0] == "-n" {
			args = args[1:]
		}
		args = args[1:]
	}
	line := strings.Join(args, " ")
	if slices.Contains(args, "--dry-run=server") && f.flagged("slow-clock") {
		time.Sleep(500 * time.Millisecond) // before the lock, so that a call beside it gets ahead
	}
	if args[0] == "delete" && f.flagged("slow-delete") {
		fmt.Fprintln(os.Stderr, "Error from server (Forbidden): denied by a webhook")
		f.flag("deleting")
		time.Sleep(time.Minute)
	}
	if args[0] == "delete" && f.flagged("interrupt") {
		f.flag("interrupted")
		_ = syscall.Kill(os.Getppid(), syscall.SIGINT)
		time.Sleep(300 * time.Millisecond)
	}
	defer f.lock()()
	down := f.flagged("down")
	log, _ := os.OpenFile(f.path("calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintln(log, line)
	switch {
	case down:
		fail("Unable to connect to the server")
	case slices.Contains(args, "--dry-run=server"):
		now, err := os.ReadFile(f.path("now"))
		if err != nil {
			now = []byte("2001-01-01T00:00:00Z")
		}
		fmt.Print(string(now))
	case strings.HasPrefix(line, "get -o json deployments,statefulsets"):
		fmt.Printf(`{"items":[%s]}`, f.read("workloads"))
	case line == "get -o json configmaps,deployments,statefulsets":
		f.list()
	case strings.HasPrefix(line, "get -o json services "):
		fmt.Print(`{"items":[]}`)
	case line == "get -o json namespace alpha":
		if f.flagged("no-namespace") {
			fail("Unable to connect to the server")
		}
		labels := ""
		if f.flagged("closed") {
			labels = fmt.Sprintf(`%q:""`, kube.ClosedLabel)
		}
		fmt.Printf(`{"metadata":{"name":"alpha","labels":{%s}}}`, labels)
	case line == "get -o json pods":
		fmt.Printf(`{"items":[%s]}`, f.read("pods"))
	case strings.HasPrefix(line, "config view --minify"):
		fmt.Print("https://127.0.0.1:1")
	case strings.HasPrefix(line, "config view --raw"):
		fmt.Print(`{"clusters":[{"cluster":{"server":"https://127.0.0.1:1","certificate-authority-data":"Q0E="}}]}`)
	case strings.HasPrefix(line, "create configmap "):
		if args[2] == kube.InfraLock && f.flagged("refuse-lock") {
			fail("Error from server (Forbidden): denied by a webhook")
		}
		if _, ok := f.load(args[2]); ok {
			fail(`Error from server (AlreadyExists): configmaps "` + args[2] + `" already exists`)
		}
		if f.flagged("forbidden") {
			fail("Error from server (Forbidden)")
		}
		made := configMap{Data: map[string]string{}}
		for _, a := range args[3:] {
			if literal, ok := strings.CutPrefix(a, "--from-literal="); ok {
				key, value, _ := strings.Cut(literal, "=")
				made.Data[key] = value
			}
		}
		f.store(args[2], made)
		if args[2] == kube.InfraLock && f.flagged("lose-lock") {
			fail("net/http: request canceled while awaiting headers")
		}
	case line == "apply -f -": // of a ConfigMap
		var o struct {
			Metadata struct{ Name string }
			Data     map[string]string
		}
		if json.NewDecoder(os.Stdin).Decode(&o) != nil {
			fail("unexpected: what is applied")
		}
		f.store(o.Metadata.Name, configMap{Data: o.Data})
	case line == "get -o json secret ploceus-variables":
		fmt.Print(f.read("secret"))
	case strings.HasPrefix(line, "delete configmap "):
		f.unflag("cm-" + args[2])
	case strings.HasPrefix(line, "delete --ignore-not-found "):
		for _, name := range args[2:] {
			fmt.Printf("%q deleted\n", name)
		}
	case strings.HasPrefix(line, "get -o json --ignore-not-found "):
		if f.flagged("no-get") {
			fail("Error from server (Forbidden)")
		}
		f.live(args[4:])
		if change := f.read("after-get"); change != "" { // somebody else writes right after the read
			name, value, _ := strings.Cut(change, " ")
			key := "other"
			if name == kube.DeploysState {
				key = "shop"
			}
			f.change(name, key, value)
		}
		f.flag("got")
	case strings.HasPrefix(line, "get -o json configmap "):
		if args[4] == kube.TimesState && f.flagged("unreadable") {
			fail("Error from server (Forbidden)")
		}
		if args[4] == kube.DeploysState && f.flagged("no-entry") {
			fail("Error from server (Forbidden)")
		}
		cm, ok := f.load(args[4])
		if !ok {
			fail("Error from server (NotFound)")
		}
		_ = json.NewEncoder(os.Stdout).Encode(cm)
	case strings.HasPrefix(line, "patch configmap "):
		if args[2] == kube.TimesState && f.flagged("unwritable") {
			fail("Error from server (Forbidden)")
		}
		f.patch(args[2], args[3], args[len(args)-1])
		if slices.Contains(args, "-o") { // the answer is the object
			cm, _ := f.load(args[2])
			_ = json.NewEncoder(os.Stdout).Encode(cm)
		}
	default:
		fail("unexpected: " + line)
	}
}

func (f fake) patch(name, how, change string) {
	cm, ok := f.load(name)
	if !ok {
		fail("Error from server (NotFound)")
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	if name == kube.DeploysState && f.flagged("destroy") { // it ends right before this write
		f.unflag("destroy")
		delete(cm.Data, "shop")
		f.store(name, cm)
		cm, _ = f.load(name) // with its new version
	}
	if how == "--type=json" {
		var ops []struct{ Op, Path, Value string }
		_ = json.Unmarshal([]byte(change), &ops)
		for _, op := range ops {
			key := strings.TrimPrefix(op.Path, "/data/")
			switch value, has := cm.Data[key]; {
			case op.Op == "test" && (!has || value != op.Value):
				fail("The request is invalid: the server rejected our request")
			case op.Op == "replace":
				cm.Data[key] = op.Value
			case op.Op == "remove":
				delete(cm.Data, key)
			}
		}
	} else {
		var merge struct {
			Metadata struct{ ResourceVersion string }
			Data     map[string]*string
		}
		_ = json.Unmarshal([]byte(change), &merge)
		if name == kube.LeftoversState && f.flagged("neighbour") {
			f.unflag("neighbour")
			cm.Data["other"] = `["service/theirs"]`
			cm.Data["shop"] = `["service/earlier"]`
			f.store(name, cm)
			cm, _ = f.load(name) // with its new version
		}
		if name == kube.LeftoversState && f.flagged("fail-once") {
			f.unflag("fail-once")
			fail("Error from server (Forbidden)")
		}
		if name == kube.LeftoversState && f.flagged("always-busy") {
			fail("Error from server (Conflict): the object has been modified")
		}
		if name == kube.ReposState && f.flagged("no-record") {
			fail("Error from server (Forbidden)")
		}
		if name == kube.DeploysState && f.flagged("conflict") {
			f.unflag("conflict")
			f.store(name, cm) // the neighbour
			fail("Error from server (Conflict): the object has been modified")
		}
		if v := merge.Metadata.ResourceVersion; v != "" && v != cm.Metadata.ResourceVersion {
			fail("Error from server (Conflict): the object has been modified")
		}
		for key, value := range merge.Data {
			if value == nil {
				delete(cm.Data, key)
			} else {
				cm.Data[key] = *value
			}
		}
	}
	f.store(name, cm)
	if other, err := os.ReadFile(f.path("meanwhile")); err == nil && name == kube.Activity {
		f.change(kube.DeploysState, "shop", string(other))
	}
	if name == kube.DeploysState && f.flagged("lose") {
		f.unflag("lose")
		fail("net/http: request canceled while awaiting headers")
	}
}
