// Package view reads an environment for whoever shows it: the API and the MCP server.
package view

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/runs"
	"github.com/vbrhino/ploceus/internal/wake"
)

type Summary struct {
	Name        string `json:"name"`
	Owner       string `json:"owner"`
	Created     string `json:"created,omitempty"`
	LastUse     string `json:"lastUse,omitempty" doc:"left out when it can't be told"`
	Goes        string `json:"goes,omitempty" doc:"when it is deleted if nobody uses it from now on, announced or not; left out when that can't be told or never happens"`
	SleepAfter  string `json:"sleepAfter"`
	DeleteAfter string `json:"deleteAfter"`
	Persistent  bool   `json:"persistent"`
	DeleteAt    string `json:"deleteAt" doc:"only when announced"`
	Volumes     int    `json:"volumes" doc:"counted only when announced"`
	Later       bool   `json:"later,omitempty" doc:"the announced date is later than the policy gives"`
	CantExpire  string `json:"cantExpire,omitempty" doc:"why it is never deleted by itself, although nobody decided that"`
	NoExtend    bool   `json:"noExtend,omitempty" doc:"extending doesn't end that"`
	Deleting    bool   `json:"deleting,omitempty" doc:"the janitor is deleting it"`
	Closed      bool   `json:"closed" doc:"nobody in it makes or changes anything until it is open again"`
	// Of a clean-up: how far it is, empty of one that a cluster admin closed, what is left of it, and what ran there.
	Cleanup  string   `json:"cleanup,omitempty" doc:"of a clean-up: cleaning, settling or clean"`
	Left     string   `json:"left,omitempty" doc:"what a clean-up can't take away, once it took long"`
	Cleaned  []string `json:"cleaned,omitempty" doc:"the repositories that ran before the clean-up, to deploy again"`
	Redeploy []string `json:"redeploy,omitempty" doc:"the repositories that are still to deploy again, also once it is open"`
	// CleanedBy is kube.ByItself when no person asked for it.
	CleanedBy string `json:"cleanedBy,omitempty" doc:"of a clean-up: who asked for it; a hyphen: nobody, its owner left"`
	// The server filters by these; they are never sent.
	PersonLabel string `json:"-"`
	TeamLabel   string `json:"-"`
	SharedWith  string `json:"-"`
	// Its times as written, and those of the policy: the server sends them to who decides about them.
	OwnSleepAfter     string `json:"-"`
	OwnDeleteAfter    string `json:"-"`
	PolicySleepAfter  string `json:"-"`
	PolicyDeleteAfter string `json:"-"`
	Unread            bool   `json:"-"` // whether its deletion is announced, or its volumes, couldn't be read
}

// Environments lists what the admin can see, without what is being deleted.
func Environments(k kube.Cluster) ([]Summary, error) { return environments(k, false) }

// ServerEnvironments are the same for the page of the server, where other people can put things right.
func ServerEnvironments(k kube.Cluster) ([]Summary, error) { return environments(k, true) }

