package kubetest

// Jobs, the pods they get and the volume claims: what the start of a run needs. All are kept as they came, as maps, with what
// the API server adds around them, so that a test can read and change them the way kubectl shows them.

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// shelf keeps objects of one kind by namespace and name.
type shelf map[string]map[string]map[string]any

func (s shelf) put(ns, name string, o map[string]any) {
	if s[ns] == nil {
		s[ns] = map[string]map[string]any{}
	}
	s[ns][name] = o
}

func (s shelf) of(ns, name string) map[string]any { return s[ns][name] }

func (s shelf) drop(ns, name string) { delete(s[ns], name) }

func (s shelf) clear(ns string) { delete(s, ns) }

// in are the objects of one namespace, in name order.
func (s shelf) in(ns string) []map[string]any {
	all := make([]map[string]any, 0, len(s[ns]))
	for _, name := range slices.Sorted(maps.Keys(s[ns])) {
		all = append(all, s[ns][name])
	}
	return all
}

// under is the map at these keys of an object, nil when there is none.
func under(o map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		next, ok := o[key].(map[string]any)
		if !ok {
			return nil
		}
		o = next
	}
	return o
}

// above is the map at these keys of an object, making what is missing.
func above(o map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		next, ok := o[key].(map[string]any)
		if !ok {
			next = map[string]any{}
			o[key] = next
		}
		o = next
	}
	return o
}

// said is the string at these keys of an object.
func said(o map[string]any, keys ...string) string {
	if len(keys) == 0 {
		return ""
	}
	s, _ := under(o, keys[:len(keys)-1]...)[keys[len(keys)-1]].(string)
	return s
}

