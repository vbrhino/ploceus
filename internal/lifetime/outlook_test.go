package lifetime

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches, per row: a page that says something else than the janitor does; a clock that is a little off called broken;
// an environment that a forged time, a missing or an unchangeable record keeps for ever without anybody seeing it; and
// an announced date that isn't shown, so an environment goes without a warning.
func TestThePageSaysWhatTheJanitorWillDo(t *testing.T) {
	now := start
	at := func(d time.Duration) string { return kubetest.Stamp(now.Add(d)) }
	record := func(last, deleteAt string) *activityMap {
		cm := &activityMap{Data: map[string]string{"last": last}}
		if deleteAt != "" {
			cm.Data[kube.DeleteAtKey] = deleteAt
		}
		return cm
	}
	fixed := func(cm *activityMap) *activityMap { cm.Immutable = true; return cm }
	old := at(-19 * kubetest.Day)
	kept := map[string]string{kube.KeepLabel: "true"}
	for name, c := range map[string]struct {
		labels, annotations map[string]string
		record              *activityMap
		janitor             verdict // only where the record can be read
		want                Outlook
	}{
		"59 minutes ahead":          {record: record(at(59*time.Minute), "")},
		"60 minutes ahead":          {record: record(at(time.Hour), "")},
		"61 minutes ahead":          {record: record(at(61*time.Minute), ""), want: Outlook{Stays: aheadWhy}},
		"ahead, with a date":        {record: record(at(2*time.Hour), at(500*kubetest.Day)), want: Outlook{Stays: aheadWhy, At: now.Add(500 * kubetest.Day), Later: true}},
		"ahead with a stale date":   {record: record(at(2*time.Hour), at(-time.Hour)), want: Outlook{Stays: aheadWhy}},
		"no record":                 {want: Outlook{Stays: missingWhy}},
		"no record in a clean-up":   {labels: map[string]string{kube.ClosedLabel: kube.Cleaning}},
		"no record, closed":         {labels: map[string]string{kube.ClosedLabel: "true"}, want: Outlook{Stays: missingWhy}},
		"no record, kept":           {labels: kept},
		"last unreadable":           {record: record("x", ""), want: Outlook{Stays: lastWhy}},
		"delete-at unreadable":      {record: record(old, "x"), want: Outlook{Stays: announcedWhy}},
		"kept, unreadable":          {labels: kept, record: record("x", "x")},
		"never deleted, unreadable": {annotations: map[string]string{kube.DeleteAnnotation: "never"}, record: record("x", "")},
		"never sleeps, no record":   {annotations: map[string]string{kube.SleepAnnotation: "never"}},
		"own times unreadable":      {annotations: map[string]string{kube.DeleteAnnotation: "x"}, record: record(old, ""), want: Outlook{Stays: timesWhy, NoExtend: true}},
		"unchangeable":              {record: fixed(record(old, "")), janitor: verdict{sleep: true, announce: now.Add(72 * time.Hour)}, want: Outlook{Stays: fixedWhy}},
		"unchangeable, stale date":  {record: fixed(record(old, at(-30*kubetest.Day))), janitor: verdict{sleep: true, announce: now.Add(72 * time.Hour)}, want: Outlook{Stays: fixedWhy}},
		"unchangeable, announced":   {record: fixed(record(old, at(-time.Hour))), janitor: verdict{delete: true}, want: Outlook{Stays: fixedWhy}},
		"date as the policy gives":  {record: record(old, at(73*time.Hour)), janitor: verdict{sleep: true}, want: Outlook{At: now.Add(73 * time.Hour)}},
		"date later than that":      {record: record(old, at(73*time.Hour+time.Second)), janitor: verdict{sleep: true}, want: Outlook{At: now.Add(73*time.Hour + time.Second), Later: true}},
	} {
		n := kubetest.Aged(c.labels, c.annotations)
		if got := outlook(DefaultPolicy, n, c.record, now); got != c.want {
			t.Errorf("%s: page %+v, want %+v", name, got, c.want)
		}
		if c.record == nil {
			continue
		}
		if l, err := readLifetime(DefaultPolicy, n, c.record.Data); err == nil && l.next(now) != c.janitor {
			t.Errorf("%s: janitor %+v, want %+v", name, l.next(now), c.janitor)
		}
	}
}

// Catches: a laptop that runs behind calling every environment in use stuck, or one that can't ask the cluster's clock
// doing so; an environment that is being deleted named; and everything called stuck when the list is slow.
func TestWhatLooksAheadIsJudgedByTheClusterClock(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *ploceus-clock*) cat clock || exit 1;;
  *"json configmaps "*) cat configmaps || exit 1;;
