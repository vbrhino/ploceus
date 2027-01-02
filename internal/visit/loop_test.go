package visit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/wake"
)

// pass is one full pass from what the fake cluster holds, for the tests that don't watch snapshots themselves.
func pass(k kube.Cluster, s settings, now time.Time) []string {
	envs, err := k.Environments()
	if err != nil {
		return []string{err.Error()}
	}
	var l struct{ Items []kube.Workload }
	if err := k.Get(&l, "deployments,statefulsets", "--all-namespaces"); err != nil {
		return []string{err.Error()}
	}
	return (&loop{}).pass(k, s, now, wake.Snapshot{At: now, Environments: envs, Workloads: l.Items})
}

// snapshotFrom is what a round would hand over of these environments and workloads at this time.
func snapshotFrom(t *testing.T, c *kubetest.Cluster, at time.Time, names []string, workloads ...kube.Workload) wake.Snapshot {
	t.Helper()
	snap := wake.Snapshot{At: at, Workloads: workloads}
	for _, name := range names {
		o := c.Namespace(name)
		if o == nil {
			t.Fatalf("no namespace %s", name)
		}
		var n kube.Namespace
		n.Metadata.Name, n.Metadata.Labels, n.Metadata.Annotations = name, o.Labels, o.Annotations
		n.Metadata.ResourceVersion, n.Metadata.CreationTimestamp = o.Version, o.Created
		if o.Deleting {
			at := time.Now().Format(time.RFC3339)
			n.Metadata.DeletionTimestamp = &at
		}
		snap.Environments = append(snap.Environments, n)
	}
	return snap
}

func newCluster(t *testing.T, activity map[string]string) (*kubetest.Cluster, kube.Cluster) {
	t.Helper()
	c := kubetest.Fake(t)
	c.Environment(system, 0, nil)
	c.Environment("demo", 0, activity)
	c.Put(system, HostsMap, map[string]string{})
	c.Put(system, AsksMap, nil)
	k, err := kube.Admin()
	if err != nil {
		t.Fatal(err)
	}
	k.Limit = kube.RunLimit
	return c, k
}

func sleepingIn(name, ns string) kube.Workload {
	w := workload(name, ns, map[string]string{"app": name})
	return w
}

func workloadList(t *testing.T, all ...kube.Workload) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"items": all})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func ingressMap(ns, host string, services ...string) map[string]any {
	name := "in"
	if ns == system {
		name = doorName
	}
	paths := []any{}
	for _, name := range services {
		paths = append(paths, map[string]any{
			"path": "/", "pathType": "Prefix",
			"backend": map[string]any{"service": map[string]any{"name": name, "port": map[string]any{"number": 8080}}},
		})
	}
	return map[string]any{
		"metadata": map[string]any{"name": name, "namespace": ns},
		"spec": map[string]any{"rules": []any{map[string]any{
			"host": host,
			"http": map[string]any{"paths": paths},
		}}},
	}
}

func doorMap(hosts ...string) map[string]any {
	rules := []any{}
	for _, host := range hosts {
		rules = append(rules, map[string]any{
			"host": host,
			"http": map[string]any{"paths": []any{map[string]any{
				"path": "/", "pathType": "Prefix",
				"backend": map[string]any{"service": map[string]any{"name": "door", "port": map[string]any{"number": 8080}}},
			}}},
		})
	}
	return map[string]any{
		"metadata": map[string]any{"name": doorName, "namespace": system, "annotations": doorAnnotations("http")},
		"spec":     map[string]any{"rules": rules},
	}
}

func serviceMap(ns, name, app string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "namespace": ns},
		"spec":     map[string]any{"selector": map[string]any{"app": app}},
	}
}

func putHosts(t *testing.T, c *kubetest.Cluster, hosts map[string]Host) {
	t.Helper()
	raw, err := json.Marshal(hosts)
	if err != nil {
		t.Fatal(err)
	}
	c.Put(system, HostsMap, map[string]string{HostsKey: string(raw)})
}

func hostsOf(t *testing.T, c *kubetest.Cluster) map[string]Host {
	t.Helper()
	cm := c.ConfigMap(system, HostsMap)
	if cm == nil {
		t.Fatal("no ConfigMap with the hosts")
	}
	hosts := map[string]Host{}
	if raw := cm.Data[HostsKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &hosts); err != nil {
			t.Fatal(err)
		}
	}
	return hosts
}

func ingressHosts(t *testing.T, c *kubetest.Cluster) []string {
	t.Helper()
	o := c.IngressObject(system, doorName)
	if o == nil {
		return nil
	}
	var hosts []string
	rules, _ := o["spec"].(map[string]any)["rules"].([]any)
	for _, rule := range rules {
		host, _ := rule.(map[string]any)["host"].(string)
		hosts = append(hosts, host)
	}
	return hosts
}

// Catches: an Ingress before the ConfigMap when a host comes, or the ConfigMap before the Ingress when it goes.
func TestTheLoopWritesInTheOrderTheDoorCanSee(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Workloads(workloadList(t, sleepingIn("web", "demo")))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))

	before := len(c.Writes())
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	writes := c.Writes()[before:]
	if len(writes) != 2 || !strings.Contains(writes[0], "patch configmap "+HostsMap) || !strings.Contains(writes[1], "create -f -") {
		t.Fatalf("a host comes: %v", writes)
	}
	if got := hostsOf(t, c); got["web-demo.example.test"].State != Asleep {
		t.Errorf("hosts: %v", got)
	}
	if got := ingressHosts(t, c); len(got) != 1 || got[0] != "web-demo.example.test" {
		t.Errorf("ingress: %v", got)
	}

	before = len(c.Writes())
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if writes := c.Writes()[before:]; len(writes) != 0 {
		t.Errorf("a second pass without a change wrote %v", writes)
	}

	c.Workloads(workloadList(t, ready(sleepingIn("web", "demo"))))
	before = len(c.Writes())
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	writes = c.Writes()[before:]
	if len(writes) != 2 || !strings.Contains(writes[0], "delete ingress "+doorName) || !strings.Contains(writes[1], "patch configmap "+HostsMap) {
		t.Fatalf("a host goes: %v", writes)
	}
	if got := hostsOf(t, c); len(got) != 0 {
		t.Errorf("hosts: %v", got)
	}
	if c.IngressObject(system, doorName) != nil {
		t.Error("the Ingress stayed")
	}
}

