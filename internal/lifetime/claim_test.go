package lifetime

import (
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/ingresscontroller"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/wake"
)

const day = kubetest.Day

// due is a cluster with alpha, announced and past its warning.
func due(t *testing.T) *kubetest.Cluster {
	t.Helper()
	c := kubetest.Fake(t)
	c.Environment("alpha", 30*day, map[string]string{"last": kubetest.Stamp(time.Now().Add(-19 * day)), kube.DeleteAtKey: kubetest.Stamp(time.Now().Add(-time.Hour))})
	return c
}

func round(t *testing.T) error {
	t.Helper()
	return Janitor(io.Discard)
}

func alpha() kube.Cluster { return kube.Cluster{NS: "alpha"} }

func namespaceRead(t *testing.T) kube.Namespace {
	t.Helper()
	var n kube.Namespace
	if err := alpha().Get(&n, "namespace", "alpha"); err != nil {
		return n
	}
	return n
}

// announcedAnew says whether alpha is there, its record can be written, and its deletion lies ahead.
func announcedAnew(c *kubetest.Cluster) bool {
	r := c.Record("alpha")
	if c.Namespace("alpha") == nil || r == nil || r.Data[kube.DeletingKey] != "" {
		return false
	}
	at, err := time.Parse(time.RFC3339, r.Data[kube.DeleteAtKey])
	return err == nil && at.After(time.Now())
}

// Catches: whatever somebody does between two calls of the janitor, a call that is accepted and the environment going all
// the same, at once or in the round after.
func TestWhatIsAcceptedWhileTheJanitorDeletesStays(t *testing.T) {
	for name, do := range map[string]func(t *testing.T, c *kubetest.Cluster) error{
		"extend": func(*testing.T, *kubetest.Cluster) error { return ExtendIn(io.Discard, alpha()) },
		"wake":   func(*testing.T, *kubetest.Cluster) error { return wake.Queue(io.Discard, alpha(), "") },
		"deploy": func(*testing.T, *kubetest.Cluster) error { return alpha().Touch() }, // what a deploy does first
		"persistent": func(t *testing.T, _ *kubetest.Cluster) error {
			n := namespaceRead(t)
			return Keep(alpha(), n, true)
		},
		"persistent by hand": func(_ *testing.T, c *kubetest.Cluster) error {
			if c.Namespace("alpha") == nil {
				return errors.New("gone")
			}
			c.Change("alpha", "", func(o *kubetest.Object) { o.Labels[kube.KeepLabel] = "true" })
			return nil
		},
		"set times": func(t *testing.T, _ *kubetest.Cluster) error {
			n := namespaceRead(t)
			return SetTimes(alpha(), n, map[string]string{"delete-after": "900h"})
		},
		"delete and make anew": func(_ *testing.T, c *kubetest.Cluster) error {
			c.Environment("alpha", 0, map[string]string{"last": kube.Now()})
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			for at := 1; ; at++ {
				c := due(t)
				calls, ran := 0, false
				var refused error
				c.Before(func(string) string {
					if calls++; calls == at && !ran {
						ran = true
						c.Before(nil) // what the actor calls isn't counted
						refused = do(t, c)
						c.Before(func(string) string { calls++; return "" })
					}
					return ""
				})
				wrong := round(t)
				c.Before(nil)
				if !ran {
					if at < 6 {
						t.Fatalf("only %d calls", at-1)
					}
					return
				}
				if refused != nil {
					continue
				}
				said := strings.Join(c.Calls(), "\n")
				if c.Namespace("alpha") == nil {
					t.Fatalf("before call %d: accepted and gone (%v)\n%s", at, wrong, said)
				}
				if err := round(t); err != nil || c.Namespace("alpha") == nil {
					t.Fatalf("before call %d: gone in the next round (%v)\n%s", at, err, strings.Join(c.Calls(), "\n"))
				}
			}
		})
	}
}

// Catches: a janitor that doesn't delete what nobody touched.
func TestTheClaimedEnvironmentIsDeleted(t *testing.T) {
	c := due(t)
	if err := round(t); err != nil || c.Namespace("alpha") != nil {
		t.Fatal(err, c.Calls())
	}
}

