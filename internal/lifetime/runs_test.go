package lifetime

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

func ago(d time.Duration) string { return kubetest.Stamp(time.Now().Add(-d)) }

// The records that the janitor acts on, by what it does with them.
func onesToActOn() map[string]map[string]string {
	return map[string]map[string]string{
		"sleep":    {"last": ago(kubetest.Day)},
		"announce": {"last": ago(16 * kubetest.Day)},
		"delete":   {"last": ago(19 * kubetest.Day), kube.DeleteAtKey: ago(time.Hour)},
	}
}

func job(age time.Duration, change ...func(map[string]any)) map[string]any {
	j := map[string]any{"metadata": map[string]any{"name": "run-1", "creationTimestamp": ago(age), "labels": map[string]string{kube.RunLabel: "shop"}}}
	for _, f := range change {
		f(j)
	}
	return j
}

func environments(t *testing.T) *kubetest.Cluster {
	c := kubetest.Fake(t)
	c.Workloads(`{"items":[{"kind":"Deployment","metadata":{"name":"web"},"spec":{"replicas":1}}]}`)
	return c
}

func said(c *kubetest.Cluster, part string) (n int) {
	for _, call := range c.Calls() {
		if strings.Contains(call, part) {
			n++
		}
	}
	return n
}

// Catches: an environment that is slept, announced or deleted under a run, also one that waits for room, and an
// announcement that stays after it.
func TestARunCountsAsUse(t *testing.T) {
	waiting := func(j map[string]any) { j["spec"] = map[string]any{"suspend": true} }
	again := func(j map[string]any) { j["status"] = map[string]any{"active": 1, "failed": 1} }
	all := onesToActOn()
	all["announced"] = map[string]string{"last": ago(16 * kubetest.Day), kube.DeleteAtKey: ago(-kubetest.Day)}
	for name, record := range all {
		for how, run := range map[string]map[string]any{"going on": job(23 * time.Hour), "waiting": job(time.Hour, waiting), "tried again": job(time.Hour, again)} {
			c := environments(t)
			c.Environment("alpha", 30*kubetest.Day, record)
			c.Jobs("alpha", run)
			var out strings.Builder
			err := Janitor(&out)
			now := c.Record("alpha")
			if err != nil || out.String() != "keep alpha: a run is going on\n" || c.Namespace("alpha") == nil || said(c, "patch Deployment") > 0 {
				t.Errorf("%s, %s: err %v\n%s%v", name, how, err, out.String(), c.Writes())
				continue
			}
			if _, announced := now.Data[kube.DeleteAtKey]; announced || now.Data["last"] < ago(time.Minute) {
				t.Errorf("%s, %s: record %v", name, how, now.Data)
			}
		}
	}
}

// Catches: an environment that a run which is over, hangs for a day or is no run keeps awake.
func TestWhatIsNoRunThatGoesOnDoesNotCount(t *testing.T) {
	for name, run := range map[string]map[string]any{
		"succeeded": job(time.Hour, func(j map[string]any) { j["status"] = map[string]any{"succeeded": 1} }),
		"failed":    job(time.Hour, func(j map[string]any) { j["status"] = map[string]any{"failed": 1} }),
		"never got a pod": job(time.Hour, func(j map[string]any) {
			j["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Failed", "status": "True"}}}
		}),
		"25 hours old":    job(25 * time.Hour),
		"no label":        job(time.Hour, func(j map[string]any) { delete(j["metadata"].(map[string]any), "labels") }),
		"no time":         job(time.Hour, func(j map[string]any) { delete(j["metadata"].(map[string]any), "creationTimestamp") }),
		"unreadable time": job(time.Hour, func(j map[string]any) { j["metadata"].(map[string]any)["creationTimestamp"] = "soon" }),
	} {
		c := environments(t)
		c.Environment("alpha", 30*kubetest.Day, onesToActOn()["sleep"])
		c.Jobs("alpha", run)
		if err := Janitor(io.Discard); err != nil || said(c, "patch Deployment") != 1 || said(c, "get -o json jobs -l "+kube.RunLabel) != 1 {
			t.Errorf("%s: err %v\n%v", name, err, c.Calls())
		}
	}
}

