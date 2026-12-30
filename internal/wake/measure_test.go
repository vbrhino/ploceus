package wake

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
)

func workloadOf(t *testing.T, text string) (w kube.Workload) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), &w); err != nil {
		t.Fatal(err)
	}
	return w
}

// sleeper is a queued workload with one container.
func sleeper(name, resources, annotations string) string {
	return fmt.Sprintf(`{"kind":"Deployment","metadata":{"name":%q,"namespace":"alpha","resourceVersion":"7","annotations":{"ploceus.dev/replicas":"2","ploceus.dev/wake-requested":"2030-01-01T09:00:00Z"%s}},
		"spec":{"replicas":0,"template":{"spec":{"containers":[{"name":"app","image":"x","resources":%s}]}}}}`, name, annotations, resources)
}

func seen(mib string) string  { return `,"ploceus.dev/measured-memory":"{\"app\":` + mib + `}"` }
func gave(size string) string { return `,"ploceus.dev/given-requests":"{\"app\":\"` + size + `\"}"` }

func TestRequestsOnlyWhereTheOwnerWroteNone(t *testing.T) {
	const from100 = "102399Ki" // 100 MiB, rounded down to odd
	for name, c := range map[string]struct{ resources, annotations, want string }{
		"none yet":                            {`{}`, seen("100"), from100},
		"written by the owner":                {`{"requests":{"memory":"64Mi"}}`, seen("100"), ""},
		"an explicit zero is the owner's too": {`{"requests":{"memory":"0"}}`, seen("100"), ""},
		"only cpu is written":                 {`{"requests":{"cpu":"1"}}`, seen("100"), from100},
		"ours follows a higher measurement":   {`{"requests":{"memory":"61441Ki"}}`, seen("100") + gave("61441Ki"), from100},
		"the owner replaced ours":             {`{"requests":{"memory":"64Mi"}}`, seen("100") + gave("61441Ki"), ""},
		"the owner removed ours":              {`{}`, seen("100") + gave("61441Ki"), from100},
		"never measured":                      {`{}`, "", ""},
		"another container was measured":      {`{}`, `,"ploceus.dev/measured-memory":"{\"old\":100}"`, ""},
		"damaged annotation":                  {`{}`, `,"ploceus.dev/measured-memory":"100"`, ""},
		"at least 32 MiB":                     {`{}`, seen("3"), "32767Ki"},
		"a margin below an own limit":         {`{"limits":{"memory":"1Gi"}}`, seen("100"), "122879Ki"},
		"never above the limit":               {`{"limits":{"memory":"110Mi"}}`, seen("100"), "112639Ki"},
		"the limit wins from the minimum":     {`{"limits":{"memory":"16Mi"}}`, seen("3"), "16383Ki"},
	} {
		w := workloadOf(t, sleeper("a", c.resources, c.annotations))
		containers, given := missingRequests(w)
		if given["app"] != c.want || len(containers) != len(given) {
			t.Errorf("%s: got %v, want %q", name, given, c.want)
		}
	}
}

func TestRequestIsNeverMistakenForTheOwners(t *testing.T) {
	for limit := 0.0; limit < 3000; limit += 7 {
		for m := 1.0; m < 3000; m += 13 {
			q := quantity(requestFor(m, limit*(1<<20)))
			if int64(q)%2048 != 1024 || limit > 0 && q > limit*(1<<20) || limit == 0 && m >= smallestMemory && q > m*(1<<20) {
				t.Fatalf("measured %v with limit %v gives %v", m, limit, q)
			}
		}
	}
}

