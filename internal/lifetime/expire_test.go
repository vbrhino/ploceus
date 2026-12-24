package lifetime

import (
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"sigs.k8s.io/yaml"
)

var start = time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

func TestDeletionIsAlwaysAnnouncedFirst(t *testing.T) {
	now := start
	ago := func(d time.Duration) string { return kubetest.Stamp(now.Add(-d)) }
	in := func(d time.Duration) string { return kubetest.Stamp(now.Add(d)) }
	announce := func(d time.Duration) verdict { return verdict{sleep: true, announce: now.Add(d)} }
	for name, c := range map[string]struct {
		last, deleteAt string
		annotations    map[string]string
		warning        time.Duration
		kept           bool
		want           verdict
	}{
		"in use":                               {last: ago(time.Hour)},
		"idle for a day":                       {last: ago(kubetest.Day), want: verdict{sleep: true}},
		"exactly at the limit":                 {last: ago(15 * kubetest.Day), want: verdict{sleep: true}},
		"just over the limit":                  {last: ago(15*kubetest.Day + time.Second), want: announce(72 * time.Hour)},
		"shorter warning":                      {last: ago(18 * kubetest.Day), warning: kubetest.Day, want: announce(kubetest.Day)},
		"warning period runs":                  {last: ago(16 * kubetest.Day), deleteAt: in(2 * kubetest.Day), want: verdict{sleep: true}},
		"warning ends this second":             {last: ago(18 * kubetest.Day), deleteAt: in(0), want: verdict{sleep: true}},
		"warning is over":                      {last: ago(18*kubetest.Day + time.Second), deleteAt: ago(time.Second), want: verdict{delete: true}},
		"no janitor for a week, not announced": {last: ago(23 * kubetest.Day), want: announce(72 * time.Hour)},
		"no janitor for a week, announced":     {last: ago(25 * kubetest.Day), deleteAt: ago(7 * kubetest.Day), want: verdict{delete: true}},
		"active again, announcement left":      {last: ago(time.Hour), deleteAt: in(kubetest.Day), want: verdict{withdraw: true}},
		"announcement of an earlier idle time": {last: ago(16 * kubetest.Day), deleteAt: ago(20 * kubetest.Day), want: announce(72 * time.Hour)},
		"warning period became longer":         {last: ago(19 * kubetest.Day), deleteAt: ago(kubetest.Day), warning: 10 * kubetest.Day, annotations: map[string]string{kube.DeleteAnnotation: "30d"}, want: verdict{sleep: true, withdraw: true}},
		"delete-after became longer":           {last: ago(19 * kubetest.Day), deleteAt: ago(kubetest.Day), annotations: map[string]string{kube.DeleteAnnotation: "720h"}, want: verdict{sleep: true, withdraw: true}},
		"clock ran ahead":                      {last: in(time.Hour)},
		"deletion follows sleep at once":       {last: ago(9 * time.Hour), annotations: map[string]string{kube.DeleteAnnotation: "3d"}, want: announce(72 * time.Hour)},
		"warning can't outlast the sleep":      {last: ago(9 * time.Hour), annotations: map[string]string{kube.DeleteAnnotation: "24h"}, want: announce(kubetest.Day)},
		"never deleted":                        {last: ago(999 * kubetest.Day), annotations: map[string]string{kube.DeleteAnnotation: "never"}, want: verdict{sleep: true}},
		"never sleeps":                         {last: ago(999 * kubetest.Day), annotations: map[string]string{kube.SleepAnnotation: "never"}},
		"kept":                                 {last: ago(99 * kubetest.Day), kept: true},
		"kept after its announcement":          {last: ago(99 * kubetest.Day), deleteAt: ago(kubetest.Day), kept: true},
	} {
		n := kubetest.Aged(nil, c.annotations)
		if c.kept {
			n.Metadata.Labels[kube.KeepLabel] = "true"
		}
		data := map[string]string{"last": c.last}
		if c.deleteAt != "" {
			data[kube.DeleteAtKey] = c.deleteAt
		}
		p := DefaultPolicy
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
	data := map[string]string{"last": kubetest.Stamp(began)}
	var announced, deleted time.Time
	for now := began; deleted.IsZero() && now.Before(began.Add(30*kubetest.Day)); now = now.Add(10 * time.Minute) {
		l, err := readLifetime(DefaultPolicy, kubetest.Aged(nil, nil), data)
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
			announced, data[kube.DeleteAtKey] = now, kubetest.Stamp(v.announce)
		}
	}
	if warned := deleted.Sub(announced); announced.IsZero() || warned < 72*time.Hour || warned > 73*time.Hour {
		t.Errorf("announced %s, deleted %s", announced, deleted)
	}
}