// whenClaimed runs do as soon as the janitor asks for the deletion of the namespace, which then fails with said.
func whenClaimed(c *kubetest.Cluster, said string, do func()) {
	c.Before(func(args string) string {
		if !strings.Contains(args, "delete --raw /api/v1/namespaces/alpha ") {
			return ""
		}
		c.Before(nil)
		if do != nil {
			do()
		}
		return said
	})
}

const broken = "Error from server (InternalError): the server is away"

// Catches: a namespace of the same name, made anew, deleted by its name.
func TestAnEnvironmentMadeAnewStays(t *testing.T) {
	c := due(t)
	whenClaimed(c, "", func() { c.Environment("alpha", 0, map[string]string{"last": kube.Now()}) })
	if err := round(t); err != nil || c.Namespace("alpha") == nil {
		t.Fatal(err, c.Calls())
	}
	if r := c.Record("alpha"); r.Data[kube.DeletingKey] != "" {
		t.Errorf("%+v", r)
	}
}

// Catches: after a deletion that failed an environment that can't be used, or that is deleted later without a new
// announcement; and giving back that counts as use.
func TestADeletionThatFailsGivesTheRecordBack(t *testing.T) {
	c := due(t)
	last := c.Record("alpha").Data["last"]
	whenClaimed(c, broken, nil)
	if err := round(t); err == nil {
		t.Fatal("not reported")
	}
	r := c.Record("alpha")
	if r == nil || len(r.Data) != 1 || r.Data["last"] != last {
		t.Fatalf("%+v", r)
	}
	if err := round(t); err != nil || !announcedAnew(c) || c.Record("alpha").Data["last"] != last {
		t.Fatal(err, c.Record("alpha"))
	}
	if err := alpha().Touch(); err != nil {
		t.Error(err)
	}
}

// patches says whether a call writes on the record the claim of the janitor or takes it off.
func patches(args, value string) bool {
	return strings.Contains(args, "patch configmap ploceus-activity") && strings.Contains(args, `"deleting":`+value)
}

// later makes the claim on alpha one of ten minutes ago, as the next round of the CronJob finds it.
func later(c *kubetest.Cluster) {
	c.Change("alpha", kube.Activity, func(o *kubetest.Object) {
		if _, claimed := o.Data[kube.DeletingKey]; claimed {
			o.Data[kube.DeletingKey] = kubetest.Stamp(time.Now().Add(-10 * time.Minute))
		}
	})
}

// Catches: a record that stays claimed for ever when giving back failed too.
func TestWhatCouldNotBeGivenBackIsGivenBackLater(t *testing.T) {
	c := due(t)
	c.Before(func(args string) string {
		if strings.Contains(args, "delete --raw /api/v1/namespaces/alpha ") || patches(args, "null") {
			return broken
		}
		return ""
	})
	if err := round(t); err == nil {
		t.Fatal("not reported")
	}
	var gone kube.Deleting
	if err := alpha().Touch(); !errors.As(err, &gone) {
		t.Fatal(err)
	}
	c.Before(nil)
	later(c)
	// The use that was refused stays, so the idle time counts from there and nothing is announced.
	if err := round(t); err != nil || c.Namespace("alpha") == nil || len(c.Record("alpha").Data) != 1 {
		t.Fatal(err, c.Record("alpha"))
	}
}

// Catches: giving back that stops at a use that came in between, or that overwrites it.
func TestGivingBackReadsAgainAfterAUse(t *testing.T) {
	c := due(t)
	used := kubetest.Stamp(time.Now())
	c.Before(func(args string) string {
		if strings.Contains(args, "delete --raw /api/v1/namespaces/alpha ") {
			return broken
		}
		if patches(args, "null") {
			c.Before(nil)
			c.Change("alpha", kube.Activity, func(o *kubetest.Object) { o.Data["last"] = used })
		}
		return ""
	})
	if err := round(t); err == nil {
		t.Fatal("not reported")
	}
	if r := c.Record("alpha"); len(r.Data) != 1 || r.Data["last"] != used {
		t.Fatalf("%+v %s", r, c.Calls())
	}
}