// environments words what can't expire for where it is shown.
func environments(k kube.Cluster, onServer bool) ([]Summary, error) {
	found, err := k.Environments()
	if err != nil {
		return nil, err
	}
	p, err := lifetime.ReadPolicy(k)
	if err != nil {
		return nil, err
	}
	ends, err := lifetime.Deletions(k, p, found)
	none := err != nil // no deletion is known
	list := []Summary{}
	for _, n := range found {
		if n.Metadata.DeletionTimestamp != nil {
			continue
		}
		e := Summary{Unread: none, Closed: n.Closed(), Name: n.Metadata.Name, Owner: n.Metadata.Labels[kube.OwnerLabel], Persistent: n.Metadata.Labels[kube.KeepLabel] == "true",
			PersonLabel: n.Metadata.Labels[kube.PersonLabel], TeamLabel: n.Metadata.Labels[kube.TeamLabel], SharedWith: n.Metadata.Annotations[kube.SharedAnnotation]}
		e.cleanUp(n)
		e.OwnSleepAfter, e.OwnDeleteAfter = lifetime.OwnTimes(n)
		e.PolicySleepAfter, e.PolicyDeleteAfter, _ = p.Texts()
		if times, wrong := p.Of(n); wrong == nil {
			e.SleepAfter, e.DeleteAfter = lifetime.Period(times.SleepAfter), lifetime.Period(times.DeleteAfter)
		}
		end := ends[e.Name]
		e.Created, e.LastUse, e.Goes = created(n), stamp(end.LastUse), stamp(end.Goes)
		e.CantExpire, e.NoExtend, e.Later, e.Deleting = end.Stays, end.NoExtend, end.Later, end.Deleting
		if way := end.WayOut(onServer); way != "" {
			e.CantExpire += "; " + way
		}
		if !end.At.IsZero() {
			e.DeleteAt = stamp(end.At)
			var claims struct{ Items []struct{} }
			// The server may not look into an environment that lacks its RoleBinding; that one says so when it is opened.
			if wrong := k.In(e.Name).Get(&claims, "persistentvolumeclaims"); !kube.Forbidden(wrong) {
				err, e.Unread = errors.Join(err, wrong), e.Unread || wrong != nil
			}
			e.Volumes = len(claims.Items)
		}
		list = append(list, e)
	}
	return list, err
}

// stamp is a time as the list says it; empty for none.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func created(n kube.Namespace) string {
	t, _ := time.Parse(time.RFC3339, n.Metadata.CreationTimestamp)
	return stamp(t)
}

// cleanUp takes what a clean-up notes on the Namespace.
func (e *Summary) cleanUp(n kube.Namespace) {
	notes := n.Metadata.Annotations
	for _, r := range kube.Redeploys(n) {
		e.Redeploy = append(e.Redeploy, r.Repo)
	}
	switch value := n.Metadata.Labels[kube.ClosedLabel]; value {
	case kube.Cleaning, kube.Settling, kube.Clean:
		e.Cleanup, e.Left, e.CleanedBy = value, notes[kube.LeftNote], notes[kube.CleanByNote]
		e.Cleaned = strings.FieldsFunc(notes[kube.ReposNote], func(r rune) bool { return r == ',' })
	}
}

type Workload struct {
	Name    string `json:"name"`
	Ready   int    `json:"ready"`
	Wanted  int    `json:"wanted"`
	Asleep  bool   `json:"asleep"`
	Infra   bool   `json:"infra"`
	URL     string `json:"url"`
	Repo    string `json:"repo"`
	Kind    string `json:"kind"`
	Created string `json:"created"`
	Updated string `json:"updated"`
	Queued  string `json:"queued" doc:"why it still waits"`
	Waking  bool   `json:"waking"`
	Phase   string `json:"phase" doc:"jobs and volumes"`
	Memory  string `json:"memory"`
	Laptop  string `json:"laptop" doc:"where it runs instead"`
	NoProbe string `json:"noProbe" doc:"containers of a repo's workload without a readiness probe"`

	Trouble  kube.Trouble `json:"trouble"`
	Restarts string       `json:"restarts" doc:"how often what runs now had to start again"`
	Wakes    []kube.Took  `json:"wakes"`
}

type Environment struct {
	Closed    bool                   `json:"closed" doc:"nobody in it makes or changes anything until it is open again"`
	Last      string                 `json:"last"`
	Infra     kube.Applied           `json:"infra"`
	Workloads []Workload             `json:"workloads"`
	Runs      []runs.Run             `json:"runs" doc:"what somebody ran there: Jobs with the label ploceus.dev/run; newest first, and at most five of those that ended"`
	Repos     map[string]kube.Repo   `json:"repos"`
	Deploys   map[string]Deploy      `json:"deploys"`
	Times     map[string][]kube.Took `json:"times" doc:"of the last deploys of every repo"`

	attempts map[string]kube.Attempt
	pods     []kube.Pod
	runJobs  []runs.Job
	runPods  []kube.Pod
	full     map[string]kube.Workload // by resource name
}

// Deploy is the last deploy of a repo, from whichever machine it was started.
type Deploy struct {
	State   string `json:"state"`
	Reason  string `json:"reason"`
	Infra   bool   `json:"-"` // it failed while it prepared the infra
	Applied bool   `json:"applied"`
	Commit  string `json:"commit"`
	Ref     string `json:"ref"`
	Started string `json:"started"`
	Ended   string `json:"ended"`
}