func TestPlanUsesMeasuredMemory(t *testing.T) {
	for name, c := range map[string]struct {
		resources, annotations string
		want                   float64
	}{
		"nothing known":                {`{}`, "", 2 * unknownStart},
		"measured":                     {`{}`, seen("900"), 1800},
		"the owner's request":          {`{"requests":{"memory":"1Gi"}}`, seen("900"), 2048},
		"the owner asks too little":    {`{"requests":{"memory":"256Mi"}}`, seen("900"), 1800},
		"ours is older than the usage": {`{"requests":{"memory":"61441Ki"}}`, seen("900") + gave("61441Ki"), 1800},
	} {
		w := workloadOf(t, sleeper("a", c.resources, c.annotations))
		if got := podMemory(w) * float64(pods(w)); got != c.want {
			t.Errorf("%s: %v MiB, want %v", name, got, c.want)
		}
	}
	room := []node{{name: "a", memTotal: 2000, cpuTotal: 8}}
	big, small := workloadOf(t, sleeper("a", `{}`, seen("900"))), workloadOf(t, sleeper("a", `{}`, seen("100")))
	if p := planWake([]kube.Workload{big}, room, 4, start); len(p.release) != 0 {
		t.Error("a workload known to be big must wait for room")
	}
	if p := planWake([]kube.Workload{small}, room, 4, start); len(p.release) != 1 {
		t.Error("a workload known to be small fits")
	}
}

