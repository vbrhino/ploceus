package wake

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lease"
)

// cluster simulates nodes on which every started workload really uses memory, whatever it requested.
type cluster struct {
	work  []kube.Workload
	nodes []node
	real  float64 // MiB each start really takes
	took  map[string]time.Time
	// after how long an autoscaler removes a node that joined and is empty; 0 never
	removes time.Duration
	// how long a node that joined is listed before it is measured
	unmeasured time.Duration
}

func newCluster(envs, apps int, nodes ...node) *cluster {
	c := &cluster{nodes: nodes, real: 600, took: map[string]time.Time{}}
	for e := range envs {
		for i := range apps + 1 {
			var w kube.Workload
			zero := 0
			w.Kind, w.Spec.Replicas = "Deployment", &zero
			w.Metadata.Namespace, w.Metadata.Name = fmt.Sprintf("env%d", e), fmt.Sprintf("app%d", i)
			w.Metadata.Annotations = map[string]string{kube.ReplicasKey: "1", kube.QueuedKey: start.Add(time.Duration(e) * time.Second).Format(time.RFC3339)}
			if i == 0 {
				w.Metadata.Name, w.Metadata.Annotations["meta.helm.sh/release-name"] = "db", kube.InfraRelease
			}
			c.work = append(c.work, w)
		}
	}
	return c
}

var start = time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

// run plays the plan for a while; a start is ready after 20 seconds. It returns the most simultaneous starts and the fullest node.
func (c *cluster) run(t *testing.T, slots, rounds int) (simultaneous int, fullest float64, last wakePlan) {
	t.Helper()
	for r := range rounds {
		now := start.Add(time.Duration(r) * 5 * time.Second)
		starting := 0
		for i := range c.work {
			w := &c.work[i]
			if at, ok := c.took[w.ID()]; ok && now.Sub(at) >= 20*time.Second {
				w.Status.ReadyReplicas = 1
			} else if ok {
				starting++
			}
		}
		last = planWake(c.work, c.nodes, slots, now)
		for _, s := range last.settled {
			delete(c.find(s.ID()).Metadata.Annotations, kube.WakingKey)
		}
		for _, s := range last.release {
			w, one := c.find(s.ID()), 1
			w.Spec.Replicas = &one
			w.Metadata.Annotations = map[string]string{kube.WakingKey: now.Format(time.RFC3339), "meta.helm.sh/release-name": w.Metadata.Annotations["meta.helm.sh/release-name"]}
			c.took[w.ID()] = now
			starting++
			for i := range c.nodes { // the scheduler looks at requests, so take the first node
				c.nodes[i].memUsed += c.real
				break
			}
			if !w.Infra() {
				if db := c.find(w.Metadata.Namespace + "/Deployment/db"); db.Status.ReadyReplicas == 0 {
					t.Fatalf("%s started before its database was ready", w.ID())
				}
			}
		}
		simultaneous = max(simultaneous, starting)
		for _, n := range c.nodes {
			fullest = max(fullest, n.memUsed/n.memTotal)
		}
	}
	return simultaneous, fullest, last
}

func (c *cluster) find(id string) *kube.Workload {
	for i := range c.work {
		if c.work[i].ID() == id {
			return &c.work[i]
		}
	}
	panic(id)
}

func TestWakeStormStaysWithinSlotsAndRoom(t *testing.T) {
	big := newCluster(20, 4, node{name: "a", memTotal: 100000, cpuTotal: 8})
	simultaneous, _, _ := big.run(t, 4, 400)
	if len(big.took) != 100 || simultaneous != 4 {
		t.Errorf("room for all: %d of 100 started, %d at once (want 4)", len(big.took), simultaneous)
	}

	small := newCluster(20, 4, node{name: "a", memTotal: 8192, cpuTotal: 8, memUsed: 3000})
	_, fullest, last := small.run(t, 4, 400)
	if len(small.took) == 0 || len(small.took) == 100 || fullest > 1 {
		t.Errorf("small node: %d started, fullest %.0f%%", len(small.took), 100*fullest)
	}
	for _, m := range last.messages {
		if !strings.Contains(m, "no node has room") && !strings.HasPrefix(m, "waits for db") {
			t.Errorf("unclear reason: %q", m)
		}
	}
	t.Logf("small node: %d of 100 started, fullest %.0f%%; starting all at once would need %.0f%%", len(small.took), 100*fullest, 100*(3000+100*small.real)/8192)
}

