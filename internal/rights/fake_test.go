package rights

// The test binary is a kubectl of a cluster with people, environments, bindings and accounts.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

const issuer = "http://login.test"

type env struct {
	Labels    map[string]string
	Shared    string
	Unmanaged bool
	Going     bool
}

type rolebinding struct {
	UID, Version string
	Role         reference
	Subjects     []reference
	Going        bool
	Finalizers   []string
}

type developerAccount struct {
	UID        string
	Finalizers []string
}

type person struct{ Subject, State, Issuer, Role, Team string } // Role in Team, blue when empty

type cluster struct {
	People   map[string]person // by name
	Admins   []string          // names
	NoAdmins bool              // the object of the global admins is gone
	Entry    string            // an entry of team green that can't be read
	Envs     map[string]env
	Bindings map[string]rolebinding
	Accounts []string
	Old      map[string]rolebinding // the bindings developer
	Devs     map[string]developerAccount
	Broken   string            // "people", "namespaces", "bindings", "old", "accounts": that list fails halfway
	Refuses  map[string]string // "create alpha": what that write answers
	// Meanwhile is made just before the first write to that environment.
	Meanwhile map[string]cluster
	Approves  string // who is approved just after the accounts are listed
	Unnames   bool   // no global admin is named any more just after that
}

func key(subject string) string { return people.Key(issuer, subject) }

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "kubectl" {
		kubetest.EndsWithin(2 * time.Minute)
		os.Exit(kubectl(os.Getenv("FAKE_CLUSTER"), os.Args[1:]))
	}
	os.Exit(kubetest.Run(m))
}

func load(dir string) (c cluster) {
	raw, err := os.ReadFile(filepath.Join(dir, "state"))
	if err := errors.Join(err, json.Unmarshal(raw, &c)); err != nil {
		panic(err)
	}
	return c
}

func save(dir string, c cluster) {
	raw, err := json.Marshal(c)
	next := filepath.Join(dir, "state.next")
	if err := errors.Join(err, os.WriteFile(next, raw, 0o600), os.Rename(next, filepath.Join(dir, "state"))); err != nil {
		panic(err)
	}
}

type world struct {
	t   *testing.T
	dir string
}

