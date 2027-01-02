package visit

// The loop in the waker: it says which hosts sleep, and wakes what somebody asked the door for.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/wake"
)

const (
	every     = 2 * time.Second
	fullEvery = 30 * time.Second
	askWithin = time.Minute // a visit whose ask lies further than this from now is no visit now
	system    = "ploceus-system"
	doorName  = "door"
)

type settings struct{ domain, scheme string }

// loop remembers what its last full pass read, so that a pass that has nothing to see asks the cluster nothing.
type loop struct {
	clock  func() time.Time // when the asks are read; nil is the time of the pass
	ran    bool
	at     time.Time
	seen   reading
	failed bool // it ended with a line that says what went wrong, or was cut
	wrote  bool // it wrote something, so the next pass looks again
	door   bool // it ended with a door
}

// Tend runs the loop of the waker until ctx ends. Without PLOCEUS_DOOR=on it only removes a door that an earlier
// setting left, and then ends. What goes wrong is said once, not again in the next pass. The snapshots come from the
// round that runs beside it; one that was used already, or is older than ten seconds, changes nothing. A turn without
// a new snapshot reads nothing and keeps what was last said.
func Tend(ctx context.Context, log io.Writer, latest *wake.Latest) {
	said := map[string]bool{}
	l := &loop{clock: time.Now}
	for {
		k, err := kube.Admin()
		k.Limit = kube.RunLimit
		k.OwnClock = true // asking the cluster for the time takes a create that the janitor may not
		var lines []string
		done, spoke := false, true
		switch {
		case err != nil:
			lines = []string{err.Error()}
		case config.Env("PLOCEUS_DOOR", "") != "on":
			lines, done = forget(k)
		case latest == nil:
			lines = []string{"no snapshot from the waker: it isn't running beside this loop"}
		default:
			if snap, ok := latest.Take(); ok {
				lines = l.pass(k, settings{domain: config.Domain, scheme: config.Scheme}, time.Now(), snap)
			} else {
				spoke = false // no pass ran, so what was said still holds
			}
		}
		if spoke {
			said = say(log, said, lines)
		}
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// say writes the lines that the pass before didn't have, and gives those of this one.
func say(log io.Writer, before map[string]bool, lines []string) map[string]bool {
	now := map[string]bool{}
	for _, line := range lines {
		if !before[line] && !now[line] {
			fmt.Fprintln(log, "visit:", line)
		}
		now[line] = true
	}
	return now
}

// forget removes a door that is left, and says whether that succeeded or it wasn't there.
func forget(k kube.Cluster) ([]string, bool) {
	if _, err := k.In(system).Run(nil, "delete", "ingress", doorName, "--ignore-not-found"); err != nil {
		return []string{err.Error()}, false
	}
	return nil, true
}

// pass is one turn of the loop. The hosts go first, so that an ask that waits for the API server cannot keep the
// door over a service that has just become ready. A full pass reads the Ingresses, the Services, the two ConfigMaps,
// and the record of use of each environment that would get a door or has an ask. The others only read the asks.
func (l *loop) pass(k kube.Cluster, s settings, now time.Time, snap wake.Snapshot) []string {
	if snap.At.IsZero() || now.Sub(snap.At) > wake.SnapshotAge {
		return []string{"the snapshot of the waker is older than ten seconds: nothing is read"}
	}
	seen := readSnapshot(now, snap)
	changed := differs(l.seen, seen)
	if l.ran && !l.failed && !l.wrote && !l.door {
		// A clean pass without a door only looks again when this snapshot has something to put behind one.
		changed = changed && someSleep(snap.Workloads)
	}
	full := !l.ran || l.failed || l.wrote || changed ||
		(now.Sub(l.at) >= fullEvery && (l.door || someSleep(snap.Workloads)))
	if !full {
		if !l.door {
			return nil
		}
		lines, _ := asks(k, l.asksClock(now))
		return lines
	}

	envs := make([]Environment, 0, len(snap.Environments))
	for _, n := range snap.Environments {
		if n.Metadata.Name != system {
			envs = append(envs, Environment{Namespace: n})
		}
	}
	lines, wrote, door := hosts(k, envs, snap.Workloads, s, now)
	asked, askWrote := asks(k, l.asksClock(now))
	lines = append(lines, asked...)
	l.ran, l.at, l.seen = true, now, seen
	l.failed, l.wrote, l.door = len(lines) > 0, wrote || askWrote, door
	return lines
}

// asksClock is the clock that judges the age of an ask: the waker's own in the loop, the pass's time in a test that
// doesn't watch a slow pass.
func (l *loop) asksClock(now time.Time) func() time.Time {
	if l.clock != nil {
		return l.clock
	}
	return func() time.Time { return now }
}

// someSleep says whether the snapshot holds anything that sleeps, waits or starts.
func someSleep(workloads []kube.Workload) bool {
	return slices.ContainsFunc(workloads, func(w kube.Workload) bool { return w.Asleep() || w.Waking() })
}

type configMap struct {
	Metadata struct{ ResourceVersion string }
	Data     map[string]string
}

// readConfigMap reads one of ploceus-system. found is false when it isn't there.
func readConfigMap(k kube.Cluster, name string) (cm configMap, found bool, err error) {
	err = k.In(system).Get(&cm, "configmap", name)
	if err != nil {
		if strings.Contains(err.Error(), "(NotFound)") {
			return cm, false, nil
		}
		return cm, false, err
	}
	return cm, true, nil
}

// readEnvironment reads one environment and the record of its use, which says whether it is claimed for deletion.
// Only an environment is woken: a namespace without the label, or the page's own, is none. A record that isn't there
// claims nothing; one that can't be read is doubt, and no wake. A namespace that can't be read is doubt too.
func readEnvironment(k kube.Cluster, name string) (Environment, bool, []string) {
	var n kube.Namespace
	if err := k.Get(&n, "namespace", name); err != nil {
		return Environment{}, false, []string{name + ": " + err.Error()}
	}
	if !n.Managed() || name == system {
		return Environment{}, false, nil
	}
	e := Environment{Namespace: n}
	record, unread, line := readRecord(k, name)
	e.Record, e.recordUnread = record, unread
	if line != "" {
		return e, true, []string{line}
	}
	return e, true, nil
}

// readRecord reads the record of use of one environment. A record that isn't there claims nothing; one that can't be
// read is doubt, said as a line.
func readRecord(k kube.Cluster, name string) (record map[string]string, unread bool, line string) {
	var cm struct{ Data map[string]string }
	switch err := k.In(name).Get(&cm, "configmap", kube.Activity); {
	case err == nil:
		return cm.Data, false, ""
	case strings.Contains(err.Error(), "(NotFound)"):
		return nil, false, ""
	default:
		return nil, true, name + ": " + err.Error()
	}
}

// asks carries out every ask once: the key goes before the wake, so that a slow or a failed wake can't repeat it.
// After the key is taken, it reads the namespace and its record anew: one that is closed, going, or can't be read by
// now is not woken, and the visitor can ask again. An ask whose time can't be read, or lies more than a minute from
// the clock when the asks were read either way, is taken away without a wake and says why: it is no visit now, and a
// clock that differs is the likely cause. The time of the pass is not that clock: the hosts of a full pass can take
// longer than the minute an ask may lie from the waker's clock.
func asks(k kube.Cluster, clock func() time.Time) (lines []string, wrote bool) {
	cm, found, err := readConfigMap(k, AsksMap)
	if err != nil {
		return []string{err.Error()}, false
	}
	if !found {
		return nil, false
	}
	now := clock()
	for _, name := range slices.Sorted(maps.Keys(cm.Data)) {
		asked := cm.Data[name]
		version, err := takeAsk(k, cm.Metadata.ResourceVersion, name)
		if err != nil {
			lines = append(lines, name+": "+err.Error())
			if strings.Contains(err.Error(), "Conflict") {
				break // every next take would use the same old resourceVersion
			}
			continue
		}
		wrote = true
		if version != "" {
			cm.Metadata.ResourceVersion = version
		}
		at, err := time.Parse(time.RFC3339, asked)
		if err != nil {
			lines = append(lines, kube.OneLine(name, 100)+": a visit woke nothing: its time can't be read")
			continue // the key is gone, but no visit is carried out without a time
		}
		if age := now.Sub(at); age.Abs() > askWithin {
			direction := "ago"
			if age < 0 {
				direction = "ahead"
			}
			seconds := int64(age.Abs().Round(time.Second) / time.Second)
			lines = append(lines, fmt.Sprintf("%s: a visit of %ds %s woke nothing: the door and the waker may have clocks that differ",
				kube.OneLine(name, 100), seconds, direction))
			continue // the key is gone, but no visit is carried out far from its time
		}
		e, isEnv, readLines := readEnvironment(k, name)
		lines = append(lines, readLines...)
		if !isEnv || !e.sure() || e.Closed() || e.going(now) {
			continue
		}
		all, err := k.In(name).Workloads()
		if err != nil {
			lines = append(lines, name+": "+err.Error())
			continue
		}
		if !slices.ContainsFunc(all, func(w kube.Workload) bool { return w.Asleep() }) {
			continue // nothing there sleeps: a record of use would only keep it from sleeping
		}
		wrote = true
		if err := wakeOne(k, name); err != nil {
			lines = append(lines, name+": "+err.Error())
		}
	}
	return lines, wrote
}

// takeAsk removes one key and gives the resourceVersion that the next write is based on.
func takeAsk(k kube.Cluster, version, name string) (string, error) {
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": version},
		"data":     map[string]any{name: nil},
	})
	if err != nil {
		return "", err
	}
	out, err := k.In(system).Run(nil, "patch", "configmap", AsksMap, "--type=merge", "-o", "json", "-p", string(patch))
	if err != nil {
		return "", err
	}
	var cm struct {
		Metadata struct{ ResourceVersion string }
	}
	if err := json.Unmarshal([]byte(out), &cm); err != nil {
		return "", err
	}
	return cm.Metadata.ResourceVersion, nil
}