// told is the number at this key of an object: a test writes it as one, the cluster as another.
func told(o map[string]any, key string) int {
	switch v := o[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}

// marks are the labels or annotations of an object, however the test wrote them.
func marks(o map[string]any, key string) map[string]string {
	switch written := o[key].(type) {
	case map[string]string:
		return written
	case map[string]any:
		all := map[string]string{}
		for k, v := range written {
			if s, ok := v.(string); ok {
				all[k] = s
			}
		}
		return all
	}
	return nil
}

// mergeInto is what a patch does to a map of strings: a value sets one, null takes one away.
func mergeInto(to map[string]string, from map[string]*string) map[string]string {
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
	return merged
}

// wanted is the label selector of a get, empty when there is none.
func wanted(args []string) string {
	if i := slices.Index(args, "-l"); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// holds says whether an object answers to a label selector: by a name alone, or by name=value.
func holds(o map[string]any, sel string) bool {
	if sel == "" {
		return true
	}
	key, value, eq := strings.Cut(sel, "=")
	got, has := marks(under(o, "metadata"), "labels")[key]
	return has && (!eq || got == value)
}

// Jobs are those of a namespace, as kubectl gives them. A list by label holds only those that have it. One
// without a UID or a resourceVersion gets one.
func (c *Cluster) Jobs(ns string, jobs ...map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jobs.clear(ns)
	for _, j := range jobs {
		name := said(j, "metadata", "name")
		if name == "" {
			name = c.next()
		}
		if c.jobs.of(ns, name) != nil {
			panic("two Jobs of the name " + name + " in " + ns)
		}
		meta := above(j, "metadata")
		if meta["namespace"] == nil {
			meta["namespace"] = ns
		}
		if meta["uid"] == nil {
			meta["uid"] = "j" + c.next()
		}
		if meta["resourceVersion"] == nil {
			meta["resourceVersion"] = c.next()
		}
		c.jobs.put(ns, name, j)
	}
}

// Pod moves the pod of a Job on: what a test writes there is what the node and the controllers would write.
// A Job of that name without a pod leaves nothing to move.
func (c *Cluster) Pod(ns, job string, edit func(pod map[string]any)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if pod := c.podOf(ns, job); pod != nil {
		edit(pod)
	}
}

// Claims are the volume claims of a namespace, as kubectl gives them. One without a UID gets one.
func (c *Cluster) Claims(ns string, claims ...map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claims.clear(ns)
	for _, claim := range claims {
		meta := above(claim, "metadata")
		if meta["uid"] == nil {
			meta["uid"] = "v" + c.next()
		}
		meta["namespace"] = ns
		c.claims.put(ns, said(claim, "metadata", "name"), claim)
	}
}

// dropClaim takes a volume claim away.
func (c *Cluster) dropClaim(ns, name string, stdin []byte) answer {
	claim := c.claims.of(ns, name)
	if claim == nil {
		return notFound("persistentvolumeclaims", name)
	}
	if why := prechecked(stdin, said(claim, "metadata", "uid"), said(claim, "metadata", "resourceVersion")); why != "" {
		return answer{Err: why}
	}
	c.claims.drop(ns, name)
	return answer{}
}

// orphans takes the claims that the object of this UID owned, which is gone: the cluster's garbage collection.
func (c *Cluster) orphans(ns, uid string) {
	for _, claim := range c.claims.in(ns) {
		if owned(claim, uid) {
			c.claims.drop(ns, said(claim, "metadata", "name"))
		}
	}
}

// claimed answers a get of volume claims, by name or as a list.
func (c *Cluster) claimed(ns string, args []string) answer {
	if args[0] == "persistentvolumeclaim" {
		if one := c.claims.of(ns, named(args)); one != nil {
			return encode(one)
		}
		return notFound("persistentvolumeclaims", named(args))
	}
	all := []any{}
	for _, claim := range c.claims.in(ns) {
		if holds(claim, wanted(args[1:])) {
			all = append(all, claim)
		}
	}
	return items(all)
}

// RefusePods makes the fake make no pod for a Job, as a quota does: `active` of the Job stays 0. `why` is what
// the API server answers when a pod is asked for by hand.
func (c *Cluster) RefusePods(why string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refused = why
}

// Log is what `kubectl logs` gives of one container of a pod.
func (c *Cluster) Log(ns, pod, container, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logs[ns+"/"+pod+"/"+container] = text
}

// read answers a get of Jobs and of pods, apart or in one list.
func (c *Cluster) read(ns string, args []string) answer {
	kinds, sel := args[0], wanted(args[1:])
	if kinds == "job" || kinds == "pod" {
		one, kind := c.pods.of(ns, named(args)), "pods"
		if kinds == "job" {
			one, kind = c.jobs.of(ns, named(args)), "jobs.batch"
		}
		if one == nil {
			return notFound(kind, named(args))
		}
		return encode(one)
	}
	all := []any{}
	from := []string{ns}
	if slices.Contains(args, "-A") {
		from = slices.Sorted(maps.Keys(c.namespaces))
	}
	for _, ns := range from {
		all = append(all, c.listed(ns, kinds, sel)...)
	}
	return items(all)
}

// listed are the Jobs and the pods of one namespace that answer to a selector.
func (c *Cluster) listed(ns, kinds, sel string) (all []any) {
	if strings.Contains(kinds, "jobs") {
		for _, j := range c.jobs.in(ns) {
			if holds(j, sel) {
				all = append(all, with(kinds, "Job", j))
			}
		}
	}
	if strings.Contains(kinds, "pods") {
		for _, p := range c.pods.in(ns) {
			if holds(p, sel) {
				all = append(all, with(kinds, "Pod", p))
			}
		}
	}
	return all
}

// named is the name in a get of one object, empty when it gives none.
func named(args []string) string {
	if len(args) > 1 {
		return args[1]
	}
	return ""
}

// with gives an item its kind when several kinds come in one list; a single kind is left as it came.
func with(kinds, kind string, o map[string]any) map[string]any {
	if !strings.Contains(kinds, ",") {
		return o
	}
	copied := maps.Clone(o)
	copied["kind"] = kind
	return copied
}

// items answers a get with what it found.
func items(all []any) answer { return encode(map[string]any{"items": all}) }

// make keeps what `create -f -` and `apply -f -` bring. What is no object the fake knows, a chart of YAML for
// one, is left alone as it was before.
func (c *Cluster) make(ns string, apply bool, stdin []byte, back bool) answer {
	var o map[string]any
	if err := json.Unmarshal(stdin, &o); err != nil {
		return answer{}
	}
	switch o["kind"] {
	case "Job":
		a := c.stamp(ns, apply, o, c.jobs, "jobs.batch", "j")
		if a.Err == "" {
			c.release(ns, o)
			if back { // with "-o json" kubectl answers what it made
				return encode(o)
			}
		}
		return a
	case "Pod":
		if c.refused != "" {
			return answer{Err: c.refused}
		}
		return c.stamp(ns, apply, o, c.pods, "pods", "p")
	case "Ingress":
		a := c.stamp(ns, apply, o, c.ingresses, "ingresses", "i")
		if a.Err == "" && back {
			return encode(o)
		}
		return a
	case "PersistentVolumeClaim":
		a := c.stamp(ns, apply, o, c.claims, "persistentvolumeclaims", "v")
		if a.Err == "" && back {
			return encode(o)
		}
		return a
	}
	return answer{}
}

// replace takes an object over as it comes, only while it is still the one that was read.
func (c *Cluster) replace(ns string, stdin []byte) answer {
	var o map[string]any
	if err := json.Unmarshal(stdin, &o); err != nil {
		return answer{Err: err.Error()}
	}
	if o["kind"] != "Ingress" {
		return answer{}
	}
	name := said(o, "metadata", "name")
	there := c.ingresses.of(ns, name)
	if there == nil {
		return notFound("ingresses", name)
	}
	if want := said(o, "metadata", "resourceVersion"); want != "" && want != said(there, "metadata", "resourceVersion") {
		return answer{Err: conflict}
	}
	meta := above(o, "metadata")
	meta["namespace"], meta["uid"], meta["creationTimestamp"] = ns, said(there, "metadata", "uid"), said(there, "metadata", "creationTimestamp")
	meta["resourceVersion"] = c.next()
	c.ingresses.put(ns, name, o)
	return encode(o)
}

// dropIngress takes one away; --ignore-not-found leaves no error for one that is gone.
func (c *Cluster) dropIngress(ns, name string, ignore bool) answer {
	if c.ingresses.of(ns, name) == nil {
		if ignore {
			return answer{}
		}
		return notFound("ingresses", name)
	}
	c.ingresses.drop(ns, name)
	return answer{}
}

// stamp keeps one object under what the API server adds: a UID, a resourceVersion and a creation time.
func (c *Cluster) stamp(ns string, apply bool, o map[string]any, to shelf, kind, uid string) answer {
	name := said(o, "metadata", "name")
	there := to.of(ns, name)
	if there == nil {
		if why := c.place(ns, kind, name); why != "" {
			return answer{Err: why}
		}
	} else if !apply {
		return answer{Err: fmt.Sprintf("Error from server (AlreadyExists): %s %q already exists", kind, name)}
	}
	meta := above(o, "metadata")
	meta["namespace"], meta["resourceVersion"] = ns, c.next()
	if there == nil {
		meta["uid"], meta["creationTimestamp"] = uid+c.next(), Stamp(time.Now().Add(c.ahead))
	} else {
		meta["uid"], meta["creationTimestamp"] = said(there, "metadata", "uid"), said(there, "metadata", "creationTimestamp")
	}
	to.put(ns, name, o)
	return answer{}
}

// place is what the API server says of a namespace that can take no new object.
func (c *Cluster) place(ns, kind, name string) string {
	n := c.namespaces[ns]
	switch {
	case n == nil:
		return notFound("namespaces", ns).Err
	case n.Deleting:
		return fmt.Sprintf("Error from server (Forbidden): %s %q is forbidden: unable to create new content in namespace %s because it is being terminated", kind, name, ns)
	}
	return ""
}

// release gives a Job that isn't suspended its pod, as the Job controller does when it makes one or lets one go.
func (c *Cluster) release(ns string, job map[string]any) {
	if suspended(job) || ended(job) || c.podOf(ns, said(job, "metadata", "name")) != nil {
		return
	}
	status := above(job, "status")
	if c.refused != "" {
		status["active"] = 0
		return
	}
	pod := c.podFor(ns, job)
	c.pods.put(ns, said(pod, "metadata", "name"), pod)
	status["active"] = 1
}

// suspended says whether a Job waits to be released.
func suspended(job map[string]any) bool { return under(job, "spec")["suspend"] == true }

// ended says whether a Job is done with: nothing it makes runs again.
func ended(job map[string]any) bool {
	status := under(job, "status")
	if told(status, "failed") > 0 || told(status, "succeeded") > 0 {
		return true
	}
	all, _ := status["conditions"].([]any)
	for _, one := range all {
		if m, ok := one.(map[string]any); ok && said(m, "status") == "True" && (said(m, "type") == "Failed" || said(m, "type") == "Complete") {
			return true
		}
	}
	return false
}

// podFor is the pod of a Job: a name of its own, the labels of its template and an owner that names the Job by UID.
func (c *Cluster) podFor(ns string, job map[string]any) map[string]any {
	pod := map[string]any{"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": said(job, "metadata", "name") + "-" + c.suffix(), "namespace": ns,
			"uid": "p" + c.next(), "resourceVersion": c.next(), "creationTimestamp": Stamp(time.Now().Add(c.ahead)),
			"labels": marks(under(job, "spec", "template", "metadata"), "labels")},
		"status": map[string]any{"phase": "Pending"}}
	if spec := under(job, "spec", "template", "spec"); spec != nil {
		pod["spec"] = maps.Clone(spec)
	}
	above(pod, "metadata")["ownerReferences"] = []any{map[string]any{"apiVersion": "batch/v1", "kind": "Job",
		"name": said(job, "metadata", "name"), "uid": said(job, "metadata", "uid"), "controller": true}}
	return pod
}

// suffix is the five characters a pod gets after the name of its Job.
func (c *Cluster) suffix() string {
	n, _ := strconv.Atoi(c.next())
	s := strconv.FormatInt(int64(n), 36)
	return strings.Repeat("0", max(0, 5-len(s))) + s
}

// podOf is the last pod of a Job, which the Job is named for.
func (c *Cluster) podOf(ns, job string) map[string]any {
	uid := said(c.jobs.of(ns, job), "metadata", "uid")
	if uid == "" {
		return nil
	}
	var last map[string]any
	for _, p := range c.pods.in(ns) {
		if owned(p, uid) && said(p, "metadata", "creationTimestamp") >= said(last, "metadata", "creationTimestamp") {
			last = p
		}
	}
	return last
}

// jobOf is the Job a pod belongs to, never one that only has its name.
func (c *Cluster) jobOf(ns string, pod map[string]any) map[string]any {
	for _, m := range owners(pod) {
		if said(m, "kind") == "Job" {
			if job := c.jobs.of(ns, said(m, "name")); job != nil && said(job, "metadata", "uid") == said(m, "uid") {
				return job
			}
		}
	}
	return nil
}

// owners are the ownerReferences of an object.
func owners(o map[string]any) []map[string]any {
	all, _ := under(o, "metadata")["ownerReferences"].([]any)
	var out []map[string]any
	for _, one := range all {
		if m, ok := one.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// owned says whether an object belongs to the one of that UID.
func owned(o map[string]any, uid string) bool {
	return slices.ContainsFunc(owners(o), func(m map[string]any) bool { return said(m, "uid") == uid })
}

// patchGiven patches the object of a manifest on stdin, which kubectl does without reading it first.
func (c *Cluster) patchGiven(ns, patch string, stdin []byte) answer {
	var o map[string]any
	if err := json.Unmarshal(stdin, &o); err != nil {
		return answer{Err: "error: " + err.Error()}
	}
	if o["kind"] != "Job" {
		return answer{Err: fmt.Sprintf("the fake patches no %v by its manifest", o["kind"])}
	}
	return c.patchJob(ns, said(o, "metadata", "name"), patch)
}

// patchJob merges what a patch of a Job brings: spec.suspend, its labels and its annotations.
func (c *Cluster) patchJob(ns, name, patch string) answer {
	job := c.jobs.of(ns, name)
	if job == nil {
		return notFound("jobs.batch", name)
	}
	var p struct {
		Metadata struct {
			ResourceVersion     string
			Labels, Annotations map[string]*string
		}
		Spec struct{ Suspend *bool }
	}
	if err := json.Unmarshal([]byte(patch), &p); err != nil {
		return answer{Err: err.Error()}
	}
	if v := p.Metadata.ResourceVersion; v != "" && v != said(job, "metadata", "resourceVersion") {
		return answer{Err: conflict}
	}
	meta := above(job, "metadata")
	if len(p.Metadata.Labels) > 0 {
		meta["labels"] = mergeInto(marks(meta, "labels"), p.Metadata.Labels)
	}
	if len(p.Metadata.Annotations) > 0 {
		meta["annotations"] = mergeInto(marks(meta, "annotations"), p.Metadata.Annotations)
	}
	if p.Spec.Suspend != nil {
		above(job, "spec")["suspend"] = *p.Spec.Suspend
	}
	meta["resourceVersion"] = c.next()
	c.release(ns, job)
	return answer{}
}

// dropJob takes a Job away, and the pod it has with it.
func (c *Cluster) dropJob(ns, name string, stdin []byte) answer {
	job := c.jobs.of(ns, name)
	if job == nil {
		return notFound("jobs.batch", name)
	}
	if why := prechecked(stdin, said(job, "metadata", "uid"), said(job, "metadata", "resourceVersion")); why != "" {
		return answer{Err: why}
	}
	uid := said(job, "metadata", "uid")
	c.jobs.drop(ns, name)
	for _, p := range c.pods.in(ns) {
		if owned(p, uid) {
			c.pods.drop(ns, said(p, "metadata", "name"))
		}
	}
	return answer{}
}

// dropPod takes a pod away and leaves its Job with one failure: no second pod comes for it.
func (c *Cluster) dropPod(ns, name string, stdin []byte) answer {
	pod := c.pods.of(ns, name)
	if pod == nil {
		return notFound("pods", name)
	}
	if why := prechecked(stdin, said(pod, "metadata", "uid"), said(pod, "metadata", "resourceVersion")); why != "" {
		return answer{Err: why}
	}
	c.pods.drop(ns, name)
	if job := c.jobOf(ns, pod); job != nil {
		status := above(job, "status")
		status["active"], status["failed"] = 0, told(status, "failed")+1
		came, _ := status["conditions"].([]any)
		status["conditions"] = append(came, map[string]any{"type": "Failed", "status": "True"})
		above(job, "metadata")["resourceVersion"] = c.next()
	}
	return answer{}
}

// log answers `kubectl logs <pod> -c <container>` with what the test wrote for that container.
func (c *Cluster) log(ns string, args []string) answer {
	pod, container := "", ""
	for i, arg := range args {
		switch {
		case arg == "-c" && i+1 < len(args):
			container = args[i+1]
		case i == 1:
			pod = arg
		}
	}
	found := c.pods.of(ns, pod)
	if job, ok := strings.CutPrefix(pod, "job/"); ok {
		found = c.podOf(ns, job)
	}
	if found == nil {
		return notFound("pods", pod)
	}
	return answer{Out: c.logs[ns+"/"+said(found, "metadata", "name")+"/"+container]}
}
