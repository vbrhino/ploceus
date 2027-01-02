package kubetest

// A cluster that keeps state, behind a kubectl that is the test binary itself: it sends its call here.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const fakeCluster = "PLOCEUS_FAKE_CLUSTER"

type call struct {
	Args  []string
	Stdin []byte
}

type answer struct {
	Out, Err string
}

// asKubectl sends this call to the cluster of the test and gives its answer.
func asKubectl(url string) int {
	stdin, _ := io.ReadAll(os.Stdin)
	raw, _ := json.Marshal(call{os.Args[1:], stdin})
	res, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer res.Body.Close()
	var a answer
	if err := json.NewDecoder(res.Body).Decode(&a); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprint(os.Stdout, a.Out)
	if a.Err != "" {
		fmt.Fprintln(os.Stderr, a.Err)
		return 1
	}
	return 0
}

// Object is a Namespace or a ConfigMap as the fake holds it. Data and Immutable are those of a ConfigMap.
type Object struct {
	UID, Version, Created string
	Labels, Annotations   map[string]string
	Data                  map[string]string
	Immutable, Deleting   bool
}

// Cluster is a fake that keeps state. What a test reads or writes of it goes through its methods.
type Cluster struct {
	mu         sync.Mutex
	before     func(args string) string
	after      func(args string) string
	events     map[string][]any // by namespace
	ahead      time.Duration
	namespaces map[string]*Object
	records    map[string]*Object // by "<namespace>/<name>"
	workloads  string
	jobs, pods shelf // Jobs and their pods, by namespace and name
	claims     shelf // volume claims, by namespace and name
	ingresses  shelf // Ingresses and Services, by namespace and name
	services   shelf
	logs       map[string]string // by "<namespace>/<pod>/<container>"
	refused    string            // why pods are refused, as with a quota
	handler    func(e Exec) int  // what kubectl exec asks of a pod
	cut, cutIn *broken           // the next exec whose line goes, of output and of input
	conns      map[net.Conn]struct{}
	calls      []string
	last       int
}

// Fake puts a kubectl on the PATH that answers from a cluster without anything in it, as seen from a pod.
func Fake(t *testing.T) *Cluster {
	t.Helper()
	c := &Cluster{namespaces: map[string]*Object{}, records: map[string]*Object{},
		jobs: shelf{}, pods: shelf{}, claims: shelf{}, ingresses: shelf{}, services: shelf{},
		events: map[string][]any{}, logs: map[string]string{}, conns: map[net.Conn]struct{}{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in call
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(c.serve(in))
	}))
	t.Cleanup(server.Close)
	// An exec is no call with an answer: it gets a connection of its own, so that its streams go as they come.
	line, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = line.Close()
		c.closeExecs()
	})
	go func() { _ = Accept(line, c.serveExec) }()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" + fakeCluster + "='" + server.URL + "' " + fakeExec + "='" + line.Addr().String() + "' exec '" + self + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv(kube.PodKubeconfig, "")
	return c
}

// Before has do run ahead of every call from here on, outside the lock, so it may call the cluster itself. What it
// returns is the error of the call, which then changes nothing. What do wrote can be read after another method.
func (c *Cluster) Before(do func(args string) string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.before = do
}

// After has do run when a call from here on has done its work. What it returns is the error of that call all the same,
// as when an answer gets lost on its way.
func (c *Cluster) After(do func(args string) string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.after = do
}

// Events are those of a namespace, as kubectl gives them.
func (c *Cluster) Events(ns string, events ...map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events[ns] = nil
	for _, e := range events {
		c.events[ns] = append(c.events[ns], e)
	}
}

// Ahead sets how far the clock of the cluster is ahead of ours.
func (c *Cluster) Ahead(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ahead = by
}

func (c *Cluster) next() string {
	c.last++
	return strconv.Itoa(c.last)
}

// Environment makes one anew, of that age, with a record of these data; nil data: without a record.
func (c *Cluster) Environment(name string, age time.Duration, data map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.namespaces[name] = &Object{UID: "n" + c.next(), Version: c.next(), Created: Stamp(time.Now().Add(-age)),
		Labels: map[string]string{kube.EnvLabel: "true"}, Annotations: Aged(nil, nil).Metadata.Annotations}
	delete(c.records, name+"/"+kube.Activity)
	if data != nil {
		c.records[name+"/"+kube.Activity] = &Object{UID: "c" + c.next(), Version: c.next(), Data: maps.Clone(data)}
	}
}

// Workloads is the list of Deployments and StatefulSets that every namespace answers with.
func (c *Cluster) Workloads(list string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workloads = list
}

// Ingress is one as a test writes it, with the name, UID and resourceVersion that the fake adds where they are missing.
func (c *Cluster) Ingress(ns string, o map[string]any) { c.putObject(ns, o, c.ingresses, "i") }