// Catches: a pass that stops between the two writes and leaves the next one without a way to make it whole.
func TestAPassStoppedInBetweenIsMadeWhole(t *testing.T) {
	t.Run("a host comes", func(t *testing.T) {
		c, k := newCluster(t, nil)
		c.Workloads(workloadList(t, sleepingIn("web", "demo")))
		c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
		c.Service("demo", serviceMap("demo", "web", "web"))
		fail := true
		c.Before(func(said string) string {
			if fail && strings.Contains(said, "create -f -") {
				fail = false
				return "Error from server (Conflict): the object has been modified"
			}
			return ""
		})
		if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) == 0 {
			t.Fatal("the failed Ingress was not said")
		}
		if got := hostsOf(t, c); len(got) != 1 || c.IngressObject(system, doorName) != nil {
			t.Fatalf("halfway: %v %v", got, c.IngressObject(system, doorName))
		}
		before := len(c.Writes())
		if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		writes := c.Writes()[before:]
		if len(writes) != 1 || !strings.Contains(writes[0], "create -f -") || c.IngressObject(system, doorName) == nil {
			t.Errorf("the next pass: %v", writes)
		}
	})

	t.Run("a host goes", func(t *testing.T) {
		c, k := newCluster(t, nil)
		putHosts(t, c, wanted("web-demo.example.test", "demo", Asleep))
		c.Ingress(system, ingressMap(system, "web-demo.example.test", "door"))
		c.Workloads(workloadList(t, ready(sleepingIn("web", "demo"))))
		c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
		c.Service("demo", serviceMap("demo", "web", "web"))
		fail := true
		c.Before(func(said string) string {
			if fail && strings.Contains(said, "delete ingress "+doorName) {
				fail = false
				return "the API server didn't answer"
			}
			return ""
		})
		if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) == 0 {
			t.Fatal("the failed deletion was not said")
		}
		if got := hostsOf(t, c); len(got) != 1 || c.IngressObject(system, doorName) == nil {
			t.Fatalf("halfway: %v %v", got, c.IngressObject(system, doorName))
		}
		before := len(c.Writes())
		if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		writes := c.Writes()[before:]
		if len(writes) != 2 || !strings.Contains(writes[0], "delete ingress "+doorName) || !strings.Contains(writes[1], "patch configmap "+HostsMap) {
			t.Errorf("the next pass: %v", writes)
		}
		if got := hostsOf(t, c); len(got) != 0 || c.IngressObject(system, doorName) != nil {
			t.Errorf("not whole: %v %v", got, c.IngressObject(system, doorName))
		}
	})
}

// Catches: an ask that wakes an environment that is awake, or one that is carried out twice.
func TestAnAskIsCarriedOutOnce(t *testing.T) {
	c, k := newCluster(t, map[string]string{"last": "2030-01-01T09:00:00Z"})
	c.Workloads(workloadList(t, sleepingIn("web", "demo"), sleepingIn("api", "demo")))
	c.Put(system, AsksMap, map[string]string{"demo": testNow.Format(time.RFC3339)})

	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := c.ConfigMap(system, AsksMap); got == nil || got.Data["demo"] != "" {
		t.Fatalf("the ask stayed: %+v", got)
	}
	if got := c.Record("demo"); got == nil || got.Data["last"] == "2030-01-01T09:00:00Z" {
		t.Errorf("no record of use: %+v", got)
	}
	was := wakeRequests(c)
	if was != 2 {
		t.Fatalf("%d of 2 sleeping workloads were queued", was)
	}
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if now := wakeRequests(c); now != was {
		t.Errorf("the same ask woke again: %d -> %d", was, now)
	}

	c.Environment("demo", 0, map[string]string{"last": "2030-01-01T09:00:00Z"})
	c.Workloads(workloadList(t, ready(sleepingIn("web", "demo")), ready(sleepingIn("api", "demo"))))
	c.Put(system, AsksMap, map[string]string{"demo": testNow.Format(time.RFC3339)})
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := c.Record("demo"); got == nil || got.Data["last"] != "2030-01-01T09:00:00Z" {
		t.Errorf("an awake environment got a record of use: %+v", got)
	}
	if now := wakeRequests(c); now != was {
		t.Errorf("an awake environment was woken: %d -> %d", was, now)
	}
}

func wakeRequests(c *kubetest.Cluster) int {
	n := 0
	for _, call := range c.Calls() {
		if strings.Contains(call, kube.QueuedKey) {
			n++
		}
	}
	return n
}

// Catches: a Touch or a wake for an environment that is closed, going, or has nothing asleep.
func TestAnAskOfWhatIsClosedGoingOrAwakeDoesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*kubetest.Cluster)
		works  []kube.Workload
	}{
		"closed": {func(c *kubetest.Cluster) {
			c.Change("demo", "", func(o *kubetest.Object) { o.Labels[kube.ClosedLabel] = kube.Cleaning })
		}, []kube.Workload{sleepingIn("web", "demo")}},
		"going": {func(c *kubetest.Cluster) {
			c.Change("demo", "", func(o *kubetest.Object) { o.Deleting = true })
		}, []kube.Workload{sleepingIn("web", "demo")}},
		"claimed": {func(c *kubetest.Cluster) {
			c.Change("demo", kube.Activity, func(o *kubetest.Object) { o.Data[kube.DeletingKey] = testNow.Format(time.RFC3339) })
		}, []kube.Workload{sleepingIn("web", "demo")}},
		"nothing sleeps": {func(*kubetest.Cluster) {}, []kube.Workload{ready(sleepingIn("web", "demo"))}},
	} {
		t.Run(name, func(t *testing.T) {
			fake, k := newCluster(t, map[string]string{"last": "2030-01-01T09:00:00Z"})
			c.change(fake)
			fake.Workloads(workloadList(t, c.works...))
			fake.Put(system, AsksMap, map[string]string{"demo": testNow.Format(time.RFC3339)})
			if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
				t.Fatalf("%v", lines)
			}
			if got := fake.ConfigMap(system, AsksMap); got == nil || got.Data["demo"] != "" {
				t.Errorf("the ask stayed: %+v", got)
			}
			if got := fake.Record("demo"); got == nil || got.Data["last"] != "2030-01-01T09:00:00Z" {
				t.Errorf("a record of use: %+v", got)
			}
			if n := wakeRequests(fake); n != 0 {
				t.Errorf("%d wakes", n)
			}
		})
	}

	t.Run("not an environment", func(t *testing.T) {
		fake, k := newCluster(t, nil)
		fake.Environment("plain", 0, map[string]string{"last": "2030-01-01T09:00:00Z"})
		fake.Change("plain", "", func(o *kubetest.Object) { delete(o.Labels, kube.EnvLabel) })
		fake.Workloads(workloadList(t, sleepingIn("web", "plain")))
		fake.Put(system, AsksMap, map[string]string{"plain": testNow.Format(time.RFC3339)})
		if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		if got := fake.ConfigMap(system, AsksMap); got == nil || got.Data["plain"] != "" {
			t.Errorf("the ask stayed: %+v", got)
		}
		if got := fake.Record("plain"); got == nil || got.Data["last"] != "2030-01-01T09:00:00Z" {
			t.Errorf("a record of use for a namespace that is no environment: %+v", got)
		}
		if n := wakeRequests(fake); n != 0 {
			t.Errorf("%d wakes", n)
		}
	})

	t.Run("a record that can't be read", func(t *testing.T) {
		fake, k := newCluster(t, map[string]string{"last": "2030-01-01T09:00:00Z"})
		fake.Workloads(workloadList(t, sleepingIn("web", "demo")))
		fake.Put(system, AsksMap, map[string]string{"demo": testNow.Format(time.RFC3339)})
		fake.Before(func(said string) string {
			if strings.Contains(said, "get -o json configmap "+kube.Activity) {
				return "the record of demo can't be read"
			}
			return ""
		})
		if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) == 0 {
			t.Error("the doubt wasn't said")
		}
		if got := fake.ConfigMap(system, AsksMap); got == nil || got.Data["demo"] != "" {
			t.Errorf("the ask stayed: %+v", got)
		}
		if got := fake.Record("demo"); got == nil || got.Data["last"] != "2030-01-01T09:00:00Z" {
			t.Errorf("a record of use in doubt: %+v", got)
		}
		if n := wakeRequests(fake); n != 0 {
			t.Errorf("%d wakes", n)
		}
	})
}

