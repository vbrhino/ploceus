package wake

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
)

const (
	classes = `{"items":[{"metadata":{"name":"other"},"provisioner":"other.example"},{"metadata":{"name":"fast"},"provisioner":"disks.example"}]}`
	refused = "refused"
)

// diskNode is a node of mib memory, of which nothing is used, with this many disks of the driver at most; below 0: it
// names no limit. taken are attached of that driver.
type diskNode struct {
	name             string
	mib, most, taken int
}

// diskCluster is a cluster with these nodes and workloads and the class "fast". replace changes what a question for a
// resource answers. asked gives the calls made, patched what was patched.
func diskCluster(t *testing.T, nodes []diskNode, replace map[string]string, workloads ...string) (asked, patched func() []string) {
	t.Helper()
	t.Setenv("PLOCEUS_STORAGE_CLASS", "fast")
	var machines, usage, carriers, attachments []string
	for _, n := range nodes {
		machines = append(machines, fmt.Sprintf(`{"metadata":{"name":%q},"status":{"allocatable":{"memory":"%dMi","cpu":"4"},"conditions":[{"type":"Ready","status":"True"}]}}`, n.name, n.mib))
		usage = append(usage, fmt.Sprintf(`{"metadata":{"name":%q},"usage":{"memory":"0","cpu":"1"}}`, n.name))
		limit := ""
		if n.most >= 0 {
			limit = fmt.Sprintf(`,"allocatable":{"count":%d}`, n.most)
		}
		carriers = append(carriers, fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"drivers":[{"name":"other.example","allocatable":{"count":1}},{"name":"disks.example"%s}]}}`, n.name, limit))
		attachments = append(attachments, fmt.Sprintf(`{"spec":{"attacher":"other.example","nodeName":%q}}`, n.name))
		for range n.taken {
			attachments = append(attachments, fmt.Sprintf(`{"spec":{"attacher":"disks.example","nodeName":%q}}`, n.name))
		}
	}
	items := func(of []string) string { return `{"items":[` + strings.Join(of, ",") + `]}` }
	answers := map[string]string{"namespaces": `{"items":[{"metadata":{"name":"env0"}}]}`, "workloads": items(workloads), "nodes": items(machines),
		"metrics": items(usage), "jobs": items(nil), "storageclasses": classes, "csinodes": items(carriers), "volumeattachments": items(attachments)}
	for resource, answer := range replace {
		answers[resource] = answer
	}
	dir := t.TempDir()
	for resource, answer := range answers {
		if err := os.WriteFile(filepath.Join(dir, resource), []byte(answer), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nd='" + dir + "'\necho \"$*\" >> $d/calls\nsay() { if [ \"$(cat $d/$1)\" = " + refused + " ]; then echo \"$1 is forbidden\" >&2; exit 1; fi; cat $d/$1; }\ncase \"$*\" in\n" +
		"*' patch '*) echo \"$*\" >> $d/patches;;\n*' namespaces '*) say namespaces;;\n*deployments,statefulsets*) say workloads;;\n*' jobs '*) say jobs;;\n" +
		"*'--raw '*) say metrics;;\n*' nodes') say nodes;;\n*' storageclasses') say storageclasses;;\n*' csinodes') say csinodes;;\n*' volumeattachments') say volumeattachments;;\n" +
		"*) echo unknown call >&2; exit 1;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	read := func(name string) func() []string {
		return func() []string {
			raw, _ := os.ReadFile(filepath.Join(dir, name))
			return slices.DeleteFunc(strings.Split(string(raw), "\n"), func(l string) bool { return l == "" })
		}
	}
	return read("calls"), read("patches")
}

// claimer is a queued workload of 100 Mi a pod. With "templates" it is a StatefulSet with a claim template, with "three"
// one with three, with "claim" a Deployment whose pods share a claim, with "ephemeral" one whose pods each get a claim of
// their own, else one without a disk.
func claimer(name, disk string, replicas int) string {
	kind, templates, volumes := "Deployment", "", `{"emptyDir":{}}`
	switch disk {
	case "templates":
		kind, templates = "StatefulSet", `"volumeClaimTemplates":[{"metadata":{"name":"data"}}],`
	case "three":
		kind, templates = "StatefulSet", `"volumeClaimTemplates":[{},{},{}],`
	case "ephemeral":
		volumes += `,{"ephemeral":{"volumeClaimTemplate":{}}}`
	case "claim":
		volumes += `,{"persistentVolumeClaim":{"claimName":"data"}}`
	}
	return fmt.Sprintf(`{"kind":%q,"metadata":{"name":%q,"namespace":"env0","resourceVersion":"2","annotations":{"ploceus.dev/replicas":"%d","ploceus.dev/wake-requested":"2030-01-01T09:00:00Z"}},
		"spec":{"replicas":0,%s"template":{"spec":{"volumes":[%s],"containers":[{"name":"c","resources":{"requests":{"memory":"100Mi"}}}]}}}}`,
		kind, name, replicas, templates, volumes)
}

func full(name string) diskNode { return diskNode{name, 10000, 2, 2} }

// Catches: a limit that isn't looked at, or claims of one kind that aren't counted; a workload without a disk that waits
// too; pods that are counted once; a disk that two starts of one round both take, and one that is reserved on the roomiest
// node although that carries no more; another driver that counts; and a node without a limit taken for a full one.
func TestTheDisksOfTheNodesCount(t *testing.T) {
	for name, c := range map[string]struct {
		nodes     []diskNode
		workloads []string
		started   []string
		said      string
	}{
		"no disk left": {[]diskNode{full("a")}, []string{claimer("db", "templates", 1), claimer("web", "", 1)}, []string{"web"},
			"no node has room for its disks: db needs 1, the nodes carry 0 more"},
		"a claim of the pod template": {[]diskNode{full("a")}, []string{claimer("db", "claim", 1)}, nil, "db needs 1, the nodes carry 0 more"},
		"three pods, two disks":       {[]diskNode{{"a", 10000, 3, 1}}, []string{claimer("db", "templates", 3)}, nil, "the nodes have room for the disks of 2 of the 3 pods of db"},
		"three pods, three disks":     {[]diskNode{{"a", 10000, 4, 1}}, []string{claimer("db", "templates", 3)}, []string{"db"}, ""},
		"one disk for two": {[]diskNode{{"a", 10000, 2, 1}}, []string{claimer("db", "templates", 1), claimer("mq", "claim", 1)}, []string{"db"},
			"mq needs 1, the nodes carry 0 more"},
		"the roomiest has none": {[]diskNode{full("a"), {"b", 5000, 1, 0}}, []string{claimer("db", "templates", 1), claimer("mq", "claim", 1)}, []string{"db"},
			"mq needs 1, the nodes carry 0 more"},
		"memory here, a disk there":  {[]diskNode{full("a"), {"b", 100, 1, 0}}, []string{claimer("db", "claim", 1)}, nil, "db needs 1, the nodes carry 0 more"},
		"more attached than allowed": {[]diskNode{{"a", 10000, 1, 3}}, []string{claimer("db", "claim", 1)}, nil, "db needs 1, the nodes carry 0 more"},
		"another driver":             {[]diskNode{{"a", 10000, 2, 1}}, []string{claimer("db", "claim", 1)}, []string{"db"}, ""},
		"an ephemeral volume":        {[]diskNode{full("a")}, []string{claimer("db", "ephemeral", 1)}, nil, "db needs 1, the nodes carry 0 more"},
		"more a pod than any node":   {[]diskNode{{"a", 10000, 2, 0}}, []string{claimer("db", "three", 1), claimer("web", "", 1)}, []string{"db", "web"}, ""},
		"more pods than the nodes":   {[]diskNode{{"a", 10000, 2, 2}}, []string{claimer("db", "templates", 3)}, []string{"db"}, ""},
		"pods that share a claim":    {[]diskNode{{"a", 10000, 2, 1}}, []string{claimer("db", "claim", 2)}, []string{"db"}, ""},
		"a shared claim takes one":   {[]diskNode{{"a", 10000, 2, 0}}, []string{claimer("db", "claim", 2), claimer("mq", "claim", 1)}, []string{"db", "mq"}, ""},
		"a disk on each of two":      {[]diskNode{{"a", 10000, 2, 1}, {"b", 10000, 2, 1}}, []string{claimer("db", "templates", 3)}, nil, "room for the disks of 2 of the 3 pods of db"},
		"memory for one of the two":  {[]diskNode{{"a", 150, 5, 0}, {"b", 10000, 2, 2}}, []string{claimer("db", "templates", 2)}, nil, "room for the disks of 1 of the 2 pods of db"},
		"two disks, one a node":      {[]diskNode{{"a", 10000, 3, 2}, {"b", 10000, 3, 2}}, []string{claimer("db", "three", 1)}, nil, "db needs 3, the nodes carry 1 more"},
		"no limit named":             {[]diskNode{{"a", 10000, -1, 5}}, []string{claimer("db", "claim", 1)}, []string{"db"}, ""},
		"no limit beside a full one": {[]diskNode{full("a"), {"b", 5000, -1, 5}}, []string{claimer("db", "claim", 1)}, []string{"db"}, ""},
	} {
		_, patched := diskCluster(t, c.nodes, nil, c.workloads...)
		round(t, 4)
		got := patched()
		said := strings.Join(got, "\n")
		if !slices.Equal(startedOf(got), c.started) || !strings.Contains(said, c.said) {
			t.Errorf("%s: %q", name, got)
		}
	}
	// A node without a CSINode has no limit.
	_, patched := diskCluster(t, []diskNode{full("a")}, map[string]string{"csinodes": `{"items":[]}`}, claimer("db", "claim", 1))
	round(t, 4)
	if got := letGo(patched()); !slices.Equal(got, []string{"db"}) {
		t.Errorf("no CSINode: %v", got)
	}
}

// Catches: a queued run whose volume isn't counted, so that it is let go on a node that carries no more.
func TestTheVolumeOfAQueuedRunCounts(t *testing.T) {
	run := `{"items":[{"kind":"Job","metadata":{"name":"exec-shop-1","namespace":"env0","uid":"u1","resourceVersion":"5","creationTimestamp":"2030-01-01T08:00:00Z"},
		"spec":{"suspend":true,"template":{"spec":{"volumes":[{"name":"cache","persistentVolumeClaim":{"claimName":"exec-shop-1"}}],
		"containers":[{"name":"run","resources":{"requests":{"memory":"100Mi"}}}]}}}}]}`
	for name, c := range map[string]struct {
		node    diskNode
		started bool
		said    string
	}{
		"no disk left": {full("a"), false, "exec-shop-1 needs 1, the nodes carry 0 more"},
		"a disk free":  {diskNode{"a", 10000, 2, 1}, true, ""},
	} {
		_, patched := diskCluster(t, []diskNode{c.node}, map[string]string{"jobs": run})
		round(t, 4)
		got := strings.Join(patched(), "\n")
		if strings.Contains(got, `"suspend":false`) != c.started || !strings.Contains(got, c.said) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// startedOf names the workloads that these patches started, with whatever number of pods.
func startedOf(patches []string) (names []string) {
	for _, p := range patches {
		if strings.Contains(p, `"ploceus.dev/waking":"`) {
			names = append(names, strings.Fields(p)[4])
		}
	}
	return names
}

