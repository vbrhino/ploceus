package jobs

// What the server shows of its Jobs: which there are, and what they print.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	logLimit = 6_000_000 // bytes of one container; a deploy prints 5 MiB at most
	logsKept = 20        // pods of which the logs of ended containers are kept
	// bytes of those logs in all: 20 pods of four containers print up to 480 MB, and the server has 768Mi
	logsBytes = 64_000_000
)

// containers are those of a pod, in the order in which they run.
var containers = []string{"fetch", "tools", "build", "deploy"}

// State is a Job as the page shows it.
type State struct {
	ID, UID, Repo, NS, Kind, By, Started string
	Waiting                              string // why it hasn't started
	Reason                               string // why a removal failed: a deploy has that in its entry
	Running, Failed                      bool
	Cancelled                            bool
	CancelledBy                          string
}

// States are the Jobs of the environments there are, and those of the shared infra, the oldest first.
func States(k kube.Cluster, envs []kube.Namespace) ([]State, error) {
	all, err := list(k, keyLabel)
	if err != nil {
		return nil, err
	}
	states := []State{}
	if len(all) == 0 {
		return states, nil
	}
	pods, err := podsOf(k, keyLabel)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(all, older)
	for _, j := range all {
		n, there := EnvironmentOf(envs, j)
		if !there && !j.Shared() {
			continue
		}
		p := podOf(j, pods)
		ended, _ := j.ended()
		s := State{ID: j.Metadata.Name, UID: j.Metadata.UID, Repo: j.repo(), NS: n.Metadata.Name, Kind: j.kind(), By: j.Metadata.Annotations[byNote],
			Started: j.Metadata.Annotations[startedNote], Running: ended == "", Failed: ended == "Failed", Waiting: waitsFor(j, all, p)}
		if j.cancelledBy() != "" && ended != "Complete" {
			s.Cancelled, s.CancelledBy, s.Waiting = true, j.cancelledBy(), ""
		}
		if s.Failed && s.Kind != Deploy && !s.Cancelled {
			s.Reason = why(j, p)
		}
		states = append(states, s)
	}
	return states, nil
}

// older sorts Jobs by when they were made; of one repository the number decides, as -10 comes after -9.
func older(a, b Job) int {
	return cmp.Or(strings.Compare(a.Metadata.CreationTimestamp, b.Metadata.CreationTimestamp), cmp.Compare(a.number(), b.number()),
		strings.Compare(a.Metadata.Name, b.Metadata.Name))
}

// waitsFor says why a Job that goes on hasn't started; empty when it has, as far as anybody can tell.
func waitsFor(j Job, all []Job, p *Pod) string {
	switch {
	case !j.goesOn():
		return ""
	case !j.Spec.Suspend && p != nil:
		return p.trouble
	case !j.Spec.Suspend:
		return ""
	}
	ahead := 0
	for _, o := range all {
		if o.goesOn() && o.Metadata.Name != j.Metadata.Name && (!o.Spec.Suspend || older(o, j) < 0) {
			ahead++
		}
	}
	switch ahead {
	case 0:
		return "waits for its turn"
	case 1:
		return "waits for 1 other deploy"
	}
	return fmt.Sprintf("waits for %d other deploys", ahead)
}

// Get is the Job of a name.
func Get(k kube.Cluster, name string) (j Job, err error) {
	err = k.In(Namespace).Get(&j, "job", name)
	return j, err
}

// Logs reads what Jobs print. A container that ended prints no more, so that is read once. The zero value works.
type Logs struct {
	mu    sync.Mutex
	ended map[string]map[string]string // pod -> container
	order []string                     // the pods of ended, the one that a container was added to last at the end
	bytes int                          // of all of ended
}

// Read is the output of the containers of a Job, one after another. It is all there once running is false, which is read
// first. A pod that is gone has no output.
func (l *Logs) Read(k kube.Cluster, name string) (text string, running, failed bool, err error) {
	j, err := Get(k, name)
	if err != nil {
		return "", false, false, err
	}
	kind, _ := j.ended()
	running, failed = kind == "", kind == "Failed"
	pods, err := podsOf(k, "job-name="+name)
	found := podOf(j, pods)
	if err != nil || found == nil {
		return "", running, failed, err
	}
	var all strings.Builder
	p := *found
	for _, c := range containers {
		started, over := p.state(c)
		if !started {
			continue
		}
		part, err := l.of(k, p.Metadata.Name, c, over)
		if err != nil {
			return "", false, false, err
		}
		all.WriteString(part)
	}
	return all.String(), running, failed, nil
}

func (l *Logs) of(k kube.Cluster, pod, container string, over bool) (string, error) {
	l.mu.Lock()
	text, kept := l.ended[pod][container]
	l.mu.Unlock()
	if kept {
		return text, nil
	}
	text, err := k.In(Namespace).Run(nil, "logs", pod, "-c", container, fmt.Sprintf("--limit-bytes=%d", logLimit))
	if err != nil || !over {
		return text, err
	}
	l.keep(pod, container, text)
	return text, nil
}

// keep holds on to the log of an ended container. A log stays whole, so what makes room is a pod at a time, and never
// the one of this log.
func (l *Logs) keep(pod, container, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ended == nil {
		l.ended = map[string]map[string]string{}
	}
	if l.ended[pod] == nil {
		l.ended[pod] = map[string]string{}
	}
	l.bytes += len(text) - len(l.ended[pod][container]) // two requests can have read the same one
	l.ended[pod][container] = text
	l.order = append(slices.DeleteFunc(l.order, func(p string) bool { return p == pod }), pod)
	for len(l.order) > logsKept || l.bytes > logsBytes && len(l.order) > 1 {
		for _, part := range l.ended[l.order[0]] {
			l.bytes -= len(part)
		}
		delete(l.ended, l.order[0])
		l.order = l.order[1:]
	}
}
