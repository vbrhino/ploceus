package usage

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
)

var clock = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

const refused = `kubectl get: Error from server (Forbidden): nodes is forbidden`

func environment(name string) kube.Namespace {
	var n kube.Namespace
	n.Metadata.Name, n.Metadata.UID = name, "uid-"+name
	n.Metadata.Labels = map[string]string{kube.EnvLabel: "true", kube.OwnerLabel: "olga", kube.TeamLabel: "blue"}
	return n
}

func aNode(name, cpu, memory string, conditions ...string) (n node) {
	n.Metadata.Name = name
	n.Status.Allocatable = map[string]string{"cpu": cpu, "memory": memory}
	for _, c := range conditions {
		n.Status.Conditions = append(n.Status.Conditions, struct{ Type, Status string }{c, "True"})
	}
	return n
}

func ofNode(name, cpu, memory string) (m metric) {
	m.Metadata.Name = name
	m.Usage = map[string]string{"cpu": cpu, "memory": memory}
	return m
}

// pod uses that in each of two containers.
func pod(ns, name, cpu, memory string) (m metric) {
	m.Metadata.Namespace, m.Metadata.Name = ns, name
	use := map[string]string{"cpu": cpu, "memory": memory}
	m.Containers = []struct{ Usage map[string]string }{{use}, {use}}
	return m
}

func running(id, kind, ns string) jobs.State {
	return jobs.State{ID: id, Kind: kind, NS: ns, Repo: "shop", By: "olga", Running: true}
}

// world is one of which everything could be read.
func world() seen {
	return seen{
		envs:    []kube.Namespace{environment("alpha"), environment("beta"), environment("quiet")},
		nodes:   []node{aNode("one", "4", "8Gi", "Ready"), aNode("two", "3900m", "4Gi", "Ready")},
		nodeUse: []metric{ofNode("one", "2", "5Gi"), ofNode("two", "1", "2Gi")},
		podUse: []metric{
			pod("alpha", "web-1", "100m", "100Mi"),
			pod("beta", "web-1", "300m", "300Mi"),
			pod("ploceus-builds", "d1-1-abcde", "200m", "200Mi"),
			pod("ploceus-builds", "d1-11-abcde", "1m", "1Mi"),  // of another Job, which has ended
			pod("ploceus-builds", "d1-1-abcde-x", "1m", "1Mi"), // no Job's
			pod("ploceus-system", "buildkit-0", "250m", "250Mi"),
			pod("ploceus-system", "buildkit-x", "7m", "7Mi"),
			pod("ploceus-system", "buildkit-0-1", "7m", "7Mi"),
			pod("elsewhere", "buildkit-0", "7m", "7Mi"),
			pod("runners", "r-1", "50m", "50Mi"),
			pod("both", "b-1", "60m", "60Mi"),
			pod("gone", "web-1", "5m", "5Mi"), // its namespace is deleted
		},
		values: map[string]string{
			"cluster-group-0": "Runners", "cluster-group-0-namespaces": "runners,both,alpha,ploceus-builds",
			"cluster-group-1": "Second", "cluster-group-1-namespaces": "both",
		},
		jobs: []jobs.State{
			running("d1-1", jobs.Deploy, "alpha"),
			running("s1-1", jobs.Shared, ""),
			{ID: "w1-1", Kind: jobs.Deploy, NS: "beta", Running: true, Waiting: "waits for its turn"},
			{ID: "e1-1", Kind: jobs.Destroy, NS: "beta"},
			{ID: "c1-1", Kind: jobs.Destroy, NS: "beta", Running: true, Cancelled: true},
		},
		volumes: map[string]int64{"alpha": 3, "beta": 0},
	}
}

func named(u ClusterUse, kind, name string) ClusterGroup {
	for _, g := range u.Groups {
		if g.Kind == kind && g.Name == name {
			return g
		}
	}
	return ClusterGroup{}
}