func podUsing(t *testing.T, name, labels, memory string) (p podUse) {
	t.Helper()
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"metadata":{"name":%q,"namespace":"alpha","labels":%s},"containers":[{"name":"app","usage":{"memory":%q}}]}`, name, labels, memory)), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPodsBelongToTheirWorkload(t *testing.T) {
	long := strings.Repeat("a", 50)
	set := func(name, index string) string {
		return fmt.Sprintf(`{"controller-revision-hash":"x-1","statefulset.kubernetes.io/pod-name":%q,"apps.kubernetes.io/pod-index":%q}`, name, index)
	}
	const hash = `{"pod-template-hash":"5d4f7c9b8"}`
	for _, c := range []struct{ name, labels, want string }{
		{"web-api-5d4f7c9b8-x2x4z", hash, "Deployment/web-api"},
		{"web-5d4f7c9b8-5d4f7c9b8-x2x4z", hash, "Deployment/web-5d4f7c9b8"},
		{"web-0-5d4f7c9b8-x2x4z", hash, "Deployment/web-0"},
		{"web-66b6c48dd5-x2x4z", hash, ""}, // the label of another version
		{"web-5d4f7c9b8", hash, ""},
		{"-5d4f7c9b8-x2x4z", hash, ""},
		{(long + "-5d4f7c9b8-")[:58] + "x2x4z", hash, ""},                      // the name is cut off inside the hash
		{long[:48] + "-5d4f7c9b8" + "x2x4z", hash, ""},                         // only the last dash is cut off
		{long[:47] + "-5d4f7c9b8-" + "x2x4z", hash, "Deployment/" + long[:47]}, // the longest that fits
		{"db-0", set("db-0", "0"), "StatefulSet/db"},
		{"db-1-12", set("db-1-12", "12"), "StatefulSet/db-1"},
		{"db-0", set("other-0", "0"), ""},
		{"db-1", set("db-1", "0"), ""},
		{"agent-x2x4z", `{"controller-revision-hash":"5d4f7c9b8"}`, ""}, // DaemonSet
		{"web-5d4f7c9b8-x2x4z", `{}`, ""},
		{"db-0", `{"app":"db"}`, ""},
	} {
		if c.want != "" {
			c.want = "alpha/" + c.want
		}
		if got := podUsing(t, c.name, c.labels, "1Mi").workload(); got != c.want {
			t.Errorf("%s %s belongs to %q, want %q", c.name, c.labels, got, c.want)
		}
	}
}

func TestOnlyAClearRiseIsWritten(t *testing.T) {
	w := workloadOf(t, sleeper("a", `{}`, `,"ploceus.dev/measured-memory":"{\"app\":100,\"gone\":900}"`))
	for use, want := range map[float64]bool{0: false, 50: false, 109: false, 110: false, 111: true} {
		next, worth := raised(w, map[string]float64{"app": use, "injected": 500})
		if worth != want || len(next) != 1 || next["app"] != max(100, use) {
			t.Errorf("%v MiB: write %t, %v", use, worth, next)
		}
	}
}

// The namespace gives a container without a limit one on the pod only. It isn't known here, but use never exceeds it.
func TestRequestFitsTheLimitOfThePod(t *testing.T) {
	const hash = `{"pod-template-hash":"1"}`
	for _, used := range []string{"4Gi", "4194303Ki", "4095.6Mi", "100M", "33Mi", "32Mi"} {
		m := highest([]podUse{podUsing(t, "a-1-x2x4z", hash, used)})["alpha/Deployment/a"]["app"]
		if q := quantity(requestFor(m, 0)); q > quantity(used) || q < 0.95*quantity(used) {
			t.Errorf("used %s: request %v", used, q)
		}
	}
	m := highest([]podUse{podUsing(t, "a-1-x2x4z", hash, "950Mi")})["alpha/Deployment/a"]["app"]
	if q := quantity(requestFor(m, 1000<<20)); m != 950 || q >= 1000<<20 || q < 999<<20 {
		t.Errorf("limit 1000 MiB: measured %v, request %v", m, q)
	}
	if m := highest([]podUse{podUsing(t, "a-1-x2x4z", hash, "300Ki")})["alpha/Deployment/a"]["app"]; m != 1 {
		t.Errorf("little use is still a measurement, got %v", m)
	}
}

func TestMemoryIsExplained(t *testing.T) {
	for want, c := range map[string][2]string{
		"app no request":                                           {`{}`, ""},
		"app no request, used up to 100 MiB":                       {`{}`, seen("100")},
		"app requests 64 MiB, used up to 100 MiB":                  {`{"requests":{"memory":"64Mi"}}`, seen("100")},
		"app requests 60 MiB (set by Ploceus), used up to 100 MiB": {`{"requests":{"memory":"61441Ki"}}`, seen("100") + gave("61441Ki")},
	} {
		if got := DescribeMemory(workloadOf(t, sleeper("a", c[0], c[1]))); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// fakeCluster answers kubectl with one file per kind of read and logs every call; refuse is shell for a patch.
func fakeCluster(t *testing.T, refuse string, replies map[string]string) (k kube.Cluster, calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"$*\" >> " + dir + "/calls\ncase \"$*\" in\n"
	for match, reply := range replies {
		file := filepath.Join(dir, strings.NewReplacer("/", "_", " ", "_").Replace(match))
		if err := os.WriteFile(file, []byte(reply), 0o600); err != nil {
			t.Fatal(err)
		}
		script += "*\"" + match + "\"*) cat " + file + ";;\n"
	}
	script += "*patch*) " + refuse + ";;\n*) echo 'Error from server (NotFound)' >&2; exit 1;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return kube.Cluster{}, func() []string {
		b, _ := os.ReadFile(dir + "/calls")
		_ = os.Remove(dir + "/calls")
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

func only(calls []string, word string) (found []string) {
	for _, c := range calls {
		if strings.Contains(c, word) {
			found = append(found, c)
		}
	}
	return found
}

const (
	alpha   = `{"items":[{"metadata":{"name":"alpha"}}]}`
	metrics = `{"items":[
		{"metadata":{"name":"api-1-xxxxx","namespace":"alpha","labels":{"pod-template-hash":"1"}},"containers":[{"name":"app","usage":{"memory":"200Mi"}}]},
		{"metadata":{"name":"api-1-yyyyy","namespace":"alpha","labels":{"pod-template-hash":"1"}},"containers":[{"name":"app","usage":{"memory":"300Mi"}}]},
		{"metadata":{"name":"api-dev-2-xxxxx","namespace":"alpha","labels":{"pod-template-hash":"2"}},"containers":[{"name":"app","usage":{"memory":"700Mi"}}]},
		{"metadata":{"name":"api-1-xxxxx","namespace":"other","labels":{"pod-template-hash":"1"}},"containers":[{"name":"app","usage":{"memory":"900Mi"}}]}]}`
)

func TestMeasureWritesPerWorkloadAndReadsNoPods(t *testing.T) {
	foreign := strings.Replace(sleeper("api", `{}`, ""), `"namespace":"alpha"`, `"namespace":"other"`, 1)
	k, calls := fakeCluster(t, "exit 0", map[string]string{"metrics.k8s.io": metrics, "json namespaces": alpha,
		"json deployments,statefulsets": `{"items":[` + sleeper("api", `{}`, "") + `,` + sleeper("api-dev", `{}`, seen("690")) + `,` + foreign + `]}`})
	if err := measure(k); err != nil {
		t.Fatal(err)
	}
	all := calls()
	patches := only(all, "patch")
	if len(patches) != 1 || !strings.HasPrefix(patches[0], "-n alpha patch Deployment api --type=merge") ||
		!strings.Contains(patches[0], `{\"app\":300}`) || !strings.Contains(patches[0], `"resourceVersion":"7"`) || strings.Contains(patches[0], `"spec"`) {
		t.Errorf("want one write, the highest of both pods of api: %q", patches)
	}
	if len(all) != 4 {
		t.Errorf("want metrics, namespaces, workloads and one write: %q", all)
	}
}

