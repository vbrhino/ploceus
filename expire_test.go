package main

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"sigs.k8s.io/yaml"
)

const day = 24 * time.Hour

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func aged(labels map[string]string, annotations map[string]string) kube.Namespace {
	var n kube.Namespace
	n.Metadata.Name, n.Metadata.Labels = "alpha", map[string]string{kube.EnvLabel: "true"}
	n.Metadata.Annotations = map[string]string{kube.SleepAnnotation: "8h", kube.DeleteAnnotation: "424h"} // announced after 15 days, deleted after 18
	for k, v := range labels {
		n.Metadata.Labels[k] = v
	}
	for k, v := range annotations {
		n.Metadata.Annotations[k] = v
	}
	return n
}

func TestDeletionIsAlwaysAnnouncedFirst(t *testing.T) {
	now := start
	ago := func(d time.Duration) string { return stamp(now.Add(-d)) }
	in := func(d time.Duration) string { return stamp(now.Add(d)) }
	announce := func(d time.Duration) verdict { return verdict{sleep: true, announce: now.Add(d)} }
	for name, c := range map[string]struct {
		last, deleteAt string
		annotations    map[string]string
		warning        time.Duration
		kept           bool
		want           verdict
	}{
		"in use":                               {last: ago(time.Hour)},
		"idle for a day":                       {last: ago(day), want: verdict{sleep: true}},
		"exactly at the limit":                 {last: ago(15 * day), want: verdict{sleep: true}},
		"just over the limit":                  {last: ago(15*day + time.Second), want: announce(72 * time.Hour)},
		"shorter warning":                      {last: ago(18 * day), warning: day, want: announce(day)},
		"warning period runs":                  {last: ago(16 * day), deleteAt: in(2 * day), want: verdict{sleep: true}},
		"warning ends this second":             {last: ago(18 * day), deleteAt: in(0), want: verdict{sleep: true}},
		"warning is over":                      {last: ago(18*day + time.Second), deleteAt: ago(time.Second), want: verdict{delete: true}},
		"no janitor for a week, not announced": {last: ago(23 * day), want: announce(72 * time.Hour)},
		"no janitor for a week, announced":     {last: ago(25 * day), deleteAt: ago(7 * day), want: verdict{delete: true}},
		"active again, announcement left":      {last: ago(time.Hour), deleteAt: in(day), want: verdict{withdraw: true}},
		"announcement of an earlier idle time": {last: ago(16 * day), deleteAt: ago(20 * day), want: announce(72 * time.Hour)},
		"warning period became longer":         {last: ago(19 * day), deleteAt: ago(day), warning: 10 * day, annotations: map[string]string{kube.DeleteAnnotation: "30d"}, want: verdict{sleep: true, withdraw: true}},
		"delete-after became longer":           {last: ago(19 * day), deleteAt: ago(day), annotations: map[string]string{kube.DeleteAnnotation: "720h"}, want: verdict{sleep: true, withdraw: true}},
		"clock ran ahead":                      {last: in(time.Hour)},
		"deletion follows sleep at once":       {last: ago(9 * time.Hour), annotations: map[string]string{kube.DeleteAnnotation: "3d"}, want: announce(72 * time.Hour)},
		"warning can't outlast the sleep":      {last: ago(9 * time.Hour), annotations: map[string]string{kube.DeleteAnnotation: "24h"}, want: announce(day)},
		"never deleted":                        {last: ago(999 * day), annotations: map[string]string{kube.DeleteAnnotation: "never"}, want: verdict{sleep: true}},
		"never sleeps":                         {last: ago(999 * day), annotations: map[string]string{kube.SleepAnnotation: "never"}},
		"kept":                                 {last: ago(99 * day), kept: true},
		"kept after its announcement":          {last: ago(99 * day), deleteAt: ago(day), kept: true},
	} {
		n := aged(nil, c.annotations)
		if c.kept {
			n.Metadata.Labels[kube.KeepLabel] = "true"
		}
		data := map[string]string{"last": c.last}
		if c.deleteAt != "" {
			data[kube.DeleteAtKey] = c.deleteAt
		}
		p := defaultPolicy
		if c.warning > 0 {
			p.warning = c.warning
		}
		l, err := readLifetime(p, n, data)
		if got := l.next(now); err != nil || got != c.want {
			t.Errorf("%s: got %+v, want %+v, err %v", name, got, c.want, err)
		}
	}
}

func TestAnAnnouncementHoldsUntilItsTime(t *testing.T) {
	began := start.Add(300 * time.Millisecond) // stored times have whole seconds
	data := map[string]string{"last": stamp(began)}
	var announced, deleted time.Time
	for now := began; deleted.IsZero() && now.Before(began.Add(30*day)); now = now.Add(10 * time.Minute) {
		l, err := readLifetime(defaultPolicy, aged(nil, nil), data)
		if err != nil {
			t.Fatal(err)
		}
		switch v := l.next(now); {
		case v.delete:
			deleted = now
		case !v.announce.IsZero():
			if !announced.IsZero() {
				t.Fatalf("announced again at %s", now)
			}
			announced, data[kube.DeleteAtKey] = now, stamp(v.announce)
		}
	}
	if warned := deleted.Sub(announced); announced.IsZero() || warned < 72*time.Hour || warned > 73*time.Hour {
		t.Errorf("announced %s, deleted %s", announced, deleted)
	}
}

