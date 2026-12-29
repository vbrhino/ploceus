package api

// What uses the cluster, through the API of the server.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/usage"
)

const rawMetrics = `get --raw /apis/metrics.k8s.io/v1beta1/`

// usedBy is a cluster with the environments, one node, a pod of the first environment, and a Job that runs.
func usedBy(t *testing.T, environments []string, more ...string) (calls func() string) {
	t.Helper()
	var envs []string
	for _, name := range environments {
		envs = append(envs, env(name, "uid-"+name, "", "blue", ""))
	}
	calls = cluster(t, append(more,
		`*"get -o json namespaces -l"*) cat "$PLOCEUS_HOME/namespaces";;`,
		`*"get -o json nodes"*) echo '{"items":[{"metadata":{"name":"one"},"status":{"allocatable":{"cpu":"4","memory":"8Gi"},"conditions":[{"type":"Ready","status":"True"}]}}]}';;`,
		`*"`+rawMetrics+`nodes"*) echo '{"items":[{"metadata":{"name":"one"},"usage":{"cpu":"1500000000n","memory":"2Gi"}}]}';;`,
		`*"`+rawMetrics+`pods"*) echo '{"items":[{"metadata":{"name":"web-1","namespace":"alpha"},"containers":[{"usage":{"cpu":"250m","memory":"64Mi"}}]}]}';;`,
		`*"get -o json jobs -l"*) printf '{"items":['; cat "$PLOCEUS_HOME/job"; printf ']}';;`,
		`*"get -o json persistentvolumeclaims"*) echo '{"items":[{"spec":{"resources":{"requests":{"storage":"1Gi"}}}},{"spec":{"resources":{"requests":{"storage":"512Mi"}}}}]}';;`)...)
	put(t, "namespaces", `{"items":[`+strings.Join(envs, ",")+`]}`)
	put(t, "job", aJob(jobID, "uid-alpha", ""))
	return calls
}

// ofCluster is what a global admin reads of a server.
func ofCluster(t *testing.T, s *Service) (use usage.ClusterUse) {
	t.Helper()
	res := as(s, "global", "GET", "/api/cluster", "")
	if res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	if err := json.Unmarshal(res.Body.Bytes(), &use); err != nil {
		t.Fatal(err)
	}
	return use
}

// Catches: a part that isn't read, or read from the wrong place, so that the answer lacks it without a word.
func TestAGlobalAdminReadsWhatUsesTheCluster(t *testing.T) {
	usedBy(t, []string{"alpha"})
	put(t, "defaults", `{"data":{"cluster-dashboard":"https://example.com/d","cluster-group-0":"Runners","cluster-group-0-namespaces":"runners"}}`)
	s, _ := populated()
	use := ofCluster(t, s)
	if use.Metrics != "ok" || len(use.Problems) != 0 || use.Dashboard != "https://example.com/d" || len(use.Groups) != 4 || use.Groups[2].Name != "Runners" {
		t.Fatalf("%+v", use)
	}
	item := use.Groups[0].Items[0]
	if item.Environment != "alpha" || item.Team != "blue" || item.Used == nil || item.Used.CPUMilli != 250 || item.VolumeBytes == nil || *item.VolumeBytes != 3<<29 {
		t.Errorf("%+v", item)
	}
	if builds := use.Groups[1].Items; len(builds) != 1 || builds[0].Job != jobID || builds[0].Environment != "alpha" || builds[0].What != "deploy" {
		t.Errorf("%+v", builds)
	}
	if use.Total.Used.CPUMilli != 1500 || use.Groups[3].Used.CPUMilli != 1250 {
		t.Errorf("%+v %+v", use.Total.Used, use.Groups[3].Used)
	}
}

func TestALaptopSaysNothingOfTheCluster(t *testing.T) {
	calls := usedBy(t, []string{"alpha"})
	if res := ask(&Service{Laptop: &laptop{}}, "GET", "/api/cluster", ""); res.Code != http.StatusConflict {
		t.Errorf("%d %s", res.Code, res.Body)
	}
	if made := calls(); strings.Contains(made, "get") {
		t.Error(made)
	}
}

// Catches: the text of kubectl taken for a cluster without metrics when it is a refusal, and the other way round.
func TestMetricsThatDontComeAreSaid(t *testing.T) {
	const sentence = `echo 'Error from server (%s)' >&2; exit 1;;`
	for name, c := range map[string]struct{ said, metrics, problem string }{
		"absent":  {"NotFound): the server could not find the requested resource (get", "absent", "this cluster has no metrics, so use isn't shown"},
		"refused": {`Forbidden): nodes.metrics.k8s.io is forbidden`, "failed", "the server may not read the metrics; a cluster admin upgrades the chart"},
		"failed":  {`ServiceUnavailable): later`, "failed", "the metrics of the cluster didn't answer"},
	} {
		t.Run(name, func(t *testing.T) {
			usedBy(t, []string{"alpha"}, `*"`+rawMetrics+`pods"*) `+strings.Replace(sentence, "%s", c.said, 1))
			s, _ := populated()
			use := ofCluster(t, s)
			if use.Metrics != c.metrics || !slices.Equal(use.Problems, []string{c.problem}) {
				t.Errorf("%s %q", use.Metrics, use.Problems)
			}
			// What arrived stays.
			if use.Total.Used == nil || use.Groups[0].Used != nil {
				t.Errorf("%+v", use)
			}
		})
	}
}

