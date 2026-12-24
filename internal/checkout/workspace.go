package checkout

import (
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
)

// Workspace is what the web UI does with the checkouts of this machine, and the deploys it started from them.
type Workspace struct {
	exe  string // deploy and destroy run in a process of their own
	mu   sync.Mutex
	jobs []*job
}

// NewWorkspace gives a workspace that runs exe, this program, for its deploys.
func NewWorkspace(exe string) *Workspace { return &Workspace{exe: exe} }

// Catalog is that of this machine without the folders, which are nobody's business in a browser.
func (w *Workspace) Catalog() ([]api.Item, error) {
	all, err := Catalog()
	if err != nil {
		return nil, err
	}
	items := []api.Item{}
	for _, i := range all {
		items = append(items, i.Item)
	}
	return items, nil
}

// Branches are those of the checkout of a repository in the catalog.
func (w *Workspace) Branches(repo string) ([]string, error) {
	item, err := find(repo)
	if err != nil {
		return nil, err
	}
	return Branches(item.Dir), nil
}

// DeployLog is what the last deploy of a repository printed, when this machine ran it.
func (w *Workspace) DeployLog(ns, repo string) string {
	raw, err := os.ReadFile(deploy.LogFile(ns, repo))
	if err != nil {
		return ""
	}
	return string(raw)
}

// job is one deploy or removal started here.
type job struct {
	ID      int
	Repo    string
	NS      string
	Kind    string
	Running bool
	Failed  bool
	started string // by the clock of the cluster, else by ours
	mu      sync.Mutex
	log     bytes.Buffer
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.log.Write(p)
}

// Start runs one background job per repo and namespace at a time.
func (w *Workspace) Start(ns, repo, kind string, extra ...string) (string, error) {
	what := repo // a removal needs no checkout
	if kind == "deploy" {
		item, err := find(repo)
		if err != nil {
			return "", err
		}
		what = item.Dir
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, j := range w.jobs {
		j.mu.Lock()
		busy := j.Running && j.Repo == repo && j.NS == ns
		j.mu.Unlock()
		if busy {
			return "", api.Problem{Status: http.StatusConflict, Text: "this repo already has a running job here"}
		}
	}
	j := &job{ID: len(w.jobs) + 1, Repo: repo, NS: ns, Kind: kind, Running: true}
	w.jobs = append(w.jobs, j)
	args := append([]string{kind, what, "-n", ns}, extra...)
	go func() {
		if kind == "deploy" {
			j.stamp()
		}
		cmd := exec.Command(w.exe, args...)
		cmd.Stdout, cmd.Stderr = j, j
		err := cmd.Run()
		j.mu.Lock()
		j.Running, j.Failed = false, err != nil
		j.mu.Unlock()
	}()
	return strconv.Itoa(j.ID), nil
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

// Jobs are those started here, without their output.
func (w *Workspace) Jobs() []api.Job {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := []api.Job{}
	for _, j := range w.jobs {
		j.mu.Lock()
		list = append(list, api.Job{ID: strconv.Itoa(j.ID), Repo: j.Repo, NS: j.NS, Kind: j.Kind, Running: j.Running, Failed: j.Failed,
			Started: j.started, Began: bytes.Contains(j.log.Bytes(), []byte("==> "))})
		j.mu.Unlock()
	}
	return list
}

// JobLog is the output of a job from a position on.
func (w *Workspace) JobLog(id string, from int) (api.JobLog, error) {
	w.mu.Lock()
	i := slices.IndexFunc(w.jobs, func(j *job) bool { return strconv.Itoa(j.ID) == id })
	if i < 0 {
		w.mu.Unlock()
		return api.JobLog{}, api.Problem{Status: http.StatusNotFound, Text: "404 page not found"}
	}
	j := w.jobs[i]
	w.mu.Unlock()
	j.mu.Lock()
	defer j.mu.Unlock()
	text := j.log.Bytes()
	from = min(max(from, 0), len(text))
	return api.JobLog{Running: j.Running, Failed: j.Failed, Next: len(text), Text: string(text[from:])}, nil
}