// line is a group or an item as one word per field.
func line(pods *int, used *ClusterAmount) string {
	if pods == nil || used == nil {
		if pods != nil || used != nil {
			return "half"
		}
		return "unknown"
	}
	return fmt.Sprintf("%d %d %d", *pods, used.CPUMilli, used.MemoryBytes/(1<<20))
}

// Catches: a pod that counts twice or in the wrong group, and a prefix of the name of the builder or of a Job that matches.
func TestEveryPodCountsOnce(t *testing.T) {
	u := divide(world(), clock)
	var order []string
	for _, g := range u.Groups {
		order = append(order, strings.TrimSpace(g.Kind+" "+g.Name)+": "+line(g.Pods, g.Used))
	}
	want := []string{
		"environments: 2 800 800",
		"builds: 4 904 904",
		"group Runners: 2 220 220",
		"group Second: 0 0 0",
		// buildkit-x, buildkit-0-1, buildkit-0 elsewhere and the deleted namespace: 4 pods, and what no pod accounts for.
		"other: 4 1076 5244",
	}
	if !slices.Equal(order, want) {
		t.Errorf("groups:\n%s", strings.Join(order, "\n"))
	}
	builds := named(u, "builds", "")
	if builds.Builder == nil || builds.Builder.CPUMilli != 500 {
		t.Errorf("builder %+v", builds.Builder)
	}
	var items []string
	for _, i := range append(named(u, "environments", "").Items, builds.Items...) {
		items = append(items, strings.Join([]string{i.Environment, i.Job, i.What, i.Repo, i.By, i.Owner, i.Team, line(i.Pods, i.Used)}, "|"))
	}
	want = []string{
		"beta||||" + "|olga|blue|1 600 600",
		"alpha||||" + "|olga|blue|1 200 200",
		"quiet||||" + "|olga|blue|0 0 0",
		"alpha|d1-1|deploy|shop|olga|||1 400 400",
		"beta|c1-1|destroy||||" + "|unknown",
		"|s1-1|shared|shop|olga|||unknown",
	}
	if !slices.Equal(items, want) {
		t.Errorf("items:\n%s", strings.Join(items, "\n"))
	}
	if u.At != "2030-01-02T03:04:05Z" || u.Metrics != "ok" || u.Dashboard != "" {
		t.Errorf("%s %s %s", u.At, u.Metrics, u.Dashboard)
	}
	if got := u.Problems; !slices.Equal(got, []string{noVolumes}) {
		t.Errorf("problems %q", got)
	}
	envs := named(u, "environments", "").Items
	if envs[0].VolumeBytes == nil || *envs[0].VolumeBytes != 0 || *envs[1].VolumeBytes != 3 || envs[2].VolumeBytes != nil {
		t.Errorf("volumes %v %v %v", envs[0].VolumeBytes, envs[1].VolumeBytes, envs[2].VolumeBytes)
	}
}

// Catches: largest last, and two of the same size in an order that changes.
func TestTheLargestComesFirst(t *testing.T) {
	items := []ClusterItem{
		{Environment: "b", Used: &ClusterAmount{1, 1}},
		{Environment: "unknown"},
		{Environment: "a", Used: &ClusterAmount{1, 1}},
		{Environment: "cpu", Used: &ClusterAmount{2, 1}},
		{Environment: "memory", Used: &ClusterAmount{0, 2}},
	}
	sortItems(items)
	var names []string
	for _, i := range items {
		names = append(names, i.Environment)
	}
	if got := strings.Join(names, " "); got != "memory cpu a b unknown" {
		t.Error(got)
	}
}

func sum(u ClusterUse) (all ClusterAmount) {
	for _, g := range u.Groups {
		if g.Used != nil {
			all.add(*g.Used)
		}
	}
	return all
}