func deploysOf(k kube.Cluster, attempts map[string]kube.Attempt) map[string]Deploy {
	views, states := map[string]Deploy{}, deploy.States(k, attempts)
	for repo, a := range attempts {
		views[repo] = Deploy{states[repo], a.Reason, a.Infra, a.Applied, a.Commit, a.Ref, a.Started, a.Ended}
	}
	return views
}

// clusterObject holds what the view reads of any object in the list.
type clusterObject struct {
	Kind     string
	Metadata struct {
		Name, CreationTimestamp string
		Labels, Annotations     map[string]string
	}
	Status struct {
		ReadyReplicas, Succeeded int
		Phase                    string
		Conditions               []struct{ Type, Status, LastUpdateTime string }
	}
	Data map[string]string
	Spec struct {
		Replicas *int
		Rules    []struct {
			Host string
			HTTP struct {
				Paths []struct {
					Backend struct{ Service struct{ Name string } }
				}
			}
		}
	}
}

// Read gives one environment as a person or an agent wants to see it.
func Read(k kube.Cluster) (Environment, error) {
	shown, err := kube.Shown() // asked once for the whole view, not for every object
	if err != nil {
		return Environment{}, err
	}
	var closed bool
	var asked sync.WaitGroup
	asked.Go(func() { closed, _ = k.Closed() }) // unread: shown as open
	objects, records, err := list(k)
	asked.Wait()
	if err != nil {
		return Environment{}, err
	}
	e := Environment{Closed: closed, Workloads: []Workload{}, Repos: map[string]kube.Repo{}, Times: map[string][]kube.Took{}, full: map[string]kube.Workload{}}
	for _, raw := range records {
		e.record(raw)
	}
	urls := map[string]string{}
	for _, raw := range objects {
		e.read(raw, urls, shown)
	}
	// Whoever reads the answer counts on lists and maps, and a record may lack them or be absent.
	if e.Infra.Components == nil {
		e.Infra.Components = []string{}
	}
	if e.Infra.Workloads == nil {
		e.Infra.Workloads = map[string][]string{}
	}
	e.Deploys = deploysOf(k, e.attempts)
	for i := range e.Workloads {
		w := &e.Workloads[i]
		w.URL = urls[w.Name]
		for _, repo := range slices.Sorted(maps.Keys(e.Repos)) {
			if slices.Contains(e.Repos[repo].Resources, kube.ResourceName(w.Kind, w.Name)) {
				w.Repo, w.NoProbe = repo, strings.Join(e.full[kube.ResourceName(w.Kind, w.Name)].Unprobed(), ", ")
			}
		}
	}
	explain(k, e.Workloads, e.full, e.pods)
	e.Runs = runs.From(e.runJobs, e.runPods, time.Now())
	recoveries(k, &e)
	slices.SortFunc(e.Workloads, func(a, b Workload) int { return strings.Compare(a.Name, b.Name) })
	return e, nil
}

// list gets the objects of an environment and, at the same time, what Ploceus keeps there. Its ConfigMaps are asked by
// name: who may only read those can't list them, as that gives the ones of the applications too.
func list(k kube.Cluster) (objects, records []json.RawMessage, err error) {
	var all, kept struct{ Items []json.RawMessage }
	var wg sync.WaitGroup
	var wrong error
	wg.Go(func() {
		var out string
		out, wrong = k.Run(nil, "get", "-o", "json", "configmaps", kube.Activity, kube.InfraState, kube.ReposState, kube.DeploysState, kube.TimesState, "--ignore-not-found")
		if wrong == nil && strings.TrimSpace(out) != "" { // nothing at all when none of them is there
			wrong = json.Unmarshal([]byte(out), &kept)
		}
	})
	err = k.Get(&all, "deployments,statefulsets,jobs,pods,persistentvolumeclaims,ingresses")
	wg.Wait()
	return all.Items, kept.Items, errors.Join(err, wrong)
}