// Catches: an ask carried out long after the visit that wrote it or long before its own clock, one whose value can't
// be read, and a dropped ask that doesn't say why without the value that the door wrote.
func TestAnOldOrUnreadableAskIsTakenAwayWithoutAWake(t *testing.T) {
	const last = "2030-01-01T09:00:00Z"
	fake, k := newCluster(t, map[string]string{"last": last})
	for name, c := range map[string]struct {
		asked string
		line  string
		wakes bool
	}{
		"old": {
			asked: testNow.Add(-61 * time.Second).Format(time.RFC3339),
			line:  "demo: a visit of 61s ago woke nothing: the door and the waker may have clocks that differ",
		},
		"ahead": {
			asked: testNow.Add(61 * time.Second).Format(time.RFC3339),
			line:  "demo: a visit of 61s ahead woke nothing: the door and the waker may have clocks that differ",
		},
		"unreadable": {
			asked: "not a time",
			line:  "demo: a visit woke nothing: its time can't be read",
		},
		"ahead within the minute": {
			asked: testNow.Add(59 * time.Second).Format(time.RFC3339),
			wakes: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake.Environment("demo", 0, map[string]string{"last": last})
			fake.Workloads(workloadList(t, sleepingIn("web", "demo")))
			fake.Put(system, AsksMap, map[string]string{"demo": c.asked})
			before := wakeRequests(fake)
			lines := pass(k, settings{"example.test", "http"}, testNow)
			if c.wakes {
				if len(lines) != 0 {
					t.Fatalf("%v", lines)
				}
			} else if len(lines) != 1 || lines[0] != c.line {
				t.Fatalf("said %q, want %q", lines, c.line)
			}
			if got := fake.ConfigMap(system, AsksMap); got == nil || got.Data["demo"] != "" {
				t.Errorf("the ask stayed: %+v", got)
			}
			got, wakes := fake.Record("demo"), wakeRequests(fake)-before
			if c.wakes {
				if got == nil || got.Data["last"] == last || wakes == 0 {
					t.Errorf("the ask did not wake the environment: record %+v, %d wakes", got, wakes)
				}
				return
			}
			if got == nil || got.Data["last"] != last {
				t.Errorf("a record of use: %+v", got)
			}
			if wakes != 0 {
				t.Errorf("%d wakes", wakes)
			}
		})
	}
}

// Catches: an ask judged by the time the pass began rather than by the clock when the asks were read, so that a full
// pass whose reads took longer than a minute drops a visit although the clocks agree.
func TestAnAskIsJudgedByTheTimeTheAsksWereRead(t *testing.T) {
	const last = "2030-01-01T09:00:00Z"
	c, k := newCluster(t, map[string]string{"last": last})
	work := sleepingIn("web", "demo")
	c.Workloads(workloadList(t, work))
	c.Put(system, AsksMap, map[string]string{"demo": testNow.Add(61 * time.Second).Format(time.RFC3339)})
	var at atomic.Int64
	at.Store(testNow.UnixNano())
	c.Before(func(said string) string {
		if strings.Contains(said, "get -o json configmap "+AsksMap) {
			// The reads of the full pass before the asks took more than a minute.
			at.Store(testNow.Add(61 * time.Second).UnixNano())
		}
		return ""
	})
	l := &loop{clock: func() time.Time { return time.Unix(0, at.Load()).UTC() }}
	if lines := l.pass(k, settings{"example.test", "http"}, testNow, snapshotFrom(t, c, testNow, []string{system, "demo"}, work)); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got, wakes := c.Record("demo"), wakeRequests(c); got == nil || got.Data["last"] == last || wakes == 0 {
		t.Errorf("the ask did not wake the environment: record %+v, %d wakes", got, wakes)
	}
}

// Catches: a dropped ask whose line comes again, and a line that doesn't make the next pass full.
func TestADroppedAskIsSaidOnce(t *testing.T) {
	c, k := newCluster(t, nil)
	work := sleepingIn("web", "demo")
	c.Workloads(workloadList(t, work))
	c.Put(system, AsksMap, map[string]string{"demo": testNow.Add(-61 * time.Second).Format(time.RFC3339)})
	l, at := &loop{}, testNow
	line := "demo: a visit of 61s ago woke nothing: the door and the waker may have clocks that differ"
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 1 || lines[0] != line {
		t.Fatalf("said %q", lines)
	}
	if !l.wrote {
		t.Fatal("the dropped ask did not make the next pass full")
	}
	at = at.Add(2 * time.Second)
	before := len(c.Calls())
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
		t.Fatalf("the same ask was said again: %q", lines)
	}
	if calls := strings.Join(c.Calls()[before:], "\n"); !strings.Contains(calls, "get -o json ingresses") {
		t.Errorf("the pass after the line was not full: %q", calls)
	}
}

// Catches: an ask for ploceus-system, labelled as an environment with something asleep there, touching its record or
// waking its waker.
func TestAnAskForPloceusSystemDoesNothing(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Environment(system, 0, map[string]string{"last": "2030-01-01T09:00:00Z"})
	c.Workloads(workloadList(t, sleepingIn("waker", system)))
	c.Put(system, AsksMap, map[string]string{system: testNow.Format(time.RFC3339)})
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := c.ConfigMap(system, AsksMap); got == nil || got.Data[system] != "" {
		t.Errorf("the ask stayed: %+v", got)
	}
	if got := c.Record(system); got == nil || got.Data["last"] != "2030-01-01T09:00:00Z" {
		t.Errorf("a record of use: %+v", got)
	}
	if n := wakeRequests(c); n != 0 {
		t.Errorf("%d wakes", n)
	}
}