// Catches: groups that don't add up to what the nodes use, and an "other" below 0.
func TestTheGroupsAddUp(t *testing.T) {
	// Every node measured: the groups are exactly the use of the nodes, whatever the pods round to.
	s := world()
	s.podUse = append(s.podUse, pod("alpha", "odd", "333333n", "1001"), pod("elsewhere", "odd", "333333n", "1001"))
	u := divide(s, clock)
	if u.Total.Used == nil || sum(u) != *u.Total.Used || *u.Total.UsedOf != u.Total.Capacity || u.Total.Unmeasured != 0 {
		t.Errorf("sum %+v, total %+v", sum(u), u.Total)
	}
	if want := (ClusterAmount{7900, 12 << 30}); u.Total.Capacity != want {
		t.Errorf("capacity %+v", u.Total.Capacity)
	}

	// One node unmeasured: "other" is its pods, not the rest of a use that lacks a node.
	s = world()
	s.nodeUse = s.nodeUse[:1]
	u = divide(s, clock)
	if got := line(named(u, "other", "").Pods, named(u, "other", "").Used); got != "4 52 52" {
		t.Errorf("other %s", got)
	}
	if want := (ClusterAmount{4000, 8 << 30}); u.Total.Unmeasured != 1 || *u.Total.UsedOf != want || u.Total.Used.CPUMilli != 2000 || u.Nodes[1].Used != nil {
		t.Errorf("total %+v", u.Total)
	}

	// Pods that are older than the measurement of the nodes: never below 0, each resource by itself.
	s = world()
	s.nodeUse = []metric{ofNode("one", "1", "8Gi"), ofNode("two", "0", "0")}
	other := named(divide(s, clock), "other", "")
	if got := line(other.Pods, other.Used); got != "4 0 6268" {
		t.Errorf("other %s", got)
	}
}