// Service is one as a test writes it.
func (c *Cluster) Service(ns string, o map[string]any) { c.putObject(ns, o, c.services, "s") }

func (c *Cluster) putObject(ns string, o map[string]any, to shelf, uid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	meta := above(o, "metadata")
	name := said(o, "metadata", "name")
	if name == "" {
		name = c.next()
		meta["name"] = name
	}
	meta["namespace"] = ns
	if meta["uid"] == nil {
		meta["uid"] = uid + c.next()
	}
	if meta["resourceVersion"] == nil {
		meta["resourceVersion"] = c.next()
	}
	to.put(ns, name, o)
}

// IngressObject is one as the cluster has it, nil when there is none.
func (c *Cluster) IngressObject(ns, name string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ingresses.of(ns, name)
}

// ServiceObject is one as the cluster has it, nil when there is none.
func (c *Cluster) ServiceObject(ns, name string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.services.of(ns, name)
}

// Namespace is a copy, nil when there is none.
func (c *Cluster) Namespace(name string) *Object { return c.copyOf(c.namespaces, name) }

// Put makes a ConfigMap, or gives one these data in place of its own.
func (c *Cluster) Put(ns, name string, data map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records[ns+"/"+name] = &Object{UID: "c" + c.next(), Version: c.next(), Data: maps.Clone(data)}
}

// ConfigMap is a copy of one, nil when there is none.
func (c *Cluster) ConfigMap(ns, name string) *Object { return c.copyOf(c.records, ns+"/"+name) }

// Record is a copy of the activity record of a namespace, nil when there is none.
func (c *Cluster) Record(ns string) *Object { return c.copyOf(c.records, ns+"/"+kube.Activity) }

func (c *Cluster) copyOf(all map[string]*Object, key string) *Object {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := all[key]
	if o == nil {
		return nil
	}
	copied := *o
	copied.Labels, copied.Annotations, copied.Data = maps.Clone(o.Labels), maps.Clone(o.Annotations), maps.Clone(o.Data)
	return &copied
}

// Change edits a namespace or, with a name, a ConfigMap of it, as a cluster admin who may do anything would.
func (c *Cluster) Change(ns, record string, edit func(*Object)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.namespaces[ns]
	if record != "" {
		o = c.records[ns+"/"+record]
	}
	if o != nil {
		edit(o)
		o.Version = c.next()
	}
}

// Calls are those so far, and Writes those of them that write.
func (c *Cluster) Calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func (c *Cluster) Writes() (writes []string) {
	for _, said := range c.Calls() {
		if !strings.Contains(said, "get -o json") && !strings.Contains(said, "--dry-run") {
			writes = append(writes, said)
		}
	}
	return writes
}

const (
	conflict = "Error from server (Conflict): the object has been modified"
	fixed    = "The ConfigMap is invalid: data: Forbidden: field is immutable when `immutable` is set"
)

func notFound(kind, name string) answer {
	return answer{Err: fmt.Sprintf("Error from server (NotFound): %s %q not found", kind, name)}
}

func encode(v any) answer {
	raw, _ := json.Marshal(v)
	return answer{Out: string(raw)}
}

func object(name, ns string, o *Object) map[string]any {
	meta := map[string]any{"name": name, "namespace": ns, "uid": o.UID, "resourceVersion": o.Version, "creationTimestamp": o.Created,
		"labels": o.Labels, "annotations": o.Annotations}
	if o.Deleting {
		meta["deletionTimestamp"] = Stamp(time.Now())
	}
	return map[string]any{"metadata": meta, "data": o.Data, "immutable": o.Immutable}
}

func (c *Cluster) serve(in call) answer {
	said := strings.Join(in.Args, " ")
	c.mu.Lock()
	c.calls = append(c.calls, said)
	before, after, refused := c.before, c.after, ""
	c.mu.Unlock()
	if before != nil {
		refused = before(said)
	}
	if refused != "" {
		return answer{Err: refused}
	}
	a := c.answered(in)
	if after != nil {
		if lost := after(said); lost != "" {
			return answer{Err: lost}
		}
	}
	return a
}

