// Package explain finds what keeps an environment from running: the causes in the order of the chain, each with what to
// do about it. It only reads, and knows nothing of MCP or of a terminal: whoever shows its answers brings their own
// words, their own mark for text that others wrote and their own limit.
package explain

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/view"
	"github.com/vbrhino/ploceus/internal/wake"
)

// Problem is one thing that keeps something from running. Its texts are as the cluster has them.
type Problem struct {
	Cause  string // one of the causes of Advice
	Of     string // the workload, or the repository for missing_infra and deploy_failed
	Do     string // what to do, in the words that Words give
	Detail string
	Log    string // the telling lines of the container that crashed

	trouble  kube.Trouble
	forInfra bool
	ofJob    bool
}

// Unknown says that a name is no workload of this environment. Whoever shows it says where to look instead.
type Unknown struct{ Name string }

func (u Unknown) Error() string { return "no workload " + strconv.Quote(u.Name) + " here" }

// Remedy is what to do about one cause. Where it points at a way to look further, Do names it with {{logs}} or
// {{status}}, which Words turn into what the caller has.
type Remedy struct{ Cause, Do string }

// Advice is in the order of the chain: what comes first makes the rest fail too.
var Advice = []Remedy{
	{"missing_infra", "Detail says why the infra isn't there. When it names a component or version, correct infra in ploceus.yaml; then deploy again"},
	{"no_room", "Let an environment sleep that nobody uses, or lower what it requests; when detail says max volume count, the nodes carry no more disks: only the first helps, or another node"},
	{"no_node", "Detail says why no node takes it: correct the volume, node selector or taint that it names, then deploy again"},
	{"refused", "Kubernetes makes no pod: ask for less than the limit in detail, or let something else in this environment stop"},
	{"image", "Correct the name or tag of the image, or log in to its registry, then deploy again"},
	{"config", "Correct what detail names, such as a missing ConfigMap, Secret or key, or the command or user of the image, then deploy again"},
	{"job_failed", "Kubernetes gave up on it; events may say why. Correct that, then deploy again"},
	{"crash", "Find the cause in log, or with {{logs}}, and correct it, then deploy again"},
	{"disk", "Its disk isn't at its node yet. When detail says Multi-Attach, the old pod still has it: put strategy.type Recreate in the Deployment, or make it a StatefulSet; else wait a few minutes"},
	{"not_ready", "Detail says what it waits for. When that is a probe: compare it with the port and path that it listens on"},
	{"deploy_failed", "When detail names a fault, correct it; then deploy again"},
	{"queued", "Wait; follow it with {{status}}"},
	{"asleep", "Wake it"},
}

// Words is what the caller calls the tool or the command that an advice points at.
type Words struct {
	Logs   string // the log of one workload
	Status string // what runs in the environment now
}

// Do is the advice for a cause, in these words.
func (w Words) Do(cause string) string {
	r := Advice[slices.IndexFunc(Advice, func(a Remedy) bool { return a.Cause == cause })]
	return strings.NewReplacer("{{logs}}", w.Logs, "{{status}}", w.Status).Replace(r.Do)
}

// Find reads the environment of k and says what keeps it from running, the most likely cause first. asked is empty for
// everything of it, and else only for that workload and the infra that it needs. The log is read of the first logs
// containers that crashed; each takes one or two calls to the cluster.
func Find(k kube.Cluster, asked string, words Words, logs int) ([]Problem, error) {
	e, err := view.Read(k)
	if err != nil {
		return nil, err
	}
	repo, concerns := "", func(view.Workload) bool { return true }
	if asked != "" {
		i := slices.IndexFunc(e.Workloads, func(w view.Workload) bool { return w.Name == asked && w.Kind != "PersistentVolumeClaim" })
		if i < 0 {
			return nil, Unknown{asked}
		}
		repo = e.Workloads[i].Repo
		if concerns, err = concerning(k, e.Workloads, e.Workloads[i]); err != nil {
			return nil, err
		}
	}
	all, told := workloadProblems(e.Workloads, concerns)
	for _, name := range slices.Sorted(maps.Keys(e.Deploys)) {
		if asked != "" && name != repo {
			continue
		}
		if cause, why := failureOf(e.Deploys[name], told[name]); cause != "" {
			all = append(all, Problem{Cause: cause, Of: name, Detail: why})
		}
	}
	rank(all, words)
	addLogs(k, all, logs)
	return all, nil
}

// concerning picks a workload and the infra that it depends on.
func concerning(k kube.Cluster, all []view.Workload, asked view.Workload) (func(view.Workload) bool, error) {
	use, err := wake.ReadInfraUse(k)
	if err != nil {
		return nil, err
	}
	object := func(v view.Workload) (w kube.Workload) {
		w.Kind, w.Metadata.Name = v.Kind, v.Name
		return w
	}
	runs := func(v view.Workload) bool { return v.Kind == "Deployment" || v.Kind == "StatefulSet" }
	var infra []string
	for _, v := range all {
		if v.Infra && runs(v) { // one of another kind belongs to no component, and then all infra would count
			infra = append(infra, kube.ResourceName(v.Kind, v.Name))
		}
	}
	waits := use.Waits(object(asked), infra)
	return func(v view.Workload) bool {
		return v.Name == asked.Name || v.Infra && (!runs(v) || waits(object(v)))
	}, nil
}