// Catches: no write at all when only the Services can't be read, and a host whose workload is ready kept.
func TestDoubtRemovesAReadyHost(t *testing.T) {
	c, k := newCluster(t, nil)
	putHosts(t, c, map[string]Host{
		"web-demo.example.test":   {Environment: "demo", State: Asleep},
		"sleep-demo.example.test": {Environment: "demo", State: Asleep},
	})
	c.Ingress(system, doorMap("web-demo.example.test", "sleep-demo.example.test"))
	c.Ingress("demo", map[string]any{
		"metadata": map[string]any{"name": "in", "namespace": "demo"},
		"spec": map[string]any{"rules": []any{
			map[string]any{"host": "web-demo.example.test", "http": map[string]any{"paths": []any{map[string]any{"backend": map[string]any{"service": map[string]any{"name": "web"}}}}}},
			map[string]any{"host": "sleep-demo.example.test", "http": map[string]any{"paths": []any{map[string]any{"backend": map[string]any{"service": map[string]any{"name": "sleep"}}}}}},
		}},
	})
	c.Workloads(workloadList(t, ready(sleepingIn("web", "demo")), sleepingIn("sleep", "demo")))
	c.Before(func(said string) string {
		if strings.Contains(said, "get -o json services") {
			return "the Services can't be read"
		}
		return ""
	})
	before := len(c.Writes())
	lines := pass(k, settings{"example.test", "http"}, testNow)
	if len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), "Services") {
		t.Errorf("the doubt wasn't said: %v", lines)
	}
	writes := c.Writes()[before:]
	if len(writes) != 2 || !strings.Contains(writes[0], "replace -f -") || !strings.Contains(writes[1], "patch configmap "+HostsMap) {
		t.Errorf("not the order of a host that goes: %v", writes)
	}
	if got := hostsOf(t, c); len(got) != 1 || got["sleep-demo.example.test"].State != Asleep {
		t.Errorf("hosts: %v", got)
	}
	if got := ingressHosts(t, c); len(got) != 1 || got[0] != "sleep-demo.example.test" {
		t.Errorf("ingress: %v", got)
	}

	before = len(c.Writes())
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) == 0 {
		t.Error("the doubt wasn't said again")
	}
	if writes := c.Writes()[before:]; len(writes) != 0 {
		t.Errorf("a doubt that changes nothing wrote %v", writes)
	}
}

// Catches: a setting that is off but still reads, writes or keeps a door that was left.
func TestOffRemovesTheOldDoorAndReadsNothing(t *testing.T) {
	t.Setenv("PLOCEUS_DOOR", "")
	c := kubetest.Fake(t)
	c.Environment(system, 0, nil)
	c.Ingress(system, ingressMap(system, "web-demo.example.test", "door"))
	var log strings.Builder
	Tend(context.Background(), &log, nil)
	if c.IngressObject(system, doorName) != nil {
		t.Error("the old door stayed")
	}
	for _, call := range c.Calls() {
		if strings.HasPrefix(call, "get") || strings.Contains(call, " get ") {
			t.Errorf("it read: %q", call)
		}
	}
	if log.String() != "" {
		t.Errorf("said %q", log.String())
	}
}

// A wait here has room on a busy machine: the retry is two seconds, and the test ends when the door is gone.
func TestOffTriesAgainUntilTheDoorIsGone(t *testing.T) {
	t.Setenv("PLOCEUS_DOOR", "")
	c := kubetest.Fake(t)
	c.Environment(system, 0, nil)
	c.Ingress(system, ingressMap(system, "web-demo.example.test", "door"))
	fail := true
	c.Before(func(said string) string {
		if fail && strings.Contains(said, "delete ingress "+doorName) {
			fail = false
			return "the API server didn't answer"
		}
		return ""
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	Tend(ctx, &strings.Builder{}, nil)
	if c.IngressObject(system, doorName) != nil {
		t.Error("the old door stayed")
	}
}

// Catches: one record of use that can't be read stopping the pass, so a ready host of another environment keeps its
// door over a running service.
func TestARecordThatCantBeReadKeepsNoReadyHost(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Environment("other", 0, nil)
	putHosts(t, c, map[string]Host{
		"web-demo.example.test":  {Environment: "demo", State: Asleep},
		"web-other.example.test": {Environment: "other", State: Asleep},
	})
	c.Ingress(system, doorMap("web-demo.example.test", "web-other.example.test"))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	c.Workloads(workloadList(t, ready(sleepingIn("web", "demo"))))
	c.Before(func(said string) string {
		if strings.Contains(said, "configmap "+kube.Activity) && strings.Contains(said, "-n other") {
			return "the record of other can't be read"
		}
		return ""
	})
	before := len(c.Writes())
	lines := pass(k, settings{"example.test", "http"}, testNow)
	if !strings.Contains(strings.Join(lines, "\n"), "other") {
		t.Errorf("the doubt wasn't said: %v", lines)
	}
	if writes := c.Writes()[before:]; len(writes) != 2 || !strings.Contains(writes[0], "delete ingress "+doorName) {
		t.Errorf("the ready host stayed: %v", writes)
	}
	if got := ingressHosts(t, c); len(got) != 0 {
		t.Errorf("ingress: %v", got)
	}
	if got := hostsOf(t, c); len(got) != 0 {
		t.Errorf("hosts: %v", got)
	}
}

// Catches: a record of an environment that can't be read keeping its door although what was read says that it must
// go, and doubt taking the door of what certainly sleeps.
func TestARecordThatCantBeReadChangesOnlyTheClaim(t *testing.T) {
	for name, c := range map[string]struct {
		change   func(*kubetest.Cluster)
		workload kube.Workload
		service  string
		goes     bool
	}{
		"a selected workload is ready": {
			change: func(*kubetest.Cluster) {}, workload: ready(sleepingIn("shop", "demo")), service: "shop", goes: true,
		},
		"the environment is closed": {
			change: func(fake *kubetest.Cluster) {
				fake.Change("demo", "", func(o *kubetest.Object) { o.Labels[kube.ClosedLabel] = kube.Cleaning })
			},
			workload: sleepingIn("web", "demo"), service: "web", goes: true,
		},
		"what sleeps certainly stays": {
			change: func(*kubetest.Cluster) {}, workload: sleepingIn("web", "demo"), service: "web",
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake, k := newCluster(t, nil)
			c.change(fake)
			putHosts(t, fake, wanted("web-demo.example.test", "demo", Asleep))
			fake.Ingress(system, doorMap("web-demo.example.test"))
			fake.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
			fake.Service("demo", serviceMap("demo", "web", c.service))
			fake.Workloads(workloadList(t, c.workload))
			fake.Before(func(said string) string {
				if strings.Contains(said, "configmap "+kube.Activity) && strings.Contains(said, "-n demo") {
					return "the record of demo can't be read"
				}
				return ""
			})
			before := len(fake.Writes())
			lines := pass(k, settings{"example.test", "http"}, testNow)
			if !strings.Contains(strings.Join(lines, "\n"), "demo") {
				t.Errorf("the doubt wasn't said: %v", lines)
			}
			writes := fake.Writes()[before:]
			if !c.goes {
				if len(writes) != 0 {
					t.Errorf("a host that certainly sleeps was changed: %v", writes)
				}
				if got := hostsOf(t, fake); len(got) != 1 || got["web-demo.example.test"].State != Asleep {
					t.Errorf("hosts: %v", got)
				}
				if got := ingressHosts(t, fake); len(got) != 1 || got[0] != "web-demo.example.test" {
					t.Errorf("ingress: %v", got)
				}
				return
			}
			if len(writes) != 2 || !strings.Contains(writes[0], "delete ingress "+doorName) || !strings.Contains(writes[1], "patch configmap "+HostsMap) {
				t.Errorf("not the order of a host that goes: %v", writes)
			}
			if got := hostsOf(t, fake); len(got) != 0 {
				t.Errorf("hosts: %v", got)
			}
			if got := ingressHosts(t, fake); len(got) != 0 {
				t.Errorf("ingress: %v", got)
			}
		})
	}
}

// Catches: a record that can't be read hiding a claim, so that a door is made for an environment that is being
// deleted.
func TestARecordThatCantBeReadMakesNoDoor(t *testing.T) {
	c, k := newCluster(t, map[string]string{kube.DeletingKey: testNow.Format(time.RFC3339)})
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	c.Workloads(workloadList(t, sleepingIn("web", "demo")))
	c.Before(func(said string) string {
		if strings.Contains(said, "configmap "+kube.Activity) {
			return "the record of demo can't be read"
		}
		return ""
	})
	before := len(c.Writes())
	pass(k, settings{"example.test", "http"}, testNow)
	if writes := c.Writes()[before:]; len(writes) != 0 {
		t.Errorf("a door was made in doubt: %v", writes)
	}
}

// Catches: a door made in doubt for a host that only the ConfigMap has, also while the Services can't be read; and an
// environment found by the end of a host's name, where web-a-demo.example.test would be taken for a host of demo.
func TestNoDoorIsMadeInDoubtAlsoWithoutTheServices(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Environment("a-demo", 0, nil)
	putHosts(t, c, map[string]Host{
		"web-demo.example.test":   {Environment: "demo", State: Asleep},
		"web-a-demo.example.test": {Environment: "a-demo", State: Asleep},
	})
	c.Before(func(said string) string {
		if strings.Contains(said, "configmap "+kube.Activity) && strings.Contains(said, "-n demo") {
			return "the record of demo can't be read"
		}
		if strings.Contains(said, "get -o json services") {
			return "the Services can't be read"
		}
		return ""
	})
	if lines := pass(k, settings{"example.test", "http"}, testNow); !strings.Contains(strings.Join(lines, "\n"), "Services") {
		t.Errorf("the doubt wasn't said: %v", lines)
	}
	if got := ingressHosts(t, c); len(got) != 1 || got[0] != "web-a-demo.example.test" {
		t.Errorf("ingress: %v", got)
	}
	if got := hostsOf(t, c); len(got) != 1 || got["web-a-demo.example.test"].Environment != "a-demo" {
		t.Errorf("hosts: %v", got)
	}
}

// Catches: a missing or broken ConfigMap of the hosts keeping every host in the Ingress, so a ready host stays over a
// running service until somebody repairs it.
func TestAReadyHostLeavesWhenTheHostsCantBeRead(t *testing.T) {
	for _, c := range []struct {
		name    string
		breakIt func(*kubetest.Cluster)
	}{
		{"missing", func(fake *kubetest.Cluster) {
			fake.Before(func(said string) string {
				if strings.Contains(said, "get -o json configmap "+HostsMap) {
					return `Error from server (NotFound): configmaps "` + HostsMap + `" not found`
				}
				return ""
			})
		}},
		{"broken", func(fake *kubetest.Cluster) {
			fake.Put(system, HostsMap, map[string]string{HostsKey: "{broken"})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, k := newCluster(t, nil)
			c.breakIt(fake)
			fake.Ingress(system, doorMap("web-demo.example.test"))
			fake.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
			fake.Service("demo", serviceMap("demo", "web", "web"))
			fake.Workloads(workloadList(t, ready(sleepingIn("web", "demo"))))
			if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) == 0 {
				t.Error("the doubt wasn't said")
			}
			if got := ingressHosts(t, fake); len(got) != 0 {
				t.Errorf("ingress: %v", got)
			}
			if c.name == "broken" {
				if got := hostsOf(t, fake); len(got) != 0 {
					t.Errorf("the broken hosts were not written over: %v", got)
				}
			}
		})
	}
}