// Catches: Jobs that can't be read taken for none, and a round that stops there.
func TestNothingIsStoppedWhileTheRunsCannotBeRead(t *testing.T) {
	all := onesToActOn()
	// Due to sleep, with an announcement to withdraw.
	all["withdraw"] = map[string]string{"last": ago(19 * kubetest.Day), kube.DeleteAtKey: ago(time.Hour)}
	for name, record := range all {
		c := environments(t)
		c.Environment("alpha", 30*kubetest.Day, record)
		c.Environment("beta", 30*kubetest.Day, onesToActOn()["sleep"])
		if name == "withdraw" {
			c.Change("alpha", "", func(o *kubetest.Object) { o.Annotations = map[string]string{kube.DeleteAnnotation: "720h"} })
		}
		c.Before(func(args string) string {
			if strings.HasPrefix(args, "-n alpha get -o json jobs ") {
				return "Error from server (Forbidden): jobs.batch is forbidden"
			}
			return ""
		})
		err := Janitor(io.Discard)
		if err == nil || !strings.Contains(err.Error(), "alpha: nothing is slept, announced or deleted") || !strings.Contains(err.Error(), "jobs.batch is forbidden") || errors.Is(err, kube.ErrChanged) {
			t.Errorf("%s: err %v", name, err)
		}
		if c.Namespace("alpha") == nil || said(c, "patch Deployment") != 1 {
			t.Errorf("%s: %v", name, c.Writes())
		}
		want := record[kube.DeleteAtKey]
		if name == "withdraw" {
			want = ""
		}
		if got := c.Record("alpha"); got == nil || got.Data[kube.DeleteAtKey] != want || got.Data["last"] != record["last"] {
			t.Errorf("%s: record %v", name, got)
		}
	}
}

// Catches: a call for the Jobs of every environment in every round.
func TestOnlyAnEnvironmentThatWouldBeActedOnIsAskedForItsRuns(t *testing.T) {
	c := environments(t)
	c.Environment("used", 30*kubetest.Day, map[string]string{"last": ago(time.Hour)})
	c.Environment("back", 30*kubetest.Day, map[string]string{"last": ago(time.Hour), kube.DeleteAtKey: ago(-kubetest.Day)})
	c.Environment("kept", 30*kubetest.Day, onesToActOn()["delete"])
	c.Change("kept", "", func(o *kubetest.Object) { o.Labels[kube.KeepLabel] = "true" })
	c.Environment("unrecorded", 30*kubetest.Day, nil)
	c.Environment("idle", 30*kubetest.Day, onesToActOn()["sleep"])
	_ = Janitor(io.Discard) // the one without a record is an error
	if all, idle := said(c, "get -o json jobs "), said(c, "-n idle get -o json jobs "); all != 1 || idle != 1 {
		t.Errorf("asked %d times, %d for the idle one\n%v", all, idle, c.Calls())
	}
}

// Catches: "ploceus sleep" that says nothing of the runs that go on, counts those that are over, counts a Job that is no
// run, or fails because the Jobs can't be read.
func TestSleepSaysHowManyRunsGoOn(t *testing.T) {
	named := func(j map[string]any, name string) { j["metadata"].(map[string]any)["name"] = name }
	over := job(time.Hour, func(j map[string]any) { named(j, "over"); j["status"] = map[string]any{"succeeded": 1} })
	other := job(time.Hour, func(j map[string]any) { named(j, "other"); delete(j["metadata"].(map[string]any), "labels") })
	waits := job(48*time.Hour, func(j map[string]any) { named(j, "waits"); j["spec"] = map[string]any{"suspend": true} })
	const slept = "sleep alpha: 1 workloads\n"
	for name, c := range map[string]struct {
		jobs   []map[string]any
		refuse string
		want   string
	}{
		"none":   {[]map[string]any{over, other}, "", slept},
		"one":    {[]map[string]any{job(time.Hour), over, other}, "", slept + "1 run goes on there\n"},
		"two":    {[]map[string]any{job(time.Hour), waits, over}, "", slept + "2 runs go on there\n"},
		"unread": {nil, "jobs is forbidden", slept + "whether runs go on there is unknown: kubectl get: jobs is forbidden\n"},
	} {
		cluster := environments(t)
		cluster.Jobs("alpha", c.jobs...)
		cluster.Before(func(args string) string {
			if strings.Contains(args, "get -o json jobs") {
				return c.refuse
			}
			return ""
		})
		var out strings.Builder
		if err := PutToSleep(&out, kube.Cluster{NS: "alpha"}); err != nil || out.String() != c.want {
			t.Errorf("%s: %q %v", name, out.String(), err)
		}
	}
}
