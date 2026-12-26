package lifetime

// What another policy would delete, told before it is saved.

import (
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

func policyOf(t *testing.T, sleepAfter, deleteAfter, warning string) Policy {
	t.Helper()
	p, err := PolicyOf(sleepAfter, deleteAfter, warning)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// idle is a record of an environment that was last used that long ago, with a deletion announced for that long from now.
func idle(now time.Time, since time.Duration, announced ...time.Duration) *activityMap {
	r := &activityMap{Data: map[string]string{"last": kubetest.Stamp(now.Add(-since))}}
	for _, in := range announced {
		r.Data[kube.DeleteAtKey] = kubetest.Stamp(now.Add(in))
	}
	return r
}

// Catches: a name that is left out or added, or told with another time than the janitor's: a deletion that the new policy
// no longer counts or withdraws, own times, a kept or unreadable one taken for going, and the edge of three days.
func TestWhatAnotherPolicyWouldDelete(t *testing.T) {
	const day, never = kubetest.Day, time.Duration(0)
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	present := policyOf(t, "8h", "7d", "3d")
	short := policyOf(t, "8h", "1d", "1h")
	immutable := func(r *activityMap) *activityMap { r.Immutable = true; return r }
	for name, c := range map[string]struct {
		proposed Policy
		record   *activityMap
		labels   map[string]string
		notes    map[string]string
		at       time.Duration // from now; never: not told
		unknown  bool
		anyway   bool
		deleting bool
	}{
		// Three days exactly: what is announced now with the warning of the default lands there.
		"announced under the old policy only": {proposed: policyOf(t, "8h", "8d", "3d"), record: idle(now, 7*day, day), at: 3 * day, anyway: true},
		"announced under both":                {proposed: present, record: idle(now, 6*day, 2*day), at: 2 * day, anyway: true},
		// Not due under a warning of an hour, so the janitor withdraws it and announces it anew.
		"withdrawn":                 {proposed: policyOf(t, "8h", "7d", "1h"), record: idle(now, 5*day, 3*day), at: 2*day + 8*time.Hour},
		"not withdrawn if it stays": {proposed: policyOf(t, "8h", "7d", "1h"), record: immutable(idle(now, 5*day, 3*day)), at: 3 * day, anyway: true},
		"announced and past":        {proposed: present, record: idle(now, 8*day, -time.Hour), at: time.Nanosecond, anyway: true},
		"not yet announced":         {proposed: short, record: idle(now, 2*day), at: time.Hour},
		"not due":                   {proposed: short, record: idle(now, day), at: 8 * time.Hour},
		"own times":                 {proposed: short, record: idle(now, 2*day), notes: map[string]string{kube.DeleteAnnotation: "30d"}},
		"kept":                      {proposed: short, record: idle(now, 20*day), labels: map[string]string{kube.KeepLabel: "true"}},
		"ahead":                     {proposed: short, record: idle(now, -3*time.Hour), unknown: true},
		"unreadable":                {proposed: short, record: &activityMap{Data: map[string]string{"last": "soon"}}, unknown: true},
		"unreadable own times":      {proposed: short, record: idle(now, 2*day), notes: map[string]string{kube.SleepAnnotation: "x"}, unknown: true},
		"no record":                 {proposed: short, unknown: true},
		"already going":             {proposed: short, record: idle(now, 20*day), deleting: true},
		"can't be announced":        {proposed: short, record: immutable(idle(now, 2*day))},
		"never sleeps":              {proposed: policyOf(t, "never", "1d", "1h"), record: idle(now, 20*day)},
		"never deleted":             {proposed: policyOf(t, "8h", "never", "1h"), record: idle(now, 20*day)},
	} {
		var n kube.Namespace
		n.Metadata.Name, n.Metadata.Labels, n.Metadata.Annotations = "alpha", c.labels, c.notes
		if c.deleting {
			n.Metadata.DeletionTimestamp = new(string)
		}
		going, unknown := wouldDelete(&present, c.proposed, []kube.Namespace{n}, map[string]*activityMap{"alpha": c.record}, now)
		told := len(going) == 1
		want := now.Add(c.at)
		if c.at == time.Nanosecond {
			want = now
		}
		if told != (c.at != never) || told && (!going[0].At.Equal(want) || going[0].Anyway != c.anyway) || (unknown == 1) != c.unknown {
			t.Errorf("%s: %+v, %d unknown", name, going, unknown)
		}
	}
}

// Catches: names in no order, and a present policy that can't be read taken for one that deletes.
func TestTheSoonestComesFirst(t *testing.T) {
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	var envs []kube.Namespace
	records := map[string]*activityMap{}
	for name, left := range map[string]time.Duration{"a": 2 * time.Hour, "b": time.Hour, "c": 3 * time.Hour} {
		var n kube.Namespace
		n.Metadata.Name = name
		envs, records[name] = append(envs, n), idle(now, 30*kubetest.Day, left)
	}
	going, _ := wouldDelete(nil, DefaultPolicy, envs, records, now)
	if len(going) != 3 || going[0].Name != "b" || going[1].Name != "a" || going[2].Name != "c" || going[0].Anyway {
		t.Errorf("%+v", going)
	}
}

// Catches: a time that next doesn't keep to, in any mix of a policy, a last use and an announcement.
func TestWhatIsToldIsWhatTheJanitorDoes(t *testing.T) {
	const day, step = kubetest.Day, 10 * time.Minute
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	var n kube.Namespace
	for _, p := range []Policy{policyOf(t, "8h", "7d", "3d"), policyOf(t, "8h", "1d", "1h"), policyOf(t, "1m", "1h", "3d"), policyOf(t, "8h", "7d", "1h"), policyOf(t, "8h", "30d", "3d"), policyOf(t, "never", "1d", "1h"), policyOf(t, "8h", "never", "1h")} {
		for _, since := range []time.Duration{0, day, 5 * day, 6 * day, 8 * day, 40 * day} {
			for _, announced := range [][]time.Duration{nil, {3 * day}, {day}, {-time.Hour}} {
				record := idle(now, since, announced...)
				told, err := whenDeleted(p, n, record, now)
				if err != nil {
					t.Fatal(err)
				}
				var gone time.Time
				for at := now; gone.IsZero() && at.Before(now.Add(45*day)); at = at.Add(step) {
					l, err := readLifetime(p, n, record.Data)
					if err != nil {
						t.Fatal(err)
					}
					switch v := l.next(at); {
					case v.delete:
						gone = at
					case v.withdraw:
						delete(record.Data, kube.DeleteAtKey)
					case !v.announce.IsZero():
						record.Data[kube.DeleteAtKey] = kubetest.Stamp(v.announce)
					}
				}
				if gone.IsZero() != told.IsZero() || gone.Before(told) || gone.After(told.Add(2*step)) {
					t.Errorf("%s, unused for %s, announced %v: told %s, deleted %s", p, since, announced, told, gone)
				}
			}
		}
	}
}