// record takes one of the ConfigMaps of Ploceus into the view.
func (e *Environment) record(raw json.RawMessage) {
	var o clusterObject
	if json.Unmarshal(raw, &o) != nil {
		return
	}
	switch o.Metadata.Name {
	case kube.Activity:
		e.Last = o.Data["last"]
	case kube.InfraState:
		_ = json.Unmarshal([]byte(o.Data[kube.InfraKey]), &e.Infra)
	case kube.DeploysState:
		e.attempts = kube.ReadAttempts(o.Data)
	case kube.TimesState:
		e.Times = kube.ReadTimes(o.Data)
	case kube.ReposState:
		for repo, record := range o.Data {
			var r kube.Repo
			if json.Unmarshal([]byte(record), &r) == nil {
				if r.Resources == nil {
					r.Resources = []string{}
				}
				e.Repos[repo] = r
			}
		}
	}
}

// read takes one object of the list into the view; urls collects the address of each service.
func (e *Environment) read(raw json.RawMessage, urls map[string]string, shown kube.Address) {
	var o clusterObject
	if json.Unmarshal(raw, &o) != nil || o.Metadata.Labels[kube.DevLabel] != "" {
		return
	}
	if o.Metadata.Labels[kube.RunLabel] != "" {
		switch o.Kind {
		case "Job", "Pod":
			e.takeRun(raw, o.Kind)
			return
		case "PersistentVolumeClaim": // what the runs of a repository keep, not what an application uses
			return
		}
	}
	switch o.Kind {
	case "Pod":
		var pod kube.Pod
		if json.Unmarshal(raw, &pod) == nil {
			e.pods = append(e.pods, pod)
		}
	case "Ingress":
		for _, rule := range o.Spec.Rules {
			for _, p := range rule.HTTP.Paths {
				if rule.Host != "" && urls[p.Backend.Service.Name] == "" {
					urls[p.Backend.Service.Name] = shown.At(rule.Host)
				}
			}
		}
	default:
		var full kube.Workload
		if o.Kind != "PersistentVolumeClaim" && json.Unmarshal(raw, &full) == nil {
			e.full[kube.ResourceName(o.Kind, o.Metadata.Name)] = full
		}
		e.Workloads = append(e.Workloads, workloadOf(o, full))
	}
}

// takeRun keeps a run's Job and its pod apart from the applications of the environment: neither of them says
// anything about an application, in its list of workloads or in what explains why those don't run.
func (e *Environment) takeRun(raw json.RawMessage, kind string) {
	if kind != "Job" {
		var p kube.Pod
		if json.Unmarshal(raw, &p) == nil {
			e.runPods = append(e.runPods, p)
		}
		return
	}
	var j runs.Job
	if json.Unmarshal(raw, &j) == nil {
		e.runJobs = append(e.runJobs, j)
	}
}

func workloadOf(o clusterObject, full kube.Workload) Workload {
	phase, updated := o.Status.Phase, o.Metadata.CreationTimestamp
	if o.Kind == "Job" {
		phase = "Running"
		if o.Status.Succeeded > 0 {
			phase = "Completed"
		}
	}
	for _, c := range o.Status.Conditions {
		if c.Type == "Progressing" && c.LastUpdateTime != "" {
			updated = c.LastUpdateTime
		}
		// Failed pods alone don't end a job: it may be trying again.
		if o.Kind == "Job" && c.Type == "Failed" && c.Status == "True" {
			phase = "Failed"
		}
	}
	memory := ""
	if o.Kind == "Deployment" || o.Kind == "StatefulSet" {
		memory = wake.DescribeMemory(full)
	}
	wanted := 1
	if o.Spec.Replicas != nil {
		wanted = *o.Spec.Replicas
	}
	ready := o.Status.ReadyReplicas
	if o.Kind == "Deployment" || o.Kind == "StatefulSet" {
		ready = full.Ready()
	}
	wakes := full.Wakes()
	if wakes == nil {
		wakes = []kube.Took{}
	}
	laptop := ""
	if by := o.Metadata.Annotations[kube.ReplacedKey]; by != "" {
		laptop = lease.DescribeSession(by)
	}
	return Workload{Name: o.Metadata.Name, Kind: o.Kind, Phase: phase, Created: o.Metadata.CreationTimestamp, Updated: updated, Ready: ready, Wanted: wanted, Memory: memory, Wakes: wakes,
		Queued: queuedReason(o.Metadata.Annotations), Waking: o.Metadata.Annotations[kube.WakingKey] != "",
		Laptop: laptop, Asleep: o.Metadata.Annotations[kube.ReplicasKey] != "" && laptop == "", Infra: o.Metadata.Annotations["meta.helm.sh/release-name"] == kube.InfraRelease}
}

