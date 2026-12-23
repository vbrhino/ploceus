package kube

import (
	"fmt"
	"io"
	"slices"
	"time"
)

const crashLimit = 5 // restarts after which waiting longer makes no sense

type Pod struct {
	Metadata struct {
		Name              string
		CreationTimestamp string
		DeletionTimestamp *string
	}
	Status struct {
		Phase      string
		Conditions []struct{ Type, Status, Reason, Message string }
		// Init containers come first, as they run first.
		InitContainerStatuses, ContainerStatuses []ContainerStatus
	}
}

type ContainerStatus struct {
	Name         string
	Ready        bool
	RestartCount int
	State        struct {
		Waiting    *struct{ Reason, Message string }
		Running    *struct{ StartedAt string }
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

// Trouble says in one line why a pod does not run, or nothing when it is fine or simply still starting.
func (p Pod) Trouble() (reason string, hopeless bool) {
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

// Troubles lists what keeps the pods of this environment from running.
func (k Cluster) Troubles() (all []string, err error) {
	var l struct{ Items []Pod }
	if err := k.Get(&l, "pods"); err != nil {
		return nil, err
	}
	for _, p := range l.Items {
		if reason, _ := p.Trouble(); reason != "" {
			all = append(all, reason)
		}
	}
	return all, nil
}

// Narrate prints new troubles while something else waits; call the result to stop.
func (k Cluster) Narrate(out io.Writer) func() {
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
			all, _ := k.Troubles()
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