func TestWakeIsFairAndCareful(t *testing.T) {
	c := newCluster(3, 1, node{name: "a", memTotal: 100000, cpuTotal: 8})
	if p := planWake(c.work, c.nodes, 1, start); len(p.release) != 1 || p.release[0].ID() != "env0/Deployment/db" {
		t.Errorf("first come, first served, infra first: %+v", p.release)
	}
	if p := planWake(c.work, nil, 4, start); len(p.release) != 1 {
		t.Errorf("without measurements one at a time, got %d", len(p.release))
	}
	hot := []node{{name: "a", memTotal: 100000, cpuTotal: 8, cpuUsed: 7}}
	if p := planWake(c.work, hot, 4, start); len(p.release) != 0 || !strings.Contains(p.messages["env0/Deployment/db"], "88% CPU") {
		t.Errorf("busy CPU must hold: %d released, %q", len(p.release), p.messages["env0/Deployment/db"])
	}
	c.find("env0/Deployment/db").Metadata.Annotations = map[string]string{kube.WakingKey: start.Format(time.RFC3339), "meta.helm.sh/release-name": kube.InfraRelease}
	one := 1
	c.find("env0/Deployment/db").Spec.Replicas = &one
	if p := planWake(c.work, c.nodes, 1, start.Add(time.Minute)); len(p.release) != 0 {
		t.Errorf("the only slot is taken, got %+v", p.release)
	}
	if p := planWake(c.work, c.nodes, 1, start.Add(stuckAfter)); len(p.release) != 1 || p.release[0].Metadata.Namespace != "env1" {
		t.Errorf("a stuck start must not block other environments: %+v", p.release)
	}
}

// Catches: a round without a measurement taken for "nobody waits for room", which takes a standing request for a node
// back and starts the minute of waiting again.
func TestARoundWithoutMeasurementsIsBlind(t *testing.T) {
	c := newCluster(1, 1)
	if p := planWake(c.work, nil, 4, start); !p.blind {
		t.Errorf("something queued and nothing measured: %+v", p)
	}
	if p := planWake(nil, nil, 4, start); p.blind {
		t.Error("nothing queued:", p)
	}
	starts := newCluster(1, 0).work // only a workload that is already starting
	starts[0].Metadata.Annotations = map[string]string{kube.WakingKey: start.Format(time.RFC3339), "meta.helm.sh/release-name": kube.InfraRelease}
	if p := planWake(starts, nil, 4, start); p.blind {
		t.Error("only a workload that already starts:", p)
	}
	// Every node is cordoned: that was measured, and it says there is no room.
	if p := planWake(c.work, []node{{name: "none available", memTotal: 1, memUsed: 1, cpuTotal: 1, cpuUsed: 1}}, 4, start); p.blind || p.need == 0 {
		t.Errorf("no node available: %+v", p)
	}
}

// Catches: a round that ends in an error and starts nothing, and a standing request for a node taken back, because the
// metrics API answers nothing or something that isn't JSON.
func TestARoundWithoutMeasurementsStillStarts(t *testing.T) {
	// A second queued workload of the same environment, so one of the two has to wait for its turn.
	const api = `{"kind":"Deployment","metadata":{"name":"api","namespace":"env0","resourceVersion":"2","annotations":{"ploceus.dev/replicas":"1","ploceus.dev/wake-requested":"2030-01-01T09:00:00Z"}},
		"spec":{"replicas":0,"template":{"spec":{"containers":[{"name":"c","resources":{"requests":{"memory":"600Mi"}}}]}}}}`
	for name, c := range map[string]struct {
		metrics, placeholder string // what the metrics call answers; the request for a node, idle or already asked for
	}{
		"the call fails":         {"echo metrics-server is starting >&2; exit 1", idle},
		"not JSON":               {"echo metrics-server is starting", idle},
		"not JSON, a node asked": {"echo metrics-server is starting", up},
	} {
		patches := fakeMetrics(t, c.metrics, "", queuedDB, api, c.placeholder)
		err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(3, start))
		got := strings.Join(patches(), "\n")
		if err != nil || strings.Count(got, kube.WakingKey) != 1 || strings.Contains(got, "Deployment node-request") {
			t.Errorf("%s: err %v, started %d, patched %q", name, err, strings.Count(got, kube.WakingKey), got)
		}
	}
}

