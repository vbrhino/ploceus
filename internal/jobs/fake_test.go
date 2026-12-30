package jobs

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// The test binary is the kubectl of these tests: it keeps objects in files and answers by name and by label.
func TestMain(m *testing.M) {
	if dir := os.Getenv("JOBS_FAKE"); dir != "" {
		kubetest.EndsWithin(2 * time.Minute)
		if err := kubectl(dir, os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(kubetest.Run(m))
}

type stored = map[string]any

func meta(o stored) stored { m, _ := o["metadata"].(stored); return m }

func kindOf(word string) string {
	all := map[string]string{"namespace": "Namespace", "namespaces": "Namespace", "job": "Job", "jobs": "Job", "serviceaccount": "ServiceAccount",
		"serviceaccounts": "ServiceAccount", "rolebinding": "RoleBinding", "configmap": "ConfigMap", "pods": "Pod", "deployments,statefulsets": "Deployment"}
	return all[word]
}

func file(dir, kind, ns, name string) string {
	if kind == "Namespace" {
		ns = ""
	}
	return filepath.Join(dir, "objects", kind+"_"+ns+"_"+name)
}

func load(path string) (o stored, err error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(raw, &o)
	}
	return o, err
}

func save(path string, o stored) error {
	raw, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func selected(o stored, selector string) bool {
	name, value, exact := strings.Cut(selector, "=")
	labels, _ := meta(o)["labels"].(stored)
	got, there := labels[name]
	return there && (!exact || got == value)
}

func kubectl(dir string, args []string) error {
	log, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	args = slices.DeleteFunc(args, func(a string) bool { return strings.HasPrefix(a, "--request-timeout") })
	ns := ""
	if args[0] == "-n" {
		ns, args = args[1], args[2:]
	}
	fmt.Fprintln(log, ns+": "+strings.Join(args, " "))
	if broken := os.Getenv("JOBS_BROKEN"); broken != "" && strings.Contains(strings.Join(args, " "), broken) {
		return fmt.Errorf("broken")
	}
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 {
			return args[i+1]
		}
		return ""
	}
	all := func(kind string) (paths []string, objects []stored) {
		found, _ := filepath.Glob(file(dir, kind, ns, "*"))
		for _, path := range found {
			o, err := load(path)
			if err == nil && (flag("-l") == "" || selected(o, flag("-l"))) {
				paths, objects = append(paths, path), append(objects, o)
			}
		}
		return paths, objects
	}
	switch args[0] {
	case "get":
		if args[1] == "-o" { // get -o json <kind> [name]
			if len(args) > 4 && args[4] != "-l" {
				o, err := load(file(dir, kindOf(args[3]), ns, args[4]))
				if err != nil {
					return fmt.Errorf("Error from server (NotFound): %s", args[4])
				}
				return json.NewEncoder(os.Stdout).Encode(o)
			}
			_, objects := all(kindOf(args[3]))
			return json.NewEncoder(os.Stdout).Encode(stored{"items": objects})
		}
		_, err := load(file(dir, kindOf(args[1]), ns, args[2]))
		return err
	case "create":
		var o stored
		if args[1] == "configmap" {
			o = stored{"kind": "ConfigMap", "metadata": stored{"name": args[2], "resourceVersion": "1"}}
		} else {
			raw, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &o); err != nil {
				return err
			}
		}
		path := file(dir, o["kind"].(string), ns, meta(o)["name"].(string))
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("Error from server (AlreadyExists): already exists")
		}
		if o["kind"] == "Job" { // as Kubernetes does: its own UID for each, and a version that every change moves on
			meta(o)["uid"], meta(o)["resourceVersion"] = strconv.FormatInt(time.Now().UnixNano(), 36), strconv.FormatInt(time.Now().UnixNano(), 10) // versions never repeat
		}
		if err := save(path, o); err != nil {
			return err
		}
		if lose := os.Getenv("JOBS_LOSE"); lose != "" && strings.HasSuffix(lose, "#"+strings.ToLower(o["kind"].(string))) {
			return fmt.Errorf("net/http: request canceled while awaiting headers")
		}
		return nil
	case "exec":
		return nil
	case "logs":
		fmt.Println("of", args[1])
		return nil
	case "patch":
		// As the API server refuses the server in a closed environment.
		n, err := load(file(dir, "Namespace", "", ns))
		if args[1] == "configmap" && args[2] != kube.Activity && err == nil && selected(n, kube.ClosedLabel) {
			return fmt.Errorf("The configmaps %q is invalid: : ValidatingAdmissionPolicy 'ploceus-closed' with binding 'ploceus-closed' denied request: the environment is closed", args[2])
		}
		return patch(file(dir, kindOf(args[1]), ns, args[2]), flag("-p"))
	case "delete":
		if args[1] == "--raw" {
			return deleteRaw(file(dir, "Job", "ploceus-builds", path.Base(args[2])))
		}
		if args[1] != "namespace" && args[2] != "-l" {
			return os.Remove(file(dir, kindOf(args[1]), ns, args[2]))
		}
		paths, _ := all(kindOf(args[1]))
		for _, path := range paths {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("unknown: %v", args)
}

// deleteRaw removes a Job only while it has the UID that the options name, and only when its pods go with it.
func deleteRaw(path string) error {
	var options struct {
		PropagationPolicy string
		Preconditions     struct{ UID string }
	}
	if err := json.NewDecoder(os.Stdin).Decode(&options); err != nil {
		return err
	}
	o, err := load(path)
	switch {
	case err != nil:
		return fmt.Errorf("Error from server (NotFound): no such job")
	case meta(o)["uid"] != options.Preconditions.UID:
		return fmt.Errorf("Error from server (Conflict): Precondition failed: UID in precondition")
	case options.PropagationPolicy != "Background":
		return fmt.Errorf("the pod of the job would be left behind")
	}
	return os.Remove(path)
}

// patch does a merge of objects, and a test with a replace of data.
func patch(at, change string) error {
	o, err := load(at)
	if err != nil {
		return fmt.Errorf("Error from server (NotFound): %w", err)
	}
	data, _ := o["data"].(stored)
	if data == nil {
		data = stored{}
	}
	var ops []struct{ Op, Path, Value string }
	if json.Unmarshal([]byte(change), &ops) == nil {
		for _, op := range ops {
			key := strings.TrimPrefix(op.Path, "/data/")
			if op.Op == "test" && data[key] != op.Value {
				return fmt.Errorf("test failed")
			}
			if op.Op == "replace" {
				data[key] = op.Value
			}
		}
		o["data"] = data
		return save(at, o)
	}
	var merged stored
	if err := json.Unmarshal([]byte(change), &merged); err != nil {
		return err
	}
	if version, ok := meta(o)["resourceVersion"].(string); ok && meta(o)["uid"] != nil {
		if asked, named := meta(merged)["resourceVersion"]; named && asked != version {
			return fmt.Errorf("Error from server (Conflict): the object has been modified")
		}
		n, err := strconv.Atoi(version)
		if err != nil {
			return err
		}
		merge(merged, stored{"metadata": stored{"resourceVersion": strconv.Itoa(n + 1)}})
	}
	merge(o, merged)
	return save(at, o)
}

func merge(into, from stored) {
	for k, v := range from {
		inner, isObject := v.(stored)
		if old, ok := into[k].(stored); ok && isObject {
			merge(old, inner)
		} else {
			into[k] = v
		}
	}
}

// cluster is a fake cluster in a folder.
type cluster struct {
	t   *testing.T
	dir string
}

func fake(t *testing.T) cluster {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nJOBS_FAKE='" + dir + "' exec '" + self + "' \"$@\"\n"
	if err := os.Mkdir(filepath.Join(dir, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return cluster{t, dir}
}

func (c cluster) put(kind, ns, name string, o stored) {
	c.t.Helper()
	if meta(o) == nil {
		o["metadata"] = stored{}
	}
	o["kind"], meta(o)["name"] = kind, name
	if err := save(file(c.dir, kind, ns, name), o); err != nil {
		c.t.Fatal(err)
	}
}

func (c cluster) get(kind, ns, name string) stored {
	o, _ := load(file(c.dir, kind, ns, name))
	return o
}

// names of the objects of a kind.
func (c cluster) names(kind, ns string) (names []string) {
	found, _ := filepath.Glob(file(c.dir, kind, ns, "*"))
	for _, path := range found {
		names = append(names, path[strings.LastIndex(path, "_")+1:])
	}
	return names
}

func (c cluster) calls() string {
	raw, _ := os.ReadFile(filepath.Join(c.dir, "calls"))
	_ = os.Remove(filepath.Join(c.dir, "calls"))
	return string(raw)
}

// environment makes the environment demo with the given UID, as a new one has its records.
func (c cluster) environment(uid string) {
	c.put("Namespace", "", "demo", stored{"metadata": stored{"uid": uid, "labels": stored{"ploceus.dev/env": "true"}}})
	c.put("ConfigMap", "demo", "ploceus-repos", stored{})
	c.put("ConfigMap", "demo", "ploceus-deploys", stored{"metadata": stored{"resourceVersion": "1"}})
}

func (c cluster) entry(repo string) string {
	data, _ := c.get("ConfigMap", "demo", "ploceus-deploys")["data"].(stored)
	entry, _ := data[repo].(string)
	return entry
}
