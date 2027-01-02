package compare

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
)

// Environment is what Read found. The values of its variables can be secrets, so nothing of it is exported but the name.
type Environment struct {
	Name      string
	repos     map[string]Side // nil: they can't be read
	infra     *kube.Applied   // nil: it can't be read
	workloads map[string]map[string]container
}

type container struct {
	set    map[string]value
	hidden []hidden
}

// hidden is a source of envFrom that couldn't be read, so neither are the names of its variables.
type hidden struct{ source, prefix, why string }

type value struct {
	text, from string // from is set for a reference that only the pod resolves
	why        string // why it can't be read
}

type object struct {
	Metadata struct{ Name string }
	Data     map[string]string
}

type keyRef struct{ Name, Key string }

type sourceRef struct{ Name string }

type spec struct {
	Name string
	Env  []struct {
		Name, Value string
		ValueFrom   *struct {
			ConfigMapKeyRef, SecretKeyRef *keyRef
			FieldRef                      *struct{ FieldPath string }
			ResourceFieldRef              *struct{ ContainerName, Resource, Divisor string }
		}
	}
	EnvFrom []struct {
		Prefix                  string
		ConfigMapRef, SecretRef *sourceRef
	}
}

type workload struct {
	Kind     string
	Metadata struct {
		Name   string
		Labels map[string]string
	}
	Spec struct {
		Template struct {
			Spec struct{ InitContainers, Containers []spec }
		}
	}
}

// Read gets of one environment what Of compares. It changes nothing, and wakes nothing.
func Read(k kube.Cluster) (Environment, error) {
	e := Environment{Name: k.NS, workloads: map[string]map[string]container{}}
	// The deploys first: a first deploy that ends between this read and the one of the repositories must not look
	// half removed, and RepoStatus reads its attempts first for the same reason.
	records, err := objects(k, "configmaps", kube.DeploysState, kube.InfraState, kube.ReposState)
	if err != nil {
		return e, err
	}
	e.records(k, records)
	out, err := k.Run(nil, "get", "-o", "json", "deployments,statefulsets")
	if err != nil {
		return e, err
	}
	var all struct{ Items []workload }
	if json.Unmarshal([]byte(out), &all) != nil { // the reason could quote a value
		return e, fmt.Errorf("the workloads of %s can't be read", k.NS)
	}
	all.Items = slices.DeleteFunc(all.Items, func(w workload) bool { return w.Metadata.Labels[kube.DevLabel] != "" })
	from := sourcesOf(k, all.Items)
	for _, w := range all.Items {
		containers := map[string]container{}
		for _, c := range slices.Concat(w.Spec.Template.Spec.InitContainers, w.Spec.Template.Spec.Containers) {
			containers[c.Name] = from.container(c)
		}
		e.workloads[strings.ToLower(w.Kind)+"/"+w.Metadata.Name] = containers
	}
	return e, nil
}

// objects gets ConfigMaps or Secrets of one kind by name, with one call. Those that aren't there are left out.
func objects(k kube.Cluster, kind string, names ...string) (map[string]map[string]string, error) {
	args := []string{"get", "-o", "json"}
	for _, n := range names {
		args = append(args, kind+"/"+n) // so that no name is read as a flag
	}
	out, err := k.Run(nil, append(args, "--ignore-not-found")...)
	if err != nil {
		return nil, err
	}
	var l struct {
		object // asked for one name, kubectl answers with the object itself
		Items  []object
	}
	if strings.TrimSpace(out) != "" && json.Unmarshal([]byte(out), &l) != nil { // the reason could quote a value
		return nil, fmt.Errorf("the %s of %s can't be read", kind, k.NS)
	}
	found := map[string]map[string]string{}
	for _, o := range append(l.Items, l.object) {
		if o.Metadata.Name != "" {
			found[o.Metadata.Name] = o.Data
		}
	}
	return found, nil
}

// records takes what Ploceus keeps about the environment. A ConfigMap of repositories or infra that is gone is not the
// same as an empty one. That of the deploys is only there after the first.
func (e *Environment) records(k kube.Cluster, found map[string]map[string]string) {
	if data, ok := found[kube.InfraState]; ok {
		var applied kube.Applied
		if raw := data[kube.InfraKey]; raw == "" || json.Unmarshal([]byte(raw), &applied) == nil {
			e.infra = &applied
		}
	}
	repos, ok := found[kube.ReposState]
	if !ok {
		return
	}
	e.repos = map[string]Side{}
	for name, raw := range repos {
		var r kube.Repo
		if json.Unmarshal([]byte(raw), &r) != nil {
			e.repos[name] = Side{Deployed: true, Unread: true}
			continue
		}
		e.repos[name] = Side{Deployed: true, Commit: r.Commit, Ref: r.Ref}
	}
	attempts := kube.ReadAttempts(found[kube.DeploysState])
	states := deploy.States(k, attempts)
	for name := range found[kube.DeploysState] {
		side := e.repos[name]
		if a, ok := attempts[name]; ok {
			side.Last = lastOf(a, states[name], side.Deployed)
		} else {
			side.Last = "unreadable"
		}
		if side.Last != "" {
			e.repos[name] = side
		}
	}
}