func fake(t *testing.T, c cluster) (*Writer, world) {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err := errors.Join(err, os.Symlink(self, filepath.Join(dir, "kubectl"))); err != nil {
		t.Fatal(err)
	}
	save(dir, c)
	t.Setenv("FAKE_CLUSTER", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return &Writer{People: &people.Cache{}, Issuer: func() (string, error) { return issuer, nil }}, world{t, dir}
}

func (w world) state() cluster   { return load(w.dir) }
func (w world) change(c cluster) { save(w.dir, c) }
func (w world) who(ns string) []string {
	var names []string
	b := w.state().Bindings[ns]
	for _, s := range b.Subjects {
		for name, p := range w.state().People {
			if s.Name == "person-"+key(p.Subject) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// calls are those made since the last time.
func (w world) calls() []string {
	raw, _ := os.ReadFile(filepath.Join(w.dir, "calls"))
	_ = os.Remove(filepath.Join(w.dir, "calls"))
	return strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
}

// writes are the calls that change or delete something.
func (w world) writes() []string {
	return slices.DeleteFunc(w.calls(), func(call string) bool {
		return !strings.Contains(call, "create ") && !strings.Contains(call, "patch ") && !strings.Contains(call, "delete ")
	})
}

func (w world) round(writer *Writer, now time.Time) []string {
	return writer.round(kube.Cluster{}, now)
}

func refuse(reason, text string) int {
	fmt.Fprintf(os.Stderr, "Error from server (%s): %s\n", reason, text)
	return 1
}

func list(broken bool, items []any) int {
	if items == nil {
		items = []any{}
	}
	raw, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		panic(err)
	}
	if broken {
		fmt.Print(string(raw[:len(raw)-1]))
		return refuse("InternalError", "the list broke off")
	}
	fmt.Print(string(raw))
	return 0
}

func (c cluster) peopleObjects() []any {
	object := func(name, kind string, data map[string]string) any {
		return map[string]any{"data": data, "metadata": map[string]any{"name": name, "resourceVersion": "1", "labels": map[string]string{"ploceus.dev/people": kind}}}
	}
	admins := map[string]string{}
	for _, name := range c.Admins {
		admins[key(c.People[name].Subject)] = `{"by":"installation"}`
	}
	items := []any{}
	if !c.NoAdmins {
		items = append(items, object("admins", "admins", admins))
	}
	teams := map[string]map[string]string{"blue": {}, "green": {}}
	if c.Entry != "" {
		teams["green"][key(c.Entry)] = "{"
	}
	for name, p := range c.People {
		from := p.Issuer
		if from == "" {
			from = issuer
		}
		items = append(items, object("person-"+people.Key(from, p.Subject), "person",
			map[string]string{"issuer": from, "subject": p.Subject, "login": name, "state": p.State, "asked": kube.Now()}))
		if p.Role != "" {
			team := p.Team
			if team == "" {
				team = "blue"
			}
			teams[team][people.Key(from, p.Subject)] = `{"role":"` + p.Role + `"}`
		}
	}
	for name, entries := range teams {
		items = append(items, object("team-"+name, "team", entries))
	}
	return items
}

func (c cluster) namespace(name string) map[string]any {
	e := c.Envs[name]
	labels := map[string]string{}
	for label, value := range e.Labels {
		labels[label] = value
	}
	if !e.Unmanaged {
		labels[kube.EnvLabel] = "true"
	}
	meta := map[string]any{"name": name, "uid": "uid-" + name, "labels": labels, "annotations": map[string]string{kube.SharedAnnotation: e.Shared}}
	if e.Going {
		meta["deletionTimestamp"] = "2001-02-03T04:05:06Z"
	}
	return map[string]any{"metadata": meta}
}

func (c cluster) binding(ns string) map[string]any {
	b := c.Bindings[ns]
	meta := map[string]any{"name": Binding, "namespace": ns, "uid": b.UID, "resourceVersion": b.Version, "finalizers": b.Finalizers}
	if b.Going {
		meta["deletionTimestamp"] = "2001-02-03T04:05:06Z"
	}
	return map[string]any{"metadata": meta, "roleRef": b.Role, "subjects": b.Subjects}
}

func names[V any](m map[string]V) []string {
	var all []string
	for name := range m {
		all = append(all, name)
	}
	slices.Sort(all)
	return all
}

func kubectl(dir string, args []string) int {
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return strings.HasPrefix(a, "--request-timeout") })
	// Asked beside the people, in no fixed order: it is no call that a test counts.
	if strings.Contains(strings.Join(args, " "), "get -o json configmap ploceus-defaults") {
		fmt.Fprintln(os.Stderr, `Error from server (NotFound): configmaps "ploceus-defaults" not found`)
		return 1
	}
	log, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(log, strings.Join(args, " "))
	log.Close()
	c := load(dir)
	ns := ""
	if args[0] == "-n" {
		ns, args = args[1], args[2:]
	}
	all := strings.Join(args, " ")
	const bindings = "/apis/rbac.authorization.k8s.io/v1/namespaces/"
	switch {
	case all == "get -o json configmaps -l ploceus.dev/people" && ns == people.Namespace:
		return list(c.Broken == "people", c.peopleObjects())
	case all == "get -o json namespaces -l "+kube.EnvLabel+"=true":
		var items []any
		for _, name := range names(c.Envs) {
			if !c.Envs[name].Unmanaged {
				items = append(items, c.namespace(name))
			}
		}
		return list(c.Broken == "namespaces", items)
	case all == "get -o json rolebindings --all-namespaces --field-selector metadata.name="+Binding:
		var items []any
		for _, name := range names(c.Bindings) {
			items = append(items, c.binding(name))
		}
		return list(c.Broken == "bindings", items)
	case all == "get -o json rolebindings --all-namespaces --field-selector metadata.name="+developer:
		var items []any
		for _, name := range names(c.Old) {
			b := c.Old[name]
			meta := map[string]any{"name": developer, "namespace": name, "uid": b.UID, "finalizers": b.Finalizers}
			if b.Going {
				meta["deletionTimestamp"] = "2001-02-03T04:05:06Z"
			}
			items = append(items, map[string]any{"metadata": meta})
		}
		return list(c.Broken == "old", items)
	case all == "get -o json serviceaccount "+developer:
		a, is := c.Devs[ns]
		if !is {
			return refuse("NotFound", `serviceaccounts "developer" not found`)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"metadata": map[string]any{"name": developer, "uid": a.UID, "finalizers": a.Finalizers}})
		return 0
	case strings.HasPrefix(all, "delete --raw ") && strings.HasSuffix(args[2], "/"+developer):
		return c.deleteDeveloper(dir, args[2])
	case all == "get -o json serviceaccounts" && ns == people.Namespace:
		var items []any
		for _, name := range c.Accounts {
			items = append(items, map[string]any{"metadata": map[string]any{"name": name}})
		}
		if p, is := c.People[c.Approves]; is {
			p.State = people.Approved
			c.People[c.Approves] = p
			save(dir, c)
		}
		if c.Unnames {
			c.Admins = nil
			save(dir, c)
		}
		return list(c.Broken == "accounts", items)
	case strings.HasPrefix(all, "get -o json namespace "):
		if _, is := c.Envs[args[4]]; !is {
			return refuse("NotFound", `namespaces "`+args[4]+`" not found`)
		}
		_ = json.NewEncoder(os.Stdout).Encode(c.namespace(args[4]))
		return 0
	case all == "get -o json rolebinding "+Binding:
		if said := c.Refuses["get "+ns]; said != "" {
			fmt.Fprintln(os.Stderr, said)
			return 1
		}
		if _, is := c.Bindings[ns]; !is {
			return refuse("NotFound", `rolebindings "`+Binding+`" not found`)
		}
		_ = json.NewEncoder(os.Stdout).Encode(c.binding(ns))
		return 0
	case strings.HasPrefix(all, "delete --raw /api/v1/namespaces/"+people.Namespace+"/serviceaccounts/"):
		name := all[strings.LastIndex(all, "/")+1:]
		if said := c.Refuses["delete "+name]; said != "" {
			fmt.Fprintln(os.Stderr, said)
			return 1
		}
		c.Accounts = slices.DeleteFunc(c.Accounts, func(a string) bool { return a == name })
		save(dir, c)
		return 0
	}
	verb := args[0]
	if verb == "delete" {
		ns, _, _ = strings.Cut(strings.TrimPrefix(args[2], bindings), "/")
		if args[2] != bindings+ns+"/rolebindings/"+Binding {
			return refuse("Forbidden", "not the binding: "+all)
		}
	}
	if next, is := c.Meanwhile[ns]; is {
		delete(c.Meanwhile, ns)
		for name, e := range next.Envs {
			c.Envs[name] = e
		}
		for name, b := range next.Bindings {
			c.Bindings[name] = b
		}
		save(dir, c)
	}
	if said := c.Refuses[verb+" "+ns]; said != "" {
		fmt.Fprintln(os.Stderr, said)
		return 1
	}
	if c.Bindings == nil {
		c.Bindings = map[string]rolebinding{}
	}
	b, there := c.Bindings[ns]
	stdin, _ := io.ReadAll(os.Stdin)
	switch {
	case all == "create -f -":
		var o struct {
			Kind     string
			Metadata struct{ Name, Namespace string }
			RoleRef  reference
			Subjects []reference
		}
		if json.Unmarshal(stdin, &o) != nil || o.Kind != "RoleBinding" || o.Metadata.Name != Binding || o.Metadata.Namespace != ns || o.Subjects == nil {
			return refuse("Forbidden", "not the binding: "+string(stdin))
		}
		if there {
			return refuse("AlreadyExists", Binding)
		}
		c.Bindings[ns] = rolebinding{UID: "new-" + ns, Version: "1", Role: o.RoleRef, Subjects: o.Subjects}
	case strings.HasPrefix(all, "patch rolebinding "+Binding+" --type=merge -p "):
		var change struct {
			Metadata map[string]string
			Subjects []reference
		}
		if json.Unmarshal([]byte(args[5]), &change) != nil || len(change.Metadata) != 1 || change.Subjects == nil {
			return refuse("Forbidden", "more than the subjects: "+all)
		}
		if !there {
			return refuse("NotFound", Binding)
		}
		if change.Metadata["resourceVersion"] != b.Version {
			return refuse("Conflict", "the object has been modified")
		}
		b.Subjects, b.Version = change.Subjects, b.Version+"1"
		c.Bindings[ns] = b
	case verb == "delete":
		var options struct {
			Preconditions struct{ UID string }
		}
		if json.Unmarshal(stdin, &options) != nil || options.Preconditions.UID == "" {
			return refuse("Forbidden", "not of what was read")
		}
		if !there {
			return refuse("NotFound", Binding)
		}
		if options.Preconditions.UID != b.UID {
			return refuse("Conflict", "the UID in the precondition does not match")
		}
		if len(b.Finalizers) > 0 {
			b.Going = true
			c.Bindings[ns] = b
		} else {
			delete(c.Bindings, ns)
		}
	default:
		return refuse("Forbidden", "not expected: "+strconv.Quote(all))
	}
	save(dir, c)
	return 0
}

