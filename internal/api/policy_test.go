package api

// The policy of the installation, set by a global admin.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/lifetime"
)

const defaults = `{"sleepAfter":"8h","deleteAfter":"7d","warning":"3d"}`

// policyCluster is a fake in which the ConfigMap of the policy is the file "policy", and there is none without it.
func policyCluster(t *testing.T, stored string, more ...string) (s *Service, calls func() string) {
	t.Helper()
	calls = world(t, append([]string{`*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"get -o json configmap ploceus-policy"*) cat "$PLOCEUS_HOME/policy" 2>/dev/null || { echo 'Error from server (NotFound): configmaps "ploceus-policy" not found' >&2; exit 1; };;`,
		`*"apply -f -"*) cat > "$PLOCEUS_HOME/applied";;`}, more...)...)
	put(t, "people", storedAs(t, everybody()))
	put(t, "policy", stored)
	s, _ = populated()
	s.Audit = &notes{}
	return s, calls
}

func setPolicy(s *Service, values, shown string) *httptest.ResponseRecorder {
	return as(s, "global", http.MethodPost, "/api/policy", `{"action":"set",`+values+`,"shown":`+shown+`}`)
}

// patched is the document of the merge patch of the policy among the calls; empty when there was none.
func patched(calls string) string {
	for _, call := range strings.Split(calls, "\n") {
		if _, doc, found := strings.Cut(call, "patch configmap ploceus-policy --type=merge -p "); found {
			doc, _, _ = strings.Cut(doc, " -n ")
			return doc
		}
	}
	return ""
}