// Catches: a status of before the sleep that counts as ready, which starts a service without its infra and ends the time of
// the wake too early; and a workload that stays waiting once the controller has looked.
func TestAStatusOfBeforeTheLastChangeIsNotReady(t *testing.T) {
	for _, kind := range []string{"Deployment", "StatefulSet"} {
		c := newCluster(1, 1)
		db := c.find("env0/Deployment/db")
		one := 1
		db.Kind, db.Spec.Replicas = kind, &one
		db.Metadata.Annotations = map[string]string{kube.WakingKey: start.Format(time.RFC3339), "meta.helm.sh/release-name": kube.InfraRelease}
		db.Metadata.Generation, db.Status.ObservedGeneration, db.Status.ReadyReplicas = 3, 2, 1
		if p := planWake(c.work, nil, 4, start); len(p.settled)+len(p.release) != 0 {
			t.Errorf("%s with an old status: settled %d, released %d", kind, len(p.settled), len(p.release))
		}
		db.Status.ObservedGeneration = 3
		if p := planWake(c.work, nil, 4, start); len(p.settled) != 1 || len(p.release) != 1 {
			t.Errorf("%s once the controller looked: settled %d, released %d", kind, len(p.settled), len(p.release))
		}
	}
}

// Catches: a log that says a workload started while its write was refused, so that it seems to start twice.
func TestTheLogSaysWhetherAWorkloadStarted(t *testing.T) {
	for answer, want := range map[string]string{
		"exit 0":                    "2030-01-01T09:00:00Z start env0/Deployment/db\n",
		"echo Conflict >&2; exit 1": "2030-01-01T09:00:00Z env0/Deployment/db not started: it changed in the meantime, the waker decides again\n",
		"echo refused >&2; exit 1":  "",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+answer+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		var log strings.Builder
		err := release(kube.Cluster{}, &log, newCluster(1, 0).work[0], start)
		if log.String() != want || (err == nil) != (answer == "exit 0") || want == "" && !strings.Contains(err.Error(), "env0/Deployment/db") {
			t.Errorf("%s: logged %q, err %v", answer, log.String(), err)
		}
	}
}

// Catches: a unit that isn't read, so that an environment with the largest limits counts as using none.
func TestQuantity(t *testing.T) {
	for text, want := range map[string]float64{"512Mi": 512 << 20, "2Gi": 2 << 30, "250m": 0.25, "1500000000n": 1.5, "3": 3, "": 0,
		"1k": 1e3, "1M": 1e6, "1G": 1e9, "1T": 1e12, "1P": 1e15, "1E": 1e18, "1Ti": 1 << 40, "1Pi": 1 << 50, "1Ei": 1 << 60} {
		if got := quantity(text); got != want {
			t.Errorf("%q = %v, want %v", text, got, want)
		}
	}
}

// The waker may look between two of these changes. A service that is queued before its infra would start without it.
func TestQueueTakesInfraBeforeServices(t *testing.T) {
	list := `{"items":[
		{"kind":"Deployment","metadata":{"name":"api","annotations":{"ploceus.dev/replicas":"1","ploceus.dev/wake-needs":"earlier"}},"spec":{"replicas":0}},
		{"kind":"Deployment","metadata":{"name":"redis","annotations":{"ploceus.dev/replicas":"1","meta.helm.sh/release-name":"infra"}},"spec":{"replicas":0}},
		{"kind":"StatefulSet","metadata":{"name":"postgres","annotations":{"ploceus.dev/replicas":"1","meta.helm.sh/release-name":"infra"}},"spec":{"replicas":0}}]}`
	for name, c := range map[string]struct{ broken, want string }{
		"all goes well":      {"nothing", "Deployment redis,StatefulSet postgres,Deployment api"},
		"infra can't change": {"StatefulSet postgres", "Deployment redis,StatefulSet postgres"},
	} {
		dir := t.TempDir()
		script := "#!/bin/sh\ncase \"$*\" in\n  *\"get -o json\"*) cat <<'J'\n" + list + "\nJ\n  ;;\n  *patch*) echo \"$2 $3\" >> " + dir + "/patched; echo \"$*\" >> " + dir + "/patches; case \"$*\" in *\"" + c.broken + "\"*) echo refused >&2; exit 1;; esac;;\nesac\n"
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		use := InfraUse{
			repos:     map[string]kube.Repo{"shop": {Manifest: "infra: {needs: [cache]}", Resources: []string{"deployment.apps/api"}}},
			consumers: map[string]kube.Needs{"shop": {Needs: []string{"cache"}}},
			workloads: map[string][]string{"cache": {"deployment.apps/redis"}, "sql": {"statefulset.apps/postgres"}},
		}
		_, err := queue(kube.Cluster{NS: "alpha"}, "", use, func() string { return "now" })
		raw, _ := os.ReadFile(filepath.Join(dir, "patched"))
		if got := strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", ","); got != c.want || (err != nil) != (c.broken != "nothing") {
			t.Errorf("%s: changed %q, err %v", name, got, err)
		}
		raw, _ = os.ReadFile(filepath.Join(dir, "patches"))
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			want := `"ploceus.dev/wake-needs":null`
			if strings.Contains(line, "Deployment api") {
				want = `"ploceus.dev/wake-needs":"now deployment.apps/redis"`
			}
			if !strings.Contains(line, want) || !strings.Contains(line, `"ploceus.dev/wake-requested":"now"`) {
				t.Errorf("%s: want %s in the same patch, got %s", name, want, line)
			}
		}
	}
}

