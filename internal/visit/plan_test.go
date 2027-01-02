package visit

import (
	"reflect"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/wake"
)

var testNow = time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)

func environment(name string) Environment {
	e := Environment{}
	e.Metadata.Name = name
	e.Metadata.Labels = map[string]string{kube.EnvLabel: "true"}
	return e
}

func hostIngress(ns, host string, services ...string) Ingress {
	var in Ingress
	in.Metadata.Name, in.Metadata.Namespace = "in", ns
	http := HTTP{}
	for _, name := range services {
		var p Path
		p.Backend.Service = &ServiceRef{Name: name}
		http.Paths = append(http.Paths, p)
	}
	in.Spec.Rules = []Rule{{Host: host, HTTP: &http}}
	return in
}

func service(ns, name string, selector map[string]string) Service {
	var s Service
	s.Metadata.Name, s.Metadata.Namespace = name, ns
	s.Spec.Selector = selector
	return s
}

func workload(name, ns string, labels map[string]string) kube.Workload {
	w := kube.Workload{Kind: "Deployment"}
	w.Metadata.Name, w.Metadata.Namespace = name, ns
	w.Metadata.Annotations = map[string]string{kube.ReplicasKey: "1"}
	w.Spec.Replicas = new(int)
	w.Spec.Template.Metadata.Labels = labels
	return w
}

func queued(w kube.Workload, at time.Time) kube.Workload {
	w.Metadata.Annotations[kube.QueuedKey] = at.Format(time.RFC3339)
	return w
}

func waking(w kube.Workload, at time.Time) kube.Workload {
	delete(w.Metadata.Annotations, kube.ReplicasKey)
	one := 1
	w.Spec.Replicas, w.Metadata.Annotations[kube.WakingKey] = &one, at.Format(time.RFC3339)
	return w
}

func ready(w kube.Workload) kube.Workload {
	delete(w.Metadata.Annotations, kube.ReplicasKey)
	one := 1
	w.Spec.Replicas, w.Status.ReadyReplicas = &one, 1
	return w
}

func view() ([]Environment, []Ingress, []Service, []kube.Workload) {
	envs := []Environment{environment("demo")}
	ingresses := []Ingress{hostIngress("demo", "web-demo.example.test", "web", "api")}
	services := []Service{
		service("demo", "web", map[string]string{"app": "web"}),
		service("demo", "api", map[string]string{"app": "api"}),
	}
	workloads := []kube.Workload{
		workload("web", "demo", map[string]string{"app": "web"}),
		workload("api", "demo", map[string]string{"app": "api"}),
	}
	return envs, ingresses, services, workloads
}

func wanted(host, env, state string) map[string]Host {
	return map[string]Host{host: {Environment: env, State: state}}
}