// Catches: a cluster that refuses one of the lists, or answers something else, and then wakes nothing; and that said again
// in every round.
func TestUnreadLimitsStopNothing(t *testing.T) {
	for _, resource := range []string{"storageclasses", "csinodes", "volumeattachments"} {
		for _, answer := range []string{refused, `{}`} {
			_, patched := diskCluster(t, []diskNode{full("a")}, map[string]string{resource: answer}, claimer("db", "templates", 1))
			room := &NodeRequest{}
			first := Round(kube.Cluster{}, 4, start, lease.Sightings{}, room)
			got := letGo(patched())
			second := Round(kube.Cluster{}, 4, start, lease.Sightings{}, room)
			if !slices.Equal(got, []string{"db"}) || first == nil || !strings.Contains(first.Error(), resource) || second != nil {
				t.Errorf("%s answers %s: started %v, %v, then %v", resource, answer, got, first, second)
			}
		}
	}
}

// Catches: calls for disks when nobody has one, and one for the attachments when no node has a limit.
func TestLimitsAreReadOnlyWhenTheyMatter(t *testing.T) {
	for name, c := range map[string]struct {
		node     diskNode
		workload string
		want     []string
	}{
		"nobody has a disk": {full("a"), claimer("web", "", 1), nil},
		"no limit":          {diskNode{"a", 10000, -1, 0}, claimer("db", "claim", 1), []string{"storageclasses", "csinodes"}},
		"a limit":           {full("a"), claimer("db", "claim", 1), []string{"storageclasses", "csinodes", "volumeattachments"}},
	} {
		asked, _ := diskCluster(t, []diskNode{c.node}, nil, c.workload)
		round(t, 4)
		var got []string
		for _, call := range asked() {
			if fields := strings.Fields(call); len(fields) == 4 && slices.Contains([]string{"storageclasses", "csinodes", "volumeattachments"}, fields[3]) {
				got = append(got, fields[3])
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", name, asked())
		}
	}
}

// Catches: a workload that waits for a disk told that it fits nowhere, or whose request for a node has another size than
// its memory.
func TestWhoWaitsForADiskAsksForANode(t *testing.T) {
	_, patched := diskCluster(t, []diskNode{full("a")}, nil, claimer("db", "claim", 1), idle)
	if err := Round(kube.Cluster{}, 4, start, lease.Sightings{}, waited(3, start)); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(patched(), "\n")
	// (100 + 1024) / 0.85
	if !strings.Contains(got, `"memory":"1323Mi"`) || !strings.Contains(got, "carry 0 more; asked for another node") || strings.Contains(got, "even when empty") {
		t.Errorf("%q", got)
	}
}

// Catches: a start whose disks are attached already, and that therefore has all its pods reserved on one node.
func TestAStartWithoutADiskLeftIsStillSpread(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 1000, cpuTotal: 4, limited: true}, {name: "b", memTotal: 1000, cpuTotal: 4, limited: true}}
	db := waking("env0", "db", 600, 2, start)
	db.Spec.VolumeClaimTemplates = []struct{}{{}}
	p := planWake([]kube.Workload{db, queued("env1", "web", 600, 1, start)}, nodes, 4, start)
	if len(p.release) != 0 {
		t.Errorf("released %v", ids(p))
	}
}

