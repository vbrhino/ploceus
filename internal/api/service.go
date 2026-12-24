package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/laptop"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/view"
	"github.com/vbrhino/ploceus/internal/wake"
)

// Service does what the routes ask, and holds what lasts longer than one request.
type Service struct {
	exe   string // deploy and destroy run in a process of their own
	ctx   context.Context
	mu    sync.Mutex
	jobs  []*job
	links map[string]func() // environments kept on localhost, with how to end that
}

// New gives a service whose connections to environments live as long as ctx. Close ends them.
func New(ctx context.Context, exe string) *Service {
	return &Service{exe: exe, ctx: ctx, links: map[string]func(){}}
}

func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, end := range s.links {
		end()
	}
}

// Routes is every path of the API.
func (s *Service) Routes() []Route {
	const environment = "/api/environments/{ns}"
	get := func(path, about string) Route { return Route{Method: http.MethodGet, Path: path, About: about} }
	post := func(action, about string) Route {
		return Route{Method: http.MethodPost, Path: environment, Action: action, About: about, Changes: true}
	}
	onLaptop := func(r Route) Route { r.Laptop = true; return r }
	return []Route{
		route(get("/api/catalog", "Repositories that can be deployed"), s.catalog),
		route(onLaptop(get("/api/branches", "Branches of a repository")), s.branches),
		route(get("/api/environments", "All environments"), s.environments),
		route(get(environment, "What runs in an environment, and whether it is on localhost"), s.environment),
		route(get(environment+"/logs/{name}", "Last log lines of a workload"), s.logs),
		route(get(environment+"/yaml/{kind}/{name}", "YAML of a workload or a volume, never of a secret"), s.yaml),
		route(get(environment+"/deploylog/{repo}", "Output of the last deploy of a repository on this machine"), s.deployLog),
		route(post("create", "Create the environment"), s.create),
		route(post("persist", "Never sleep or delete it"), s.persist(true)),
		route(post("unpersist", "Let it sleep and be deleted again"), s.persist(false)),
		route(post("extend", "Call off an announced deletion"), s.extend),
		route(post("sleep", "Stop everything; volumes stay"), s.sleep),
		route(post("wake", "Queue what sleeps to start"), s.wake),
		route(post("restart", "Restart a workload"), s.restart),
		route(onLaptop(post("connect", "Put every service on localhost")), s.link(true)),
		route(onLaptop(post("disconnect", "Take its services off localhost again")), s.link(false)),
		route(onLaptop(post("deploy", "Deploy a repository; without ref the working copy. Answers with the job")), s.deploy),
		route(onLaptop(post("destroy", "Remove a repository and the infra only it needed; confirm repeats its name. Answers with the job")), s.destroy),
		route(post("delete", "Delete the environment; confirm repeats its name"), s.remove),
		route(get("/api/jobs", "Deploys and removals started here"), s.listJobs),
		route(get("/api/jobs/{id}", "Output of one job from a position on"), s.jobLog),
	}
}

// None is the input of a route that asks for nothing.
type None struct{}

type inRepo struct {
	Repo string `query:"repo" json:"-"`
}

type inEnvironment struct {
	NS string `path:"ns" json:"-"`
}

type inLogs struct {
	inEnvironment
	Name string `path:"name" json:"-"`
}

type inYAML struct {
	inEnvironment
	Kind string `path:"kind" json:"-"`
	Name string `path:"name" json:"-"`
}

type inDeployLog struct {
	inEnvironment
	Repo string `path:"repo" json:"-"`
}

type inCreate struct {
	inEnvironment
	Owner string `json:"owner"`
}

type inWake struct {
	inEnvironment
	Repo string `json:"repo,omitempty"`
}

type inRestart struct {
	inEnvironment
	Workload string `json:"workload"`
}

type inDeploy struct {
	inEnvironment
	Repo string `json:"repo"`
	Ref  string `json:"ref,omitempty"`
}

type inDestroy struct {
	inEnvironment
	Repo    string `json:"repo"`
	Confirm string `json:"confirm"`
}

type inDelete struct {
	inEnvironment
	Confirm string `json:"confirm"`
}

type inJob struct {
	ID   int `path:"id" json:"-"`
	From int `query:"from" json:"-"`
}

// Environment is an environment as the page shows it.
type Environment struct {
	view.Environment
	Local Local `json:"local"`
}

// Local says which services are on localhost, and whether this UI or a command in a terminal keeps them there.
type Local struct {
	On    bool           `json:"on"`
	Here  bool           `json:"here"`
	Ports map[string]int `json:"ports"`
}

// Output is what the command line would print.
type Output struct {
	Output string `json:"output"`
}