// Catches: an empty ConfigMap read as something else than the default, a policy that can't be read answered as a failure
// or filled in with the default, and no answer of the cluster taken for one that can be set anew.
func TestThePolicyAsItStands(t *testing.T) {
	for name, c := range map[string]struct {
		stored, want string
		code         int
	}{
		"empty":      {`{"metadata":{"resourceVersion":"1"}}`, defaults, 200},
		"none":       {"", defaults, 200},
		"set":        {`{"data":{"sleep-after":"48h","delete-after":"never","warning":"90m"}}`, `{"sleepAfter":"2d","deleteAfter":"never","warning":"1h30m"}`, 200},
		"unreadable": {`{"data":{"delete-after":"soon"}}`, `{"unreadable":"delete-after: \"soon\" is not a period such as 8h, 3d or never"}`, 200},
		"no answer":  {`no JSON`, "", 502},
	} {
		s, _ := policyCluster(t, c.stored)
		res := as(s, "global", http.MethodGet, "/api/policy", "")
		if res.Code != c.code || c.want != "" && strings.TrimSpace(res.Body.String()) != c.want {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: a second save that overwrites the first, a write without the resourceVersion that was read, a value that is
// dropped or changed on the way, a name without a setting that stays and keeps the policy unreadable, and a wrong value
// that reaches the cluster.
func TestSettingThePolicy(t *testing.T) {
	const values = `"sleepAfter":"4h","deleteAfter":"48h","warning":"1d"`
	const written = `"data":{"delete-after":"48h","sleep-after":"4h","warning":"1d"},"metadata":{"resourceVersion":"5"}`
	of := func(data string) string { return `{"metadata":{"resourceVersion":"5"},"data":` + data + `}` }
	for name, c := range map[string]struct {
		stored, values, shown string
		code                  int
		patch, said           string
	}{
		"set":                      {of(`{}`), values, defaults, 200, `{` + written + `}`, ""},
		"written otherwise":        {of(`{"delete-after":"168h"}`), values, defaults, 200, written, ""},
		"others now":               {of(`{"sleep-after":"2h"}`), values, defaults, 409, "", "changed meanwhile"},
		"readable now":             {of(`{}`), values, `{"unreadable":"x"}`, 409, "", "changed meanwhile"},
		"unreadable now":           {of(`{"warning":"x"}`), values, defaults, 409, "", "changed meanwhile"},
		"unreadable, set anew":     {of(`{"delete":"1d","warning":"x"}`), values, `{"unreadable":"x"}`, 200, `"delete":null,"delete-after":"48h"`, ""},
		"none to write":            {"", values, defaults, 409, "", "there is no ConfigMap ploceus-policy"},
		"no period":                {of(`{}`), `"sleepAfter":"4h","deleteAfter":"soon","warning":"1d"`, defaults, 400, "", `delete-after: \"soon\" is not a period`},
		"one left empty":           {of(`{}`), `"sleepAfter":"","deleteAfter":"2d","warning":"1d"`, defaults, 400, "", "sleepAfter"},
		"one left out":             {of(`{}`), `"sleepAfter":"4h","deleteAfter":"2d"`, defaults, 400, "", "warning"},
		"too short":                {of(`{}`), `"sleepAfter":"4h","deleteAfter":"59m","warning":"1d"`, defaults, 400, "", "at least 1h"},
		"more days than never has": {of(`{}`), `"sleepAfter":"4h","deleteAfter":"40000d","warning":"1d"`, defaults, 400, "", "is not a period"},
	} {
		s, calls := policyCluster(t, c.stored)
		res := setPolicy(s, c.values, c.shown)
		patch := patched(calls())
		if res.Code != c.code || (patch == "") != (c.patch == "") || !strings.Contains(patch, c.patch) || !strings.Contains(strings.ReplaceAll(res.Body.String(), `"`, `\"`), c.said) {
			t.Errorf("%s: %d %s, patch %s", name, res.Code, res.Body, patch)
		}
	}
	s, _ := policyCluster(t, of(`{}`), `*"patch configmap ploceus-policy"*) echo 'Error from server (Conflict): the object has been modified' >&2; exit 1;;`)
	if res := setPolicy(s, values, defaults); res.Code != 409 || !strings.Contains(res.Body.String(), "changed meanwhile") {
		t.Errorf("a conflict: %d %s", res.Code, res.Body)
	}
}

// Catches: "ploceus policy set" that drops what the server wrote, or a server that reads or writes over what it wrote
// other than as the command does.
func TestTheCommandAndTheServerShareThePolicy(t *testing.T) {
	s, calls := policyCluster(t, `{"metadata":{"resourceVersion":"1"}}`)
	// store merges the patch of the server, as the cluster does.
	store := func(patch string) {
		var p struct{ Data map[string]string }
		if err := json.Unmarshal([]byte(patch), &p); err != nil {
			t.Fatal(err, patch)
		}
		raw, _ := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": "2"}, "data": p.Data})
		put(t, "policy", string(raw))
	}
	if res := setPolicy(s, `"sleepAfter":"4h","deleteAfter":"9d","warning":"2d"`, defaults); res.Code != 200 {
		t.Fatal(res.Code, res.Body)
	}
	store(patched(calls()))
	if err := lifetime.SetPolicy(io.Discard, map[string]string{"warning": "1d"}); err != nil {
		t.Fatal(err)
	}
	applied, err := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "applied"))
	if err != nil || !strings.Contains(string(applied), `"data":{"delete-after":"9d","sleep-after":"4h","warning":"1d"}`) {
		t.Fatalf("%s %v", applied, err)
	}
	put(t, "policy", string(applied))
	shown := strings.TrimSpace(as(s, "global", http.MethodGet, "/api/policy", "").Body.String())
	if shown != `{"sleepAfter":"4h","deleteAfter":"9d","warning":"1d"}` {
		t.Fatal(shown)
	}
	if res := setPolicy(s, `"sleepAfter":"5h","deleteAfter":"9d","warning":"1d"`, shown); res.Code != 200 {
		t.Error(res.Code, res.Body)
	}
}

// Catches: another policy than the one that was asked about, one that can't be read and so can't be repaired either,
// times that aren't the janitor's, and an environment that isn't known left out of the count.
func TestWhatWouldBeDeleted(t *testing.T) {
	last := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	records := `*"field-selector metadata.name=ploceus-activity"*) echo '{"items":[{"metadata":{"namespace":"alpha"},"data":{"last":"` + last + `"}}]}';;`
	const short = "/api/policy/deletions?sleepAfter=8h&deleteAfter=1d&warning=1h"
	for name, c := range map[string]struct {
		stored, path string
		code         int
		names        string
		unknown      int
		anyway       bool
	}{
		"shorter":            {`{}`, short, 200, "alpha", 1, false},
		"nothing":            {`{}`, "/api/policy/deletions?sleepAfter=8h&deleteAfter=30d&warning=1h", 200, "", 1, false},
		"present too":        {`{"data":{"delete-after":"1d","warning":"1h"}}`, short, 200, "alpha", 1, true},
		"present unreadable": {`{"data":{"delete-after":"x"}}`, short, 200, "alpha", 1, false},
		"wrong":              {`{}`, "/api/policy/deletions?sleepAfter=8h&deleteAfter=1d&warning=never", 400, "", 0, false},
	} {
		s, _ := policyCluster(t, c.stored, records)
		res := as(s, "global", http.MethodGet, c.path, "")
		var got PolicyDeletions
		_ = json.Unmarshal(res.Body.Bytes(), &got)
		var names []string
		for _, d := range got.Deletions {
			names = append(names, d.Name)
			at, err := time.Parse(time.RFC3339, d.At)
			if left := time.Until(at); err != nil || left < 55*time.Minute || left > time.Hour || d.Anyway != c.anyway {
				t.Errorf("%s: %+v", name, d)
			}
		}
		if res.Code != c.code || strings.Join(names, ",") != c.names || got.Unknown != c.unknown {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: the policy of a cluster read or written by the UI on a laptop, which has no people and no rights.
func TestALaptopHasNoPolicyRoutes(t *testing.T) {
	nothing(t)
	for _, c := range [][3]string{{"GET", "/api/policy", ""}, {"GET", "/api/policy/deletions?sleepAfter=8h&deleteAfter=7d&warning=3d", ""},
		{"POST", "/api/policy", `{"action":"set","sleepAfter":"8h","deleteAfter":"7d","warning":"3d","shown":{}}`}} {
		if res := ask(&Service{Laptop: &laptop{}}, c[0], c[1], c[2]); res.Code != 409 || !strings.Contains(res.Body.String(), "page of the server") {
			t.Errorf("%s %s: %d %s", c[0], c[1], res.Code, res.Body)
		}
	}
}

// Catches: a list that goes on telling the times of the policy that was there before.
func TestANewPolicyIsInTheNextList(t *testing.T) {
	s, calls := policyCluster(t, `{"metadata":{"resourceVersion":"1"}}`)
	s.recent.kept = time.Hour
	// Each call gives what was asked since the one before.
	lists := func() int {
		as(s, "global", http.MethodGet, "/api/environments", "")
		return strings.Count(calls(), "get -o json configmap ploceus-policy")
	}
	first, again := lists(), lists()
	setPolicy(s, `"sleepAfter":"4h","deleteAfter":"9d","warning":"2d"`, defaults)
	calls()
	if after := lists(); first != 1 || again != 0 || after != 1 {
		t.Errorf("asked %d, %d, %d times", first, again, after)
	}
}