// Catches: a claim that counts on over a deletion that was never answered, taken off while the call can still arrive.
func TestADeletionWithoutAnAnswerKeepsTheClaimForTheNextRound(t *testing.T) {
	for _, said := range []string{
		"didn't end within 30s",
		"Error from server (Timeout): the request may still be processed",
		"Error from server: etcdserver: request timed out",
	} {
		c := due(t)
		whenClaimed(c, said, nil)
		if err := round(t); err == nil || c.Record("alpha").Data[kube.DeletingKey] == "" {
			t.Fatal(said, err, c.Record("alpha"))
		}
		later(c)
		if err := round(t); err != nil || !announcedAnew(c) {
			t.Fatal(said, err, c.Record("alpha"))
		}
	}
}

// Catches: a claim on a record that can't be changed, which only somebody else can have made so, taken for one that the
// janitor deletes on or fails on in every round.
func TestAClaimedRecordThatCantBeChangedIsNeverDeleted(t *testing.T) {
	c := due(t)
	c.Change("alpha", kube.Activity, func(o *kubetest.Object) { o.Data[kube.DeletingKey], o.Immutable = kube.Now(), true })
	if err := round(t); err != nil || c.Namespace("alpha") == nil || len(c.Writes()) != 0 {
		t.Fatal(err, c.Writes())
	}
}

// Catches: a claim that somebody in the environment takes away while the janitor deletes, which lets a use pass.
func TestAUseAfterTheClaimWasTakenAwayStaysOrIsGone(t *testing.T) {
	c := due(t)
	var used error
	whenClaimed(c, "", func() {
		c.Change("alpha", kube.Activity, func(o *kubetest.Object) { delete(o.Data, kube.DeletingKey) })
		used = alpha().Touch()
	})
	// Nothing keeps the namespace from going: whoever takes the claim away can't count on the use.
	if err := round(t); err != nil || used != nil || c.Namespace("alpha") != nil {
		t.Fatal(err, used, c.Calls())
	}
}

// Catches: "can't expire" or a date from an old claim.
func TestAnOldClaimIsNone(t *testing.T) {
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	n := kubetest.Aged(nil, nil)
	record := &activityMap{Data: map[string]string{"last": kubetest.Stamp(now.Add(-19 * day)), kube.DeleteAtKey: kubetest.Stamp(now.Add(-time.Hour))}}
	for age, fresh := range map[time.Duration]bool{59 * time.Minute: true, 61 * time.Minute: false, -59 * time.Minute: true, -61 * time.Minute: false} {
		record.Data[kube.DeletingKey] = kubetest.Stamp(now.Add(-age))
		o := outlook(DefaultPolicy, n, record, now)
		at, err := whenDeleted(DefaultPolicy, n, record, now)
		if o.Deleting != fresh || !o.At.IsZero() || o.Stays != "" || err != nil || at.IsZero() != fresh || !fresh && !at.After(now) {
			t.Errorf("%s: %+v, deleted %s %v", age, o, at, err)
		}
	}
}

