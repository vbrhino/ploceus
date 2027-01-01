package mcp

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vbrhino/ploceus/internal/checkout"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/view"
	"github.com/vbrhino/ploceus/internal/wake"
)

const (
	maxItems = 50     // of a list in one answer
	maxText  = 20_000 // bytes of outside text in one answer
)

type inEnvironment struct {
	Namespace string `json:"namespace" doc:"name of the environment"`
}

type inDir struct {
	Dir string `json:"dir" doc:"absolute path of the checkout"`
}

type inCatalog struct {
	Search string `json:"search,omitempty" doc:"part of a name"`
}

type nothing struct{}

type catalogAnswer struct {
	Repositories []repository `json:"repositories"`
	More         int          `json:"more" doc:"how many are left out; use search"`
}

type repository struct {
	Name        string  `json:"name"`
	Dir         string  `json:"dir"`
	Description outside `json:"description,omitempty"`
	Blocker     outside `json:"blocker,omitempty" doc:"why it can't be deployed"`
}

type checkAnswer struct {
	Valid  bool      `json:"valid"`
	Issues []outside `json:"issues"`
	More   int       `json:"more" doc:"problems left out; ploceus check shows all of them"`
}

type environmentsAnswer struct {
	Environments []environment `json:"environments"`
	More         int           `json:"more" doc:"environments left out; ploceus env list shows all of them"`
}

type environment struct {
	Name       string `json:"name"`
	Owner      string `json:"owner"`
	Persistent bool   `json:"persistent" doc:"never sleeps and is never deleted"`
	DeleteAt   string `json:"delete_at" doc:"empty unless announced"`
	CantExpire string `json:"cant_expire,omitempty" doc:"why it is never deleted by itself, although nobody decided that"`
}

type statusAnswer struct {
	Infra        infra      `json:"infra"`
	Repositories []deployed `json:"repositories"`
	Workloads    []workload `json:"workloads"`
	Runs         []runEntry `json:"runs" doc:"builds and tests run there, newest first, with at most five of those that ended"`
	More         int        `json:"more" doc:"entries of the three lists left out; ploceus status shows all but the jobs that aren't runs, kubectl get jobs -n <namespace> shows those, with KUBECONFIG set to the file of ploceus env create or the one ploceus login prints"`
}

type infra struct {
	Version    string   `json:"version"`
	Components []string `json:"components"`
	Shared     []string `json:"shared" doc:"run once for every environment"`
}

type deployed struct {
	Name   string  `json:"name"`
	Ref    outside `json:"ref,omitempty"`
	Commit string  `json:"commit"`
	At     string  `json:"at"`
}

type workload struct {
	Name       string  `json:"name"`
	Kind       string  `json:"kind"`
	State      string  `json:"state" enum:"running,starting,queued,asleep,off,on_laptop,completed,failed"`
	Ready      int     `json:"ready"`
	Wanted     int     `json:"wanted"`
	Repository string  `json:"repository" doc:"empty for infra"`
	URL        string  `json:"url"`
	Detail     outside `json:"detail,omitempty"`
}

type inEvents struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload,omitempty" doc:"only of this workload and its pods"`
}

type eventsAnswer struct {
	Events []event `json:"events"`
	More   int     `json:"more"`
}

type event struct {
	At      string  `json:"at"`
	Warning bool    `json:"warning"`
	Object  outside `json:"object"` // an event can name anything here; the cluster doesn't check it
	Count   int     `json:"count"`
	Text    outside `json:"text"`
}

type inLogs struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload" doc:"name of a workload, or the id of a run"`
	Lines     int    `json:"lines,omitempty" doc:"per container; default 100, at most 500"`
}

type logsAnswer struct {
	Log outside `json:"log"`
	Cut bool    `json:"cut" doc:"older lines were left out for size"`
}

type inWorkload struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
}

type inWake struct {
	Namespace  string `json:"namespace"`
	Repository string `json:"repository,omitempty" doc:"only this one and the infra it needs"`
}

type changedAnswer struct {
	Workloads int `json:"workloads" doc:"how many this call changed"`
}

type sleepAnswer struct {
	Workloads int  `json:"workloads" doc:"how many this call changed"`
	Runs      *int `json:"runs,omitempty" doc:"builds and tests that go on there; left out when they can't be read"`
}

type restartAnswer struct {
	Restarted string `json:"restarted"`
}

