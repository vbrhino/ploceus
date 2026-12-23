package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

const (
	readyTimeout = 10 * time.Minute
	steadyFor    = 5 * time.Second // without a probe a container counts as ready until the moment it crashes
	crashLimit   = 5               // restarts after which waiting longer makes no sense
)

type pod struct {
	Metadata struct {
		Name              string
		CreationTimestamp string
		DeletionTimestamp *string
	}
	Status struct {
		Phase      string
		Conditions []struct{ Type, Status, Reason, Message string }
		// Init containers come first, as they run first.
		InitContainerStatuses, ContainerStatuses []containerStatus
	}
}

type containerStatus struct {
	Name         string
	Ready        bool
	RestartCount int
	State        struct {
		Waiting    *struct{ Reason, Message string }
		Terminated *struct {
			Reason   string
			ExitCode int
		}
	}
	LastState struct {
		Terminated *struct {
			Reason   string
			ExitCode int
		}
	}
}

// trouble says in one line why a pod does not run, or nothing when it is fine or simply still starting.
func (p pod) trouble() (reason string, hopeless bool) {
	if p.Metadata.DeletionTimestamp != nil || p.Status.Phase == "Succeeded" {
		return "", false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status == "False" {
			return fmt.Sprintf("%s has no node: %s", p.Metadata.Name, c.Message), false
		}
	}
	for _, c := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		if c.Ready {
			continue
		}
		if w := c.State.Waiting; w != nil && slices.Contains([]string{"ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError"}, w.Reason) {
			return fmt.Sprintf("%s cannot start: %s %s", p.Metadata.Name, w.Reason, w.Message), false
		}
		last := c.LastState.Terminated
		if last == nil && c.State.Terminated != nil && c.State.Terminated.ExitCode != 0 {
			last = c.State.Terminated
		}
		if last != nil && last.ExitCode != 0 {
			why := fmt.Sprintf("exit code %d", last.ExitCode)
			if last.Reason == "OOMKilled" {
				why = "out of memory, raise its memory limit"
			}
			return fmt.Sprintf("%s crashed %d times: %s", p.Metadata.Name, max(c.RestartCount, 1), why), c.RestartCount >= crashLimit
		}
	}
	return "", false
}

// troubles lists what keeps the pods of this environment from running.
func (k kube) troubles() (all []string, hopeless bool, err error) {
	var l struct{ Items []pod }
	if err := k.get(&l, "pods"); err != nil {
		return nil, false, err
	}
	for _, p := range l.Items {
		if reason, lost := p.trouble(); reason != "" {
			all, hopeless = append(all, reason), hopeless || lost
		}
	}
	return all, hopeless, nil
}

// narrate prints new troubles while something else waits; call the result to stop.
func (k kube) narrate(out io.Writer) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		said := map[string]bool{}
		for {
			select {
			case <-stop:
				return
			case <-time.After(3 * time.Second):
			}
			all, _, _ := k.troubles()
			for _, t := range all {
				if !said[t] {
					fmt.Fprintln(out, "  "+t)
					said[t] = true
				}
			}
		}
	}()
	return func() { close(stop); <-done }
}

// settled means the latest version of a workload runs completely and nothing of the previous one is left.
func (w workload) settled() bool {
	s, wanted := w.Status, w.replicas()
	if s.ObservedGeneration < w.Metadata.Generation || s.ReadyReplicas < wanted {
		return false
	}
	if w.Kind == "StatefulSet" {
		return s.CurrentRevision == s.UpdateRevision
	}
	return s.UpdatedReplicas >= wanted && s.Replicas <= wanted
}

// newest picks the latest pod of a workload: an older one that crashed says nothing about this deploy.
func newest(pods []pod, workload string) (found pod) {
	for _, p := range pods {
		if strings.HasPrefix(p.Metadata.Name, workload+"-") && p.Metadata.CreationTimestamp >= found.Metadata.CreationTimestamp {
			found = p
		}
	}
	return found
}

// awaitReady waits until what a deploy applied really runs. It gives up early when a pod of it keeps crashing.
func (k kube) awaitReady(out io.Writer, resources []string) error {
	said, lost, deadline := "", 0, time.Now().Add(readyTimeout)
	steady := time.Now()
	for {
		if stopping.Load() {
			return errStopped
		}
		all, err := k.workloads()
		if err != nil {
			return err
		}
		var mine, waiting []string
		for _, w := range all {
			if !slices.Contains(resources, resourceName(w.Kind, w.Metadata.Name)) || w.replicas() == 0 {
				continue
			}
			mine = append(mine, w.Metadata.Name)
			if !w.settled() {
				waiting = append(waiting, w.Metadata.Name)
			}
		}
		if len(mine) == 0 {
			return nil
		}
		if len(waiting) == 0 {
			if time.Since(steady) >= steadyFor {
				return nil
			}
			time.Sleep(time.Second)
			continue
		}
		steady = time.Now()
		var l struct{ Items []pod }
		if err := k.get(&l, "pods"); err != nil {
			return err
		}
		line, hopeless := "waiting for "+strings.Join(waiting, ", "), false
		for _, name := range waiting {
			if reason, gone := newest(l.Items, name).trouble(); reason != "" {
				line, hopeless = line+"; "+reason, hopeless || gone
			}
		}
		if hopeless { // the pods of this deploy may still have to appear, so don't judge at first sight
			lost++
		} else {
			lost = 0
		}
		if line != said {
			fmt.Fprintln(out, line)
			said = line
		}
		if lost > 3 || time.Now().After(deadline) {
			return fmt.Errorf("deployed, but not running: %s", strings.TrimPrefix(line, "waiting for "))
		}
		time.Sleep(time.Second)
	}
}
