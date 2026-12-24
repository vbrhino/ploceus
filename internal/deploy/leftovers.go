package deploy

import (
	"bytes"
	"fmt"
	"slices"
	"sync"

	"github.com/vbrhino/ploceus/internal/kube"
)

// collector puts on the list of the environment what the commands apply, while they run: a later one can fail, and this
// process can be killed. What is on the record or the list already isn't written.
type collector struct {
	a             *attempt
	known         []string
	line          []byte // of stdout, not whole yet
	mu            sync.Mutex
	all, unsent   []string
	more, stopped chan struct{}
	full          bool
	failed        error
}

func collect(a *attempt, known []string) *collector {
	c := &collector{a: a, known: known, more: make(chan struct{}, 1), stopped: make(chan struct{})}
	go func() { // prints nothing: the deploy sets the output meanwhile
		defer close(c.stopped)
		for range c.more {
			c.send()
		}
	}()
	return c
}

// Write reads the names from stdout. It never waits for the cluster, which would slow the commands.
func (c *collector) Write(p []byte) (int, error) {
	c.line = append(c.line, p...)
	if at := bytes.LastIndexByte(c.line, '\n'); at >= 0 {
		c.read(string(c.line[:at]))
		c.line = c.line[at+1:]
	}
	return len(p), nil
}

func (c *collector) read(lines string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range appliedResources(lines) {
		if slices.Contains(c.all, name) {
			continue
		}
		c.all = append(c.all, name)
		if !slices.Contains(c.known, name) {
			c.unsent = append(c.unsent, name)
		}
	}
	if len(c.unsent) > 0 {
		select {
		case c.more <- struct{}{}:
		default: // the write that is waiting takes these along
		}
	}
}

func (c *collector) send() {
	c.mu.Lock()
	names := c.unsent
	c.unsent = nil
	c.mu.Unlock()
	if len(names) == 0 {
		return
	}
	full, err := c.a.k.ChangeLeftovers(c.a.repo, names, nil) // the cluster of the attempt: a cancel doesn't cut it off
	c.mu.Lock()
	defer c.mu.Unlock()
	c.full, c.failed = c.full || full, err
	if err != nil {
		c.unsent = append(names, c.unsent...) // the next write takes them again
	}
}

// end writes what is left and says what couldn't be kept. failed says that the commands did: then no record gets what
// they applied. After it nothing runs beside the deploy.
func (c *collector) end(failed bool) {
	c.read(string(c.line))
	close(c.more)
	<-c.stopped
	switch {
	case c.a.overtaken(): // what was known at the start may be on no record or list any more
		c.unsent = c.all
	case failed && slices.ContainsFunc(c.all, func(name string) bool { return slices.Contains(c.known, name) }):
		c.unsent = c.unrecorded()
	}
	c.send()
	if c.failed != nil {
		unkept(c.failed)
	}
	if c.full {
		fmt.Fprintf(output, "note: more was applied than the environment keeps names of (%d KiB); destroy leaves the rest\n", kube.LeftoversSize>>10)
	}
}

// list adds names to the list of the repository; one that is there already is not written again.
func (a *attempt) list(names []string) {
	if _, err := a.k.ChangeLeftovers(a.repo, names, nil); err != nil {
		unkept(err)
	}
}

func unkept(err error) {
	fmt.Fprintf(output, "note: the environment doesn't keep all that the commands applied, so destroy may leave some of it: %v\n", err)
}

// unrecorded gives the applied names that the record doesn't have now, all of them when it can't be read: a destroy may
// have cleared record and list while the commands ran. The entry doesn't tell, as destroy removes that last.
func (c *collector) unrecorded() []string {
	repos, err := c.a.k.Repos()
	if err != nil {
		return c.all
	}
	return slices.DeleteFunc(slices.Clone(c.all), func(name string) bool {
		return slices.Contains(repos[c.a.repo].Resources, name)
	})
}

// record writes what a deploy that succeeded applied. The list first gets what the old record has and the new one
// lacks, and only afterwards loses what the new one has: in between, the environment knows too much, never too little.
func (m *manifest) record(k kube.Cluster, a *attempt, before kube.State, next *kube.Repo) error {
	old, listed := before.Repos[m.name].Resources, before.Leftovers[m.name]
	change := func(add, remove []string) {
		if len(add)+len(remove) == 0 {
			return // an unchanged deploy writes nothing
		}
		if _, err := a.k.ChangeLeftovers(m.name, add, remove); err != nil {
			unkept(err)
		}
	}
	change(slices.DeleteFunc(slices.Clone(old), func(r string) bool {
		return slices.Contains(next.Resources, r) || slices.Contains(listed, r)
	}), nil)
	if err := k.RecordRepo(m.name, next); err != nil {
		return err
	}
	change(nil, slices.DeleteFunc(slices.Clone(next.Resources), func(r string) bool {
		return slices.Contains(old, r) && !slices.Contains(listed, r)
	}))
	return nil
}