esac`
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("kubectl", script)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	going, deleted := kubetest.Aged(nil, nil), "2030-01-01T00:00:00Z"
	going.Metadata.Name, going.Metadata.DeletionTimestamp = "going", &deleted
	envs := []kube.Namespace{kubetest.Aged(nil, nil), going}
	later := time.Now().Add(3 * time.Hour)
	write("configmaps", `{"items":[{"metadata":{"namespace":"alpha"},"data":{"last":"`+kubetest.Stamp(later)+`"}}]}`)
	for name, c := range map[string]struct {
		clock, stays string
		fails        bool
	}{
		"the laptop is behind": {clock: kubetest.Stamp(later)},
		"the time is forged":   {clock: kubetest.Stamp(time.Now()), stays: aheadWhy},
		"no clock":             {clock: "", fails: true},
	} {
		write("clock", c.clock)
		got, err := Deletions(kube.Cluster{}, DefaultPolicy, envs)
		if (err != nil) != c.fails || len(got) != 1 || got["alpha"].Stays != c.stays {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if err := os.Remove(filepath.Join(dir, "configmaps")); err != nil {
		t.Fatal(err)
	}
	if got, err := Deletions(kube.Cluster{}, DefaultPolicy, envs); err == nil || len(got) != 0 {
		t.Errorf("a failed list: %+v, %v", got, err)
	}
}

// Catches: a date of deletion that is told only once it is announced, or for what is never deleted or can't be told; a
// last use that goes missing over an announcement that can't be read, or a forged one that is told as a time.
func TestEveryEnvironmentTellsItsLastUseAndWhenItGoes(t *testing.T) {
	const day = kubetest.Day
	now := time.Now().UTC().Truncate(time.Second)
	stamp := func(in time.Duration) string { return kubetest.Stamp(now.Add(in)) }
	cases := map[string]struct {
		metadata, data string
		used, goes     time.Duration // from now; 0: left out
	}{
		"announced":     {data: `"last":"` + stamp(-10*day) + `","delete-at":"` + stamp(2*day) + `"`, used: -10 * day, goes: 2 * day},
		"not-announced": {data: `"last":"` + stamp(-day) + `"`, used: -day, goes: 6*day + 8*time.Hour},
		"kept":          {metadata: `"labels":{"ploceus.dev/persistent":"true"}`, data: `"last":"` + stamp(-day) + `"`, used: -day},
		"never":         {metadata: `"annotations":{"ploceus.dev/delete-after":"never"}`, data: `"last":"` + stamp(-day) + `"`, used: -day},
		"no-record":     {},
		"ahead":         {data: `"last":"` + stamp(3*time.Hour) + `"`, used: 3 * time.Hour},
		"bad-date":      {data: `"last":"` + stamp(-day) + `","delete-at":"soon"`, used: -day},
		"bad-use":       {data: `"last":"soon"`},
	}
	var envs []kube.Namespace
	var records []string
	for name, c := range cases {
		var n kube.Namespace
		if err := json.Unmarshal([]byte(`{"metadata":{`+c.metadata+`}}`), &n); err != nil {
			t.Fatal(err)
		}
		n.Metadata.Name = name
		envs = append(envs, n)
		if c.data != "" {
			records = append(records, `{"metadata":{"namespace":"`+name+`"},"data":{`+c.data+`}}`)
		}
	}
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *ploceus-clock*) printf ` + stamp(0) + `;;
  *) cat "` + dir + `/configmaps";;
esac`
	for file, text := range map[string]string{"kubectl": script, "configmaps": `{"items":[` + strings.Join(records, ",") + `]}`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	got, err := Deletions(kube.Cluster{}, DefaultPolicy, envs)
	if err != nil {
		t.Fatal(err)
	}
	from := func(in time.Duration) time.Time {
		if in == 0 {
			return time.Time{}
		}
		return now.Add(in)
	}
	for name, c := range cases {
		if o := got[name]; !o.LastUse.Equal(from(c.used)) || !o.Goes.Equal(from(c.goes)) {
			t.Errorf("%s: used %s, goes %s", name, o.LastUse, o.Goes)
		}
	}
}