// wakeOne records the use before it wakes, so that a sleeping environment isn't deleted while it starts. A Deleting
// ends it: there is nothing to wake.
func wakeOne(k kube.Cluster, ns string) error {
	in := k.In(ns)
	if err := in.Touch(); err != nil {
		var gone kube.Deleting
		if errors.As(err, &gone) {
			return nil
		}
		return err
	}
	_, err := wake.Request(in, "")
	var gone kube.Deleting
	if errors.As(err, &gone) {
		return nil
	}
	return err
}

func readIngresses(k kube.Cluster) ([]Ingress, error) {
	var l struct{ Items []Ingress }
	err := k.Get(&l, "ingresses", "--all-namespaces")
	return l.Items, err
}

func readServices(k kube.Cluster) ([]Service, error) {
	var l struct{ Items []Service }
	err := k.Get(&l, "services", "--all-namespaces")
	return l.Items, err
}

// withRecords reads the record of use of the environments that would get a door, or already have one. The others
// change nothing, so their records are not read. A record that can't be read is doubt about that environment alone. The
// environments are changed in place; they belong to one pass and to nobody else.
func withRecords(k kube.Cluster, envs []Environment, workloads []kube.Workload, ingresses []Ingress, services []Service, servicesErr error, state hostsState, d door, s settings, now time.Time) ([]Environment, []string) {
	need := map[string]bool{}
	for _, h := range state.values {
		need[h.Environment] = true
	}
	for host := range d.hosts {
		for _, e := range envs {
			if own(host, e.Metadata.Name, s.domain) {
				need[e.Metadata.Name] = true
			}
		}
	}
	if servicesErr == nil {
		for _, h := range plan(envs, ingresses, services, workloads, s.domain, now) {
			need[h.Environment] = true
		}
	}
	var lines []string
	for i := range envs {
		name := envs[i].Metadata.Name
		if !need[name] {
			continue
		}
		record, unread, line := readRecord(k, name)
		envs[i].Record, envs[i].recordUnread = record, unread
		if line != "" {
			lines = append(lines, line)
		}
	}
	return envs, lines
}