// deleteDeveloper deletes the account or the binding developer at path, only of what was read. One with a finalizer stays.
func (c cluster) deleteDeveloper(dir, path string) int {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	ns, kind := parts[len(parts)-3], parts[len(parts)-2]
	var options struct{ Preconditions struct{ UID string } }
	if stdin, _ := io.ReadAll(os.Stdin); json.Unmarshal(stdin, &options) != nil {
		return refuse("Forbidden", "not of what was read")
	}
	if said := c.Refuses["delete "+kind+" "+ns]; said != "" {
		fmt.Fprintln(os.Stderr, said)
		return 1
	}
	switch kind {
	case "serviceaccounts":
		a := c.Devs[ns]
		if options.Preconditions.UID != a.UID {
			return refuse("Conflict", "the UID in the precondition does not match")
		}
		if len(a.Finalizers) == 0 {
			delete(c.Devs, ns)
		}
	case "rolebindings":
		b := c.Old[ns]
		if options.Preconditions.UID != b.UID {
			return refuse("Conflict", "the UID in the precondition does not match")
		}
		if len(b.Finalizers) == 0 {
			delete(c.Old, ns)
		} else {
			b.Going = true
			c.Old[ns] = b
		}
	default:
		return refuse("Forbidden", "not expected: "+path)
	}
	save(dir, c)
	return 0
}