// The workloads that a wake has left ready: it wakes no disks, so it must not have the limits read for it.
const restedWake = `{"kind":"Deployment","metadata":{"name":"db","namespace":"env0","resourceVersion":"2","annotations":{"ploceus.dev/replicas":"1","ploceus.dev/wake-requested":"2030-01-01T09:00:00Z","ploceus.dev/waking":"2030-01-01T09:00:00Z"}},"status":{"observedGeneration":3,"readyReplicas":1},"spec":{"replicas":1,"template":{"spec":{"volumes":[{"emptyDir":{}},{"persistentVolumeClaim":{"claimName":"data"}}],"containers":[{"name":"c","resources":{"requests":{"memory":"100Mi"}}}]}}}}`

// Catches: a wake that is ready already asking the cluster for the limits of the disks it no longer waits for.
func TestARestedWakeAsksNothingOfTheDisks(t *testing.T) {
	asked, _ := diskCluster(t, []diskNode{full("a")}, nil, restedWake)
	round(t, 4)
	var got []string
	for _, call := range asked() {
		if fields := strings.Fields(call); len(fields) == 4 && slices.Contains([]string{"storageclasses", "csinodes", "volumeattachments"}, fields[3]) {
			got = append(got, fields[3])
		}
	}
	if len(got) != 0 {
		t.Errorf("a rested wake asked for %v", got)
	}
}