func (c *Cluster) answered(in call) answer {
	c.mu.Lock()
	defer c.mu.Unlock()
	ns, args := "", in.Args
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "-n" {
			ns, args = args[1], args[2:]
		} else {
			args = args[1:]
		}
	}
	switch {
	// As "ploceus logs" asks for the Job of a run.
	case len(args) == 5 && args[0] == "get" && args[1] == "job" && args[3] == "-o" && marks(under(c.jobs.of(ns, args[2]), "metadata"), "labels")[kube.RunLabel] != "":
		return c.get(ns, args[1:3])
	case len(args) > 3 && args[0] == "get":
		return c.get(ns, args[3:])
	case len(args) > 4 && args[0] == "patch":
		return c.patched(ns, args[1:], in.Stdin)
	case len(args) > 2 && args[0] == "replace" && args[1] == "-f":
		return c.replace(ns, in.Stdin)
	case len(args) > 1 && args[0] == "delete":
		return c.deleted(ns, args, in.Stdin)
	case len(args) > 2 && args[0] == "create" && args[1] == "configmap":
		return c.create(ns, args[2], args[3:])
	case len(args) > 2 && (args[0] == "create" || args[0] == "apply") && args[1] == "-f":
		return c.make(ns, args[0] == "apply", in.Stdin, slices.Contains(args, "json"))
	case len(args) > 1 && args[0] == "logs":
		return c.log(ns, args)
	}
	return answer{}
}

// deleted answers what kubectl delete asks, by a path or by a kind and a name.
func (c *Cluster) deleted(ns string, args []string, stdin []byte) answer {
	switch {
	case len(args) > 2 && args[1] == "--raw":
		return c.delete(args[2], stdin)
	case len(args) > 2 && args[1] == "namespace":
		return c.delete("/api/v1/namespaces/"+args[2], nil)
	case len(args) > 2 && (args[1] == "ingress" || args[1] == "ingresses"):
		return c.dropIngress(ns, args[2], slices.Contains(args, "--ignore-not-found"))
	}
	return answer{}
}

// objects answers a get of Ingresses or Services: one by name, or every one of the namespaces asked for.
func (c *Cluster) objects(ns string, args []string, all shelf, kind string) answer {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if o := all.of(ns, args[0]); o != nil {
			return encode(o)
		}
		return notFound(kind, args[0])
	}
	from := []string{ns}
	if ns == "" || slices.Contains(args, "-A") || slices.Contains(args, "--all-namespaces") {
		from = slices.Sorted(maps.Keys(c.namespaces))
	}
	found := []any{}
	for _, name := range from {
		for _, o := range all.in(name) {
			found = append(found, o)
		}
	}
	return items(found)
}

func (c *Cluster) get(ns string, args []string) answer {
	switch args[0] {
	case "job", "jobs", "pod", "pods", "jobs,pods":
		return c.read(ns, args)
	case "persistentvolumeclaim", "persistentvolumeclaims":
		return c.claimed(ns, args)
	case "events":
		return items(slices.Concat([]any{}, c.events[ns]))
	case "namespaces":
		all := []any{}
		for _, name := range slices.Sorted(maps.Keys(c.namespaces)) {
			o := object(name, "", c.namespaces[name])
			if holds(o, wanted(args[1:])) {
				all = append(all, o)
			}
		}
		return items(all)
	case "namespace":
		if o := c.namespaces[args[1]]; o != nil {
			return encode(object(args[1], "", o))
		}
		return notFound("namespaces", args[1])
	case "configmap":
		if o := c.records[ns+"/"+args[1]]; o != nil {
			return encode(object(args[1], ns, o))
		}
		return notFound("configmaps", args[1])
	case "configmaps":
		all := []any{}
		for _, key := range slices.Sorted(maps.Keys(c.records)) {
			of, name, _ := strings.Cut(key, "/")
			all = append(all, object(name, of, c.records[key]))
		}
		return items(all)
	case "ingress", "ingresses", "ingresses.networking.k8s.io":
		return c.objects(ns, args[1:], c.ingresses, "ingresses")
	case "service", "services":
		return c.objects(ns, args[1:], c.services, "services")
	case "deployments,statefulsets":
		if c.workloads != "" {
			return answer{Out: c.workloads}
		}
	}
	return items([]any{})
}

// patched answers a patch: of an object by its name, or by its manifest on stdin.
func (c *Cluster) patched(ns string, args []string, stdin []byte) answer {
	if args[0] == "-f" {
		return c.patchGiven(ns, args[len(args)-1], stdin)
	}
	a := c.patch(ns, args[0], args[1], args[len(args)-1])
	if a.Err == "" && slices.Contains(args, "json") && args[0] == "configmap" {
		return encode(object(args[1], ns, c.records[ns+"/"+args[1]]))
	}
	return a
}