// Catches: what isn't known shown as 0.
func TestUnknownIsLeftOut(t *testing.T) {
	absent := errors.New("Error from server (NotFound): the server could not find the requested resource")
	text := func(u ClusterUse) string {
		raw, err := json.Marshal(u)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	s := world()
	s.nodeUseErr, s.podUseErr, s.volumes = absent, absent, map[string]int64{}
	got := text(divide(s, clock))
	for _, field := range []string{`"used"`, `"usedOf"`, `"pods"`, `"builder"`, `"volumeBytes"`} {
		if strings.Contains(got, field) {
			t.Errorf("%s in %s", field, got)
		}
	}
	if !strings.Contains(got, `"unmeasured":2`) || !strings.Contains(got, `"pressure":[]`) {
		t.Error(got)
	}

	// A cluster without metrics still says which environments there are, their volumes and what is being built.
	s = world()
	s.nodeUseErr, s.podUseErr = absent, absent
	u := divide(s, clock)
	var items []string
	for _, i := range append(named(u, "environments", "").Items, named(u, "builds", "").Items...) {
		size := "-"
		if i.VolumeBytes != nil {
			size = strconv.FormatInt(*i.VolumeBytes, 10)
		}
		items = append(items, strings.Join([]string{i.Environment, i.Job, i.What, size}, "|"))
	}
	if want := []string{"alpha|||3", "beta|||0", "quiet|||-", "beta|c1-1|destroy|-", "alpha|d1-1|deploy|-", "|s1-1|shared|-"}; !slices.Equal(items, want) {
		t.Errorf("items without metrics:\n%s", strings.Join(items, "\n"))
	}
	if len(u.Nodes) != 2 {
		t.Errorf("nodes without metrics %+v", u.Nodes)
	}

	s = world()
	s.nodeUseErr = absent
	u = divide(s, clock)
	if got := text(ClusterUse{Total: u.Total, Nodes: u.Nodes}); strings.Contains(got, `"used"`) || u.Metrics != "absent" {
		t.Errorf("%s %s", u.Metrics, got)
	}
	if got := line(named(u, "other", "").Pods, named(u, "other", "").Used); got != "4 52 52" {
		t.Errorf("other without nodes %s", got)
	}

	s = world()
	s.podUseErr = absent
	u = divide(s, clock)
	if got := text(ClusterUse{Groups: u.Groups}); strings.Contains(got, `"used"`) || strings.Contains(got, `"pods"`) || strings.Contains(got, `"builder"`) {
		t.Error(got)
	}
	if u.Total.Used == nil {
		t.Error("the use of the nodes is gone")
	}

	// Without the nodes there is no total, and without the Jobs no items of builds; both lists of environments stay.
	s = world()
	s.nodesErr, s.jobsErr = errors.New("timeout"), errors.New("timeout")
	u = divide(s, clock)
	if u.Total != nil || u.Nodes != nil || named(u, "builds", "").Items != nil || strings.Count(text(u), `"items"`) != 1 {
		t.Error(text(u))
	}

	// Nothing to list is an empty list.
	u = divide(seen{}, clock)
	if got := text(u); strings.Count(got, `"items":[]`) != 2 || !strings.Contains(got, `"nodes":[]`) || !strings.Contains(got, `"problems":[]`) {
		t.Error(got)
	}
}

func groupSaid(place int, why string) string {
	return fmt.Sprintf("group %d in clusterPage.groups of the values of the chart can't be used: %s", place, why)
}

// Catches: a sentence that is missing, said twice, or beside the one that stands in its place.
func TestWhatIsMissingIsSaid(t *testing.T) {
	absent, failed, forbidden := errors.New("(NotFound)"), errors.New("timeout"), errors.New(refused)
	for name, c := range map[string]struct {
		change  func(*seen)
		metrics string
		want    []string
	}{
		"nodes":                       {func(s *seen) { s.nodesErr = failed }, "ok", []string{noNodes}},
		"nodes refused":               {func(s *seen) { s.nodesErr = forbidden }, "ok", []string{nodesRefused}},
		"no metrics":                  {func(s *seen) { s.nodeUseErr, s.podUseErr = absent, absent }, "absent", []string{metricsAbsent}},
		"metrics of nodes":            {func(s *seen) { s.nodeUseErr = failed }, "failed", []string{metricsFailed}},
		"metrics of pods":             {func(s *seen) { s.podUseErr = failed }, "failed", []string{metricsFailed}},
		"both failed":                 {func(s *seen) { s.nodeUseErr, s.podUseErr = failed, failed }, "failed", []string{metricsFailed}},
		"absent and failed":           {func(s *seen) { s.nodeUseErr, s.podUseErr = absent, failed }, "failed", []string{metricsFailed}},
		"failed and absent":           {func(s *seen) { s.nodeUseErr, s.podUseErr = failed, absent }, "failed", []string{metricsFailed}},
		"refused and failed":          {func(s *seen) { s.nodeUseErr, s.podUseErr = forbidden, failed }, "failed", []string{metricsRefused}},
		"failed and refused":          {func(s *seen) { s.nodeUseErr, s.podUseErr = failed, forbidden }, "failed", []string{metricsRefused}},
		"jobs":                        {func(s *seen) { s.jobsErr = failed }, "ok", []string{noJobs}},
		"values":                      {func(s *seen) { s.valuesErr = failed }, "ok", []string{noValues}},
		"a link that is none":         {func(s *seen) { s.values["cluster-dashboard"] = "javascript:alert(1)" }, "ok", []string{badLink}},
		"a group without a name":      {func(s *seen) { s.values["cluster-group-0"] = "" }, "ok", []string{groupSaid(1, "it has no name")}},
		"a group name too long":       {func(s *seen) { s.values["cluster-group-0"] = strings.Repeat("a", 41) }, "ok", []string{groupSaid(1, "its name is longer than 40 characters")}},
		"a group name with a newline": {func(s *seen) { s.values["cluster-group-0"] = "a\nb" }, "ok", []string{groupSaid(1, "its name holds a control character")}},
		"a group with too many namespaces": {func(s *seen) {
			names := make([]string, 21)
			for i := range names {
				names[i] = "n" + strconv.Itoa(i)
			}
			s.values["cluster-group-0-namespaces"] = strings.Join(names, ",")
		}, "ok", []string{groupSaid(1, "it names more than 20 namespaces")}},
		"a group with a bad namespace":         {func(s *seen) { s.values["cluster-group-0-namespaces"] = "a,Bad_Name" }, "ok", []string{groupSaid(1, `"Bad_Name" is no name of a namespace`)}},
		"a namespace with a control character": {func(s *seen) { s.values["cluster-group-0-namespaces"] = "a,b\x1b[31mred" }, "ok", []string{groupSaid(1, "the name of a namespace holds a control character")}},
		"a control character after 60":         {func(s *seen) { s.values["cluster-group-0-namespaces"] = strings.Repeat("a", 60) + "\x1b" }, "ok", []string{groupSaid(1, "the name of a namespace holds a control character")}},
		"a group without any":                  {func(s *seen) { s.values["cluster-group-0-namespaces"] = "" }, "ok", []string{groupSaid(1, "it names no namespace")}},
		"groups 1 and 3": {func(s *seen) {
			s.values["cluster-group-0"] = ""
			s.values["cluster-group-2"] = strings.Repeat("a", 41)
			s.values["cluster-group-2-namespaces"] = "runners"
		}, "ok", []string{groupSaid(1, "it has no name"), groupSaid(3, "its name is longer than 40 characters")}},
		"everything": {func(s *seen) {
			s.nodesErr, s.nodeUseErr, s.jobsErr, s.valuesErr, s.volumes = failed, failed, failed, failed, nil
		}, "failed", []string{noNodes, metricsFailed, noJobs, noVolumes, noValues}},
	} {
		s := world()
		s.volumes["quiet"] = 1
		c.change(&s)
		if u := divide(s, clock); u.Metrics != c.metrics || !slices.Equal(u.Problems, c.want) {
			t.Errorf("%s: %s %q", name, u.Metrics, u.Problems)
		}
	}
}

// Catches: an unhealthy or cordoned node that is dropped, or a condition that is read the wrong way.
func TestEveryNodeIsListed(t *testing.T) {
	sick := aNode("sick", "1", "1Gi", "DiskPressure", "MemoryPressure", "PIDPressure", "NetworkUnavailable")
	sick.Spec.Unschedulable = true
	sick.Status.Conditions = append(sick.Status.Conditions, struct{ Type, Status string }{"Ready", "Unknown"})
	s := seen{nodes: []node{aNode("well", "1500m", "1Ki", "Ready"), sick}, nodeUse: []metric{ofNode("stranger", "1", "1Gi")}}
	u := divide(s, clock)
	raw, err := json.Marshal(u.Nodes)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"name":"well","ready":true,"cordoned":false,"pressure":[],"cpuMilli":1500,"memoryBytes":1024},` +
		`{"name":"sick","ready":false,"cordoned":true,"pressure":["disk","memory","pid"],"cpuMilli":1000,"memoryBytes":1073741824}]`
	if string(raw) != want {
		t.Errorf("%s", raw)
	}
	if u.Total.Unmeasured != 2 || u.Total.Used != nil {
		t.Errorf("%+v", u.Total)
	}
}

// Catches: a value that the schema of the chart doesn't see, such as one written by hand, and that reaches the page.
func TestOnlyAWebAddressIsALink(t *testing.T) {
	long := "https://example.com/" + strings.Repeat("a", maxLink-len("https://example.com/"))
	for link, want := range map[string]bool{
		"http://example.com": true, "https://example.com:8443/d/one?x=1#y": true, "https://[::1]/a": true, "https://example.com/a@b": true, long: true,
		long + "a": false, "javascript:alert(1)": false, "https://user@example.com": false, "https://user:pw@example.com": false, "https://": false,
		"https:///path": false, "https://:443/": false, "example.com": false, "ftp://example.com": false, "https://exam ple.com": false,
		"https://example.com/a\nb": false, "https://example.com/a\x00": false, `https://example.com\@other.example`: false, "": false,
	} {
		if webAddress(link) != want {
			t.Errorf("%q: %t", link, !want)
		}
	}
	s := world()
	s.values["cluster-dashboard"] = long
	if u := divide(s, clock); u.Dashboard != long {
		t.Errorf("%q", u.Dashboard)
	}
}

