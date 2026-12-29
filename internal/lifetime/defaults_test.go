package lifetime

// The times that the values of the chart give, in the ConfigMap ploceus-defaults.

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// stored puts a file into the folder of the fake; an empty one is none.
func stored(t *testing.T, name, text string) {
	t.Helper()
	if text == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), name), []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
}

// timesCase is what the two ConfigMaps say, and what follows from it.
type timesCase struct {
	policy, defaults string
	want, managed    string
	fails            string
}

const pageTimes = `{"data":{"sleep-after":"2h","delete-after":"10d","warning":"1d"}}`

func checkTimes(t *testing.T, cases map[string]timesCase) {
	t.Helper()
	for name, c := range cases {
		kubetest.Expiring(t, kubetest.Aged(nil, nil), "true", map[string]string{})
		stored(t, "policy", c.policy)
		stored(t, "defaults", c.defaults)
		// As ReadPolicy, with one look at the cluster for both.
		got, err := FetchPolicy(kube.Cluster{})
		var p Policy
		if err == nil {
			p, err = got.read()
		}
		if c.fails != "" {
			if err == nil || !strings.Contains(err.Error(), c.fails) ||
				strings.Contains(c.fails, "values") && strings.Contains(err.Error(), "ploceus policy set") {
				t.Errorf("%s: %v", name, err)
			}
		} else if sleep, del, warn := p.Texts(); err != nil || sleep+" "+del+" "+warn != c.want {
			t.Errorf("%s: %s %s %s, %v", name, sleep, del, warn, err)
		}
		if managed := strings.Join(got.Managed(), " "); managed != c.managed {
			t.Errorf("%s: managed %q", name, managed)
		}
	}
}

// Catches: a time of the page that wins over one of the values, one that stays lost when the values leave it out, a wrong
// one under a time of the values that stops everything, and a name of a newer version that does.
func TestTheTimesOfTheValuesWin(t *testing.T) {
	checkTimes(t, map[string]timesCase{
		"no object":           {pageTimes, "", "2h 10d 1d", "", ""},
		"without data":        {pageTimes, `{}`, "2h 10d 1d", "", ""},
		"one":                 {pageTimes, `{"data":{"delete-after":"30d"}}`, "2h 30d 1d", "deleteAfter", ""},
		"all, no page":        {"", `{"data":{"sleep-after":"4h","delete-after":"never","warning":"2d"}}`, "4h never 2d", "sleepAfter deleteAfter warning", ""},
		"wrong one under it":  {`{"data":{"delete-after":"soon"}}`, `{"data":{"delete-after":"30d"}}`, "8h 30d 3d", "deleteAfter", ""},
		"short one under it":  {`{"data":{"delete-after":"1s"}}`, `{"data":{"delete-after":"30d"}}`, "8h 30d 3d", "deleteAfter", ""},
		"a name it knows not": {pageTimes, `{"data":{"wake-after":"1h","delete-after":"30d"}}`, "2h 30d 1d", "deleteAfter", ""},
	})
}

// Catches: a wrong time or no answer that is passed over, and a message that sends the admin to the command for what only
// the values can repair.
func TestWhatIsWrongInTheTimesOfTheValues(t *testing.T) {
	checkTimes(t, map[string]timesCase{
		"wrong one beside it":  {`{"data":{"warning":"x"}}`, `{"data":{"delete-after":"30d"}}`, "", "deleteAfter", "ploceus-policy: warning:"},
		"unreadable":           {pageTimes, `{"data":{"delete-after":"soon"}}`, "", "deleteAfter", "policy.deleteAfter in the values of the chart"},
		"empty":                {pageTimes, `{"data":{"warning":""}}`, "", "warning", "policy.warning in the values of the chart"},
		"too short":            {pageTimes, `{"data":{"sleep-after":"1s"}}`, "", "sleepAfter", "policy.sleepAfter in the values of the chart"},
		"both wrong":           {`{"data":{"warning":"x"}}`, `{"data":{"delete-after":"59m"}}`, "", "deleteAfter", "policy.deleteAfter in the values of the chart"},
		"no answer":            {pageTimes, `no JSON`, "", "", "invalid character"},
		"no answer of the one": {`no JSON`, `{}`, "", "", "invalid character"},
	})
}