func (s *server) allTools() []tool {
	return []tool{
		define("catalog", "Repositories that can be deployed, and where their checkout is", reads, catalog),
		define("check", "Is the ploceus.yaml of a checkout valid?", reads, check),
		define("environments", "All environments. Only a person can create or delete one", reads, environments),
		define("status", "What runs in an environment, at which address, and from which commit; and the builds and tests that run or ran there", reads, status),
		define("compare_environments", "What differs between two environments: commits, infra, workloads and which variables, never their values", reads, compareEnvironments),
		define("explain", "Why something in an environment doesn't run: the causes in order, with what to do and the telling log lines. Ask this first when a deploy fails", reads, explained),
		define("events", "What Kubernetes reports about an environment, newest first", reads, events),
		define("logs", "Last log lines of a workload, of all its pods; of a run by its id, of its command alone", reads, logs),
		define("deploy", "Build a checkout and roll it out. Answers at once with an id; use follow. Runs the commands in its ploceus.yaml on this machine", renewed, s.deploy),
		defineWaiting("follow", "Wait for a deploy: answers when it ends, or after wait seconds with the new output", reads, s.follow),
		define("cancel", "End a deploy after the step it is in. What it already applied stays", stops, s.cancel),
		define("restart", "Restart a workload. This counts as use: idle time starts again and an announced deletion is called off", renewed, restart),
		define("wake", "Queue what sleeps in an environment to start; status shows the progress. This counts as use: idle time starts again and an announced deletion is called off", adds, wakeUp),
		define("exec", "Run a command, such as a build or test, in a pod of an environment, with the working copy of a checkout. The command reaches what every pod there reaches. Answers at once with an id; use exec_follow. The run goes on when this server ends; status has its id. A flag that the output names, such as --image, is the field of that name; --include has none", renewed, s.exec),
		defineWaiting("exec_follow", "Wait for a build or test: answers when it ends, or after wait seconds. While it goes on the log of the command isn't in the answer; logs with the id in run gives its last lines. After goes_on, unknown or partial, the id in run with its namespace follows it again", adds, s.execFollow),
		define("exec_stop", "Stop a build or test that runs in an environment, by its id from status or from exec. What it wrote stays in logs while its pod is there", stops, s.execStop),
		define("sleep", "Stop everything in an environment. Volumes stay; wake brings it back. Builds and tests that run there go on; runs says how many", stops, sleep),
	}
}

func open(ns string) (kube.Cluster, error) {
	if !kube.EnvironmentName(ns) {
		return kube.Cluster{}, refusal(fmt.Sprintf("invalid namespace %q; environments lists them", ns))
	}
	k, err := kube.Developer(ns)
	if errors.Is(err, os.ErrNotExist) {
		if there, err := kube.Elsewhere(); err != nil {
			return k, err
		} else if there {
			return k, refusal(fmt.Sprintf("no credentials for %q on this machine; environments lists what exists. A person signs in with: ploceus login <address of the server>, and creates and changes environments on the page of the server", ns))
		}
		return k, refusal(fmt.Sprintf("no credentials for %q on this machine; environments lists what exists. A person signs in with: ploceus login; for an environment without a person, a person creates one with: ploceus env create %s --owner <who>", ns, ns))
	}
	k.Steady = true // a cluster that doesn't answer must not hold a call for ever
	return k, err
}

func catalog(in inCatalog) (catalogAnswer, error) {
	items, err := checkout.Catalog()
	a := catalogAnswer{Repositories: []repository{}}
	for _, i := range items {
		if strings.Contains(strings.ToLower(i.Name), strings.ToLower(in.Search)) {
			a.Repositories = append(a.Repositories, repository{i.Name, i.Dir, short(i.Description), short(i.Blocker)})
		}
	}
	a.Repositories, a.More = first(a.Repositories)
	var file *os.PathError
	if errors.Is(err, os.ErrNotExist) && errors.As(err, &file) {
		err = refusal(fmt.Sprintf("there is no catalog %s; create the file, or correct catalogs in the settings and start this server again", file.Path))
	}
	return a, err
}