// Catches: a door whose hosts are right but whose scheme or rules are not, which is never corrected.
func TestTheDoorIsReplacedWhenItsRulesChange(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Workloads(workloadList(t, sleepingIn("web", "demo")))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	annotations := func() map[string]any {
		o := c.IngressObject(system, doorName)
		if o == nil {
			t.Fatal("no door")
		}
		all, _ := o["metadata"].(map[string]any)["annotations"].(map[string]any)
		return all
	}
	if got := annotations()["traefik.ingress.kubernetes.io/router.entrypoints"]; got != "web" {
		t.Fatalf("entrypoints: %v", got)
	}
	before := len(c.Writes())
	if lines := pass(k, settings{"example.test", "https"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	writes := c.Writes()[before:]
	if len(writes) != 1 || !strings.Contains(writes[0], "replace -f -") {
		t.Fatalf("the changed rules were not written: %v", writes)
	}
	got := annotations()
	if got["traefik.ingress.kubernetes.io/router.entrypoints"] != "websecure" || got["traefik.ingress.kubernetes.io/router.tls"] != "true" {
		t.Errorf("annotations: %v", got)
	}
	before = len(c.Writes())
	if lines := pass(k, settings{"example.test", "https"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if writes := c.Writes()[before:]; len(writes) != 0 {
		t.Errorf("a second pass without a change wrote %v", writes)
	}
}

// Catches: carrying out every ask before a ready host leaves its door.
func TestTheHostsGoBeforeTheAsks(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Environment("other", 0, map[string]string{"last": "2030-01-01T09:00:00Z"})
	putHosts(t, c, wanted("web-demo.example.test", "demo", Asleep))
	c.Ingress(system, doorMap("web-demo.example.test"))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	c.Workloads(workloadList(t, ready(sleepingIn("web", "demo")), sleepingIn("job", "other")))
	c.Put(system, AsksMap, map[string]string{"other": testNow.Format(time.RFC3339)})
	before := len(c.Writes())
	if lines := pass(k, settings{"example.test", "http"}, testNow); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	writes := c.Writes()[before:]
	if len(writes) == 0 || !strings.Contains(writes[0], "delete ingress "+doorName) {
		t.Errorf("an ask went before the ready host left: %v", writes)
	}
}

// Catches: an ask for an environment with an expired claim that is used up without a wake, because the waker asks the
// cluster for the time and the janitor may not create a ConfigMap.
func TestTheWakerCountsOnItsOwnClock(t *testing.T) {
	t.Setenv("PLOCEUS_DOOR", "on")
	domain, scheme := config.Domain, config.Scheme
	config.Domain, config.Scheme = "example.test", "http"
	t.Cleanup(func() { config.Domain, config.Scheme = domain, scheme })

	c, _ := newCluster(t, map[string]string{
		"last":           "2030-01-01T09:00:00Z",
		kube.DeletingKey: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	})
	c.Workloads(workloadList(t, sleepingIn("web", "demo")))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	c.Put(system, AsksMap, map[string]string{"demo": time.Now().UTC().Format(time.RFC3339)})
	c.Before(func(said string) string {
		if strings.Contains(said, "create configmap ploceus-clock") {
			return "Error from server (Forbidden): configmaps is forbidden: the janitor may not create"
		}
		return ""
	})

	latest := &wake.Latest{}
	latest.Put(snapshotFrom(t, c, time.Now(), []string{system, "demo"}, sleepingIn("web", "demo")))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		Tend(ctx, &strings.Builder{}, latest)
		close(done)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for wakeRequests(c) == 0 {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the ask woke nothing")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Tend did not end when its context did")
	}
	for _, call := range c.Calls() {
		if strings.Contains(call, "create configmap ploceus-clock") {
			t.Errorf("the waker asked the cluster for the time: %q", call)
		}
	}
	if got := c.Record("demo"); got == nil || got.Data[kube.DeletingKey] != "" {
		t.Errorf("the expired claim stayed: %+v", got)
	}
}

// Catches: a tick without a snapshot forgetting what the last pass said, so the same line comes again at every round.
func TestATickWithoutASnapshotKeepsWhatWasSaid(t *testing.T) {
	t.Setenv("PLOCEUS_DOOR", "on")
	domain, scheme := config.Domain, config.Scheme
	config.Domain, config.Scheme = "example.test", "http"
	t.Cleanup(func() { config.Domain, config.Scheme = domain, scheme })

	c, _ := newCluster(t, nil)
	c.Workloads(workloadList(t, sleepingIn("web", "demo")))
	passed := make(chan struct{})
	var once sync.Once
	c.Before(func(said string) string {
		if strings.Contains(said, "configmap "+AsksMap) {
			once.Do(func() { close(passed) }) // the last read of a full pass
		}
		if strings.Contains(said, "get -o json ingresses") {
			return "the Ingresses can't be read"
		}
		return ""
	})
	latest := &wake.Latest{}
	var log strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		Tend(ctx, &log, latest)
		close(done)
	}()
	snap := snapshotFrom(t, c, time.Now(), []string{system, "demo"}, sleepingIn("web", "demo"))
	latest.Put(snap)
	select {
	case <-passed:
	case <-time.After(15 * time.Second):
		cancel()
		<-done
		t.Fatal("the first pass didn't run")
	}
	time.Sleep(4 * every) // a round slower than the loop leaves ticks with no snapshot
	before := len(c.Calls())
	snap = snapshotFrom(t, c, time.Now(), []string{system, "demo"}, sleepingIn("web", "demo"))
	latest.Put(snap)
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(strings.Join(c.Calls()[before:], "\n"), "get -o json ingresses") {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("the pass after the tick with no snapshot didn't run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	if got := strings.Count(log.String(), "the Ingresses can't be read"); got != 1 {
		t.Errorf("the same line was written %d times: %q", got, log.String())
	}
}

// Catches: PLOCEUS_DOOR=on not being the setting that starts the loop.
func TestTendWithTheSettingOnBuildsTheDoor(t *testing.T) {
	t.Setenv("PLOCEUS_DOOR", "on")
	domain, scheme := config.Domain, config.Scheme
	config.Domain, config.Scheme = "example.test", "http"
	t.Cleanup(func() { config.Domain, config.Scheme = domain, scheme })

	c, _ := newCluster(t, nil)
	c.Workloads(workloadList(t, sleepingIn("web", "demo")))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))

	latest := &wake.Latest{}
	latest.Put(snapshotFrom(t, c, time.Now(), []string{system, "demo"}, sleepingIn("web", "demo")))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		Tend(ctx, &strings.Builder{}, latest)
		close(done)
	}()
	deadline := time.Now().Add(30 * time.Second)
	for len(ingressHosts(t, c)) == 0 {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the door was not made")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Tend did not end when its context did")
	}
}