func TestUnreadableValuesGiveNoVerdict(t *testing.T) {
	old := kubetest.Stamp(start.Add(-99 * kubetest.Day))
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
		if l, err := readLifetime(DefaultPolicy, kubetest.Aged(nil, c.annotations), c.data); err == nil {
			t.Errorf("%s was accepted: %+v", name, l)
		}
	}
}

func TestDeletesOnlyWhenNothingChangedSinceReading(t *testing.T) {
	now := time.Now()
	due := map[string]string{"last": kubetest.Stamp(now.Add(-19 * kubetest.Day)), kube.DeleteAtKey: kubetest.Stamp(now.Add(-time.Hour))}
	active := map[string]string{"last": kubetest.Stamp(now)}
	plain := kubetest.Aged(nil, nil)
	foreign := kubetest.Aged(map[string]string{kube.EnvLabel: "false"}, nil)
	for name, c := range map[string]struct {
		later   kube.Namespace
		second  map[string]string
		deleted bool
		fails   bool
	}{
		"nothing changed":     {later: plain, second: nil, deleted: true},
		"used meanwhile":      {later: plain, second: active},
		"rewritten meanwhile": {later: plain, second: due},
		"kept meanwhile":      {later: kubetest.Aged(map[string]string{kube.KeepLabel: "true"}, nil)},
		"longer meanwhile":    {later: kubetest.Aged(nil, map[string]string{kube.DeleteAnnotation: "720h"})},
		"no longer ours":      {later: foreign},
		"unreadable":          {later: kubetest.Aged(nil, map[string]string{kube.DeleteAnnotation: "x"}), fails: true},
	} {
		reads := []map[string]string{due}
		if c.second != nil {
			reads = append(reads, c.second)
		}
		calls := kubetest.Expiring(t, c.later, "true", reads...)
		err := tend(io.Discard, kube.Cluster{NS: "alpha"}, DefaultPolicy, plain)
		if got := strings.Contains(calls(), "delete namespace alpha"); got != c.deleted || (err != nil) != c.fails {
			t.Errorf("%s: deleted %t, err %v\n%s", name, got, err, calls())
		}
	}
	calls := kubetest.Expiring(t, plain, "true", due, nil)
	if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, DefaultPolicy, plain); err == nil || strings.Contains(calls(), "delete") {
		t.Errorf("a failed second read must keep the environment: %v\n%s", err, calls())
	}
}

func TestAnnounceAlsoSleepsAndYieldsToActivity(t *testing.T) {
	idle := map[string]string{"last": kubetest.Stamp(time.Now().Add(-16 * kubetest.Day))}
	calls := kubetest.Expiring(t, kubetest.Aged(nil, nil), "true", idle)
	if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, DefaultPolicy, kubetest.Aged(nil, nil)); err != nil {
		t.Fatal(err)
	}
	if got := calls(); !strings.Contains(got, `"delete-at":"20`) || !strings.Contains(got, `"resourceVersion":"1"`) || !strings.Contains(got, "patch Deployment web") || strings.Contains(got, "delete namespace") {
		t.Errorf("want a versioned announcement and sleep:\n%s", got)
	}
	calls = kubetest.Expiring(t, kubetest.Aged(nil, nil), `echo "Error from server (Conflict): modified" >&2; exit 1`, idle)
	if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, DefaultPolicy, kubetest.Aged(nil, nil)); err != nil || strings.Contains(calls(), "patch Deployment") {
		t.Errorf("activity during the announcement: err %v\n%s", err, calls())
	}
	calls = kubetest.Expiring(t, kubetest.Aged(nil, nil), "true", map[string]string{"last": kubetest.Stamp(time.Now()), kube.DeleteAtKey: kubetest.Stamp(time.Now().Add(kubetest.Day))})
	if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, DefaultPolicy, kubetest.Aged(nil, nil)); err != nil || !strings.Contains(calls(), `"delete-at":null`) {
		t.Errorf("an announcement left behind must go: err %v\n%s", err, calls())
	}
}

func TestJanitorSkipsKeptEnvironments(t *testing.T) {
	calls := kubetest.Expiring(t, kubetest.Aged(map[string]string{kube.KeepLabel: "true"}, nil), "true", map[string]string{"last": "2020-01-01T00:00:00Z"})
	if err := Janitor(io.Discard); err != nil || strings.Contains(calls(), "patch") || strings.Contains(calls(), "delete") {
		t.Errorf("err %v\n%s", err, calls())
	}
}

func TestJanitorMayOnlyPatchTheActivity(t *testing.T) {
	raw, err := os.ReadFile("../../platform/chart/templates/ploceus.yaml")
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
		if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
			t.Fatal(err)
		}
		if role.Kind != "ClusterRole" || role.Metadata.Name != "ploceus-janitor" {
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