// Started names the job that does the work.
type Started struct {
	ID int `json:"id"`
}

// Empty is the answer that has nothing to tell.
type Empty struct{}

func (s *Service) catalog(context.Context, None) ([]deploy.Item, error) { return deploy.Catalog() }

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

func (s *Service) branches(_ context.Context, in inRepo) ([]string, error) {
	item, err := findItem(in.Repo)
	if err != nil {
		return nil, err
	}
	return deploy.Branches(item.Dir), nil
}

func (s *Service) environments(context.Context, None) ([]view.Summary, error) {
	k, err := kube.Admin()
	if err != nil {
		return nil, err
	}
	return view.Environments(k)
}

func (s *Service) environment(_ context.Context, in inEnvironment) (Environment, error) {
	k, err := kube.Developer(in.NS)
	if err != nil {
		return Environment{}, err
	}
	e, err := view.Read(k)
	c := laptop.ReadConnection(k.NS)
	return Environment{e, Local{On: c.Alive(), Here: c.PID == os.Getpid(), Ports: c.Ports}}, err
}

func (s *Service) logs(_ context.Context, in inLogs) (Output, error) {
	return output(func(out io.Writer) error {
		k, err := kube.Developer(in.NS)
		if err != nil {
			return err
		}
		return k.PrintLogs(out, in.Name)
	})
}

// yaml shows one resource; the allowlist keeps secrets out of the browser.
func (s *Service) yaml(_ context.Context, in inYAML) (Output, error) {
	k, err := kube.Developer(in.NS)
	if err != nil || !kube.NamePattern.MatchString(in.Name) && len(in.Name) < 40 ||
		!slices.Contains([]string{"Deployment", "StatefulSet", "Job", "PersistentVolumeClaim"}, in.Kind) || strings.HasPrefix(in.Name, "-") {
		return Output{}, Problem{http.StatusBadRequest, "unknown resource"}
	}
	text, err := k.Run(nil, "get", kube.ResourceName(in.Kind, in.Name), "-o", "yaml")
	return Output{text}, err
}

// deployLog returns the last deploy of a repo, also when it was started from the command line.
func (s *Service) deployLog(_ context.Context, in inDeployLog) (Output, error) {
	if !kube.NamePattern.MatchString(in.NS) {
		return Output{}, Problem{http.StatusBadRequest, "unknown namespace"}
	}
	raw, err := os.ReadFile(deploy.LogFile(in.NS, in.Repo))
	if err != nil {
		raw = nil
	}
	return Output{string(raw)}, nil
}

// output runs what a command does and keeps what it prints, also in front of its error.
func output(do func(io.Writer) error) (Output, error) {
	var out bytes.Buffer
	if err := do(&out); err != nil {
		return Output{}, errors.New(out.String() + err.Error())
	}
	return Output{out.String()}, nil
}

func (s *Service) create(_ context.Context, in inCreate) (Output, error) {
	if !kube.NamePattern.MatchString(in.Owner) {
		return Output{}, Problem{http.StatusBadRequest, "invalid owner"}
	}
	return output(func(out io.Writer) error { return lifetime.Create(out, in.NS, in.Owner, nil) })
}

func (s *Service) persist(on bool) func(context.Context, inEnvironment) (Output, error) {
	return func(_ context.Context, in inEnvironment) (Output, error) {
		return output(func(out io.Writer) error { return lifetime.Persist(out, in.NS, on) })
	}
}

func (s *Service) extend(_ context.Context, in inEnvironment) (Output, error) {
	return output(func(out io.Writer) error { return lifetime.Extend(out, in.NS) })
}

func (s *Service) sleep(_ context.Context, in inEnvironment) (Output, error) {
	return output(func(out io.Writer) error {
		k, err := kube.Developer(in.NS)
		if err != nil {
			return err
		}
		return lifetime.PutToSleep(out, k)
	})
}

func (s *Service) wake(_ context.Context, in inWake) (Output, error) {
	return output(func(out io.Writer) error {
		k, err := kube.Developer(in.NS)
		if err != nil {
			return err
		}
		return wake.Queue(out, k, in.Repo)
	})
}

func (s *Service) restart(_ context.Context, in inRestart) (Output, error) {
	if !kube.NamePattern.MatchString(in.Workload) {
		return Output{}, Problem{http.StatusBadRequest, "invalid workload"}
	}
	return output(func(out io.Writer) error { return deploy.Restart(out, in.Workload, in.NS) })
}

// link puts an environment on localhost for as long as the UI runs, or ends that. Services that sleep follow once awake.
func (s *Service) link(on bool) func(context.Context, inEnvironment) (Empty, error) {
	return func(_ context.Context, in inEnvironment) (Empty, error) { return Empty{}, s.connect(in.NS, on) }
}