// Catches: a group that the schema would refuse and that takes namespaces out of "other" all the same.
func TestAGroupThatCantBeUsedIsPassedOver(t *testing.T) {
	names := make([]string, 21)
	for i := range names {
		names[i] = "n" + strconv.Itoa(i)
	}
	for name, g := range map[string][3]string{
		"no name":             {"", "a", "it has no name"},
		"a long name":         {strings.Repeat("a", 41), "a", "its name is longer than 40 characters"},
		"two lines":           {"a\nb", "a", "its name holds a control character"},
		"no namespace":        {"a", "", "it names no namespace"},
		"no namespace at all": {"a", "Upper", `"Upper" is no name of a namespace`},
		"the first one":       {"a", "a,Upper,Bad_Name", `"Upper" is no name of a namespace`},
		"too many":            {"a", strings.Join(names, ","), "it names more than 20 namespaces"},
	} {
		found, problems := groups(map[string]string{"cluster-group-0": g[0], "cluster-group-0-namespaces": g[1]})
		if found != nil || !slices.Equal(problems, []string{groupSaid(1, g[2])}) {
			t.Errorf("%s: %v %q", name, found, problems)
		}
	}
	values := map[string]string{"cluster-group-9": strings.Repeat("é", 40), "cluster-group-9-namespaces": strings.Join(names[:20], ",")}
	if found, problems := groups(values); len(found) != 1 || len(problems) != 0 {
		t.Errorf("%v %q", found, problems)
	}
	long := strings.Repeat("é", 61)
	found, problems := groups(map[string]string{"cluster-group-0": "a", "cluster-group-0-namespaces": long})
	if found != nil || !slices.Equal(problems, []string{groupSaid(1, fmt.Sprintf("%q is no name of a namespace", strings.Repeat("é", 60)))}) {
		t.Errorf("long: %v %q", found, problems)
	}
}

