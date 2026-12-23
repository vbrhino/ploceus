package ui

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/laptop"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/wake"
)

//go:embed static
var uiFiles embed.FS

// job is one deploy started from the browser.
type job struct {
	ID      int    `json:"id"`
	Repo    string `json:"repo"`
	NS      string `json:"ns"`
	Kind    string `json:"kind"`
	Running bool   `json:"running"`
	Failed  bool   `json:"failed"`
	started string // by the clock of the cluster, else by ours
	mu      sync.Mutex
	log     bytes.Buffer
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.log.Write(p)
}

type ui struct {
	exe   string
	mu    sync.Mutex
	jobs  []*job
	ctx   context.Context
	links map[string]func() // environments this UI keeps on localhost, with how to end that
}

func Serve(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return fmt.Errorf("the UI only listens on 127.0.0.1, not %q", addr)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	u := &ui{exe: exe, ctx: ctx, links: map[string]func(){}}
	static, err := fs.Sub(uiFiles, "static")
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /api/catalog", u.catalog)
	mux.HandleFunc("GET /api/branches", u.branches)
	mux.HandleFunc("GET /api/environments", u.environments)
	mux.HandleFunc("GET /api/environments/{ns}", u.environment)
	mux.HandleFunc("GET /api/environments/{ns}/logs/{name}", func(w http.ResponseWriter, r *http.Request) {
		u.run(w, "logs", r.PathValue("name"), "-n", r.PathValue("ns"))
	})
	mux.HandleFunc("GET /api/environments/{ns}/yaml/{kind}/{name}", u.yaml)
	mux.HandleFunc("GET /api/environments/{ns}/deploylog/{repo}", u.deployLog)
	mux.HandleFunc("POST /api/environments/{ns}", u.act)
	mux.HandleFunc("GET /api/jobs", u.listJobs)
	mux.HandleFunc("GET /api/jobs/{id}", u.jobLog)
	fmt.Printf("Ploceus UI: http://%s\n", addr)
	server := &http.Server{Addr: addr, Handler: guard(addr, mux), ReadHeaderTimeout: 5 * time.Second}
	go func() { <-ctx.Done(); server.Close() }()
	err = server.ListenAndServe()
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, end := range u.links {
		end()
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// guard keeps other websites out: a fixed Host stops DNS rebinding, the custom header stops cross-site posts.
func guard(addr string, next http.Handler) http.Handler {
	_, port, _ := net.SplitHostPort(addr)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr && r.Host != "localhost:"+port {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("X-Ploceus") != "1" {
			http.Error(w, "missing header", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (u *ui) catalog(w http.ResponseWriter, _ *http.Request) {
	items, err := deploy.Catalog()
	reply(w, items, err)
}

func findItem(name string) (deploy.Item, error) {
	items, err := deploy.Catalog()
	if err != nil {
		return deploy.Item{}, err
	}
	for _, i := range items {
		if i.Name == name {
			return i, nil
		}
	}
	return deploy.Item{}, fmt.Errorf("%q is not in the catalog", name)
}

func (u *ui) branches(w http.ResponseWriter, r *http.Request) {
	item, err := findItem(r.URL.Query().Get("repo"))
	if err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, deploy.Branches(item.Dir), nil)
}

type environmentSummary struct {
	Name        string `json:"name"`
	Owner       string `json:"owner"`
	SleepAfter  string `json:"sleepAfter"`
	DeleteAfter string `json:"deleteAfter"`
	Persistent  bool   `json:"persistent"`
	DeleteAt    string `json:"deleteAt"` // only when announced
	Volumes     int    `json:"volumes"`  // counted only when announced
}

func (u *ui) environments(w http.ResponseWriter, _ *http.Request) {
	k, err := kube.Admin()
	if err != nil {
		reply(w, nil, err)
		return
	}
	found, err := k.Environments()
	if err != nil {
		reply(w, nil, err)
		return
	}
	p, err := lifetime.ReadPolicy(k)
	if err != nil {
		reply(w, nil, err)
		return
	}
	ends, err := lifetime.Deletions(k, p, found)
	list := []environmentSummary{}
	for _, n := range found {
		if n.Metadata.DeletionTimestamp != nil {
			continue
		}
		e := environmentSummary{Name: n.Metadata.Name, Owner: n.Metadata.Labels[kube.OwnerLabel], Persistent: n.Metadata.Labels[kube.KeepLabel] == "true"}
		if times, wrong := p.Of(n); wrong == nil {
			e.SleepAfter, e.DeleteAfter = lifetime.Period(times.SleepAfter), lifetime.Period(times.DeleteAfter)
		}
		if at, ok := ends[e.Name]; ok {
			e.DeleteAt = at.UTC().Format(time.RFC3339)
			var claims struct{ Items []struct{} }
			err = errors.Join(err, k.In(e.Name).Get(&claims, "persistentvolumeclaims"))
			e.Volumes = len(claims.Items)
		}
		list = append(list, e)
	}
	reply(w, list, err)
}

type workloadView struct {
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
	Queued  string `json:"queued"` // why it still waits
	Waking  bool   `json:"waking"`
	Phase   string `json:"phase"` // jobs and volumes
	Memory  string `json:"memory"`
	Laptop  string `json:"laptop"`  // where it runs instead
	NoProbe string `json:"noProbe"` // containers of a repo's workload without a readiness probe

	Trouble  kube.Trouble `json:"trouble"`
	Restarts string       `json:"restarts"` // how often what runs now had to start again
}

type environmentView struct {
	Last      string                `json:"last"`
	Infra     kube.Applied          `json:"infra"`
	Workloads []workloadView        `json:"workloads"`
	Repos     map[string]kube.Repo  `json:"repos"`
	Deploys   map[string]deployView `json:"deploys"`
	Local     localView             `json:"local"`

	attempts map[string]kube.Attempt
	pods     []kube.Pod
	full     map[string]kube.Workload // by resource name
}

// deployView is the last deploy of a repo, from whichever machine it was started.
type deployView struct {
	State   string `json:"state"`
	Reason  string `json:"reason"`
	Applied bool   `json:"applied"`
	Commit  string `json:"commit"`
	Ref     string `json:"ref"`
	Started string `json:"started"`
	Ended   string `json:"ended"`
}

func deployViews(k kube.Cluster, attempts map[string]kube.Attempt) map[string]deployView {
	views, states := map[string]deployView{}, deploy.States(k, attempts)
	for repo, a := range attempts {
		views[repo] = deployView{states[repo], a.Reason, a.Applied, a.Commit, a.Ref, a.Started, a.Ended}
	}
	return views
}

// localView says which services are on localhost, and whether this UI or a command in a terminal keeps them there.
type localView struct {
	On    bool           `json:"on"`
	Here  bool           `json:"here"`
	Ports map[string]int `json:"ports"`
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

func (u *ui) environment(w http.ResponseWriter, r *http.Request) {
	k, err := kube.Developer(r.PathValue("ns"))
	if err != nil {
		reply(w, nil, err)
		return
	}
	var all struct{ Items []json.RawMessage }
	if err := k.Get(&all, "deployments,statefulsets,jobs,pods,persistentvolumeclaims,ingresses,configmaps"); err != nil {
		reply(w, nil, err)
		return
	}
	view := environmentView{Workloads: []workloadView{}, Repos: map[string]kube.Repo{}, full: map[string]kube.Workload{}}
	urls := map[string]string{}
	for _, raw := range all.Items {
		view.read(raw, urls)
	}
	view.Deploys = deployViews(k, view.attempts)
	for i := range view.Workloads {
		w := &view.Workloads[i]
		w.URL = urls[w.Name]
		for _, repo := range slices.Sorted(maps.Keys(view.Repos)) {
			if slices.Contains(view.Repos[repo].Resources, kube.ResourceName(w.Kind, w.Name)) {
				w.Repo, w.NoProbe = repo, strings.Join(view.full[kube.ResourceName(w.Kind, w.Name)].Unprobed(), ", ")
			}
		}
	}
	explain(k, view.Workloads, view.full, view.pods)
	recoveries(k, &view)
	c := laptop.ReadConnection(k.NS)
	view.Local = localView{On: c.Alive(), Here: c.PID == os.Getpid(), Ports: c.Ports}
	slices.SortFunc(view.Workloads, func(a, b workloadView) int { return strings.Compare(a.Name, b.Name) })
	reply(w, view, nil)
}

// read takes one object of the list into the view; urls collects the address of each service.
func (view *environmentView) read(raw json.RawMessage, urls map[string]string) {
	var o clusterObject
	if json.Unmarshal(raw, &o) != nil || o.Metadata.Labels[kube.DevLabel] != "" {
		return
	}
	switch o.Kind {
	case "Pod":
		var pod kube.Pod
		if json.Unmarshal(raw, &pod) == nil {
			view.pods = append(view.pods, pod)
		}
	case "Ingress":
		for _, rule := range o.Spec.Rules {
			for _, p := range rule.HTTP.Paths {
				if rule.Host != "" && urls[p.Backend.Service.Name] == "" {
					urls[p.Backend.Service.Name] = "http://" + rule.Host + config.HTTPPort
				}
			}
		}
	case "ConfigMap":
		switch o.Metadata.Name {
		case kube.Activity:
			view.Last = o.Data["last"]
		case kube.InfraState:
			_ = json.Unmarshal([]byte(o.Data[kube.InfraKey]), &view.Infra)
		case kube.DeploysState:
			view.attempts = kube.ReadAttempts(o.Data)
		case kube.ReposState:
			for repo, record := range o.Data {
				var r kube.Repo
				if json.Unmarshal([]byte(record), &r) == nil {
					view.Repos[repo] = r
				}
			}
		}
	default:
		var full kube.Workload
		if o.Kind != "PersistentVolumeClaim" && json.Unmarshal(raw, &full) == nil {
			view.full[kube.ResourceName(o.Kind, o.Metadata.Name)] = full
		}
		view.Workloads = append(view.Workloads, viewWorkload(o, full))
	}
}

func viewWorkload(o clusterObject, full kube.Workload) workloadView {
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
	laptop := ""
	if by := o.Metadata.Annotations[kube.ReplacedKey]; by != "" {
		laptop = lease.DescribeSession(by)
	}
	return workloadView{Name: o.Metadata.Name, Kind: o.Kind, Phase: phase, Created: o.Metadata.CreationTimestamp, Updated: updated, Ready: o.Status.ReadyReplicas, Wanted: wanted, Memory: memory,
		Queued: queuedReason(o.Metadata.Annotations), Waking: o.Metadata.Annotations[kube.WakingKey] != "",
		Laptop: laptop, Asleep: o.Metadata.Annotations[kube.ReplicasKey] != "" && laptop == "", Infra: o.Metadata.Annotations["meta.helm.sh/release-name"] == kube.InfraRelease}
}

// explain adds what keeps workloads from running. Events are read only when the state of the pods leaves a question.
func explain(k kube.Cluster, views []workloadView, full map[string]kube.Workload, pods []kube.Pod) {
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
func waits(v workloadView, newest []kube.Pod) bool {
	notReady := slices.ContainsFunc(newest, func(p kube.Pod) bool { _, ready := p.Runs(); return !ready })
	if v.Kind == "Job" {
		return v.Phase == "Running" && (len(newest) == 0 || notReady)
	}
	return v.Ready < v.Wanted || notReady
}

const steadyAgain = time.Minute // a crash looper seems to run in between

// recoveries marks deploys that ended with an error after they were applied, while everything of them runs by now.
func recoveries(k kube.Cluster, view *environmentView) {
	clock := sync.OnceValues(k.Time)
	for repo, d := range view.Deploys {
		if d.State != "failed" || !d.Applied {
			continue
		}
		since, runs := view.runsSince(repo)
		if runs && (since == "" || longAgo(clock, since)) {
			d.State = "recovered"
			view.Deploys[repo] = d
		}
	}
}

// runsSince says whether every Deployment and StatefulSet a repo applied runs, and since when one of them may still crash.
// What is gone, sleeps or is on a laptop doesn't run, and what is scaled to 0 doesn't count.
func (view *environmentView) runsSince(repo string) (since string, runs bool) {
	for _, r := range view.Repos[repo].Resources {
		if !strings.HasPrefix(r, "deployment.apps/") && !strings.HasPrefix(r, "statefulset.apps/") {
			continue
		}
		i := slices.IndexFunc(view.Workloads, func(v workloadView) bool { return kube.ResourceName(v.Kind, v.Name) == r })
		if i < 0 {
			return "", false
		}
		v, w := view.Workloads[i], view.full[r]
		if v.Wanted == 0 && !v.Asleep && v.Laptop == "" {
			continue
		}
		if v.Asleep || v.Laptop != "" || v.Trouble.State != "" || !deploy.Settled(w) {
			return "", false
		}
		since, runs = max(since, w.UnprovenSince(view.pods)), true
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

// yaml shows one resource; the allowlist keeps secrets out of the browser.
func (u *ui) yaml(w http.ResponseWriter, r *http.Request) {
	kind, name := r.PathValue("kind"), r.PathValue("name")
	k, err := kube.Developer(r.PathValue("ns"))
	if err != nil || !kube.NamePattern.MatchString(name) && len(name) < 40 ||
		!slices.Contains([]string{"Deployment", "StatefulSet", "Job", "PersistentVolumeClaim"}, kind) || strings.HasPrefix(name, "-") {
		http.Error(w, "unknown resource", http.StatusBadRequest)
		return
	}
	text, err := k.Run(nil, "get", kube.ResourceName(kind, name), "-o", "yaml")
	reply(w, map[string]string{"output": text}, err)
}

// deployLog returns the last deploy of a repo, also when it was started from the command line.
func (u *ui) deployLog(w http.ResponseWriter, r *http.Request) {
	if !kube.NamePattern.MatchString(r.PathValue("ns")) {
		http.Error(w, "unknown namespace", http.StatusBadRequest)
		return
	}
	raw, err := os.ReadFile(deploy.LogFile(r.PathValue("ns"), r.PathValue("repo")))
	if err != nil {
		raw = nil
	}
	reply(w, map[string]string{"output": string(raw)}, nil)
}

func (u *ui) act(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("ns")
	var in struct {
		Action, Owner, Repo, Ref, Confirm, Workload string
	}
	if !kube.NamePattern.MatchString(ns) || json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	switch in.Action {
	case "create":
		if !kube.NamePattern.MatchString(in.Owner) {
			http.Error(w, "invalid owner", http.StatusBadRequest)
			return
		}
		u.run(w, "env", "create", ns, "--owner", in.Owner)
	case "persist":
		u.run(w, "env", "persist", ns)
	case "unpersist":
		u.run(w, "env", "persist", ns, "--off")
	case "extend":
		u.run(w, "env", "extend", ns)
	case "sleep":
		u.run(w, "sleep", "-n", ns)
	case "wake":
		args := []string{"wake", "-n", ns, "--no-wait"}
		if in.Repo != "" && !strings.HasPrefix(in.Repo, "-") {
			args = append(args, in.Repo)
		}
		u.run(w, args...)
	case "connect", "disconnect":
		reply(w, map[string]string{}, u.link(ns, in.Action == "connect"))
	case "restart":
		if !kube.NamePattern.MatchString(in.Workload) {
			http.Error(w, "invalid workload", http.StatusBadRequest)
			return
		}
		u.run(w, "restart", in.Workload, "-n", ns)
	case "destroy":
		if in.Confirm != in.Repo || strings.HasPrefix(in.Repo, "-") {
			http.Error(w, "confirm the repo to destroy", http.StatusBadRequest)
			return
		}
		u.start(w, ns, in.Repo, "destroy", "destroy", in.Repo, "-n", ns)
	case "delete":
		if in.Confirm != ns {
			http.Error(w, "type the name of the environment to confirm", http.StatusBadRequest)
			return
		}
		u.mu.Lock()
		linked := u.links[ns] != nil
		u.mu.Unlock()
		if linked {
			_ = u.link(ns, false)
		}
		u.run(w, "env", "delete", ns, "--yes")
	case "deploy":
		u.deploy(w, ns, in.Repo, in.Ref)
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
	}
}

// link puts an environment on localhost for as long as the UI runs, or ends that. Services that sleep follow once awake.
func (u *ui) link(ns string, on bool) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	end := u.links[ns]
	if !on {
		if end == nil {
			return errors.New("this connection was made in a terminal; end it there with Ctrl-C")
		}
		delete(u.links, ns)
		end()
		return nil
	}
	if end != nil {
		return nil
	}
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if _, err := wake.Request(k, ""); err != nil {
		return err
	}
	if laptop.ReadConnection(ns).Alive() {
		return nil
	}
	_, end, err = laptop.Open(k, u.ctx, os.Stderr, nil)
	if err == nil {
		u.links[ns] = end
	}
	return err
}

func (u *ui) run(w http.ResponseWriter, args ...string) {
	out, err := exec.Command(u.exe, args...).CombinedOutput()
	if err != nil {
		http.Error(w, string(out), http.StatusBadGateway)
		return
	}
	reply(w, map[string]string{"output": string(out)}, nil)
}

func (u *ui) deploy(w http.ResponseWriter, ns, repo, ref string) {
	item, err := findItem(repo)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if item.Blocker != "" {
		http.Error(w, item.Blocker, http.StatusConflict)
		return
	}
	args := []string{"deploy", item.Dir, "-n", ns}
	if ref != "" {
		if !slices.Contains(deploy.Branches(item.Dir), ref) {
			http.Error(w, "unknown branch", http.StatusBadRequest)
			return
		}
		args = append(args, "--ref", ref)
	}
	u.start(w, ns, repo, "deploy", args...)
}

// start runs one background job per repo and namespace at a time.
func (u *ui) start(w http.ResponseWriter, ns, repo, kind string, args ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, j := range u.jobs {
		j.mu.Lock()
		busy := j.Running && j.Repo == repo && j.NS == ns
		j.mu.Unlock()
		if busy {
			http.Error(w, "this repo already has a running job here", http.StatusConflict)
			return
		}
	}
	j := &job{ID: len(u.jobs) + 1, Repo: repo, NS: ns, Kind: kind, Running: true}
	u.jobs = append(u.jobs, j)
	go func() {
		if kind == "deploy" {
			j.stamp()
		}
		cmd := exec.Command(u.exe, args...)
		cmd.Stdout, cmd.Stderr = j, j
		err := cmd.Run()
		j.mu.Lock()
		j.Running, j.Failed = false, err != nil
		j.mu.Unlock()
	}()
	reply(w, map[string]int{"id": j.ID}, nil)
}

// stamp notes when the job started, to compare with the start of the deploy the environment remembers. Without the
// cluster our own clock does, which can't differ much from that of a cluster on this machine: a later deploy still wins.
func (j *job) stamp() {
	now := time.Now()
	if k, err := kube.Developer(j.NS); err == nil {
		if theirs, err := k.Time(); err == nil {
			now = theirs
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	// The deploy derives its start from a clock of whole seconds and one call to the cluster, so it can come out early.
	j.started = now.Add(-5 * time.Second).UTC().Format(time.RFC3339)
}

func (u *ui) listJobs(w http.ResponseWriter, _ *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	list := []map[string]any{}
	for _, j := range u.jobs {
		j.mu.Lock()
		list = append(list, map[string]any{"id": j.ID, "repo": j.Repo, "ns": j.NS, "kind": j.Kind, "running": j.Running, "failed": j.Failed, "started": j.started,
			"began": bytes.Contains(j.log.Bytes(), []byte("==> "))}) // from there on the environment knows it
		j.mu.Unlock()
	}
	reply(w, list, nil)
}

func (u *ui) jobLog(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	from, _ := strconv.Atoi(r.URL.Query().Get("from"))
	u.mu.Lock()
	if id < 1 || id > len(u.jobs) {
		u.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	j := u.jobs[id-1]
	u.mu.Unlock()
	j.mu.Lock()
	defer j.mu.Unlock()
	text := j.log.Bytes()
	from = min(max(from, 0), len(text))
	reply(w, map[string]any{"running": j.Running, "failed": j.Failed, "next": len(text), "text": string(text[from:])}, nil)
}
