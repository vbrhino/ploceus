package people

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

type stored struct {
	Kind    string // the value of the label; empty: no label
	Version int
	Data    map[string]string
}

// cluster is what the fake kubectl keeps between its calls.
type cluster struct {
	Objects     map[string]stored
	NoNamespace bool
	Broken      string // reading or asking the time fails: "get", "clock" or "values"
	Writes      int
	Fail        map[int]string            // the nth write fails with this
	Meanwhile   map[int]map[string]stored // somebody else's objects, there just before the nth write
	Hold        string                    // a call of this kind waits until the test lets it go: a verb, or what is created
	// The accounts of the namespace, each with its number: one that comes back is another. Removing and making them isn't
	// counted in Writes.
	Accounts      map[string]int
	Made          int  // accounts ever
	Races         bool // somebody else makes an account just before it is made
	DeletionsFail int  // so many removals of an account fail
	TokenFails    string
	TokenSays     string            // the answer of create token in place of a key   // create token answers this
	Used          []string          // environments of team blue
	Going         []string          // those of them that are being deleted
	Appear        []string          // made in team blue with the first write
	Persons       map[string]string // of those in Used: the key of the person
	Shut          []string          // those of them that are closed
	Values        map[string]string // what the values of the chart give; nil: there is no such object
	// Every environment, by name: the key of its person and its team.
	Environments map[string][2]string
}

// The test binary is the fake: linked as kubectl, helm or docker.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "kubectl":
		kubetest.EndsWithin(2 * time.Minute)
		os.Exit(fakeKubectl(os.Getenv("FAKE_CLUSTER"), os.Args[1:]))
	case "helm", "docker":
		kubetest.EndsWithin(2 * time.Minute)
		os.Exit(1)
	}
	os.Exit(kubetest.Run(m))
}

func load(dir string) (c cluster) {
	raw, err := os.ReadFile(filepath.Join(dir, "state"))
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err != nil {
		panic(err)
	}
	return c
}

func save(dir string, c cluster) {
	raw, err := json.Marshal(c)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "state"), raw, 0o600)
	}
	if err != nil {
		panic(err)
	}
}