func check(in inDir) (checkAnswer, error) {
	if !filepath.IsAbs(in.Dir) {
		return checkAnswer{}, refusal("dir must be an absolute path; catalog lists the checkouts")
	}
	issues, err := deploy.Issues(in.Dir)
	if err != nil {
		next := "fix the file and check again"
		if strings.HasPrefix(err.Error(), "no ploceus.yaml") {
			next = "catalog lists the checkouts"
		}
		return checkAnswer{}, advised{err, next}
	}
	a := checkAnswer{Valid: len(issues) == 0, Issues: []outside{}}
	for _, i := range issues {
		a.Issues = append(a.Issues, short(i))
	}
	a.Issues, a.More = first(a.Issues)
	return a, err
}

func environments(nothing) (environmentsAnswer, error) {
	a := environmentsAnswer{Environments: []environment{}}
	k, err := kube.Admin()
	if errors.Is(err, os.ErrNotExist) {
		return a, refusal("no admin credentials on this machine, so the environments can't be listed; ask a person for the name of yours and use status")
	}
	if err != nil {
		return a, err
	}
	k.Steady = true
	all, err := view.Environments(k)
	for _, e := range all {
		a.Environments = append(a.Environments, environment{e.Name, e.Owner, e.Persistent, e.DeleteAt, e.CantExpire})
	}
	a.Environments, a.More = first(a.Environments)
	return a, err
}

func status(in inEnvironment) (statusAnswer, error) {
	k, err := open(in.Namespace)
	if err != nil {
		return statusAnswer{}, err
	}
	e, err := view.Read(k)
	if err != nil {
		return statusAnswer{}, err
	}
	a := statusAnswer{Infra: infra{e.Infra.Version, orEmpty(e.Infra.Components), orEmpty(e.Infra.Shared)}, Repositories: []deployed{}, Workloads: []workload{}, Runs: runEntries(e.Runs)}
	for name, r := range e.Repos {
		a.Repositories = append(a.Repositories, deployed{name, short(r.Ref), r.Commit, r.At})
	}
	slices.SortFunc(a.Repositories, func(x, y deployed) int { return strings.Compare(x.Name, y.Name) })
	for _, w := range e.Workloads {
		if w.Kind != "PersistentVolumeClaim" {
			state, detail := stateOf(w)
			a.Workloads = append(a.Workloads, workload{w.Name, w.Kind, state, w.Ready, w.Wanted, w.Repo, w.URL, short(detail)})
		}
	}
	// Each list is cut on its own, after the sort, so that the same entries come in every answer; view.Read has the
	// workloads in name order.
	repos, moreRepos := first(a.Repositories)
	works, moreWorks := first(a.Workloads)
	ran, moreRan := first(a.Runs)
	a.Repositories, a.Workloads, a.Runs, a.More = repos, works, ran, moreRepos+moreWorks+moreRan
	return a, nil
}

// stateOf puts the most telling fact first: a replaced service has no replicas either, but it doesn't sleep.
func stateOf(w view.Workload) (state, detail string) {
	switch {
	case w.Laptop != "":
		return "on_laptop", w.Laptop
	case w.Kind == "Job" && w.Phase != "Running":
		return strings.ToLower(w.Phase), "" // completed or failed
	case w.Kind == "Job":
		return "running", ""
	case w.Queued != "":
		return "queued", w.Queued
	case w.Asleep:
		return "asleep", ""
	case w.Wanted == 0:
		return "off", ""
	case w.Ready < w.Wanted:
		return "starting", ""
	}
	return "running", ""
}

func events(in inEvents) (eventsAnswer, error) {
	k, err := open(in.Namespace)
	if err != nil {
		return eventsAnswer{}, err
	}
	var names []string
	if in.Workload != "" {
		if names, err = workloadNames(k, in.Workload); err != nil {
			return eventsAnswer{}, err
		}
	}
	all, err := k.Events()
	a := eventsAnswer{Events: []event{}}
	for _, e := range all {
		name := e.InvolvedObject.Name
		if in.Workload == "" || ownerOf(name, names) == in.Workload {
			a.Events = append(a.Events, event{e.At(), e.Type == "Warning", short(e.InvolvedObject.Kind + "/" + name), max(e.Count, 1), short(e.Reason + ": " + e.Message)})
		}
	}
	a.Events, a.More = first(a.Events)
	return a, err
}

// workloadNames lists the deployments, statefulsets and jobs, and the one that is asked for, which may be gone.
func workloadNames(k kube.Cluster, asked string) ([]string, error) {
	var l struct{ Items []kube.Workload }
	err := k.Get(&l, "deployments,statefulsets,jobs")
	names := []string{asked}
	for _, w := range l.Items {
		names = append(names, w.Metadata.Name)
	}
	return names, err
}