func (c *Cluster) patch(ns, kind, name, patch string) answer {
	if kind == "job" {
		return c.patchJob(ns, name, patch)
	}
	var o *Object
	switch kind {
	case "configmap":
		o = c.records[ns+"/"+name]
	case "namespace":
		o = c.namespaces[name]
	default:
		return answer{}
	}
	if o == nil {
		return notFound(kind+"s", name)
	}
	var p struct {
		Metadata struct {
			ResourceVersion     string
			Labels, Annotations map[string]*string
		}
		Data      map[string]*string
		Immutable *bool
	}
	if err := json.Unmarshal([]byte(patch), &p); err != nil {
		return answer{Err: err.Error()}
	}
	if v := p.Metadata.ResourceVersion; v != "" && v != o.Version {
		return answer{Err: conflict}
	}
	merge := func(to map[string]string, from map[string]*string) (map[string]string, bool) {
		merged := maps.Clone(to)
		if merged == nil {
			merged = map[string]string{}
		}
		for key, value := range from {
			if value == nil {
				delete(merged, key)
			} else {
				merged[key] = *value
			}
		}
		return merged, !maps.Equal(merged, to)
	}
	data, changed := merge(o.Data, p.Data)
	immutable := o.Immutable
	if p.Immutable != nil {
		immutable = *p.Immutable
	}
	if o.Immutable && (changed || !immutable) {
		return answer{Err: fixed}
	}
	labels, relabelled := merge(o.Labels, p.Metadata.Labels)
	annotations, annotated := merge(o.Annotations, p.Metadata.Annotations)
	if changed || relabelled || annotated || immutable != o.Immutable { // a patch that changes nothing passes
		o.Data, o.Labels, o.Annotations, o.Immutable, o.Version = data, labels, annotations, immutable, c.next()
	}
	return answer{}
}

func (c *Cluster) delete(path string, stdin []byte) answer {
	kind, ns, name := where(path)
	switch kind {
	case "jobs":
		return c.dropJob(ns, name, stdin)
	case "pods":
		return c.dropPod(ns, name, stdin)
	case "persistentvolumeclaims":
		return c.dropClaim(ns, name, stdin)
	case "namespaces":
		return c.dropNamespace(ns, stdin)
	case "configmaps":
		return c.dropRecord(ns, name, stdin)
	case "ingresses":
		return c.dropIngress(ns, name, false)
	}
	return notFound(kind, name)
}

// dropNamespace takes an environment away, and every record of it.
func (c *Cluster) dropNamespace(ns string, stdin []byte) answer {
	o := c.namespaces[ns]
	if o == nil {
		return notFound("namespaces", ns)
	}
	if why := prechecked(stdin, o.UID, o.Version); why != "" {
		return answer{Err: why}
	}
	delete(c.namespaces, ns)
	maps.DeleteFunc(c.records, func(k string, _ *Object) bool { return strings.HasPrefix(k, ns+"/") })
	c.jobs.clear(ns)
	c.pods.clear(ns)
	c.claims.clear(ns)
	return answer{}
}

// dropRecord takes a ConfigMap away, and what it owned.
func (c *Cluster) dropRecord(ns, name string, stdin []byte) answer {
	key := ns + "/" + name
	o := c.records[key]
	if o == nil {
		return notFound("configmaps", name)
	}
	if why := prechecked(stdin, o.UID, o.Version); why != "" {
		return answer{Err: why}
	}
	delete(c.records, key)
	c.orphans(ns, o.UID)
	return answer{}
}

// where splits the address of an object into its kind, its namespace and its name.
func where(path string) (kind, ns, name string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		if part != "namespaces" {
			continue
		}
		if i+1 < len(parts) {
			ns = parts[i+1]
		}
		if i+3 < len(parts) {
			kind, name = parts[i+2], parts[i+3]
		}
	}
	if kind == "" {
		kind, name = "namespaces", ns
	}
	return
}

// prechecked says whether the preconditions of a delete answer to that object.
func prechecked(stdin []byte, uid, version string) string {
	var options struct {
		Preconditions struct{ UID, ResourceVersion *string }
	}
	if len(stdin) > 0 {
		if err := json.Unmarshal(stdin, &options); err != nil {
			return err.Error()
		}
	}
	want, v := options.Preconditions.UID, options.Preconditions.ResourceVersion
	if want != nil && *want != uid || v != nil && *v != version {
		return "Error from server (Conflict): Precondition failed"
	}
	return ""
}

func (c *Cluster) create(ns, name string, flags []string) answer {
	if slices.Contains(flags, "--dry-run=server") {
		return answer{Out: Stamp(time.Now().Add(c.ahead))}
	}
	if c.namespaces[ns] == nil {
		return notFound("namespaces", ns)
	}
	if c.records[ns+"/"+name] != nil {
		return answer{Err: fmt.Sprintf("error: failed to create configmap: configmaps %q already exists", name)}
	}
	data := map[string]string{}
	for _, flag := range flags {
		if key, value, ok := strings.Cut(strings.TrimPrefix(flag, "--from-literal="), "="); ok && strings.HasPrefix(flag, "--from-literal=") {
			data[key] = value
		}
	}
	c.records[ns+"/"+name] = &Object{UID: "c" + c.next(), Version: c.next(), Data: data}
	return answer{}
}