// Catches: a pass that reads the cluster although nothing sleeps, waits or starts and the last full pass left no door.
func TestNothingSleepsAsksNothing(t *testing.T) {
	c, k := newCluster(t, nil)
	work := ready(sleepingIn("web", "demo"))
	c.Workloads(workloadList(t, work))
	l, at := &loop{}, testNow
	snap := snapshotFrom(t, c, at, []string{system, "demo"}, work)
	if lines := l.pass(k, settings{"example.test", "http"}, at, snap); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if l.door {
		t.Fatal("a door for a service that runs")
	}
	for i := 1; i <= 3; i++ {
		at = at.Add(time.Second)
		snap = snapshotFrom(t, c, at, []string{system, "demo"}, work)
		before := len(c.Calls())
		if lines := l.pass(k, settings{"example.test", "http"}, at, snap); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		if got := c.Calls()[before:]; len(got) != 0 {
			t.Errorf("pass %d asked %d times: %q", i, len(got), got)
		}
	}
	at = at.Add(31 * time.Second)
	snap = snapshotFrom(t, c, at, []string{system, "demo"}, work)
	before := len(c.Calls())
	if lines := l.pass(k, settings{"example.test", "http"}, at, snap); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := c.Calls()[before:]; len(got) != 0 {
		t.Errorf("a pass after thirty seconds asked %d times although nothing sleeps: %q", len(got), got)
	}
}

// Catches: a difference in a workload that neither sleeps, waits nor starts making a full pass while there is no door.
func TestADifferenceWhileNothingSleepsAsksNothing(t *testing.T) {
	c, k := newCluster(t, nil)
	running := ready(sleepingIn("web", "demo"))
	c.Workloads(workloadList(t, running))
	l, at := &loop{}, testNow
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, running)); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if l.door || l.wrote || l.failed {
		t.Fatalf("the first pass ended with door=%t wrote=%t failed=%t", l.door, l.wrote, l.failed)
	}
	stopped := running
	stopped.Status.ReadyReplicas = 0
	at = at.Add(2 * time.Second)
	before := len(c.Calls())
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, stopped)); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := c.Calls()[before:]; len(got) != 0 {
		t.Errorf("a difference that nothing asleep makes asked %d times: %q", len(got), got)
	}
}

// Catches: a pass whose calls grow with the environments it holds, although nothing changed.
func TestCallsDoNotGrowWithTheEnvironments(t *testing.T) {
	c, k := newCluster(t, nil)
	names := []string{system}
	var works []kube.Workload
	for i := range 20 {
		ns := fmt.Sprintf("env%d", i)
		c.Environment(ns, 0, nil)
		names = append(names, ns)
		host := "web-" + ns + ".example.test"
		c.Ingress(ns, ingressMap(ns, host, "web"))
		c.Service(ns, serviceMap(ns, "web", "web"))
		works = append(works, sleepingIn("web", ns))
	}
	c.Workloads(workloadList(t, works...))
	l, at := &loop{}, testNow
	for i := range 2 { // the first pass writes the doors, the second confirms them
		at = at.Add(2 * time.Second)
		if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, names, works...)); len(lines) != 0 {
			t.Fatalf("pass %d: %v", i, lines)
		}
	}
	at = at.Add(2 * time.Second)
	before := len(c.Calls())
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, names, works...)); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := c.Calls()[before:]; len(got) != 1 || !strings.Contains(got[0], "configmap "+AsksMap) {
		t.Errorf("a steady pass asked %d times: %q", len(got), got)
	}
}

// Catches: a snapshot that says a service is ready leaving its door until the next full pass, or for ever.
func TestASnapshotThatSaysReadyTakesTheHostOut(t *testing.T) {
	c, k := newCluster(t, nil)
	sleeping := sleepingIn("web", "demo")
	c.Workloads(workloadList(t, sleeping))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	l, at := &loop{}, testNow
	snap := snapshotFrom(t, c, at, []string{system, "demo"}, sleeping)
	if lines := l.pass(k, settings{"example.test", "http"}, at, snap); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := ingressHosts(t, c); len(got) != 1 {
		t.Fatalf("no door: %v", got)
	}
	at = at.Add(2 * time.Second)
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, sleeping)); len(lines) != 0 {
		t.Fatalf("the pass after the write: %v", lines)
	}
	at = at.Add(2 * time.Second)
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, ready(sleepingIn("web", "demo")))); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := ingressHosts(t, c); len(got) != 0 {
		t.Errorf("the door of a ready service stayed: %v", got)
	}
}