// hostsState is what was read of ploceus-door-hosts.
type hostsState struct {
	values  map[string]Host
	version string
	found   bool // the ConfigMap is there
	broken  bool // its hosts key holds something that isn't a map
	unknown bool // the ConfigMap itself couldn't be read
	err     error
}

// hosts reads what the hosts are, plans and writes what differs. What can't be read changes nothing in that pass,
// except that a host with a ready workload goes even when the Services or the ConfigMap of the hosts can't be read:
// that is one door too many, never one too few.
func hosts(k kube.Cluster, envs []Environment, workloads []kube.Workload, s settings, now time.Time) (lines []string, wrote, hasDoor bool) {
	ingresses, err := readIngresses(k)
	if err != nil {
		return []string{err.Error()}, false, false
	}
	door := findDoor(ingresses)
	services, servicesErr := readServices(k)
	state := readHosts(k)
	for _, err := range []error{servicesErr, state.err} {
		if err != nil {
			lines = append(lines, err.Error())
		}
	}
	var records []string
	envs, records = withRecords(k, envs, workloads, ingresses, services, servicesErr, state, door, s, now)
	lines = append(lines, records...)

	ready := readyHosts(ingresses, workloads, envs, s.domain, now)
	desired := map[string]Host{}
	if servicesErr == nil {
		desired = plan(envs, ingresses, services, workloads, s.domain, now)
	} else {
		// The Services can't be read: only what is certainly too much goes.
		source := state.values
		if state.unknown || !state.found || state.broken {
			source = map[string]Host{}
			for host := range door.hosts {
				source[host] = Host{}
			}
		}
		for host, h := range source {
			if !ready[host] {
				desired[host] = h
			}
		}
	}
	// A record that can't be read may claim the environment: its door can stay, but none is made, also while the
	// Services can't be read. The environment is the one written beside the host, not the end of its name: web-a-demo
	// is a host of a-demo too.
	maps.DeleteFunc(desired, func(host string, h Host) bool {
		return !door.hosts[host] && inDoubt(envs, h)
	})

	// With the Services unread, a known hosts value still only loses the hosts that are certainly ready; a broken
	// one is left alone until the Services can be read.
	writeHostsAllowed := state.found && !state.unknown && (servicesErr == nil || !state.broken)
	current := state.values
	if state.unknown || !state.found {
		current = nil
	}
	written, wrote := writeDoor(k, desired, current, state, door, s.scheme, writeHostsAllowed)
	lines = append(lines, written...)
	return lines, wrote, len(desired) > 0
}

