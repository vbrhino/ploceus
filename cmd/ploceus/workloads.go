package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/runs"
	"github.com/vbrhino/ploceus/internal/wake"
)

func sleepWake(out io.Writer, ns, verb, repo string, wait bool) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if verb == "sleep" {
		return lifetime.PutToSleep(out, k)
	}
	if err := wake.Queue(out, k, repo); err != nil || !wait {
		return err
	}
	if repo == "" {
		return wake.Await(k, out, wake.Everything)
	}
	use, err := wake.ReadInfraUse(k)
	if err != nil {
		return err
	}
	return wake.Await(k, out, use.OfWake(repo))
}

func status(out io.Writer, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	shown, err := kube.Shown() // asked once for the whole view, not for every address
	if err != nil {
		return err
	}
	if err := deploy.InfraStatus(k, out); err != nil {
		return err
	}
	if err := deploy.RepoStatus(k, out); err != nil {
		return err
	}
	var all []kube.Workload
	var jobs []runs.Job
	var pods []kube.Pod
	var wrong, runWrong error
	var asked sync.WaitGroup
	asked.Go(func() { all, wrong = k.Workloads() })
	// One call for both of them: the Jobs of the runs, and with their label the pods that belong to those Jobs.
	asked.Go(func() { jobs, pods, runWrong = readRuns(k) })
	asked.Wait()
	if err := errors.Join(wrong, runWrong); err != nil {
		return err
	}
	for _, w := range all {
		if w.Stands() != "" {
			continue
		}
		asleep := ""
		if by := w.ReplacedBy(); by != "" {
			asleep = " " + lease.DescribeSession(by)
		} else if w.Asleep() {
			asleep = " asleep"
			if w.Queued() {
				asleep = " queued: " + w.Metadata.Annotations[kube.MessageKey]
			}
		}
		fmt.Fprintf(out, "%s/%s %d/%d%s\n", w.Kind, w.Metadata.Name, w.Status.ReadyReplicas, w.Replicas(), asleep)
	}
	if err := showRuns(out, runs.From(jobs, pods, time.Now())); err != nil {
		return err
	}
	hosts, err := k.Run(nil, "get", "ingress", "-o", `jsonpath={range .items[*].spec.rules[*]}{.host}{"\n"}{end}`)
	for host := range strings.SplitSeq(hosts, "\n") {
		if host = strings.TrimSpace(host); host != "" {
			fmt.Fprintln(out, shown.At(host))
		}
	}
	return err
}

// readRuns asks what an environment has of runs: their Jobs and their pods in one call.
func readRuns(k kube.Cluster) (jobs []runs.Job, pods []kube.Pod, err error) {
	var all struct{ Items []json.RawMessage }
	if err := k.Get(&all, "jobs,pods", "-l", kube.RunLabel); err != nil {
		return nil, nil, err
	}
	for _, raw := range all.Items {
		var kind struct{ Kind string }
		if json.Unmarshal(raw, &kind) != nil {
			continue
		}
		if kind.Kind == "Job" {
			var j runs.Job
			if json.Unmarshal(raw, &j) == nil {
				jobs = append(jobs, j)
			}
			continue
		}
		var p kube.Pod
		if json.Unmarshal(raw, &p) == nil {
			pods = append(pods, p)
		}
	}
	return jobs, pods, nil
}

// showRuns says what was run in the environment, and nothing at all when nothing was.
func showRuns(out io.Writer, list []runs.Run) error {
	if len(list) == 0 {
		return nil
	}
	fmt.Fprintln(out, "Runs")
	return runRows(out, list)
}

// runRows writes one row for each run.
func runRows(out io.Writer, list []runs.Run) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, r := range list {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", r.ID, stateOf(r), howLong(r), kube.OneLine(r.Command, 60), kube.OneLine(r.By, 40))
	}
	return table.Flush()
}

// stateOf is the state of a run, with why it waits, or with its exit code once it has one.
func stateOf(r runs.Run) string {
	if r.Why != "" {
		return r.State + ": " + r.Why
	}
	if r.Exit == nil {
		return r.State
	}
	return fmt.Sprintf("%s, exit %d", r.State, *r.Exit)
}

// howLong is how long a run takes or took, from the start of its command to its end, or to now. Without a start there
// is nothing to count from.
func howLong(r runs.Run) string {
	started, err := time.Parse(time.RFC3339, r.Started)
	if err != nil {
		return ""
	}
	end := time.Now()
	if ended, err := time.Parse(time.RFC3339, r.Ended); err == nil {
		end = ended
	}
	return max(end.Sub(started), 0).Round(time.Second).String()
}

func logs(out io.Writer, ns, name string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	return k.PrintLogs(out, name)
}