func (s *Service) connect(ns string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := s.links[ns]
	if !on {
		if end == nil {
			return errors.New("this connection was made in a terminal; end it there with Ctrl-C")
		}
		delete(s.links, ns)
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
	_, end, err = laptop.Open(k, s.ctx, os.Stderr, nil)
	if err == nil {
		s.links[ns] = end
	}
	return err
}

func (s *Service) remove(_ context.Context, in inDelete) (Output, error) {
	if in.Confirm != in.NS {
		return Output{}, Problem{http.StatusBadRequest, "type the name of the environment to confirm"}
	}
	s.mu.Lock()
	linked := s.links[in.NS] != nil
	s.mu.Unlock()
	if linked {
		_ = s.connect(in.NS, false)
	}
	return output(func(out io.Writer) error { return lifetime.Delete(out, in.NS, true) })
}

func (s *Service) destroy(_ context.Context, in inDestroy) (Started, error) {
	if in.Confirm != in.Repo || strings.HasPrefix(in.Repo, "-") {
		return Started{}, Problem{http.StatusBadRequest, "confirm the repo to destroy"}
	}
	return s.start(in.NS, in.Repo, "destroy", "destroy", in.Repo, "-n", in.NS)
}

func (s *Service) deploy(_ context.Context, in inDeploy) (Started, error) {
	item, err := findItem(in.Repo)
	if err != nil {
		return Started{}, Problem{http.StatusNotFound, err.Error()}
	}
	if item.Blocker != "" {
		return Started{}, Problem{http.StatusConflict, item.Blocker}
	}
	args := []string{"deploy", item.Dir, "-n", in.NS}
	if in.Ref != "" {
		if !slices.Contains(deploy.Branches(item.Dir), in.Ref) {
			return Started{}, Problem{http.StatusBadRequest, "unknown branch"}
		}
		args = append(args, "--ref", in.Ref)
	}
	return s.start(in.NS, in.Repo, "deploy", args...)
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

// start runs one background job per repo and namespace at a time.
func (s *Service) start(ns, repo, kind string, args ...string) (Started, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		j.mu.Lock()
		busy := j.Running && j.Repo == repo && j.NS == ns
		j.mu.Unlock()
		if busy {
			return Started{}, Problem{http.StatusConflict, "this repo already has a running job here"}
		}
	}
	j := &job{ID: len(s.jobs) + 1, Repo: repo, NS: ns, Kind: kind, Running: true}
	s.jobs = append(s.jobs, j)
	go func() {
		if kind == "deploy" {
			j.stamp()
		}
		cmd := exec.Command(s.exe, args...)
		cmd.Stdout, cmd.Stderr = j, j
		err := cmd.Run()
		j.mu.Lock()
		j.Running, j.Failed = false, err != nil
		j.mu.Unlock()
	}()
	return Started{j.ID}, nil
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

// Job is one deploy or removal, without its output.
type Job struct {
	ID      int    `json:"id"`
	Repo    string `json:"repo"`
	NS      string `json:"ns"`
	Kind    string `json:"kind" enum:"deploy,destroy"`
	Running bool   `json:"running"`
	Failed  bool   `json:"failed"`
	Started string `json:"started" doc:"only of a deploy"`
	Began   bool   `json:"began" doc:"the deploy got far enough for the environment to remember it"`
}

// JobLog is the output of a job from a position on.
type JobLog struct {
	Running bool   `json:"running"`
	Failed  bool   `json:"failed"`
	Next    int    `json:"next" doc:"give this as from"`
	Text    string `json:"text"`
}

func (s *Service) listJobs(context.Context, None) ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := []Job{}
	for _, j := range s.jobs {
		j.mu.Lock()
		list = append(list, Job{ID: j.ID, Repo: j.Repo, NS: j.NS, Kind: j.Kind, Running: j.Running, Failed: j.Failed, Started: j.started,
			Began: bytes.Contains(j.log.Bytes(), []byte("==> "))})
		j.mu.Unlock()
	}
	return list, nil
}

func (s *Service) jobLog(_ context.Context, in inJob) (JobLog, error) {
	s.mu.Lock()
	if in.ID < 1 || in.ID > len(s.jobs) {
		s.mu.Unlock()
		return JobLog{}, Problem{http.StatusNotFound, "404 page not found"}
	}
	j := s.jobs[in.ID-1]
	s.mu.Unlock()
	j.mu.Lock()
	defer j.mu.Unlock()
	text := j.log.Bytes()
	from := min(max(in.From, 0), len(text))
	return JobLog{Running: j.Running, Failed: j.Failed, Next: len(text), Text: string(text[from:])}, nil
}