// inDoubt says whether the record of use of this host's environment can't be read.
func inDoubt(envs []Environment, h Host) bool {
	return slices.ContainsFunc(envs, func(e Environment) bool {
		return e.Metadata.Name == h.Environment && !e.sure()
	})
}

// readyHosts are the hosts whose Ingress names a Service that a ready workload of that name runs: their door is
// certainly too much, also when the selectors of the Services or the hosts couldn't be read.
func readyHosts(ingresses []Ingress, workloads []kube.Workload, envs []Environment, domain string, now time.Time) map[string]bool {
	byName := map[string]Environment{}
	for _, e := range envs {
		byName[e.Metadata.Name] = e
	}
	ready := map[string]map[string]bool{}
	for _, w := range workloads {
		if w.Replicas() > 0 && wake.IsReady(w) && w.ReplacedBy() == "" {
			if ready[w.Metadata.Namespace] == nil {
				ready[w.Metadata.Namespace] = map[string]bool{}
			}
			ready[w.Metadata.Namespace][w.Metadata.Name] = true
		}
	}
	found := map[string]bool{}
	for _, in := range ingresses {
		env, isEnv := byName[in.Metadata.Namespace]
		if !isEnv || in.Metadata.Namespace == system || in.Metadata.DeletionTimestamp != nil || env.Closed() || env.going(now) {
			continue
		}
		for _, rule := range in.Spec.Rules {
			if !own(rule.Host, env.Metadata.Name, domain) {
				continue
			}
			for _, name := range backends(rule) {
				if ready[in.Metadata.Namespace][name] {
					found[rule.Host] = true
				}
			}
		}
	}
	return found
}