func TestNoMetricsNoWork(t *testing.T) {
	k, calls := fakeCluster(t, "exit 0", nil)
	if err := measure(k); err != nil {
		t.Error(err)
	}
	if got := calls(); len(got) != 1 {
		t.Errorf("should stop after asking for metrics: %q", got)
	}
}

func TestStartSetsRequestsInTheSamePatch(t *testing.T) {
	round := func(t *testing.T, refuse, resources string) []string {
		k, calls := fakeCluster(t, refuse, map[string]string{"json namespaces": alpha, "json nodes": `{"items":[]}`, "json jobs": `{"items":[]}`,
			"json deployments,statefulsets": `{"items":[` + sleeper("api", resources, seen("100")) + `]}`})
		if err := Round(k, 4, time.Now(), lease.Sightings{}, nil); err != nil {
			t.Error(err)
		}
		return only(calls(), "patch")
	}
	change := func(t *testing.T, call string) (c struct {
		Metadata struct {
			ResourceVersion string
			Annotations     map[string]*string
		}
		Spec struct {
			Replicas int
			Template *struct {
				Spec struct{ Containers []map[string]any }
			}
		}
	}) {
		_, raw, _ := strings.Cut(call, " -p ")
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("one patch", func(t *testing.T) {
		got := round(t, "exit 0", `{}`)
		if len(got) != 1 || !strings.Contains(got[0], "--type=strategic") {
			t.Fatalf("want one strategic patch: %q", got)
		}
		c := change(t, got[0])
		if c.Metadata.ResourceVersion != "7" || c.Spec.Replicas != 2 || c.Metadata.Annotations[kube.WakingKey] == nil || c.Metadata.Annotations[givenKey] == nil {
			t.Errorf("incomplete: %s", got[0])
		}
		// Catches: a released workload without the record that its start is added to later.
		if wakes := c.Metadata.Annotations[kube.WakesKey]; wakes == nil || !strings.Contains(*wakes, queueStep) {
			t.Errorf("no record of the wake: %s", got[0])
		}
		if gone, ok := c.Metadata.Annotations[kube.ReplicasKey]; !ok || gone != nil {
			t.Errorf("still marked asleep: %s", got[0])
		}
		if want := `[map[name:app resources:map[requests:map[memory:102399Ki]]]]`; c.Spec.Template == nil || fmt.Sprint(c.Spec.Template.Spec.Containers) != want {
			t.Errorf("only the request may be in it: %s", got[0])
		}
	})
	t.Run("owner's request", func(t *testing.T) {
		if got := round(t, "exit 0", `{"requests":{"memory":"1Gi"}}`); len(got) != 1 || strings.Contains(got[0], "containers") {
			t.Errorf("must stay as it is: %q", got)
		}
	})
	t.Run("switched off", func(t *testing.T) {
		t.Setenv("PLOCEUS_MEASURED_REQUESTS", "off")
		if got := round(t, "exit 0", `{}`); len(got) != 1 || strings.Contains(got[0], "containers") {
			t.Errorf("must start without requests: %q", got)
		}
	})
	t.Run("conflict", func(t *testing.T) {
		if got := round(t, `echo "Error from server (Conflict): modified" >&2; exit 1`, `{}`); len(got) != 1 {
			t.Errorf("decide again on fresh data, don't push on: %q", got)
		}
	})
	t.Run("refused", func(t *testing.T) {
		got := round(t, `case "$*" in *containers*) echo "Error from server (Invalid)" >&2; exit 1;; esac`, `{}`)
		if len(got) != 2 || strings.Contains(got[1], "containers") || change(t, got[1]).Spec.Replicas != 2 {
			t.Errorf("a refused request must not keep a workload asleep: %q", got)
		}
	})
}