// ownerOf picks the workload that an object is named after. The longest wins: api-gateway-1 is not of api.
func ownerOf(object string, names []string) (owner string) {
	for _, n := range names {
		if (object == n || strings.HasPrefix(object, n+"-")) && len(n) > len(owner) {
			owner = n
		}
	}
	return owner
}

func logs(in inLogs) (logsAnswer, error) {
	k, err := open(in.Namespace)
	if err != nil {
		return logsAnswer{}, err
	}
	if in.Lines == 0 {
		in.Lines = 100
	}
	if !kube.NamePattern.MatchString(in.Workload) {
		return logsAnswer{}, noWorkload(in.Workload)
	}
	text, err := k.Logs(in.Workload, min(max(in.Lines, 1), 500))
	end := tail(text, maxText)
	return logsAnswer{outside(end), len(end) < len(text)}, known(err, in.Workload)
}

func restart(in inWorkload) (restartAnswer, error) {
	k, err := open(in.Namespace)
	if err != nil {
		return restartAnswer{}, err
	}
	err = lifetime.RestartIn(io.Discard, k, in.Workload)
	// Not known: a restart also writes the activity, and that being gone says nothing about the workload.
	if err != nil && strings.HasPrefix(err.Error(), "no workload") {
		err = notRestartable(k, in.Workload)
	}
	return restartAnswer{in.Workload}, err
}

// notRestartable tells a job, which status lists too, from a name that isn't there.
func notRestartable(k kube.Cluster, name string) error {
	var jobs struct{ Items []kube.Workload }
	if err := k.Get(&jobs, "jobs"); err != nil {
		return err
	}
	if slices.ContainsFunc(jobs.Items, func(j kube.Workload) bool { return j.Metadata.Name == name }) {
		return refusal(fmt.Sprintf("%q is a job, which can't be restarted; deploy its repository again to run it", name))
	}
	return noWorkload(name)
}

func wakeUp(in inWake) (changedAnswer, error) {
	k, err := open(in.Namespace)
	if err != nil {
		return changedAnswer{}, err
	}
	if err := k.Touch(); err != nil {
		return changedAnswer{}, err
	}
	n, err := wake.Request(k, in.Repository)
	// The whole message: output of kubectl can hold a part of it, and a refusal goes out without a mark.
	if unknown := fmt.Sprintf("%q is not deployed in %s", in.Repository, in.Namespace); err != nil && err.Error() == unknown {
		err = refusal(unknown + "; status lists the repositories")
	}
	return changedAnswer{n}, err
}

func sleep(in inEnvironment) (sleepAnswer, error) {
	k, err := open(in.Namespace)
	if err != nil {
		return sleepAnswer{}, err
	}
	n, err := lifetime.Sleep(k, nil)
	a := sleepAnswer{Workloads: n}
	if runs, countErr := lifetime.Unfinished(k); countErr == nil {
		a.Runs = &runs
	}
	return a, err
}

// known turns a workload that doesn't exist into something an agent can act on.
func known(err error, workload string) error {
	var none kube.NoPod
	if errors.As(err, &none) {
		return refusal(none.ForAgent()) // ours: an agent may do what it says
	}
	if err != nil && (strings.Contains(err.Error(), "NotFound") || strings.Contains(err.Error(), "no workload")) {
		return noWorkload(workload)
	}
	return err
}

func noWorkload(name string) error {
	return refusal(fmt.Sprintf("no workload %q here; status lists them", name))
}

func orEmpty(list []string) []string { return append([]string{}, list...) }

func first[T any](list []T) ([]T, int) {
	n := min(len(list), maxItems)
	return list[:n], len(list) - n
}

// short keeps a remark from filling the answer.
func short(text string) outside {
	const most = 300
	if len(text) > most {
		text = strings.ToValidUTF8(text[:most], "") + "..."
	}
	return outside(text)
}

// tail keeps the end of a text, from the start of a line where that is possible.
func tail(text string, most int) string {
	if len(text) <= most {
		return text
	}
	text = text[len(text)-most:]
	if i := strings.IndexByte(text, '\n'); i >= 0 && i < len(text)-1 {
		return text[i+1:]
	}
	for len(text) > 0 && !utf8.RuneStart(text[0]) {
		text = text[1:]
	}
	return text
}