// Catches: a door also while one of the Services behind the host runs, is on a laptop, has no replica of its own, or
// crashes.
func TestPlanOnlyWhenEveryServiceSleeps(t *testing.T) {
	for name, breakIt := range map[string]func([]kube.Workload){
		"one is ready":       func(w []kube.Workload) { w[0] = ready(w[0]) },
		"one is on a laptop": func(w []kube.Workload) { w[0].Metadata.Annotations[kube.ReplacedKey] = "session" },
		"one has no replica by its owner": func(w []kube.Workload) {
			delete(w[0].Metadata.Annotations, kube.ReplicasKey)
		},
		"one crashes": func(w []kube.Workload) {
			delete(w[0].Metadata.Annotations, kube.ReplicasKey)
			one := 1
			w[0].Spec.Replicas = &one
		},
	} {
		envs, ingresses, services, workloads := view()
		breakIt(workloads)
		got := plan(envs, ingresses, services, workloads, "example.test", testNow)
		if len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
	envs, ingresses, services, workloads := view()
	if got := plan(envs, ingresses, services, workloads, "example.test", testNow); !reflect.DeepEqual(got, wanted("web-demo.example.test", "demo", Asleep)) {
		t.Errorf("both asleep: %v", got)
	}
}

// Catches: a door for a host of another environment, of the page, with two labels, or one that two environments name.
func TestPlanOnlyForItsOwnHost(t *testing.T) {
	for name, c := range map[string]struct {
		host string
		more []Ingress
		envs []Environment
	}{
		"another environment": {"web-other.example.test", nil, nil},
		"the page":            {"login.example.test", nil, nil},
		"two labels":          {"a.web-demo.example.test", nil, nil},
		"two environments": {"web-demo.example.test", []Ingress{hostIngress("other", "web-demo.example.test", "web")},
			[]Environment{environment("other")}},
	} {
		envs, _, services, workloads := view()
		ingresses := []Ingress{hostIngress("demo", c.host, "web", "api")}
		envs = append(envs, c.envs...)
		ingresses = append(ingresses, c.more...)
		if got := plan(envs, ingresses, services, workloads, "example.test", testNow); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Catches: a door for an environment that is closed or on its way to be deleted, or one that the janitor claimed.
func TestPlanSkipsClosedAndGoing(t *testing.T) {
	for name, change := range map[string]func(*Environment){
		"closed": func(e *Environment) { e.Metadata.Labels[kube.ClosedLabel] = kube.Cleaning },
		"going":  func(e *Environment) { at := "2030-01-01T11:00:00Z"; e.Metadata.DeletionTimestamp = &at },
		"claimed": func(e *Environment) {
			e.Record = map[string]string{kube.DeletingKey: testNow.Format(time.RFC3339)}
		},
	} {
		envs, ingresses, services, workloads := view()
		change(&envs[0])
		if got := plan(envs, ingresses, services, workloads, "example.test", testNow); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Catches: the wrong state, a slow start taken for a start, and the furthest of two taken for the one before it.
func TestPlanState(t *testing.T) {
	for name, c := range map[string]struct {
		workloads []kube.Workload
		want      string
	}{
		"asleep": {[]kube.Workload{workload("web", "demo", map[string]string{"app": "web"})}, Asleep},
		"queued": {[]kube.Workload{queued(workload("web", "demo", map[string]string{"app": "web"}), testNow)}, Queued},
		"starting": {[]kube.Workload{waking(workload("web", "demo", map[string]string{"app": "web"}), testNow.Add(-time.Minute))},
			Starting},
		"slow": {[]kube.Workload{waking(workload("web", "demo", map[string]string{"app": "web"}), testNow.Add(-wake.StuckAfter-time.Second))},
			Slow},
		"starting after a queued one": {[]kube.Workload{
			queued(workload("web", "demo", map[string]string{"app": "web"}), testNow),
			waking(workload("api", "demo", map[string]string{"app": "api"}), testNow.Add(-time.Minute)),
		}, Starting},
		"queued after an asleep one": {[]kube.Workload{
			workload("web", "demo", map[string]string{"app": "web"}),
			queued(workload("api", "demo", map[string]string{"app": "api"}), testNow),
		}, Queued},
		"one start is not slow": {[]kube.Workload{
			waking(workload("web", "demo", map[string]string{"app": "web"}), testNow.Add(-wake.StuckAfter-time.Second)),
			waking(workload("api", "demo", map[string]string{"app": "api"}), testNow.Add(-time.Minute)),
		}, Starting},
		"every start is slow": {[]kube.Workload{
			waking(workload("web", "demo", map[string]string{"app": "web"}), testNow.Add(-wake.StuckAfter-time.Second)),
			waking(workload("api", "demo", map[string]string{"app": "api"}), testNow.Add(-2*wake.StuckAfter)),
		}, Slow},
	} {
		envs, ingresses, services, _ := view()
		got := plan(envs, ingresses, services, c.workloads, "example.test", testNow)
		if want := wanted("web-demo.example.test", "demo", c.want); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