// Catches: a conflict that ends the wake, and a request stamped with the clock of the laptop, which the waker counts from.
func TestWakeRetriesWhenAWorkloadChangedMeanwhile(t *testing.T) {
	calls := kubetest.Kubectl(t, kubetest.Environment("alice"))
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := Request(k, ""); n != 1 || err != nil {
		t.Errorf("queued %d, err %v", n, err)
	}
	if got := strings.Count(calls(), "patch Deployment redis"); got != 2 {
		t.Errorf("a conflict must be tried again, saw %d patches", got)
	}
	if !strings.Contains(calls(), `"ploceus.dev/wake-requested":"2001-01-01T00:00:00Z"`) {
		t.Error("not the time of the cluster:", calls())
	}
}

// Catches: a deploy that skips the wake request although there is something for it to do, such as a mark that keeps a
// service asleep after it is given back.
func TestWhatIsUnsettled(t *testing.T) {
	for name, c := range map[string]struct {
		annotations string
		want        bool
	}{
		"asleep":      {`"` + kube.ReplicasKey + `":"1"`, true},
		"waking":      {`"` + kube.WakingKey + `":"x"`, true},
		"stay asleep": {`"` + kube.StayKey + `":"true"`, true},
		"awake":       {``, false},
	} {
		if got := Unsettled(workloadOf(t, `{"metadata":{"annotations":{`+c.annotations+`}}}`)); got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

// Catches: a start that the quota refuses keeping a slot from the other environments, a slot given away while pods that
// were made still start, or on a condition of before the wake or on another one, and services that start before an infra that is refused.
func TestARefusedPodHoldsNoSlot(t *testing.T) {
	const refused = `pods "a" is forbidden: exceeded quota: ceiling`
	for name, c := range map[string]struct {
		observed      int
		type_, saying string
		made, ready   int
		starts        int
	}{
		"refused":                     {2, "ReplicaFailure", refused, 0, 0, 1},
		"by a status of before":       {1, "ReplicaFailure", refused, 0, 0, 0},
		"another failure":             {2, "ReplicaFailure", "admission webhook denied the request", 0, 0, 0},
		"in part, pods still start":   {2, "ReplicaFailure", refused, 2, 1, 0},
		"in part, the made are ready": {2, "ReplicaFailure", refused, 2, 2, 1},
		"another condition":           {2, "Available", refused, 0, 0, 0},
	} {
		w := newCluster(2, 1).work
		db, one := &w[0], 1
		db.Spec.Replicas, db.Metadata.Generation, db.Status.ObservedGeneration = &one, 2, c.observed
		db.Metadata.Annotations = map[string]string{kube.WakingKey: start.Format(time.RFC3339), "meta.helm.sh/release-name": kube.InfraRelease}
		// Three wanted, so that two that are ready aren't the whole.
		if c.made > 0 {
			three := 3
			db.Spec.Replicas, db.Status.Replicas, db.Status.ReadyReplicas = &three, c.made, c.ready
		}
		db.Status.Conditions = append(db.Status.Conditions, struct{ Type, Status, Message string }{c.type_, "True", c.saying})
		p := planWake(w, []node{{name: "n", memTotal: 1 << 20}}, 1, start)
		if len(p.release) != c.starts || c.starts == 1 && p.release[0].Metadata.Namespace != "env1" || !strings.HasPrefix(p.messages[w[1].ID()], "waits for db") {
			t.Errorf("%s: %v %v", name, p.release, p.messages)
		}
	}
}