// Catches: an environment deleted on a claim that a janitor left when it stopped, also one that was kept since or whose
// policy can't be read.
func TestAJanitorThatStoppedAfterItsClaim(t *testing.T) {
	for name, since := range map[string]func(c *kubetest.Cluster){
		"nothing since": func(*kubetest.Cluster) {},
		"persistent since": func(c *kubetest.Cluster) {
			c.Change("alpha", "", func(o *kubetest.Object) { o.Labels[kube.KeepLabel] = "true" })
		},
		"no policy since": func(c *kubetest.Cluster) {
			c.Before(func(args string) string {
				if strings.Contains(args, "ploceus-policy") {
					return broken
				}
				return ""
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := due(t)
			stopped := false
			c.Before(func(args string) string {
				stopped = stopped || strings.Contains(args, "delete --raw /api/v1/namespaces/alpha ")
				if stopped {
					return broken
				}
				return ""
			})
			if err := round(t); err == nil {
				t.Fatal("not reported")
			}
			if r := c.Record("alpha"); r == nil || r.Immutable || r.Data[kube.DeletingKey] == "" {
				t.Fatalf("no claim: %+v", r)
			}
			c.Before(nil)
			later(c)
			since(c)
			_ = round(t)
			r := c.Record("alpha")
			if c.Namespace("alpha") == nil || r == nil || r.Data[kube.DeletingKey] != "" || r.Data[kube.DeleteAtKey] != "" && name != "nothing since" {
				t.Fatalf("%+v %s", r, c.Calls())
			}
			if name == "nothing since" && !announcedAnew(c) {
				t.Errorf("%+v", r)
			}
		})
	}
}

// Catches: a deletion that wasn't answered and happens all the same, undone.
func TestADeletionThatWasNotAnsweredStands(t *testing.T) {
	c := due(t)
	whenClaimed(c, "didn't end within 30s", func() { c.Change("alpha", "", func(o *kubetest.Object) { o.Deleting = true }) })
	if err := round(t); err != nil || c.Record("alpha").Data[kube.DeletingKey] == "" {
		t.Fatal(err, c.Record("alpha"))
	}
}

// Catches: a claim that somebody else wrote deleting the environment, or staying.
func TestAClaimThatIsNotTheJanitorsOnlyDelays(t *testing.T) {
	c := due(t)
	c.Change("alpha", kube.Activity, func(o *kubetest.Object) { o.Data[kube.DeletingKey] = "x" })
	if err := round(t); err != nil || !announcedAnew(c) {
		t.Fatal(err, c.Record("alpha"))
	}
}

// Catches: "Extend" that takes the claim away or says that it worked, and a caller in this package that goes on.
func TestNothingStartsInAClaimedEnvironment(t *testing.T) {
	const gone = "environment alpha is being deleted; make a new one once it is gone"
	const web = `{"items":[{"kind":"Deployment","metadata":{"name":"web"},"spec":{"replicas":1}}]}`
	for name, do := range map[string]func() error{
		"extend":   func() error { return ExtendIn(io.Discard, alpha()) },
		"restart":  func() error { return RestartIn(io.Discard, alpha(), "web") },
		"wake":     func() error { return wake.Queue(io.Discard, alpha(), "") },
		"create":   func() error { return Create(io.Discard, "alpha", "alice", nil) },
		"createIn": func() error { return CreateIn(io.Discard, kube.Cluster{}, namespaceRead(t), DefaultPolicy) },
		"keep":     func() error { return Keep(alpha(), namespaceRead(t), true) },
		"times":    func() error { return SetTimes(alpha(), namespaceRead(t), nil) },
	} {
		c := due(t)
		c.Workloads(web)
		c.Put("ploceus-system", ingresscontroller.SettingsMap, nil) // the chart's, which "env create" reads
		c.Change("alpha", "", func(o *kubetest.Object) { o.Labels[kube.OwnerLabel] = "alice" })
		c.Change("alpha", kube.Activity, func(o *kubetest.Object) { o.Data[kube.DeletingKey] = kube.Now() })
		if err := do(); err == nil || err.Error() != gone {
			t.Errorf("%s: %v", name, err)
		}
		if after := c.Record("alpha"); after == nil || after.Data[kube.DeletingKey] == "" {
			t.Errorf("%s: the claim is gone", name)
		}
		for _, said := range c.Writes() {
			if !strings.Contains(said, "patch configmap ploceus-activity") {
				t.Errorf("%s went on: %s", name, said)
			}
		}
	}
}

// Catches: "never" taken for a period that an old enough last use has passed.
func TestNeverIsNoPeriod(t *testing.T) {
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	for _, last := range []time.Time{{}, time.Date(1, 1, 1, 0, 0, 1, 0, time.UTC), time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC), now, now.Add(3 * time.Hour)} {
		for name, notes := range map[string]map[string]string{
			"sleeping": {kube.SleepAnnotation: "never"},
			"deleting": {kube.DeleteAnnotation: "never"},
			"both":     {kube.SleepAnnotation: "never", kube.DeleteAnnotation: "never"},
		} {
			n := kubetest.Aged(nil, notes)
			record := &activityMap{Data: map[string]string{"last": kubetest.Stamp(last), kube.DeleteAtKey: kubetest.Stamp(now.Add(-time.Hour))}}
			l, err := readRecord(DefaultPolicy, n, *record)
			if err == nil {
				v := l.next(now)
				sleeps := name == "deleting" && now.Sub(last) > 8*time.Hour
				if v.delete || !v.announce.IsZero() || v.sleep != sleeps || v.withdraw == last.After(now.Add(clockSlack)) {
					t.Errorf("%s, last %s: %+v", name, last, v)
				}
			}
			if o := outlook(DefaultPolicy, n, record, now); o.Stays != "" || !o.At.IsZero() {
				t.Errorf("%s, last %s: %+v", name, last, o)
			}
			if at, wrong := whenDeleted(DefaultPolicy, n, record, now); wrong != nil || !at.IsZero() {
				t.Errorf("%s, last %s: deleted %s, %v", name, last, at, wrong)
			}
		}
	}
}