func TestUnreadableValuesGiveNoVerdict(t *testing.T) {
	old := stamp(start.Add(-99 * day))
	for name, c := range map[string]struct {
		annotations, data map[string]string
	}{
		"last":              {nil, map[string]string{"last": "nonsense"}},
		"no last":           {nil, nil},
		"delete-at":         {nil, map[string]string{"last": old, kube.DeleteAtKey: "soon"}},
		"empty delete-at":   {nil, map[string]string{"last": old, kube.DeleteAtKey: ""}},
		"delete-after":      {map[string]string{kube.DeleteAnnotation: "x"}, map[string]string{"last": old}},
		"zero delete-after": {map[string]string{kube.DeleteAnnotation: "0s"}, map[string]string{"last": old}},
		"sleep-after":       {map[string]string{kube.SleepAnnotation: ""}, map[string]string{"last": old}},
	} {
		if l, err := readLifetime(defaultPolicy, aged(nil, c.annotations), c.data); err == nil {
			t.Errorf("%s was accepted: %+v", name, l)
		}
	}
}

// expiring fakes a cluster with one environment. Later reads of the activity get the last given version.
func expiring(t *testing.T, now kube.Namespace, patch string, activities ...map[string]string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	item := func(i int) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": kube.Activity, "namespace": "alpha", "resourceVersion": string(rune('1' + i))}, "data": activities[i]}
	}
	for i := range activities {
		if activities[i] != nil { // nil: this read fails
			write("activity"+string(rune('1'+i)), item(i))
		}
	}
	meta := map[string]any{"name": "alpha", "labels": now.Metadata.Labels, "annotations": now.Metadata.Annotations}
	write("namespace", map[string]any{"metadata": meta})
	write("namespaces", map[string]any{"items": []any{map[string]any{"metadata": meta}}})
	write("configmaps", map[string]any{"items": []any{item(0)}})
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"json configmap ploceus-policy"*) cat policy 2>/dev/null || { echo "Error from server (NotFound)" >&2; exit 1; };;
  *"json configmap "*) echo x >> reads; n=$(grep -c x reads); [ $n -gt ` + string(rune('0'+len(activities))) + ` ] && n=` + string(rune('0'+len(activities))) + `; cat activity$n;;
  *"json configmaps "*) cat configmaps;;
  *"json namespace "*) cat namespace;;
  *"json namespaces "*) cat namespaces;;
  *"json deployments"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"web"},"spec":{"replicas":1}}]}';;
  *"json persistentvolumeclaims"*) echo '{"items":[{},{}]}';;
  *"patch configmap"*) ` + patch + `;;
esac`
	for name, text := range map[string]string{"kubectl": script, "admin.yaml": "", "alpha.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
}

func TestDeletesOnlyWhenNothingChangedSinceReading(t *testing.T) {
	now := time.Now()
	due := map[string]string{"last": stamp(now.Add(-19 * day)), kube.DeleteAtKey: stamp(now.Add(-time.Hour))}
	active := map[string]string{"last": stamp(now)}
	plain := aged(nil, nil)
	foreign := aged(map[string]string{kube.EnvLabel: "false"}, nil)
	for name, c := range map[string]struct {
		later   kube.Namespace
		second  map[string]string
		deleted bool
		fails   bool
	}{
		"nothing changed":     {later: plain, second: nil, deleted: true},
		"used meanwhile":      {later: plain, second: active},
		"rewritten meanwhile": {later: plain, second: due},
		"kept meanwhile":      {later: aged(map[string]string{kube.KeepLabel: "true"}, nil)},
		"longer meanwhile":    {later: aged(nil, map[string]string{kube.DeleteAnnotation: "720h"})},
		"no longer ours":      {later: foreign},
		"unreadable":          {later: aged(nil, map[string]string{kube.DeleteAnnotation: "x"}), fails: true},
	} {
		reads := []map[string]string{due}
		if c.second != nil {
			reads = append(reads, c.second)
		}
		calls := expiring(t, c.later, "true", reads...)
		err := tend(io.Discard, kube.Cluster{NS: "alpha"}, defaultPolicy, plain)
		if got := strings.Contains(calls(), "delete namespace alpha"); got != c.deleted || (err != nil) != c.fails {
			t.Errorf("%s: deleted %t, err %v\n%s", name, got, err, calls())
		}
	}
	calls := expiring(t, plain, "true", due, nil)
	if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, defaultPolicy, plain); err == nil || strings.Contains(calls(), "delete") {
		t.Errorf("a failed second read must keep the environment: %v\n%s", err, calls())
	}
}

func TestAnnounceAlsoSleepsAndYieldsToActivity(t *testing.T) {
	idle := map[string]string{"last": stamp(time.Now().Add(-16 * day))}
	calls := expiring(t, aged(nil, nil), "true", idle)
	if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, defaultPolicy, aged(nil, nil)); err != nil {
		t.Fatal(err)
	}
	if got := calls(); !strings.Contains(got, `"delete-at":"20`) || !strings.Contains(got, `"resourceVersion":"1"`) || !strings.Contains(got, "patch Deployment web") || strings.Contains(got, "delete namespace") {
		t.Errorf("want a versioned announcement and sleep:\n%s", got)
	}
	calls = expiring(t, aged(nil, nil), `echo "Error from server (Conflict): modified" >&2; exit 1`, idle)
	if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, defaultPolicy, aged(nil, nil)); err != nil || strings.Contains(calls(), "patch Deployment") {
		t.Errorf("activity during the announcement: err %v\n%s", err, calls())
	}
	calls = expiring(t, aged(nil, nil), "true", map[string]string{"last": stamp(time.Now()), kube.DeleteAtKey: stamp(time.Now().Add(day))})
	if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, defaultPolicy, aged(nil, nil)); err != nil || !strings.Contains(calls(), `"delete-at":null`) {
		t.Errorf("an announcement left behind must go: err %v\n%s", err, calls())
	}
}