// Catches: an environment deleted or put to sleep by a last use that is forged, or a janitor that fails on it for ever.
func TestTheJanitorLeavesALastUseAheadAlone(t *testing.T) {
	data := map[string]string{"last": kubetest.Stamp(time.Now().Add(2 * time.Hour)), kube.DeleteAtKey: kubetest.Stamp(time.Now().Add(500 * kubetest.Day))}
	calls := kubetest.Expiring(t, kubetest.Aged(nil, nil), "true", data)
	var out strings.Builder
	if err := tend(&out, kube.Cluster{NS: "alpha"}, DefaultPolicy, kubetest.Aged(nil, nil)); err != nil || !strings.Contains(out.String(), aheadWhy) ||
		strings.Contains(calls(), "patch") || strings.Contains(calls(), "delete namespace") {
		t.Errorf("err %v, said %q\n%s", err, out.String(), calls())
	}
}

// Catches: "Extend" that leaves an environment without a record, or with one that can't be changed, as it was; that
// fails when somebody else made it first; that says nothing useful to who may not; or deletes a record that it could
// have written to.
func TestExtendMakesTheRecordAnew(t *testing.T) {
	const fixed = `{"immutable":true,"data":{"last":"2020-01-01T00:00:00Z"}}`
	for name, c := range map[string]struct {
		record, create, drop string // what the cluster answers; an empty record is none
		says                 string
		made, dropped        bool
	}{
		"missing": {made: true},
		// A second use within a second writes what is there already, which passes on a record that can't be changed.
		"unchangeable, used this second": {record: fixed, made: true, dropped: true},
		"unchangeable":                   {record: fixed, made: true, dropped: true},
		"made meanwhile": {create: `echo 'error: failed to create configmap: configmaps "ploceus-activity" already exists' >&2; : > writable; exit 1`,
			made: true},
		"held": {record: fixed, drop: `echo '{"kind":"ConfigMap","metadata":{"finalizers":["x/y"]}}'`,
			says: "finalizer x/y", dropped: true},
		"may not": {create: `echo 'error: failed to create configmap: configmaps is forbidden: User "x" cannot create resource "configmaps" in API group "" in the namespace "alpha"' >&2; exit 1`, says: "you may not make the record of use of alpha anew",
			made: true},
		"may not delete": {record: fixed, drop: `echo 'Error from server (Forbidden): no' >&2; exit 1`, says: "ask a cluster admin", dropped: true},
		"another fault":  {record: `{"data":{}}`, says: "the server is away"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			script := `#!/bin/sh
trap 'case "$*" in *"patch configmap ploceus-activity "*"-o json"*) echo "{}";; esac' EXIT
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *"patch configmap"*) [ -e writable ] && exit 0; [ -s record ] && { echo 'the server is away, or data: Forbidden: field is immutable' >&2; exit 1; }
    echo 'Error from server (NotFound)' >&2; exit 1;;
  *"get -o json configmap"*) [ -s record ] && { cat record; exit 0; }; echo 'Error from server (NotFound)' >&2; exit 1;;
  *"delete --raw"*) ` + c.drop + `;;
  *"create configmap"*) ` + c.create + `;;
esac`
			files := map[string]string{"kubectl": script, "record": c.record}
			if strings.HasSuffix(name, "this second") {
				files["writable"] = ""
			}
			for file, text := range files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			err := ExtendIn(io.Discard, kube.Cluster{NS: "alpha"})
			if c.says == "" && err != nil || c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)) {
				t.Errorf("err %v", err)
			}
			made, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil || strings.Contains(string(made), "create configmap ploceus-activity --from-literal=last=20") != c.made ||
				strings.Contains(string(made), "delete --raw /api/v1/namespaces/alpha/configmaps/ploceus-activity") != c.dropped {
				t.Errorf("calls %s", made)
			}
		})
	}
}

// Catches: a closed environment without a record, which a cluster admin only writes to and so never makes anew.
func TestExtendMakesTheRecordAnewInAClosedEnvironment(t *testing.T) {
	kubetest.Kubectl(t, kubetest.Environment("alice"))
	dir := os.Getenv("PLOCEUS_HOME")
	script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"create configmap"*) case "$KUBECONFIG" in
    *alpha.yaml) echo "ValidatingAdmissionPolicy 'ploceus-closed' denied request" >&2; exit 1;;
    *) : > "` + dir + `/made";; esac;;
  *"configmap"*) echo 'Error from server (NotFound)' >&2; exit 1;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	err := Extend(io.Discard, "alpha")
	if _, none := os.Stat(filepath.Join(dir, "made")); err != nil || none != nil {
		t.Errorf("err %v, record %v", err, none)
	}
}