// Catches: a comparison that misses what plan reads, or one that counts a resourceVersion or a note.
func TestDiffSeesWhatPlanLooksAt(t *testing.T) {
	plain := func() kube.Workload { return workload("web", "demo", map[string]string{"app": "web"}) }
	base := wake.Snapshot{Environments: []kube.Namespace{environment("demo").Namespace}, Workloads: []kube.Workload{plain()}}
	before := readSnapshot(testNow, base)
	for name, change := range map[string]func(*kube.Workload){
		"waits":       func(w *kube.Workload) { *w = queued(*w, testNow) },
		"starts":      func(w *kube.Workload) { *w = waking(*w, testNow) },
		"is ready":    func(w *kube.Workload) { *w = ready(*w) },
		"is replaced": func(w *kube.Workload) { w.Metadata.Annotations[kube.ReplacedKey] = "session" },
		"stands in": func(w *kube.Workload) {
			w.Metadata.Labels = map[string]string{kube.DevLabel: "web"}
		},
		"pod labels":   func(w *kube.Workload) { w.Spec.Template.Metadata.Labels["app"] = "api" },
		"wakes since":  func(w *kube.Workload) { *w = waking(*w, testNow.Add(-time.Minute)) },
		"has replicas": func(w *kube.Workload) { one := 1; w.Spec.Replicas = &one },
	} {
		w := plain()
		change(&w)
		if !differs(before, readSnapshot(testNow, wake.Snapshot{Environments: base.Environments, Workloads: []kube.Workload{w}})) {
			t.Errorf("a workload that %s read the same", name)
		}
	}
	for name, change := range map[string]func(*kube.Namespace){
		"has another name": func(n *kube.Namespace) { n.Metadata.Name = "other" },
		"is closed":        func(n *kube.Namespace) { n.Metadata.Labels[kube.ClosedLabel] = kube.Cleaning },
		"is going":         func(n *kube.Namespace) { at := testNow.Format(time.RFC3339); n.Metadata.DeletionTimestamp = &at },
	} {
		n := environment("demo").Namespace
		change(&n)
		if !differs(before, readSnapshot(testNow, wake.Snapshot{Environments: []kube.Namespace{n}, Workloads: base.Workloads})) {
			t.Errorf("an environment that %s read the same", name)
		}
	}
	w := plain()
	w.Metadata.ResourceVersion = "99"
	w.Metadata.Annotations["note"] = "another"
	n := environment("demo").Namespace
	n.Metadata.ResourceVersion = "99"
	n.Metadata.Annotations = map[string]string{"note": "another"}
	if differs(before, readSnapshot(testNow, wake.Snapshot{Environments: []kube.Namespace{n}, Workloads: []kube.Workload{w}})) {
		t.Error("a new resourceVersion or note counts as a change")
	}
	slow := plain()
	slow = waking(slow, testNow)
	snap := wake.Snapshot{Environments: base.Environments, Workloads: []kube.Workload{slow}}
	if !differs(readSnapshot(testNow, snap), readSnapshot(testNow.Add(wake.StuckAfter+time.Second), snap)) {
		t.Error("a start that became slow by time alone read the same")
	}
}

// Catches: a new Ingress or a door changed by hand put right before the thirty seconds that look again.
func TestWhatTheSnapshotDoesNotShowWaitsForTheFullPass(t *testing.T) {
	t.Run("a new Ingress", func(t *testing.T) {
		c, k := newCluster(t, nil)
		work := sleepingIn("web", "demo")
		c.Workloads(workloadList(t, work))
		l, at := &loop{}, testNow
		if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
		c.Service("demo", serviceMap("demo", "web", "web"))
		at = at.Add(2 * time.Second)
		before := len(c.Calls())
		if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		if got := c.Calls()[before:]; len(got) != 0 {
			t.Errorf("the pass before thirty seconds asked %q", got)
		}
		if got := ingressHosts(t, c); len(got) != 0 {
			t.Errorf("the new Ingress made a door at once: %v", got)
		}
		at = at.Add(30 * time.Second)
		if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		if got := ingressHosts(t, c); len(got) != 1 || got[0] != "web-demo.example.test" {
			t.Errorf("after thirty seconds: %v", got)
		}
	})

	t.Run("a door changed by hand", func(t *testing.T) {
		c, k := newCluster(t, nil)
		work := sleepingIn("web", "demo")
		c.Workloads(workloadList(t, work))
		c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
		c.Service("demo", serviceMap("demo", "web", "web"))
		l, at := &loop{}, testNow
		if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		at = at.Add(2 * time.Second)
		if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
			t.Fatalf("the pass after the write: %v", lines)
		}
		o := c.IngressObject(system, doorName)
		if o == nil {
			t.Fatal("no door")
		}
		o["metadata"].(map[string]any)["annotations"].(map[string]any)["traefik.ingress.kubernetes.io/router.entrypoints"] = "websecure"
		at = at.Add(2 * time.Second)
		if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		if got := c.IngressObject(system, doorName)["metadata"].(map[string]any)["annotations"].(map[string]any)["traefik.ingress.kubernetes.io/router.entrypoints"]; got != "websecure" {
			t.Errorf("the door was put right before thirty seconds: %v", got)
		}
		at = at.Add(30 * time.Second)
		if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
			t.Fatalf("%v", lines)
		}
		if got := c.IngressObject(system, doorName)["metadata"].(map[string]any)["annotations"].(map[string]any)["traefik.ingress.kubernetes.io/router.entrypoints"]; got != "web" {
			t.Errorf("the door after thirty seconds: %v", got)
		}
	})
}

// Catches: a pass after one that wrote not looking at the Ingresses, so a write that half arrived is not made whole at once.
func TestAPassAfterAWriteIsFull(t *testing.T) {
	c, k := newCluster(t, nil)
	work := sleepingIn("web", "demo")
	c.Workloads(workloadList(t, work))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	l, at := &loop{}, testNow
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if !l.wrote {
		t.Fatal("the first pass wrote nothing")
	}
	at = at.Add(2 * time.Second)
	before := len(c.Calls())
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	if got := strings.Join(c.Calls()[before:], "\n"); !strings.Contains(got, "get -o json ingresses") {
		t.Errorf("the pass after a write was not full: %q", got)
	}
}