// Catches: a reason after one that already holds, or a group between two wrong ones that is lost.
func TestOnlyTheFirstReasonAndTheGoodGroupStay(t *testing.T) {
	names := make([]string, 21)
	for i := range names {
		names[i] = "n" + strconv.Itoa(i)
	}
	for name, c := range map[string][3]string{
		"name before count":        {"", strings.Join(names, ","), "it has no name"},
		"length before control":    {strings.Repeat("a", 40) + "\n", "a", "its name is longer than 40 characters"},
		"length before count":      {strings.Repeat("a", 41), strings.Join(names, ","), "its name is longer than 40 characters"},
		"control before count":     {"a\nb", strings.Join(names, ","), "its name holds a control character"},
		"control before namespace": {"a\nb", "Upper", "its name holds a control character"},
		"count before namespace":   {"a", strings.Join(names, ",") + ",Upper", "it names more than 20 namespaces"},
	} {
		_, problems := groups(map[string]string{"cluster-group-0": c[0], "cluster-group-0-namespaces": c[1]})
		if want := []string{groupSaid(1, c[2])}; !slices.Equal(problems, want) {
			t.Errorf("%s: %q", name, problems)
		}
	}

	s := world()
	s.volumes["quiet"] = 1
	s.values["cluster-group-0"] = ""
	s.values["cluster-group-2"] = "Third"
	s.values["cluster-group-2-namespaces"] = "Bad_Name"
	u := divide(s, clock)
	want := []string{groupSaid(1, "it has no name"), groupSaid(3, `"Bad_Name" is no name of a namespace`)}
	if !slices.Equal(u.Problems, want) {
		t.Errorf("problems %q", u.Problems)
	}
	if got := line(named(u, "group", "Second").Pods, named(u, "group", "Second").Used); got != "1 120 120" {
		t.Errorf("Second between the wrong groups: %s", got)
	}
}