func TestJanitorSkipsKeptEnvironments(t *testing.T) {
	calls := expiring(t, aged(map[string]string{kube.KeepLabel: "true"}, nil), "true", map[string]string{"last": "2020-01-01T00:00:00Z"})
	if err := janitor(io.Discard); err != nil || strings.Contains(calls(), "patch") || strings.Contains(calls(), "delete") {
		t.Errorf("err %v\n%s", err, calls())
	}
}

func TestEveryActivityCallsTheDeletionOff(t *testing.T) {
	for name, act := range map[string]func() error{
		"extend":    func() error { return envExtend(io.Discard, "alpha") },
		"persist":   func() error { return envPersist(io.Discard, "alpha", true) },
		"unpersist": func() error { return envPersist(io.Discard, "alpha", false) },
		"create":    func() error { return envCreate(io.Discard, "alpha", "alice", nil) },
		"wake":      func() error { return sleepWake(io.Discard, "alpha", "wake", "", false) },
	} {
		calls := fakeKubectl(t, environment("alice"))
		if err := act(); err != nil || !strings.Contains(calls(), `"delete-at":null`) {
			t.Errorf("%s: err %v\n%s", name, err, calls())
		}
	}
}

func TestListAndUIShowAnAnnouncedDeletion(t *testing.T) {
	last, at := time.Now().Add(-16*day), time.Now().Add(2*day)
	for name, c := range map[string]struct {
		n     kube.Namespace
		data  map[string]string
		shown bool
	}{
		"announced":     {aged(nil, nil), map[string]string{"last": stamp(last), kube.DeleteAtKey: stamp(at)}, true},
		"not announced": {aged(nil, nil), map[string]string{"last": stamp(last)}, false},
		"out of date":   {aged(nil, nil), map[string]string{"last": stamp(time.Now()), kube.DeleteAtKey: stamp(at)}, false},
		"kept":          {aged(map[string]string{kube.KeepLabel: "true"}, nil), map[string]string{"last": stamp(last), kube.DeleteAtKey: stamp(at)}, false},
		"unreadable":    {aged(nil, nil), map[string]string{"last": stamp(last), kube.DeleteAtKey: "<b>"}, false},
	} {
		expiring(t, c.n, "true", c.data)
		var out strings.Builder
		if err := envList(&out); err != nil || strings.Contains(out.String(), "ploceus env extend alpha") != c.shown || !strings.HasPrefix(out.String(), "alpha\t") {
			t.Errorf("%s: err %v, list %q", name, err, out.String())
		}
		res := httptest.NewRecorder()
		(&ui{}).environments(res, nil)
		var got []environmentSummary
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got) != 1 {
			t.Fatalf("%s: %v %s", name, err, res.Body)
		}
		if c.shown && (got[0].DeleteAt != stamp(at) || got[0].Volumes != 2) || !c.shown && got[0].DeleteAt != "" {
			t.Errorf("%s: %+v", name, got[0])
		}
	}
}

func TestJanitorMayOnlyPatchTheActivity(t *testing.T) {
	raw, err := os.ReadFile("platform/ploceus.yaml")
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var role struct {
			Kind     string
			Metadata struct{ Name string }
			Rules    []struct{ Resources, ResourceNames, Verbs []string }
		}
		if err := yaml.Unmarshal([]byte(doc), &role); err != nil || role.Kind != "ClusterRole" || role.Metadata.Name != "ploceus-janitor" {
			continue
		}
		for _, r := range role.Rules {
			if slices.Contains(r.Resources, "configmaps") {
				seen = slices.Equal(r.ResourceNames, []string{kube.Activity}) && slices.Equal(r.Verbs, []string{"get", "patch"})
			}
			if slices.Contains(r.Resources, "namespaces") && !slices.Equal(r.Verbs, []string{"get", "list", "delete"}) {
				t.Errorf("namespaces: %v", r.Verbs)
			}
		}
	}
	if !seen {
		t.Error("the janitor needs get and patch on the activity ConfigMap only")
	}
}
