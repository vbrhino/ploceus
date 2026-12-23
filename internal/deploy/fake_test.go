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
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// The test binary is the fake kubectl as well: it keeps ConfigMaps and refuses a patch as the API server does.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "kubectl" {
		fake{dir: os.Getenv("FAKE_KUBECTL")}.kubectl(os.Args[1:])
		os.Exit(0)
	}
	os.Exit(m.Run())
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

// fakeCluster's clock stands in 2001.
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

func beatFast(t *testing.T) {
	was := beatEvery
	beatEvery = 10 * time.Millisecond
	t.Cleanup(func() { beatEvery = was })
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened")
		}
	}
}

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

func (f fake) put(name, key, value string) {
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
		args = args[1:]
		if len(args) > 0 && args[0] == "alpha" {
			args = args[1:]
		}
	}
	line := strings.Join(args, " ")
	down := f.flagged("down")
	log, _ := os.OpenFile(f.path("calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintln(log, line)
	switch {
	case down:
		fail("Unable to connect to the server")
	case slices.Contains(args, "--dry-run=server"):
		fmt.Print("2001-01-01T00:00:00Z")
	case strings.HasPrefix(line, "create configmap "):
		if _, ok := f.load(args[2]); ok {
			fail(`Error from server (AlreadyExists): configmaps "` + args[2] + `" already exists`)
		}
		if f.flagged("forbidden") {
			fail("Error from server (Forbidden)")
		}
		f.store(args[2], configMap{})
	case strings.HasPrefix(line, "get -o json configmap "):
		cm, ok := f.load(args[4])
		if !ok {
			fail("Error from server (NotFound)")
		}
		_ = json.NewEncoder(os.Stdout).Encode(cm)
	case strings.HasPrefix(line, "patch configmap "):
		f.patch(args[2], args[3], args[5])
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
		f.set("shop", string(other))
	}
	if name == kube.DeploysState && f.flagged("lose") {
		f.unflag("lose")
		fail("net/http: request canceled while awaiting headers")
	}
}