// Catches: a start for no pods that takes no memory at all, so that a pod too large for any node starts anyway.
func TestZeroPodsStillTakesOne(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 8000, cpuTotal: 8}}
	p := planWake([]kube.Workload{queued("env0", "zero", 9000, 0, start)}, nodes, 4, start)
	if len(p.release) != 0 {
		t.Errorf("released %v", ids(p))
	}
}

// Catches: a node that is taken past its room counting against the room of the others, in the count of places.
func TestATooFullNodeGrantsNoRoom(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 8000, cpuTotal: 8, memUsed: 7000}, {name: "b", memTotal: 2000, cpuTotal: 8}}
	if got := places(nodes, 1000); got != 1 {
		t.Errorf("places: %v", got)
	}
}

// Catches: the disks of a node taken below none, by a take of more than it carries.
func TestTakeStopsAtNone(t *testing.T) {
	n := node{disks: 1}
	n.take(3)
	if n.disks != 0 {
		t.Errorf("disks: %d", n.disks)
	}
}

// Catches: more disks attached than a node carries leaving it a few below none.
func TestMoreAttachedThanTheLimitLeavesNone(t *testing.T) {
	diskCluster(t, []diskNode{{"a", 10000, 1, 3}}, nil)
	nodes := []node{{name: "a"}}
	if err := readDisks(kube.Cluster{}, nodes); err != nil {
		t.Fatal(err)
	}
	if !nodes[0].limited || nodes[0].disks != 0 {
		t.Errorf("%+v", nodes[0])
	}
}

// Catches: the second pod of a claim taken on a node that has it already taking another claim on a node that was
// passed over, and so one disk the pods don't use.
func TestASharedClaimIsTakenOnce(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 4000, cpuTotal: 8, limited: true, disks: 2},
		{name: "b", memTotal: 6000, cpuTotal: 8, limited: true, disks: 1}}
	reserve(nodes, 1000, 2, volumes{shared: 1})
	if nodes[0].pending != 0 || nodes[0].disks != 2 {
		t.Errorf("%+v %+v", nodes[0], nodes[1])
	}
}

// Catches: pods of a start that fit no node spread over the roomless nodes one by one, instead of all on the one
// with the most room, where the room can never come.
func TestWhatFitsNowIsReservedInOne(t *testing.T) {
	nodes := []node{{name: "a", memTotal: 3600}, {name: "b", memTotal: 200}}
	reserve(nodes, 4000, 3, volumes{})
	if nodes[1].pending != 0 || nodes[0].pending != 12000 {
		t.Errorf("%+v %+v", nodes[0], nodes[1])
	}
}