// readHosts reads which hosts the waker wrote, and the resourceVersion to write over it. A key that can't be read is
// written over with that version; a ConfigMap that is missing needs the chart installed again.
func readHosts(k kube.Cluster) hostsState {
	cm, found, err := readConfigMap(k, HostsMap)
	if err != nil {
		return hostsState{values: map[string]Host{}, unknown: true, err: err}
	}
	if !found {
		return hostsState{values: map[string]Host{}, err: fmt.Errorf("ConfigMap %s/%s is missing: upgrade or reinstall the chart", system, HostsMap)}
	}
	state := hostsState{values: map[string]Host{}, version: cm.Metadata.ResourceVersion, found: true}
	if raw := cm.Data[HostsKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &state.values); err != nil {
			state.broken = true
			state.values = map[string]Host{}
			state.err = fmt.Errorf("the hosts in ConfigMap %s/%s can't be read: %w; removing the key %q repairs it", system, HostsMap, err, HostsKey)
		}
	}
	return state
}

// door is the Ingress in ploceus-system as it was read: the hosts it has, its annotations and its rules.
type door struct {
	version     string
	exists      bool
	hosts       map[string]bool
	annotations map[string]string
	rules       []Rule
}

func findDoor(ingresses []Ingress) door {
	d := door{hosts: map[string]bool{}, annotations: map[string]string{}}
	for _, in := range ingresses {
		if in.Metadata.Namespace != system || in.Metadata.Name != doorName {
			continue
		}
		d.exists, d.version, d.hosts = true, in.Metadata.ResourceVersion, map[string]bool{}
		d.annotations, d.rules = maps.Clone(in.Metadata.Annotations), slices.Clone(in.Spec.Rules)
		for _, rule := range in.Spec.Rules {
			d.hosts[rule.Host] = true
		}
	}
	return d
}

// matches says whether the Ingress is already what the waker would write for these hosts and this scheme. It
// compares what the waker owns: the traefik annotations and the rules.
func (d door) matches(hosts []string, scheme string) bool {
	if !d.exists {
		return false
	}
	set := map[string]bool{}
	for _, host := range hosts {
		set[host] = true
	}
	if !maps.Equal(d.hosts, set) || !sameTraefik(d.annotations, doorAnnotations(scheme)) {
		return false
	}
	return reflect.DeepEqual(d.rules, DoorRules(hosts))
}

// sameTraefik says whether the traefik annotations are exactly those wanted.
func sameTraefik(got, want map[string]string) bool {
	for key, value := range got {
		if strings.HasPrefix(key, "traefik.ingress.kubernetes.io/") && want[key] != value {
			return false
		}
	}
	for key, value := range want {
		if got[key] != value {
			return false
		}
	}
	return true
}

// writeDoor writes the two objects in the order that the door can always see: a host comes into the ConfigMap
// before the Ingress, and leaves the Ingress before the ConfigMap. Without a ConfigMap that can be written, only
// hosts leave the Ingress: none is added that the door wouldn't know.
func writeDoor(k kube.Cluster, desired map[string]Host, current map[string]Host, state hostsState, d door, scheme string, mayWriteHosts bool) (lines []string, wrote bool) {
	extra := false
	for host := range d.hosts {
		if _, keep := desired[host]; !keep {
			extra = true
			break
		}
	}
	if extra {
		var keep []string
		for host := range d.hosts {
			if _, still := desired[host]; still {
				keep = append(keep, host)
			}
		}
		slices.Sort(keep)
		if err := d.write(k, keep, scheme); err != nil {
			return []string{err.Error()}, true
		}
		wrote = true
	}
	if mayWriteHosts && (state.broken || !maps.Equal(current, desired)) {
		if err := writeHosts(k, desired, state.version); err != nil {
			return append(lines, err.Error()), true
		}
		wrote = true
	}
	if !mayWriteHosts {
		// The ConfigMap can't be written, but a door whose rules or annotations differ is still corrected for
		// the hosts it already has. A host that is missing stays missing until the ConfigMap is repaired.
		if !extra && d.exists && !d.matches(slices.Sorted(maps.Keys(d.hosts)), scheme) {
			if err := d.write(k, slices.Sorted(maps.Keys(d.hosts)), scheme); err != nil {
				return append(lines, err.Error()), true
			}
			wrote = true
		}
		return lines, wrote
	}
	missing := false
	hosts := make([]string, 0, len(desired))
	for host := range desired {
		if !d.hosts[host] {
			missing = true
		}
		hosts = append(hosts, host)
	}
	slices.Sort(hosts)
	if missing || !d.matches(hosts, scheme) {
		mayWrite := d.exists || len(hosts) > 0
		if err := d.write(k, hosts, scheme); err != nil {
			return append(lines, err.Error()), mayWrite
		}
		wrote = mayWrite
	}
	return lines, wrote
}