// Catches: times of the values that the janitor doesn't follow, a deletion by the times of the page while those of the
// values can't be had, and one by what the values said before they became longer.
func TestTheJanitorFollowsTheTimesOfTheValues(t *testing.T) {
	due := map[string]string{"last": kubetest.Stamp(time.Now().Add(-9 * kubetest.Day)), kube.DeleteAtKey: kubetest.Stamp(time.Now().Add(-time.Hour))}
	plain := kubetest.Aged(nil, nil)
	plain.Metadata.Annotations = nil
	for name, c := range map[string]struct {
		defaults       string
		deleted, fails bool
	}{
		"not there":  {"", true, false},
		"shorter":    {`{"data":{"delete-after":"1d"}}`, true, false},
		"longer":     {`{"data":{"delete-after":"30d"}}`, false, false},
		"unreadable": {`{"data":{"delete-after":"soon"}}`, false, true},
		"no answer":  {`fail`, false, true},
	} {
		calls := kubetest.Expiring(t, plain, "true", due)
		stored(t, "defaults", c.defaults)
		if err := Janitor(io.Discard); (err != nil) != c.fails || strings.Contains(calls(), "delete --raw /api/v1/namespaces/alpha ") != c.deleted {
			t.Errorf("%s through the janitor: err %v\n%s", name, err, calls())
		}
		// Only the look right before deleting gives this.
		calls = kubetest.Expiring(t, plain, "true", due)
		stored(t, "defaults", c.defaults)
		if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, DefaultPolicy, plain); (err != nil) != c.fails || strings.Contains(calls(), "delete --raw /api/v1/namespaces/alpha ") != c.deleted {
			t.Errorf("%s right before deleting: err %v\n%s", name, err, calls())
		}
	}
}

// Catches: a stricter time of the values that deletes what is long idle at once, without the full warning.
func TestAStricterTimeOfTheValuesIsAnnouncedFirst(t *testing.T) {
	calls := kubetest.Expiring(t, kubetest.Aged(nil, nil), "true", map[string]string{"last": kubetest.Stamp(time.Now().Add(-30 * kubetest.Day))})
	plain := kubetest.Aged(nil, nil)
	plain.Metadata.Annotations = nil
	stored(t, "policy", `{"data":{"delete-after":"90d"}}`) // only the values make it due
	stored(t, "defaults", `{"data":{"delete-after":"5d"}}`)
	p, err := ReadPolicy(kube.Cluster{})
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := tend(&out, kube.Cluster{NS: "alpha"}, p, plain); err != nil || strings.Contains(calls(), "delete namespace") {
		t.Fatal(err, calls())
	}
	_, at, found := strings.Cut(strings.TrimSpace(out.String()), "delete after ")
	at, _, _ = strings.Cut(at, "\n")
	when, err := time.Parse(time.RFC3339, at)
	if left := time.Until(when); !found || err != nil || left > 3*kubetest.Day || left < 3*kubetest.Day-5*time.Minute {
		t.Errorf("the full warning of 3d: %q %v", out.String(), err)
	}
}

// commandCluster is a fake for "ploceus policy": the ConfigMaps are the files "policy" and "defaults", and what is
// written is in the calls, or in "created".
func commandCluster(t *testing.T, write string) (calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
cd "` + dir + `"
case "$*" in
  *--patch-file=/dev/stdin*) said="$*"; echo "${said%--patch-file=*}-p $(cat)${said#*--patch-file=/dev/stdin}" >> calls;;
  *) echo "$*" >> calls;;
esac
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"json configmap ploceus-policy"*) cat policy 2>/dev/null || { echo "Error from server (NotFound)" >&2; exit 1; };;
  *"json configmap ploceus-defaults"*) cat defaults 2>/dev/null || { echo "Error from server (NotFound)" >&2; exit 1; };;
  *"create -f -"*) cat > created; ` + write + `;;
  *"patch configmap ploceus-policy"*) ` + write + `;;