// workloadProblems also says of which repositories a workload tells what is wrong.
func workloadProblems(workloads []view.Workload, concerns func(view.Workload) bool) (all []Problem, told map[string]bool) {
	all, told = []Problem{}, map[string]bool{}
	resting := map[string][]view.Workload{}
	for _, w := range workloads {
		cause := causeOf(w)
		sleeps := cause == "queued" || cause == "asleep"
		if cause != "" && !sleeps && cause != "job_failed" { // these say nothing about why a deploy failed
			told[w.Repo] = true
		}
		switch {
		case cause == "" || !concerns(w):
		case sleeps:
			resting[cause] = append(resting[cause], w)
		default:
			detail := w.Trouble.Reason
			if cause == "job_failed" {
				detail = "the job failed, and no pod of it says why"
			}
			all = append(all, Problem{Cause: cause, Of: w.Name, Detail: detail, trouble: w.Trouble, forInfra: w.Infra, ofJob: w.Kind == "Job"})
		}
	}
	for _, cause := range slices.Sorted(maps.Keys(resting)) { // one problem for all, because one wake solves it
		var names []string
		for _, w := range resting[cause] {
			names = append(names, w.Name)
		}
		all = append(all, Problem{Cause: cause, Of: strings.Join(names, ", "), Detail: resting[cause][0].Queued})
	}
	return all, told
}

func causeOf(w view.Workload) string {
	switch t := w.Trouble; {
	case w.Queued != "":
		return "queued"
	case w.Asleep:
		return "asleep"
	case t.State == "No node" && t.Why == kube.Shortage:
		return "no_room"
	case t.State == "No node":
		return "no_node"
	case t.State == "Crashing":
		return "crash"
	case t.State == "Not ready" && t.Why == kube.DiskWait:
		return "disk"
	case t.State == "Not ready":
		return "not_ready"
	case t.State == "" && w.Kind == "Job" && w.Phase == "Failed":
		return "job_failed"
	case t.State == "":
		return ""
	case t.Why == "":
		return "refused"
	case strings.Contains(t.Why, "Image"):
		return "image"
	}
	return "config"
}

// failureOf leaves out a deploy that was applied when a workload of it already says what is wrong.
func failureOf(d view.Deploy, told bool) (cause, why string) {
	switch {
	case d.State == "unfinished":
		return "deploy_failed", "it began " + d.Started + " and never ended"
	case d.State != "failed" || d.Applied && told:
		return "", ""
	case d.Infra:
		return "missing_infra", d.Reason
	}
	return "deploy_failed", d.Reason
}

// rank orders by the chain, infra workloads first, and gives each problem its advice.
func rank(all []Problem, words Words) {
	place := func(p Problem) int {
		i := slices.IndexFunc(Advice, func(a Remedy) bool { return a.Cause == p.Cause })
		if p.forInfra { // a service that lacks its database crashes too
			return i - len(Advice)
		}
		return i
	}
	slices.SortStableFunc(all, func(a, b Problem) int { return place(a) - place(b) })
	for i := range all {
		all[i].Do = words.Do(all[i].Cause)
		if all[i].ofJob { // Kubernetes neither runs an unchanged job again nor lets its containers change
			all[i].Do = strings.Replace(all[i].Do, "then deploy again", "then delete the job with kubectl, because a deploy doesn't run it again, and deploy again", 1)
		}
	}
}

// addLogs reads the log of the containers that crashed, of the first problems that have one.
func addLogs(k kube.Cluster, all []Problem, most int) {
	read := 0
	for i := range all {
		if t := all[i].trouble; t.Container != "" && read < most {
			read++
			all[i].Log = tellingLines(k.CrashLog(t.Pod, t.Container))
		}
	}
}

var telling = regexp.MustCompile(`(?i)error|fatal|panic|exception|caused by|traceback|refused|denied|not found|no such|cannot|unable|failed`)

// tellingLines keeps the last lines, where a program says why it stops, and before those the lines that name a failure.
func tellingLines(log string) string {
	const last, before, longest = 12, 12, 240
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(log), "\n") {
		if l = strings.TrimSpace(l); len(l) > longest {
			l = strings.ToValidUTF8(l[:longest], "") + "..."
		}
		if l != "" && (len(lines) == 0 || lines[len(lines)-1] != l) {
			lines = append(lines, l)
		}
	}
	end := max(len(lines)-last, 0)
	var named []string
	for _, l := range lines[:end] {
		if telling.MatchString(l) {
			named = append(named, l)
		}
	}
	return strings.Join(append(named[max(len(named)-before, 0):], lines[end:]...), "\n")
}