// lastOf says how the last deploy stands, also when what it applied is no longer named by ploceus-repos.
func lastOf(a kube.Attempt, state string, inRepos bool) string {
	switch {
	case a.Applied && !inRepos && state != "running": // a destroy took the record, perhaps after the deploy ended well
		return "half removed"
	case state == "failed" && a.Applied:
		return "not ready"
	case state == "done":
		return ""
	}
	return state
}

// sources are the ConfigMaps and Secrets that containers refer to. One that is nil couldn't be read.
type sources struct{ configMaps, secrets map[string]map[string]string }

func sourcesOf(k kube.Cluster, all []workload) sources {
	configMaps, secrets := map[string]bool{}, map[string]bool{}
	for _, w := range all {
		for _, c := range slices.Concat(w.Spec.Template.Spec.InitContainers, w.Spec.Template.Spec.Containers) {
			c.refers(configMaps, secrets)
		}
	}
	read := func(kind string, names map[string]bool) map[string]map[string]string {
		if len(names) == 0 {
			return map[string]map[string]string{}
		}
		found, err := objects(k, kind, slices.Sorted(maps.Keys(names))...)
		if err != nil {
			return nil // every variable from there says that it can't be read
		}
		return found
	}
	return sources{read("configmap", configMaps), read("secret", secrets)}
}

func (c spec) refers(configMaps, secrets map[string]bool) {
	for _, f := range c.EnvFrom {
		if f.ConfigMapRef != nil {
			configMaps[f.ConfigMapRef.Name] = true
		}
		if f.SecretRef != nil {
			secrets[f.SecretRef.Name] = true
		}
	}
	for _, v := range c.Env {
		if from := v.ValueFrom; from != nil && from.ConfigMapKeyRef != nil {
			configMaps[from.ConfigMapKeyRef.Name] = true
		} else if from != nil && from.SecretKeyRef != nil {
			secrets[from.SecretKeyRef.Name] = true
		}
	}
}

// container gives the variables as Kubernetes would set them: a later envFrom wins, and env wins over all of them.
func (s sources) container(c spec) container {
	got := container{set: map[string]value{}}
	for _, f := range c.EnvFrom {
		if f.ConfigMapRef != nil {
			got.addAll("ConfigMap", f.ConfigMapRef.Name, f.Prefix, s.configMaps)
		}
		if f.SecretRef != nil {
			got.addAll("Secret", f.SecretRef.Name, f.Prefix, s.secrets)
		}
	}
	for _, v := range c.Env {
		switch from := v.ValueFrom; {
		case from == nil:
			got.set[v.Name] = value{text: v.Value}
		case from.ConfigMapKeyRef != nil:
			got.add(v.Name, "ConfigMap", *from.ConfigMapKeyRef, s.configMaps)
		case from.SecretKeyRef != nil:
			got.add(v.Name, "Secret", *from.SecretKeyRef, s.secrets)
		case from.FieldRef != nil:
			got.set[v.Name] = value{from: "field", text: from.FieldRef.FieldPath}
		case from.ResourceFieldRef != nil:
			r := from.ResourceFieldRef
			got.set[v.Name] = value{from: "resource", text: r.ContainerName + " " + r.Resource + " " + r.Divisor}
		default:
			got.set[v.Name] = value{why: "it is a kind of reference that compare doesn't know"}
		}
	}
	return got
}

func (c *container) addAll(kind, name, prefix string, all map[string]map[string]string) {
	if all == nil {
		why := kind + " " + name + " can't be read"
		for variable := range c.set {
			if strings.HasPrefix(variable, prefix) { // this source may set it anew
				c.set[variable] = value{why: why}
			}
		}
		c.hidden = append(c.hidden, hidden{kind + " " + name, prefix, why})
		return
	}
	for key := range all[name] {
		c.set[prefix+key] = valueOf(kind, name, key, all[name][key])
	}
}

// add leaves a variable as it is when what it refers to isn't there: Kubernetes sets nothing then.
func (c *container) add(variable, kind string, ref keyRef, all map[string]map[string]string) {
	if all == nil {
		c.set[variable] = value{why: kind + " " + ref.Name + " can't be read"}
	} else if raw, ok := all[ref.Name][ref.Key]; ok {
		c.set[variable] = valueOf(kind, ref.Name, ref.Key, raw)
	}
}

func valueOf(kind, name, key, raw string) value {
	if kind == "Secret" {
		decoded, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return value{why: "Secret " + name + ", key " + key + " isn't valid base64"}
		}
		raw = string(decoded)
	}
	return value{text: raw}
}