// explain adds what keeps workloads from running. Events are read only when the state of the pods leaves a question.
func explain(k kube.Cluster, views []Workload, full map[string]kube.Workload, pods []kube.Pod) {
	var events struct{ Items []kube.Event }
	asked := false
	for i := range views {
		v := &views[i]
		w, known := full[kube.ResourceName(v.Kind, v.Name)]
		if !known || v.Asleep || v.Laptop != "" || v.Wanted == 0 || v.Phase == "Completed" {
			continue
		}
		v.Trouble = w.Trouble(pods, nil)
		v.Restarts = w.Restarts(pods)
		if v.Trouble.State == "" && waits(*v, w.Newest(pods)) {
			if !asked { // without them there is just less to tell
				asked = true
				_ = k.Get(&events, "events", "--field-selector=type=Warning")
			}
			v.Trouble = w.Trouble(pods, events.Items)
		}
		v.Trouble.Reason = kube.OneLine(v.Trouble.Reason, 500)
	}
}

// waits says whether something of a workload isn't ready yet. A job counts no ready replicas: its last pod tells.
func waits(v Workload, newest []kube.Pod) bool {
	notReady := slices.ContainsFunc(newest, func(p kube.Pod) bool { _, ready := p.Runs(); return !ready })
	if v.Kind == "Job" {
		return v.Phase == "Running" && (len(newest) == 0 || notReady)
	}
	return v.Ready < v.Wanted || notReady
}

const steadyAgain = time.Minute // a crash looper seems to run in between

// recoveries marks deploys that ended with an error after they were applied, while everything of them runs by now.
func recoveries(k kube.Cluster, e *Environment) {
	clock := sync.OnceValues(k.Time)
	for repo, d := range e.Deploys {
		if d.State != "failed" || !d.Applied {
			continue
		}
		since, runs := e.runsSince(repo)
		if runs && (since == "" || longAgo(clock, since)) {
			d.State = "recovered"
			e.Deploys[repo] = d
		}
	}
}

// runsSince says whether every Deployment and StatefulSet a repo applied runs, and since when one of them may still crash.
// What is gone, sleeps or is on a laptop doesn't run, and what is scaled to 0 doesn't count.
func (e *Environment) runsSince(repo string) (since string, runs bool) {
	for _, r := range e.Repos[repo].Resources {
		if !strings.HasPrefix(r, "deployment.apps/") && !strings.HasPrefix(r, "statefulset.apps/") {
			continue
		}
		i := slices.IndexFunc(e.Workloads, func(v Workload) bool { return kube.ResourceName(v.Kind, v.Name) == r })
		if i < 0 {
			return "", false
		}
		v, w := e.Workloads[i], e.full[r]
		if v.Wanted == 0 && !v.Asleep && v.Laptop == "" {
			continue
		}
		if v.Asleep || v.Laptop != "" || v.Trouble.State != "" || !deploy.Settled(w) {
			return "", false
		}
		since, runs = max(since, w.UnprovenSince(e.pods)), true
	}
	return since, runs
}

func longAgo(clock func() (time.Time, error), stamp string) bool {
	now, err := clock()
	at, wrong := time.Parse(time.RFC3339, stamp)
	return err == nil && wrong == nil && now.Sub(at) >= steadyAgain
}

func queuedReason(a map[string]string) string {
	if a[kube.QueuedKey] == "" || a[kube.ReplicasKey] == "" || a[kube.ReplacedKey] != "" {
		return ""
	}
	return a[kube.MessageKey]
}