// write makes the Ingress with these hosts, replaces it, or deletes it when there is none.
func (d *door) write(k kube.Cluster, hosts []string, scheme string) error {
	if len(hosts) == 0 {
		if !d.exists {
			return nil
		}
		if _, err := k.In(system).Run(nil, "delete", "ingress", doorName, "--ignore-not-found"); err != nil {
			return err
		}
		d.exists, d.version, d.hosts, d.annotations, d.rules = false, "", map[string]bool{}, map[string]string{}, nil
		return nil
	}
	object, err := doorObject(hosts, scheme, d.version)
	if err != nil {
		return err
	}
	how := "replace"
	if !d.exists {
		how = "create"
	}
	out, err := k.In(system).Run(object, how, "-f", "-", "-o", "json")
	if err != nil {
		return err
	}
	var made struct {
		Metadata struct{ ResourceVersion string }
	}
	if json.Unmarshal([]byte(out), &made) == nil && made.Metadata.ResourceVersion != "" {
		d.version = made.Metadata.ResourceVersion
	}
	d.exists, d.hosts = true, map[string]bool{}
	for _, host := range hosts {
		d.hosts[host] = true
	}
	d.annotations, d.rules = doorAnnotations(scheme), DoorRules(hosts)
	return nil
}

// doorAnnotations are the ones Traefik reads of the door.
func doorAnnotations(scheme string) map[string]string {
	annotations := map[string]string{"traefik.ingress.kubernetes.io/router.priority": "1000000"}
	if scheme == "https" {
		annotations["traefik.ingress.kubernetes.io/router.entrypoints"] = "websecure"
		annotations["traefik.ingress.kubernetes.io/router.tls"] = "true"
	} else {
		annotations["traefik.ingress.kubernetes.io/router.entrypoints"] = "web"
	}
	return annotations
}

// DoorRules are one rule per host, each with path / and the Service door.
func DoorRules(hosts []string) []Rule {
	path := "/"
	port := Port{Number: 8080}
	rules := make([]Rule, len(hosts))
	for i, host := range hosts {
		var p Path
		p.Path, p.PathType = &path, "Prefix"
		p.Backend.Service = &ServiceRef{Name: doorName, Port: &port}
		rules[i] = Rule{Host: host, HTTP: &HTTP{Paths: []Path{p}}}
	}
	return rules
}

type doorIngress struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		ResourceVersion string            `json:"resourceVersion,omitempty"`
		Annotations     map[string]string `json:"annotations,omitempty"`
	} `json:"metadata"`
	Spec struct {
		Rules []Rule `json:"rules"`
	} `json:"spec"`
}

// doorObject is the one Ingress that answers for every sleeping host.
func doorObject(hosts []string, scheme, version string) ([]byte, error) {
	var object doorIngress
	object.APIVersion, object.Kind = "networking.k8s.io/v1", "Ingress"
	object.Metadata.Name, object.Metadata.Namespace = doorName, system
	object.Metadata.ResourceVersion, object.Metadata.Annotations = version, doorAnnotations(scheme)
	object.Spec.Rules = DoorRules(hosts)
	return json.Marshal(object)
}

func writeHosts(k kube.Cluster, hosts map[string]Host, version string) error {
	raw, err := json.Marshal(hosts)
	if err != nil {
		return err
	}
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": version},
		"data":     map[string]any{HostsKey: string(raw)},
	})
	if err != nil {
		return err
	}
	_, err = k.In(system).Run(nil, "patch", "configmap", HostsMap, "--type=merge", "-p", string(patch))
	return err
}