// Catches: a full pass that failed at one of its calls and is not made whole by the next pass.
func TestAFailedFullPassComesAgain(t *testing.T) {
	for name, broken := range map[string]string{
		"the Ingresses":   "get -o json ingresses",
		"the Services":    "get -o json services",
		"the hosts":       "configmap " + HostsMap,
		"the asks":        "configmap " + AsksMap,
		"a record of use": "configmap " + kube.Activity,
	} {
		t.Run(name, func(t *testing.T) {
			c, k := newCluster(t, nil)
			work := sleepingIn("web", "demo")
			c.Workloads(workloadList(t, work))
			if name != "the asks" { // without a door, only the failure can bring the next full pass
				c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
				c.Service("demo", serviceMap("demo", "web", "web"))
			}
			fail := true
			c.Before(func(said string) string {
				if fail && strings.Contains(said, broken) {
					fail = false
					return "the call failed"
				}
				return ""
			})
			l, at := &loop{}, testNow
			snap := snapshotFrom(t, c, at, []string{system, "demo"}, work)
			if lines := l.pass(k, settings{"example.test", "http"}, at, snap); len(lines) == 0 {
				t.Fatal("the failure was not said")
			}
			at = at.Add(2 * time.Second)
			before := len(c.Calls())
			l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work))
			calls := strings.Join(c.Calls()[before:], "\n")
			if !strings.Contains(calls, "get -o json ingresses") {
				t.Errorf("the pass after a failure was not full: %q", calls)
			}
			if broken != "get -o json ingresses" && !strings.Contains(calls, broken) {
				t.Errorf("the failed call was not made again: %q", calls)
			}
		})
	}
}

// Catches: a snapshot older than ten seconds or one that was used already changing the cluster.
func TestAnOldOrUsedSnapshotWritesNothing(t *testing.T) {
	c, k := newCluster(t, nil)
	work := sleepingIn("web", "demo")
	c.Workloads(workloadList(t, work))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	snap := snapshotFrom(t, c, testNow, []string{system, "demo"}, work)
	before := len(c.Calls())
	if lines := (&loop{}).pass(k, settings{"example.test", "http"}, testNow.Add(wake.SnapshotAge+time.Second), snap); len(lines) == 0 {
		t.Error("an old snapshot was used without a word")
	}
	if got := c.Calls()[before:]; len(got) != 0 {
		t.Errorf("an old snapshot asked %q", got)
	}
	latest := &wake.Latest{}
	latest.Put(snap)
	if _, ok := latest.Take(); !ok {
		t.Fatal("the first take gave nothing")
	}
	if _, ok := latest.Take(); ok {
		t.Error("a used snapshot was taken again")
	}
}

// Catches: an ask that wakes an environment it saw open, although it has been closed before the key was taken.
func TestAnAskForAnEnvironmentClosedInTheMeantimeDoesNothing(t *testing.T) {
	c, k := newCluster(t, nil)
	work := sleepingIn("web", "demo")
	c.Workloads(workloadList(t, work))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	l, at := &loop{}, testNow
	snap := snapshotFrom(t, c, at, []string{system, "demo"}, work)
	if lines := l.pass(k, settings{"example.test", "http"}, at, snap); len(lines) != 0 {
		t.Fatalf("%v", lines)
	}
	at = at.Add(2 * time.Second)
	if lines := l.pass(k, settings{"example.test", "http"}, at, snapshotFrom(t, c, at, []string{system, "demo"}, work)); len(lines) != 0 {
		t.Fatalf("the pass after the write: %v", lines)
	}
	c.Change("demo", "", func(o *kubetest.Object) { o.Labels[kube.ClosedLabel] = kube.Cleaning })
	c.Put(system, AsksMap, map[string]string{"demo": at.Format(time.RFC3339)})
	at = at.Add(2 * time.Second)
	if lines := l.pass(k, settings{"example.test", "http"}, at, snap); len(lines) != 0 {
		t.Errorf("%v", lines)
	}
	if got := c.ConfigMap(system, AsksMap); got == nil || got.Data["demo"] != "" {
		t.Errorf("the ask stayed: %+v", got)
	}
	if got := c.Record("demo"); got != nil && got.Data["last"] != "" {
		t.Errorf("a closed environment was touched: %+v", got)
	}
	if n := wakeRequests(c); n != 0 {
		t.Errorf("%d wakes after the environment was closed", n)
	}
}

// Catches: a round that hands over only what it keeps, or nothing at all.
func TestRoundHandsOverAllThatItRead(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Environment("other", 0, nil)
	c.Change("other", "", func(o *kubetest.Object) { o.Deleting = true })
	c.Workloads(workloadList(t, sleepingIn("web", "demo"), sleepingIn("api", "other")))
	latest := &wake.Latest{}
	if err := wake.Round(k, 4, testNow, lease.Sightings{}, nil, latest); err != nil {
		t.Fatal(err)
	}
	snap, ok := latest.Take()
	if !ok {
		t.Fatal("the round handed over nothing")
	}
	if !snap.At.Equal(testNow) {
		t.Errorf("the time is %v", snap.At)
	}
	if len(snap.Environments) != 3 {
		t.Errorf("environments: %v", snap.Environments)
	}
	if len(snap.Workloads) != 2 {
		t.Fatalf("the workloads of a deleting environment were dropped before they were handed over: %v", snap.Workloads)
	}
}

// Catches: a read that failed still handing over what the read before it found.
func TestAFailedRoundHandsOverNothing(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Workloads(workloadList(t, sleepingIn("web", "demo")))
	c.Before(func(said string) string {
		if strings.Contains(said, "deployments,statefulsets") {
			return "the workloads can't be read"
		}
		return ""
	})
	latest := &wake.Latest{}
	if err := wake.Round(k, 4, testNow, lease.Sightings{}, nil, latest); err == nil {
		t.Fatal("the failed read was not said")
	}
	if _, ok := latest.Take(); ok {
		t.Error("a failed round handed over a snapshot")
	}
}

// Catches: a snapshot shared between the round and the loop that one of them changes under the other.
func TestRoundAndTheLoopShareSnapshots(t *testing.T) {
	c, k := newCluster(t, nil)
	c.Workloads(workloadList(t, sleepingIn("web", "demo")))
	c.Ingress("demo", ingressMap("demo", "web-demo.example.test", "web"))
	c.Service("demo", serviceMap("demo", "web", "web"))
	latest, l := &wake.Latest{}, &loop{}
	stop := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = wake.Round(k, 4, testNow.Add(time.Duration(i)*time.Second), lease.Sightings{}, nil, latest)
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	taken := 0
	deadline := time.Now().Add(10 * time.Second)
	for taken == 0 {
		if snap, ok := latest.Take(); ok {
			taken++
			l.pass(k, settings{"example.test", "http"}, snap.At, snap)
			break
		}
		if time.Now().After(deadline) {
			close(stop)
			wait.Wait()
			t.Fatal("no snapshot reached the loop")
		}
		time.Sleep(time.Millisecond)
	}
	for i := range 3 {
		if i%2 == 0 {
			c.Workloads(workloadList(t, ready(sleepingIn("web", "demo"))))
		} else {
			c.Workloads(workloadList(t, sleepingIn("web", "demo")))
		}
		if snap, ok := latest.Take(); ok {
			taken++
			l.pass(k, settings{"example.test", "http"}, snap.At, snap)
		}
		time.Sleep(time.Millisecond)
	}
	close(stop)
	wait.Wait()
	if taken == 0 || !l.ran {
		t.Errorf("%d snapshots reached the loop, ran=%t", taken, l.ran)
	}
}