// Catches: a last use that means nothing, by which something sleeps or is deleted.
func TestALastUseFromBeforeThereWasAnEnvironment(t *testing.T) {
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	made := now.Add(-30 * day)
	n := kubetest.Aged(nil, nil)
	n.Metadata.CreationTimestamp = kubetest.Stamp(made)
	for name, c := range map[string]struct {
		last time.Time
		says bool
	}{
		"zero":                  {time.Time{}, false},
		"an hour before":        {made.Add(-time.Hour), true},
		"more than that before": {made.Add(-time.Hour - time.Second), false},
		"since":                 {made.Add(day), true},
	} {
		record := &activityMap{Data: map[string]string{"last": kubetest.Stamp(c.last), kube.DeleteAtKey: kubetest.Stamp(now.Add(-time.Hour))}}
		l, err := readRecord(DefaultPolicy, n, *record)
		o := outlook(DefaultPolicy, n, record, now)
		if (err == nil) != c.says || (o.Stays == lastWhy) == c.says {
			t.Errorf("%s: %+v %v, page %+v", name, l, err, o)
		}
		if at, _ := whenDeleted(DefaultPolicy, n, record, now); at.IsZero() == c.says {
			t.Errorf("%s: deleted %s", name, at)
		}
	}
}

// Catches: a date that is told and not kept to, or a deletion that wasn't told, in a few thousand mixes.
func TestTheToldDateAndTheDeletionAgree(t *testing.T) {
	const step = time.Hour
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(from ...string) string { return from[r.IntN(len(from))] }
	around := func(d time.Duration) string { return kubetest.Stamp(now.Add(d/2 - time.Duration(r.Int64N(int64(d))))) }
	for i := range 3000 {
		notes := map[string]string{kube.SleepAnnotation: pick("1m", "8h", "3d", "never"), kube.DeleteAnnotation: pick("1h", "1d", "7d", "never")}
		n := kubetest.Aged(nil, notes)
		n.Metadata.CreationTimestamp = pick("", kubetest.Stamp(now.Add(-20*day)))
		data := map[string]string{"last": pick(around(30*day), around(30*day), around(4*time.Hour), "0001-01-01T00:00:00Z", "1900-01-01T00:00:00Z", "soon")}
		if r.IntN(2) == 0 {
			data[kube.DeleteAtKey] = pick(around(20*day), around(20*day), "x")
		}
		if r.IntN(4) == 0 {
			data[kube.DeletingKey] = pick(around(6*time.Hour), around(6*time.Hour), "x")
		}
		record := &activityMap{Data: data, Immutable: r.IntN(8) == 0}
		told, wrong := whenDeleted(DefaultPolicy, n, record, now)
		var gone time.Time
		played := *record
		played.Data = map[string]string{}
		for k, v := range data {
			played.Data[k] = v
		}
		for at := now; gone.IsZero() && at.Before(now.Add(30*day)); at = at.Add(step) {
			l, err := readRecord(DefaultPolicy, n, played)
			if err != nil {
				break
			}
			if played.claimed() && !played.Immutable { // given back before it decides
				delete(played.Data, kube.DeletingKey)
				delete(played.Data, kube.DeleteAtKey)
				if l, err = readRecord(DefaultPolicy, n, played); err != nil {
					break
				}
			}
			switch v := l.next(at); {
			case v.delete:
				gone = at
			case v.withdraw:
				delete(played.Data, kube.DeleteAtKey)
			case !v.announce.IsZero():
				played.Data[kube.DeleteAtKey] = kubetest.Stamp(v.announce)
			}
		}
		// What can't be told now isn't played: a last use ahead becomes one that counts.
		if wrong != nil || kube.Claim(data, now) { // being deleted now, or given back and announced anew
			continue
		}
		if gone.IsZero() != told.IsZero() || gone.Before(told) || gone.After(told.Add(2*step)) {
			t.Fatalf("%d: %v %v, immutable %t: told %s, deleted %s", i, notes, data, record.Immutable, told, gone)
		}
	}
}

