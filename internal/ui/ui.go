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

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/laptop"
	"github.com/vbrhino/ploceus/internal/view"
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

// localView says which services are on localhost, and whether this UI or a command in a terminal keeps them there.
type localView struct {
	On    bool           `json:"on"`
	Here  bool           `json:"here"`
	Ports map[string]int `json:"ports"`
}

func (u *ui) environments(w http.ResponseWriter, _ *http.Request) {
	k, err := kube.Admin()
	if err != nil {
		reply(w, nil, err)
		return
	}
	list, err := view.Environments(k)
	reply(w, list, err)
}

func (u *ui) environment(w http.ResponseWriter, r *http.Request) {
	k, err := kube.Developer(r.PathValue("ns"))
	if err != nil {
		reply(w, nil, err)
		return
	}
	e, err := view.Read(k)
	c := laptop.ReadConnection(k.NS)
	reply(w, struct {
		view.Environment
		Local localView `json:"local"`
	}{e, localView{On: c.Alive(), Here: c.PID == os.Getpid(), Ports: c.Ports}}, err)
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