esac`
	for name, text := range map[string]string{"kubectl": script, "admin.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() []string {
		raw, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
}

// writes are what was sent to the cluster to change it: the document of a patch, or of a create.
func writes(t *testing.T, calls []string) []string {
	t.Helper()
	var sent []string
	for _, call := range calls {
		if _, doc, found := strings.Cut(call, "patch configmap ploceus-policy --type=merge -p "); found {
			doc, _, _ = strings.Cut(doc, " -n ")
			sent = append(sent, "patch "+doc)
		}
		if strings.Contains(call, "create -f -") {
			doc, err := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "created"))
			if err != nil {
				t.Fatal(err)
			}
			sent = append(sent, "create "+string(doc))
		}
		if strings.Contains(call, "apply") {
			sent = append(sent, call)
		}
	}
	return sent
}

// Catches: a time of the values that the command changes; a stored time under it that the command takes away, also from a
// ConfigMap that "kubectl apply" wrote before; a write over what was written meanwhile; and a refusal that doesn't say
// where the time is set.
func TestPolicySetBesideTheValues(t *testing.T) {
	const applied = `{"metadata":{"resourceVersion":"5","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{}"}},"data":{"sleep-after":"2h","delete-after":"10d","typo":"x"}}`
	const given = `{"data":{"delete-after":"30d"}}`
	patch := func(data string) string { return `patch {"data":` + data + `,"metadata":{"resourceVersion":"5"}}` }
	for name, c := range map[string]struct {
		policy, defaults string
		changes          map[string]string
		write            string
		sent, said       string
		fails            string
	}{
		"a time of the values":     {applied, given, map[string]string{"delete-after": "7d", "sleep-after": "3h"}, "", "", "", "delete-after is given by the values of the chart; change policy.deleteAfter there and upgrade"},
		"written otherwise":        {applied, given, map[string]string{"delete-after": "720h"}, "", patch(`{"typo":null}`), "delete after 30d asleep", ""},
		"beside one":               {applied, given, map[string]string{"sleep-after": "3h"}, "", patch(`{"sleep-after":"3h","typo":null}`), "given by the values of the chart: policy.deleteAfter", ""},
		"old wrong one under it":   {`{"metadata":{"resourceVersion":"5"},"data":{"delete-after":"soon"}}`, given, map[string]string{"warning": "1d"}, "", patch(`{"warning":"1d"}`), "warn 1d before", ""},
		"wrong values":             {applied, `{"data":{"delete-after":"soon"}}`, map[string]string{"sleep-after": "3h"}, "", "", "", "policy.deleteAfter in the values of the chart"},
		"no period for one":        {applied, given, map[string]string{"delete-after": "soon"}, "", "", "", `"soon" is not a period`},
		"changed meanwhile":        {applied, given, map[string]string{"sleep-after": "3h"}, `echo 'Error from server (Conflict): the object has been modified' >&2; exit 1`, patch(`{"sleep-after":"3h","typo":null}`), "", "changed meanwhile; run it again"},
		"no object":                {"", given, map[string]string{"sleep-after": "3h"}, "", `create {"apiVersion":"v1","data":{"sleep-after":"3h"},"kind":"ConfigMap","metadata":{"name":"ploceus-policy","namespace":"ploceus-system"}}`, "sleep after 3h without use, delete after 30d asleep", ""},
		"no object, one by now":    {"", given, map[string]string{"sleep-after": "3h"}, `echo 'Error from server (AlreadyExists): configmaps "ploceus-policy" already exists' >&2; exit 1`, "create ", "", "changed meanwhile; run it again"},
		"no object, nothing to do": {"", given, map[string]string{"delete-after": "30d"}, "", "", "delete after 30d asleep", ""},
	} {
		calls := commandCluster(t, c.write)
		stored(t, "policy", c.policy)
		stored(t, "defaults", c.defaults)
		var out strings.Builder
		err := SetPolicy(&out, c.changes)
		if c.fails == "" && err != nil || c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)) || !strings.Contains(out.String(), c.said) {
			t.Errorf("%s: %q %v", name, out.String(), err)
		}
		got := writes(t, calls())
		if c.sent == "" && len(got) != 0 || c.sent != "" && (len(got) != 1 || !strings.HasPrefix(got[0], c.sent)) {
			t.Errorf("%s: sent %v", name, got)
		}
	}
}

// Catches: "ploceus policy" that doesn't say which times the values give.
func TestPolicyShowsWhatTheValuesGive(t *testing.T) {
	for defaults, want := range map[string]string{
		"": "sleep after 8h without use, delete after 7d asleep, warn 3d before\n",
		`{"data":{"sleep-after":"4h","warning":"1d"}}`: "sleep after 4h without use, delete after 7d asleep, warn 1d before\ngiven by the values of the chart: policy.sleepAfter, policy.warning\n",
	} {
		calls := commandCluster(t, "")
		stored(t, "defaults", defaults)
		var out strings.Builder
		if err := ShowPolicy(&out); err != nil || out.String() != want || slices.ContainsFunc(calls(), func(c string) bool { return strings.Contains(c, "patch") }) {
			t.Errorf("%s: %q, %v", defaults, out.String(), err)
		}
	}
}