// Catches: environments that can't be listed, so that every pod is filed under "other".
func TestWithoutTheEnvironmentsThereIsNoAnswer(t *testing.T) {
	calls := usedBy(t, []string{"alpha"}, `*"get -o json namespaces -l"*) echo 'Error from server (Forbidden): MARK' >&2; exit 1;;`)
	s, _ := populated()
	res := as(s, "global", "GET", "/api/cluster", "")
	if res.Code != http.StatusBadGateway || strings.Contains(res.Body.String(), "MARK") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
	if made := calls(); strings.Contains(made, "get -o json nodes") {
		t.Error(made)
	}
}

// Catches: one call that hangs, and with it the whole answer.
func TestASlowPartIsLeftOut(t *testing.T) {
	usedBy(t, []string{"alpha"})
	fake, _, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator))
	t.Setenv("KUBECTL", filepath.Join(fake, "kubectl"))
	inCluster := os.Getenv("KUBERNETES_SERVICE_HOST")
	kubetest.Hanging(t, `case "$*" in *"get -o json nodes"*) hang;; *) exec "$KUBECTL" "$@";; esac`)
	t.Setenv("KUBERNETES_SERVICE_HOST", inCluster)
	s, _ := populated()
	s.useWithin = 4 * time.Second
	start := time.Now()
	use := ofCluster(t, s)
	if took := time.Since(start); took > s.useWithin+4*time.Second {
		t.Errorf("took %s", took)
	}
	if use.Total != nil || use.Nodes != nil || !slices.Equal(use.Problems, []string{"the nodes can't be read"}) || use.Groups[0].Used == nil {
		t.Errorf("%+v", use)
	}
}

// Catches: calls that grow with who asks, or with each poll of a page, and volumes that are read as often as the rest.
func TestTheClusterIsReadOnceForEverybody(t *testing.T) {
	calls := usedBy(t, []string{"alpha", "beta"})
	s, _ := populated()
	all := []string{"get -o json namespaces -l", "get -o json nodes", rawMetrics + "nodes", rawMetrics + "pods", "get -o json jobs -l", "get -o json configmap ploceus-defaults"}
	check := func(when string, times, volumes int) {
		t.Helper()
		made := calls()
		for _, call := range all {
			if n := strings.Count(made, call); n != times {
				t.Errorf("%s: %d times %q", when, n, call)
			}
		}
		if n := strings.Count(made, "get -o json persistentvolumeclaims"); n != volumes {
			t.Errorf("%s: %d times the volumes, want %d", when, n, volumes)
		}
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if res := as(s, "global", "GET", "/api/cluster", ""); res.Code != 200 {
				t.Errorf("%d %s", res.Code, res.Body)
			}
		})
	}
	wg.Wait()
	check("ten at once", 1, 2)
	time.Sleep(3 * time.Second)
	ofCluster(t, s)
	check("3 s later", 0, 0)
	time.Sleep(9 * time.Second)
	ofCluster(t, s)
	check("12 s later", 1, 0)
}

// Catches: a call for the volumes of every environment at once, and one refusal that drops them all.
func TestTheVolumesAreReadAFewAtATime(t *testing.T) {
	environments := []string{"alpha"}
	for i := range 11 {
		environments = append(environments, "env"+strconv.Itoa(i))
	}
	usedBy(t, environments, `*"-n env3 get -o json persistentvolumeclaims"*) echo 'Error from server (Forbidden): persistentvolumeclaims is forbidden' >&2; exit 1;;`,
		`*"get -o json persistentvolumeclaims"*) echo start >> "$PLOCEUS_HOME/flight"; sleep 0.3; echo end >> "$PLOCEUS_HOME/flight"; echo '{"items":[]}';;`)
	s, _ := populated()
	use := ofCluster(t, s)
	raw, err := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "flight"))
	if err != nil {
		t.Fatal(err)
	}
	running, most := 0, 0
	for _, line := range strings.Fields(string(raw)) {
		if line == "start" {
			running++
		} else {
			running--
		}
		most = max(most, running)
	}
	if most > volumesAtOnce || most < 2 {
		t.Errorf("%d at once", most)
	}
	var unread []string
	for _, i := range use.Groups[0].Items {
		if i.VolumeBytes == nil {
			unread = append(unread, i.Environment)
		}
	}
	if !slices.Equal(unread, []string{"env3"}) || !slices.Equal(use.Problems, []string{"the volumes of some environments can't be read"}) {
		t.Errorf("unread %q, %q", unread, use.Problems)
	}
}

// Catches: the volumes of an environment that is gone given to a new one with its name.
func TestTheVolumesAreKeptByUID(t *testing.T) {
	calls := usedBy(t, []string{"alpha"})
	s, _ := populated()
	var n kube.Namespace
	n.Metadata.Name = "alpha"
	for _, uid := range []string{"1", "2", "2"} {
		n.Metadata.UID = uid
		s.keepUse()
		if _, err := s.volumesOf(t.Context(), n); err != nil {
			t.Fatal(err)
		}
	}
	if made := calls(); strings.Count(made, "persistentvolumeclaims") != 2 {
		t.Error(made)
	}
}
