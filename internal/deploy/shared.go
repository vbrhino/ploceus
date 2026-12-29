package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

// Components that environments can use together run once, in their own namespace. An environment reaches them through a
// service with the same short name, so applications need no other configuration.
const (
	sharedState = "ploceus-shared"
	sharedKey   = "ploceus.dev/shared" // chart annotation: component=service[,service], separated by whitespace

)

// shareable maps each component the chart allows to share to its services.
func (c chart) shareable() map[string][]string {
	all := map[string][]string{}
	for _, rule := range strings.Fields(c.Annotations[sharedKey]) {
		name, services, _ := strings.Cut(rule, "=")
		all[name] = strings.Split(services, ",")
	}
	return all
}

// sharedInstalled reports what runs centrally: component -> services. Nothing installed is not an error.
func sharedInstalled(k kube.Cluster) (map[string][]string, error) {
	var cm struct{ Data map[string]string }
	running := map[string][]string{}
	if err := k.In(kube.SharedNS).Get(&cm, "configmap", sharedState); err != nil {
		if strings.Contains(err.Error(), "NotFound") || strings.Contains(err.Error(), "Forbidden") {
			return running, nil
		}
		return nil, err
	}
	return running, json.Unmarshal([]byte(cm.Data["components"]), &running)
}

// ErrSharedRecord is a record that can't be read, so what runs centrally is unknown. That isn't the same as nothing
// installed: whoever asks can tell the two apart.
var ErrSharedRecord = errors.New("the record of the shared infra can't be read")

// SharedRecord is what "shared install" last wrote down: the version and the components that run centrally. Nothing
// installed is not an error.
func SharedRecord(k kube.Cluster) (version string, components []string, err error) {
	var cm struct{ Data map[string]string }
	components = []string{}
	if err := k.In(kube.SharedNS).Get(&cm, "configmap", sharedState); err != nil {
		if strings.Contains(err.Error(), "NotFound") {
			err = nil
		}
		return "", components, err
	}
	running := map[string][]string{}
	if text := cm.Data["components"]; text != "" && json.Unmarshal([]byte(text), &running) != nil {
		return "", components, ErrSharedRecord
	}
	return cm.Data["version"], append(components, slices.Sorted(maps.Keys(running))...), nil
}

// split divides the needed components: what runs centrally is shared, unless a repo here asks for its own copy.
func split(components []string, consumers map[string]kube.Needs, running map[string][]string) (own, shared []string) {
	own = []string{} // stored as [], not null
	for _, name := range components {
		private := slices.ContainsFunc(slices.Sorted(maps.Keys(consumers)), func(repo string) bool { return slices.Contains(consumers[repo].Own, name) })
		if _, ok := running[name]; ok && !private {
			shared = append(shared, name)
		} else {
			own = append(own, name)
		}
	}
	return own, shared
}

func dropAliases(k kube.Cluster, keep []string) error {
	var l struct {
		Items []struct{ Metadata struct{ Name string } }
	}
	if err := k.Get(&l, "services", "-l", kube.AliasLabel+"=true"); err != nil {
		return err
	}
	for _, s := range l.Items {
		if !slices.Contains(keep, s.Metadata.Name) {
			if _, err := k.Run(nil, "delete", "service", s.Metadata.Name, "--ignore-not-found"); err != nil {
				return err
			}
		}
	}
	return nil
}

func applyAliases(k kube.Cluster, services []string) error {
	var items []any
	for _, name := range services {
		items = append(items, map[string]any{"apiVersion": "v1", "kind": "Service",
			"metadata": map[string]any{"name": name, "labels": map[string]string{kube.AliasLabel: "true"}},
			"spec":     map[string]any{"type": "ExternalName", "externalName": name + "." + kube.SharedNS + ".svc.cluster.local"}})
	}
	if len(items) == 0 {
		return nil
	}
	raw, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": items})
	if err != nil {
		return err
	}
	_, err = k.Run(raw, "apply", "-f", "-")
	return err
}

// InstallShared is for whoever runs the cluster: it installs everything the chart marks as shareable, once.
func InstallShared(out io.Writer, version string) error {
	if err := kube.OnlyHere("shared install"); err != nil {
		return err
	}
	if !versionOK(version) {
		return fmt.Errorf("invalid version %q; give one such as 1.4.0, or leave it out for the newest", version)
	}
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	return installShared(out, k.In(kube.SharedNS), version, nil)
}

// CheckVersion is for a version that the page names. It becomes an argument of Helm.
func CheckVersion(version string) error {
	if len(version) > 100 || !versionOK(version) {
		return errors.New("invalid version; give one such as 1.4.0, or nothing for the newest")
	}
	return nil
}

