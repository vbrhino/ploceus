package offload

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

func lowerUnmade(t *testing.T, d time.Duration) {
	t.Helper()
	was := unmadeLimit
	unmadeLimit = d
	t.Cleanup(func() { unmadeLimit = was })
}

func onNode(c *kubetest.Cluster, job, node string) {
	c.Pod(envNS, job, func(pod map[string]any) {
		spec, ok := pod["spec"].(map[string]any)
		if !ok {
			spec = map[string]any{}
			pod["spec"] = spec
		}
		spec["nodeName"] = node
	})
}

func podUID(t *testing.T) string {
	t.Helper()
	var l struct{ Items []kube.Pod }
	if err := env().Get(&l, "pods"); err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 1 {
		t.Fatal("pods:", len(l.Items))
	}
	return l.Items[0].Metadata.UID
}

func warningOf(uid, reason, message, at string) status {
	return status{"type": "Warning", "reason": reason, "message": message,
		"involvedObject": status{"uid": uid, "name": "job-00001"}, "lastTimestamp": at}
}

func normalOf(uid, reason, message, at string) status {
	return status{"type": "Normal", "reason": reason, "message": message,
		"involvedObject": status{"uid": uid, "name": "job-00001"}, "lastTimestamp": at}
}

// Catches: a warning about the pod not said, said again at every look, or
// taken from another pod of the same name.
func TestAPodWarningIsSaidOnceAndOnlyForItsPod(t *testing.T) {
	const own = "its pod can't start yet: FailedMount: waiting for a volume"
	for _, row := range []struct {
		name   string
		events func(uid string) []map[string]any
	}{
		{name: "its pod", events: func(uid string) []map[string]any {
			return []map[string]any{warningOf(uid, "FailedMount", "waiting for a volume", "2030-01-01T00:00:00Z")}
		}},
		{name: "another pod of the name", events: func(uid string) []map[string]any {
			return []map[string]any{
				warningOf("another", "FailedMount", "of another pod", "2030-01-02T00:00:00Z"),
				warningOf(uid, "FailedMount", "waiting for a volume", "2030-01-01T00:00:00Z"),
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := aCluster(t)
			lowerUnmade(t, time.Hour)
			aRun(t, c, "job", "shop", "queued")
			release(t, "job")
			podIs(c, "job", containers(waits("run", "ContainerCreating", ""), running("io")))
			onNode(c, "job", "node-1")
			_, uid := onlyJob(t)
			c.Events(envNS, row.events(podUID(t))...)
			onLook(c, func(n int) {
				if n == 4 {
					podIs(c, "job", containers(running("run"), running("io")))
				}
			})
			var lines heard
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			pod, err := await(ctx, env(), Started{Job: "job", UID: uid}, shortRepo("shop"), lines.say)
			c.Before(nil)
			if err != nil {
				t.Fatal(err)
			}
			if pod == "" {
				t.Error("no pod")
			}
			if !slices.Equal([]string(lines), []string{own}) {
				t.Errorf("said %q, want [%q]", lines, own)
			}
		})
	}
}

// Catches: a warning about a pod that can't start waited out for ever, and an
// unmade pod given up on without a warning.
func TestAnUnmadePodGivesUpOnlyWithAWarning(t *testing.T) {
	t.Run("with a warning", func(t *testing.T) {
		c := aCluster(t)
		lowerUnmade(t, 80*time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		onLook(c, func(n int) {
			if n != 1 {
				return
			}
			name, _ := onlyJob(t)
			release(t, name)
			podIs(c, name, containers(waits("run", "ContainerCreating", ""), running("io")))
			onNode(c, name, "node-1")
			c.Events(envNS, warningOf(podUID(t), "FailedMount", "waiting for a volume", "2030-01-01T00:00:00Z"))
		})
		var lines heard
		_, err := start(t, ctx, aStart("shop"), &lines)
		c.Before(nil)
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("err:", err)
		}
		want := "after " + unmadeLimit.String() + " its pod can't start: FailedMount: waiting for a volume"
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q, want %q", err, want)
		}
		if len(jobs(t)) != 0 {
			t.Error("the Job stays")
		}
		if !slices.Contains(lines, "its pod can't start yet: FailedMount: waiting for a volume") {
			t.Errorf("said %q", lines)
		}
	})

	t.Run("without a warning", func(t *testing.T) {
		c := aCluster(t)
		lowerUnmade(t, 50*time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var began time.Time
		onLook(c, func(n int) {
			name, _ := onlyJob(t)
			if n == 1 {
				release(t, name)
				podIs(c, name, containers(waits("run", "ContainerCreating", ""), running("io")))
				onNode(c, name, "node-1")
				began = time.Now()
			}
			if !began.IsZero() && time.Since(began) >= 3*unmadeLimit {
				podIs(c, name, containers(running("run"), running("io")))
			}
		})
		var lines heard
		if _, err := start(t, ctx, aStart("shop"), &lines); err != nil {
			t.Fatal(err)
		}
		c.Before(nil)
		if elapsed := time.Since(began); elapsed < unmadeLimit {
			t.Errorf("started after %s, before the limit %s", elapsed, unmadeLimit)
		}
		if len(lines) != 0 {
			t.Errorf("said %q without a warning", lines)
		}
	})
}

// Catches: a warning that a newer normal event has ended ending a healthy start at its limit.
func TestANewerNormalEventEndsAWarning(t *testing.T) {
	c := aCluster(t)
	lowerUnmade(t, 80*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var began time.Time
	onLook(c, func(n int) {
		name, _ := onlyJob(t)
		if n == 1 {
			release(t, name)
			podIs(c, name, containers(waits("run", "ContainerCreating", ""), running("io")))
			onNode(c, name, "node-1")
			uid := podUID(t)
			c.Events(envNS,
				warningOf(uid, "FailedMount", "failed to sync configmap cache", "2030-01-01T00:00:00Z"),
				normalOf(uid, "Pulling", "pulling image", "2030-01-02T00:00:00Z"))
			began = time.Now()
		}
		if !began.IsZero() && time.Since(began) >= 3*unmadeLimit {
			podIs(c, name, containers(running("run"), running("io")))
		}
	})
	var lines heard
	_, err := start(t, ctx, aStart("shop"), &lines)
	c.Before(nil)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(began); elapsed < 3*unmadeLimit {
		t.Errorf("started after %s, before %s", elapsed, 3*unmadeLimit)
	}
	for _, line := range lines {
		if strings.Contains(line, "FailedMount") {
			t.Errorf("said %q after a newer normal event", line)
		}
	}
}

// Catches: an unmade time that stays after no container waits to be made.
func TestUnmadeClearsWhenNoContainerWaitsToBeMade(t *testing.T) {
	c := aCluster(t)
	lowerUnmade(t, 80*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var began time.Time
	onLook(c, func(n int) {
		name, _ := onlyJob(t)
		switch {
		case n == 1:
			release(t, name)
			podIs(c, name, containers(waits("run", "ContainerCreating", ""), running("io")))
			onNode(c, name, "node-1")
			c.Events(envNS, warningOf(podUID(t), "FailedMount", "waiting for a volume", "2030-01-01T00:00:00Z"))
			began = time.Now()
		case n == 2:
			podIs(c, name, containers(waits("run", "CrashLoopBackOff", "back-off restarting failed container"), running("io")))
		case !began.IsZero() && time.Since(began) >= 3*unmadeLimit:
			podIs(c, name, containers(running("run"), running("io")))
		}
	})
	var lines heard
	_, err := start(t, ctx, aStart("shop"), &lines)
	c.Before(nil)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(began); elapsed < 3*unmadeLimit {
		t.Errorf("started after %s, before %s", elapsed, 3*unmadeLimit)
	}
}

// Catches: a pod that ended in phase Failed without a reason losing why its prepare container failed.
func TestAFailedPrepareKeepsItsReason(t *testing.T) {
	c := aCluster(t)
	onLook(c, func(n int) {
		if n != 1 {
			return
		}
		name, _ := onlyJob(t)
		release(t, name)
		podIs(c, name, status{"phase": "Failed", "initContainerStatuses": []status{stopped("prepare", "OOMKilled", 137, "")}})
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	want := "the program of Ploceus couldn't be put into the pod: out of memory"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v, want %q", err, want)
	}
	if len(jobs(t)) != 0 {
		t.Error("the Job stays")
	}
}

// Catches: a newer normal event that shows no progress ending a warning and its limit.
func TestANonProgressNormalEventDoesNotEndAWarning(t *testing.T) {
	c := aCluster(t)
	lowerUnmade(t, 80*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	onLook(c, func(n int) {
		if n != 1 {
			return
		}
		name, _ := onlyJob(t)
		release(t, name)
		podIs(c, name, containers(waits("run", "ContainerCreating", ""), running("io")))
		onNode(c, name, "node-1")
		uid := podUID(t)
		c.Events(envNS,
			warningOf(uid, "FailedCreatePodSandBox", "network not ready", "2030-01-01T00:00:00Z"),
			normalOf(uid, "SandboxChanged", "pod sandbox changed", "2030-01-02T00:00:00Z"))
	})
	var lines heard
	_, err := start(t, ctx, aStart("shop"), &lines)
	c.Before(nil)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("err:", err)
	}
	want := "after " + unmadeLimit.String() + " its pod can't start: FailedCreatePodSandBox: network not ready"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("%q, want %q", err, want)
	}
	if len(jobs(t)) != 0 {
		t.Error("the Job stays")
	}
	if !slices.Contains(lines, "its pod can't start yet: FailedCreatePodSandBox: network not ready") {
		t.Errorf("said %q", lines)
	}
}

// Catches: an evicted pod read as a command that couldn't start.
func TestAnEvictedPodSaysEvicted(t *testing.T) {
	c := aCluster(t)
	onLook(c, func(n int) {
		if n != 1 {
			return
		}
		name, _ := onlyJob(t)
		release(t, name)
		podIs(c, name, status{"phase": "Failed", "reason": "Evicted", "message": "the node was low on memory",
			"containerStatuses": []status{stopped("run", "Error", 137, ""), running("io")}})
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if err == nil || !strings.Contains(err.Error(), "Evicted: the node was low on memory") {
		t.Fatalf("%v, want Evicted", err)
	}
	if strings.Contains(err.Error(), "exit code 137") {
		t.Errorf("%q still says the container ended", err)
	}
	if len(jobs(t)) != 0 {
		t.Error("the Job stays")
	}
}

func podTakenAway(t *testing.T, conditions []status) error {
	t.Helper()
	c := aCluster(t)
	onLook(c, func(n int) {
		if n != 1 {
			return
		}
		name, _ := onlyJob(t)
		release(t, name)
		st := status{"phase": "Running", "containerStatuses": []status{stopped("run", "Error", 143, ""), running("io")}}
		if conditions != nil {
			st["conditions"] = conditions
		}
		podIs(c, name, st)
		c.Pod(envNS, name, func(pod map[string]any) { meta(pod)["deletionTimestamp"] = kube.Now() })
	})
	_, err := start(t, context.Background(), aStart("shop"), &heard{})
	c.Before(nil)
	if len(jobs(t)) != 0 {
		t.Error("the Job stays")
	}
	return err
}

// Catches: a drained node read as somebody stopping the pod, and a pod that a
// person deletes read as the cluster taking it away.
func TestAPodTakenAwaySaysWho(t *testing.T) {
	t.Run("drained node", func(t *testing.T) {
		err := podTakenAway(t, []status{{"type": "DisruptionTarget", "status": "True",
			"reason": "TerminationByKubelet", "message": "Node is draining"}})
		want := "the cluster took its pod away: TerminationByKubelet: Node is draining"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	})
	t.Run("person deletes", func(t *testing.T) {
		err := podTakenAway(t, nil)
		want := "its pod is being taken away: somebody stopped it"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	})
}