// fake puts a cluster with these objects on the PATH.
func fake(t *testing.T, c cluster) (k kube.Cluster, state func() cluster, calls func() string) {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kubectl", "helm", "docker"} {
		if err := os.Symlink(self, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if c.Objects == nil {
		c.Objects = map[string]stored{}
	}
	save(dir, c)
	t.Setenv("FAKE_CLUSTER", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	// The server opens the cluster as itself to see the environments; there are none.
	t.Setenv("PLOCEUS_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "admin.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return kube.Cluster{}, func() cluster { return load(dir) },
		func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
}

// wait says that a call is here, and keeps it until the test says go.
func wait(dir, say, until string) {
	if err := os.WriteFile(filepath.Join(dir, say), nil, 0o600); err != nil {
		panic(err)
	}
	for range 3000 { // half a minute: a test that failed leaves no process behind for good
		if _, err := os.Stat(filepath.Join(dir, until)); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// held returns once a write is held, with what lets it go.
func held(t *testing.T) (release func()) {
	t.Helper()
	dir := os.Getenv("FAKE_CLUSTER")
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "holding")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no write is held")
		}
	}
	return func() {
		if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// account is what kubectl does with the accounts and their tokens.
func (c cluster) account(dir string, args []string) (int, bool) {
	all := strings.Join(args, " ")
	const raw = "delete --raw /api/v1/namespaces/" + Namespace + "/serviceaccounts/"
	switch {
	case strings.HasPrefix(all, raw):
		name := strings.TrimPrefix(all, raw)
		if c.DeletionsFail > 0 {
			c.DeletionsFail--
			save(dir, c)
			return refuse("InternalError", "no removal"), true
		}
		if _, is := c.Accounts[name]; !is {
			return refuse("NotFound", `serviceaccounts "`+name+`" not found`), true
		}
		delete(c.Accounts, name)
	case strings.HasPrefix(all, "create serviceaccount "):
		_, is := c.Accounts[args[2]]
		if is || c.Races {
			if !is { // somebody else was first
				c.Accounts = map[string]int{args[2]: 1}
				c.Made++
				save(dir, c)
			}
			return fail(`error: failed to create serviceaccount: serviceaccounts "` + args[2] + `" already exists`), true
		}
		if c.Accounts == nil {
			c.Accounts = map[string]int{}
		}
		c.Made++
		c.Accounts[args[2]] = c.Made
	case strings.HasPrefix(all, "create token "):
		if strings.Join(args[3:], " ") != "--duration=1h -o json" {
			return refuse("Forbidden", "not a key of an hour: "+all), true
		}
		if c.TokenFails != "" {
			return fail(c.TokenFails), true
		}
		number, is := c.Accounts[args[2]]
		if !is {
			return fail(`error: failed to create token: serviceaccounts "` + args[2] + `" not found`), true
		}
		if c.TokenSays != "" {
			fmt.Print(c.TokenSays)
			return 0, true
		}
		fmt.Printf(`{"spec":{"expirationSeconds":3600},"status":{"token":"KEY-%s-%d"}}`, args[2], number)
	default:
		return 0, false
	}
	save(dir, c)
	return 0, true
}

// fail is what kubectl says in its own words.
func fail(why string) int {
	fmt.Fprintln(os.Stderr, why)
	return 1
}

// refuse is what kubectl says when it hands on the answer of the server.
func refuse(reason, text string) int {
	fmt.Fprintf(os.Stderr, "Error from server (%s): %s\n", reason, text)
	return 1
}

func fakeKubectl(dir string, args []string) int {
	log, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	// A patch on stdin is logged as if it were an argument, so that a test reads it in the calls.
	if i := slices.Index(args, "--patch-file=/dev/stdin"); i >= 0 {
		body, _ := io.ReadAll(os.Stdin)
		args = slices.Replace(args, i, i+1, "-p", string(body))
	}
	// So is the object that is made: what stands on it is part of what a test looks at.
	var made []byte
	if i := slices.Index(args, "-f"); i >= 0 && len(args) > 2 && args[2] == "create" {
		made, _ = io.ReadAll(os.Stdin)
		args = slices.Replace(args, i, i+2, "-f", string(made))
	}
	fmt.Fprintln(log, strings.Join(args, " "))
	log.Close()
	all := " " + strings.Join(args, " ")
	broken := load(dir).Broken
	if strings.Contains(all, "ploceus-clock") {
		if broken == "clock" {
			return refuse("InternalError", "no time")
		}
		fmt.Print("2001-02-03T04:05:06Z")
		return 0
	}
	if strings.Contains(all, " config view ") {
		fmt.Print("https://127.0.0.1:1")
		return 0
	}
	if strings.HasSuffix(all, " get -o json namespaces -l "+kube.EnvLabel+"=true") {
		c := load(dir)
		if c.Broken == "namespaces" {
			return refuse("InternalError", "no namespaces")
		}
		items := []any{}
		for _, name := range slices.Sorted(maps.Keys(c.Environments)) {
			labels := map[string]string{kube.EnvLabel: "true", kube.PersonLabel: c.Environments[name][0], kube.TeamLabel: c.Environments[name][1]}
			items = append(items, map[string]any{"metadata": map[string]any{"name": name, "labels": labels}})
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"items": items})
		return 0
	}
	if team, is := strings.CutPrefix(all, " get -o json namespaces -l "+kube.TeamLabel+"="); is {
		c := load(dir)
		if c.Broken == "namespaces" {
			return refuse("InternalError", "no namespaces")
		}
		items := []any{}
		if team != "blue" {
			c.Used = nil
		}
		if team == "blue" && c.Writes > 0 {
			c.Used = append(c.Used, c.Appear...)
		}
		for _, name := range c.Used { // one that is being deleted is still there
			labels := map[string]string{"ploceus.dev/env": "true", "ploceus.dev/team": "blue", "ploceus.dev/person": c.Persons[name]}
			if slices.Contains(c.Shut, name) {
				labels["ploceus.dev/closed"] = "clean"
			}
			meta := map[string]any{"name": name, "labels": labels}
			if slices.Contains(c.Going, name) {
				meta["deletionTimestamp"] = "2001-02-03T04:05:06Z"
			}
			items = append(items, map[string]any{"metadata": meta})
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"items": items})
		return 0
	}
	if strings.HasSuffix(all, " -n ploceus-system get -o json configmap ploceus-defaults") {
		c := load(dir)
		switch {
		case c.Broken == "values":
			return refuse("InternalError", "MARK: no values")
		case c.Values == nil:
			return refuse("NotFound", `configmaps "ploceus-defaults" not found`)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"data": c.Values})
		return 0
	}
	if !strings.HasPrefix(all, " -n "+Namespace+" ") {
		return refuse("Forbidden", "not the namespace of people: "+all)
	}
	if h := load(dir).Hold; h != "" && (args[2] == h || args[3] == h) {
		wait(dir, "holding", "release")
	}
	c := load(dir)
	if code, is := c.account(dir, args[2:]); is {
		return code
	}
	switch args[2] {
	case "get":
		// The label is what keeps other ConfigMaps of the namespace out of the list.
		if !strings.HasSuffix(all, " get -o json configmaps -l "+label) {
			return refuse("Forbidden", "not the people: "+all)
		}
		if broken == "get" {
			return refuse("InternalError", "no list")
		}
		items := []any{}
		for _, name := range slices.Sorted(maps.Keys(c.Objects)) {
			if o := c.Objects[name]; o.Kind != "" {
				items = append(items, map[string]any{"data": o.Data, "metadata": map[string]any{
					"name": name, "resourceVersion": strconv.Itoa(o.Version), "labels": map[string]string{label: o.Kind}}})
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"items": items})
		return 0
	case "create", "patch", "delete":
		c.Writes++
		maps.Copy(c.Objects, c.Meanwhile[c.Writes])
		if why := c.Fail[c.Writes]; why != "" {
			save(dir, c)
			fmt.Fprintln(os.Stderr, why)
			return 1
		}
		if args[2] == "delete" {
			// Without a precondition the API server removes whatever is there by then.
			var options struct {
				Preconditions struct{ ResourceVersion string }
			}
			name, raw := strings.CutPrefix(all, " -n "+Namespace+" delete --raw /api/v1/namespaces/"+Namespace+"/configmaps/")
			name, stdin := strings.CutSuffix(name, " -f -")
			if !raw || !stdin || json.NewDecoder(os.Stdin).Decode(&options) != nil || options.Preconditions.ResourceVersion == "" {
				save(dir, c)
				return refuse("Forbidden", "not a removal of what was read: "+all)
			}
			save(dir, c)
			o, is := c.Objects[name]
			if !is {
				return refuse("NotFound", name)
			}
			if options.Preconditions.ResourceVersion != strconv.Itoa(o.Version) {
				return refuse("Conflict", "the object has been modified")
			}
			delete(c.Objects, name)
			save(dir, c)
			return 0
		}
		var change struct {
			Metadata struct {
				Name, ResourceVersion string
				Labels                map[string]string
			}
			Data map[string]*string
		}
		var raw []byte
		if args[2] == "create" {
			raw = made
		} else {
			raw = []byte(args[len(args)-1])
		}
		if err := json.Unmarshal(raw, &change); err != nil {
			panic(err)
		}
		if args[2] == "create" {
			save(dir, c)
			if c.NoNamespace {
				return refuse("NotFound", `namespaces "`+Namespace+`" not found`)
			}
			name := change.Metadata.Name
			if _, is := c.Objects[name]; is {
				return refuse("AlreadyExists", name)
			}
			data := map[string]string{}
			for field, value := range change.Data {
				data[field] = *value
			}
			c.Objects[name] = stored{change.Metadata.Labels[label], 1, data}
		} else {
			name := args[4]
			o, is := c.Objects[name]
			save(dir, c)
			if !is {
				return refuse("NotFound", name)
			}
			// Without a resourceVersion the API server takes a patch as it comes.
			if v := change.Metadata.ResourceVersion; v != "" && v != strconv.Itoa(o.Version) {
				return refuse("Conflict", "the object has been modified")
			}
			if o.Data == nil {
				o.Data = map[string]string{}
			}
			for field, value := range change.Data {
				if value == nil {
					delete(o.Data, field)
				} else {
					o.Data[field] = *value
				}
			}
			o.Version++
			c.Objects[name] = o
		}
		save(dir, c)
		return 0
	}
	return refuse("Forbidden", "not expected: "+all)
}

// busy says whether the lock is taken.
func busy(q *queue) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.taken
}