// SharedJob is InstallShared in the pod of a Job, with the key of its token. It has none of the values that a cluster
// admin installed with, so it changes nothing where there are some. Why it failed goes to why as well, in one line.
func SharedJob(out, why io.Writer, version string) (err error) {
	defer stop.Gently()()
	printed, restore := asInPod(out)
	defer restore()
	defer endWithin(jobLimit)()
	defer func() {
		if err != nil {
			_, _ = io.WriteString(why, reasonOf(err, printed.values))
			err = whichStop(err)
		}
	}()
	if err := CheckVersion(version); err != nil {
		return err
	}
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	watch = &stopwatch{begun: time.Now()}
	step("Install the shared infra")
	if err := installShared(printed, k.In(kube.SharedNS), version, keptValues); err != nil {
		return printed.hideIn(err)
	}
	step("Done")
	return nil
}

// installShared asks may, when given, whether the chart can be rolled out over what there is.
func installShared(out io.Writer, k kube.Cluster, version string, may func(kube.Cluster, chart) error) error {
	c, err := resolve(k, map[string]kube.Needs{kube.SharedNS: {Version: version}})
	if err != nil {
		return err
	}
	services := c.shareable()
	if len(services) == 0 {
		return fmt.Errorf("infra %s marks nothing as shareable (%s)", c.Version, sharedKey)
	}
	components, err := c.expand(map[string]kube.Needs{kube.SharedNS: {Needs: slices.Sorted(maps.Keys(services))}})
	if err != nil {
		return err
	}
	for _, name := range components {
		if _, ok := services[name]; !ok {
			return fmt.Errorf("%q is needed by a shared component but isn't shareable itself", name)
		}
	}
	if may != nil {
		if err := may(k, c); err != nil {
			return err
		}
	}
	if stopAsked() { // nothing is changed yet; from here Helm ends, and what it made is written down
		return stop.ErrStopped
	}
	if err := rollOut(k, c, components, nil); err != nil {
		return fmt.Errorf("shared infra: %w", err)
	}
	raw, err := json.Marshal(services)
	if err != nil {
		return err
	}
	state, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": sharedState},
		"data": map[string]string{"version": c.Version, "components": string(raw)}})
	if err != nil {
		return err
	}
	if _, err := k.Run(state, "apply", "-f", "-"); err != nil {
		return err
	}
	fmt.Fprintf(out, "shared infra %s: %s\n", c.Version, strings.Join(components, ", "))
	return nil
}

var (
	errOwnValues    = errors.New("shared infra was installed with values of its own; a cluster admin upgrades it with ploceus shared install")
	errUnreadValues = errors.New("the values of the installed shared infra can't be read, so nothing was changed")
)

// keptValues refuses to roll c out where that would put values back to the defaults: only the switches of the components
// are ours. Never which values there are: they can be secrets.
func keptValues(k kube.Cluster, c chart) error {
	// Not through helm: "get" refuses --plain-http.
	out, said, err := printedBy(tools.Command(k, nil, "", "helm", "--namespace", k.NS, "get", "values", kube.InfraRelease, "-o", "json"))
	switch {
	case err != nil && strings.Contains(said, "release: not found"):
		return nil
	case stopAsked():
		return stop.ErrStopped
	case err != nil:
		return errUnreadValues
	}
	var values map[string]any
	if json.Unmarshal(out, &values) != nil { // its error would quote them
		return errUnreadValues
	}
	others := paths("", values)
	others = slices.DeleteFunc(others, c.switches)
	if len(others) == 0 {
		return nil
	}
	// A part that this version no longer has was switched by the installed one.
	var cm struct{ Data map[string]string }
	if err := k.Get(&cm, "configmap", sharedState); err == nil && cm.Data["version"] != "" {
		if was, err := resolve(k, map[string]kube.Needs{kube.SharedNS: {Version: cm.Data["version"]}}); err == nil {
			others = slices.DeleteFunc(others, was.switches)
		}
	}
	if len(others) > 0 {
		return errOwnValues
	}
	return nil
}

// switches says whether a value of this path turns a component of the chart on or off.
func (c chart) switches(path string) bool {
	for _, condition := range c.components() {
		if slices.Contains(strings.Split(condition, ","), path) {
			return true
		}
	}
	return false
}

// paths are those of the values that are set, as a condition of a chart names them.
func paths(under string, values map[string]any) (all []string) {
	for name, value := range values {
		if inner, ok := value.(map[string]any); ok {
			all = append(all, paths(under+name+".", inner)...)
		} else {
			all = append(all, under+name)
		}
	}
	return all
}