// Catches: "Extend" or "Wake" after the deletion began told what kubectl said, also when the namespace starts to go
// between the look for the record and making it anew.
func TestWhoComesAfterTheRecordIsGoneIsTold(t *testing.T) {
	const terminating = "Error from server (Forbidden): configmaps is forbidden: unable to create new content in namespace alpha because it is being terminated"
	for name, do := range map[string]func() error{
		"extend":                  func() error { return ExtendIn(io.Discard, alpha()) },
		"wake":                    func() error { return wake.Queue(io.Discard, alpha(), "") },
		"extend, going meanwhile": func() error { return ExtendIn(io.Discard, alpha()) },
	} {
		c := kubetest.Fake(t)
		c.Environment("alpha", time.Hour, nil)
		meanwhile := strings.Contains(name, "meanwhile")
		if !meanwhile {
			c.Change("alpha", "", func(o *kubetest.Object) { o.Deleting = true })
		}
		c.Before(func(args string) string {
			if strings.Contains(args, "create configmap") {
				return terminating
			}
			return ""
		})
		var gone kube.Deleting
		if err := do(); !errors.As(err, &gone) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Catches: a second run of the janitor that takes the claim of the first off while that one deletes, which lets a use in
// that the deletion doesn't see.
func TestASecondRunLeavesAClaimThatIsBeingDeletedOn(t *testing.T) {
	c := due(t)
	var second, used error
	var wrote int
	whenClaimed(c, "", func() {
		before := len(c.Writes())
		second = round(t)
		wrote = len(c.Writes()) - before
		used = ExtendIn(io.Discard, alpha())
	})
	var gone kube.Deleting
	if err := round(t); err != nil || second != nil || wrote != 0 || !errors.As(used, &gone) || c.Namespace("alpha") != nil {
		t.Fatal(err, second, wrote, used, c.Calls())
	}
}

// Catches: the page saying "being deleted" of an environment that the janitor never deletes, or "Extend" no way out of a
// record that can't be changed.
func TestAClaimWhereNothingIsDeletedIsNotTold(t *testing.T) {
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	data := map[string]string{"last": kubetest.Stamp(now.Add(-19 * day)), kube.DeletingKey: kubetest.Stamp(now)}
	for name, c := range map[string]struct {
		labels, notes map[string]string
		fixed         bool
		stays         string
	}{
		"persistent": {labels: map[string]string{kube.KeepLabel: "true"}},
		"never":      {notes: map[string]string{kube.DeleteAnnotation: "never"}},
		"immutable":  {fixed: true, stays: fixedWhy},
	} {
		n := kubetest.Aged(c.labels, c.notes)
		record := &activityMap{Data: data, Immutable: c.fixed}
		o := outlook(DefaultPolicy, n, record, now)
		if at, err := whenDeleted(DefaultPolicy, n, record, now); o.Deleting || o.Stays != c.stays || err != nil || !at.IsZero() {
			t.Errorf("%s: %+v, deleted %s %v", name, o, at, err)
		}
	}
	for age, works := range map[time.Duration]bool{0: false, 10 * time.Minute: true} {
		fake := due(t)
		fake.Change("alpha", kube.Activity, func(o *kubetest.Object) {
			o.Data[kube.DeletingKey], o.Immutable = kubetest.Stamp(time.Now().Add(-age)), true
		})
		err := ExtendIn(io.Discard, alpha())
		if r := fake.Record("alpha"); (err == nil) != works || r.Immutable == works {
			t.Errorf("%s: %v %+v", age, err, r)
		}
	}
}
