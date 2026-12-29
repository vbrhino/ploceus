package deploy

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"sync"

	"github.com/vbrhino/ploceus/internal/kube"
)

// lineLimit is longer than any name kubectl prints: a line of its output that goes on past this is forgotten, and what
// comes after it counts from the next line.
const lineLimit = 1 << 10

// lines reads whole lines from what a program prints and keeps no more than one of them, so that output of any size
// takes the same room.
type lines struct {
	buf []byte
	cut bool // the line that is going on is past lineLimit already
}

func (l *lines) write(p []byte, each func(string)) {
	if l.cut {
		at := bytes.IndexByte(p, '\n') // what comes before this is the rest of the line that was cut
		if at < 0 {
			return
		}
		l.cut, p = false, p[at+1:]
	}
	l.buf = append(l.buf, p...)
	for {
		at := bytes.IndexByte(l.buf, '\n')
		if at < 0 {
			break
		}
		each(string(l.buf[:at]))
		l.buf = l.buf[at+1:]
	}
	switch {
	case len(l.buf) == 0:
		l.buf = nil // what was read is no longer kept
	case len(l.buf) > lineLimit:
		l.buf, l.cut = nil, true
	}
}

// rest gives what is left of a last line that never ended.
func (l *lines) rest(each func(string)) {
	if len(l.buf) > 0 {
		each(string(l.buf))
		l.buf = nil
	}
}

// What one line of kubectl says about an object. What stands behind "deleted" is a dry run, where nothing was taken
// away.
var (
	appliedLine = regexp.MustCompile(`^(` + resource + `) (?:created|configured|unchanged|serverside-applied)\s*$`)
	// What "kubectl replace --force" says after it has deleted the object. A replace alone puts nothing on the record.
	replacedLine = regexp.MustCompile(`^(` + resource + `) replaced\s*$`)
	deletedLine  = regexp.MustCompile(
		`^(` + groupResource + `) "(` + objectName + `)" (?:force )?deleted(?: from (` + objectName + `) namespace)?$`)
)

// collector puts on the list of the environment what the commands apply, while they run: a later one can fail, and this
// process can be killed. What is on the record or the list already isn't written.
type collector struct {
	a            *attempt
	known, steps []string
	line         lines
	mu           sync.Mutex
	// every name the commands applied, and those of them that the same commands took away again afterwards
	all, gone     []string
	unsent        []string
	step          string // the last deploy command that began
	more, stopped chan struct{}
	full          bool
	failed        error
}

func collect(a *attempt, known, steps []string) *collector {
	c := &collector{a: a, known: known, steps: steps, more: make(chan struct{}, 1), stopped: make(chan struct{})}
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
	c.line.write(p, c.read)
	return len(p), nil
}

func (c *collector) read(line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := appliedLine.FindStringSubmatch(line); m != nil {
		if !slices.Contains(c.all, m[1]) {
			c.all = append(c.all, m[1])
			if !slices.Contains(c.known, m[1]) {
				c.unsent = append(c.unsent, m[1])
			}
		}
		c.back(m[1])
	} else if m := replacedLine.FindStringSubmatch(line); m != nil {
		c.back(m[1])
	} else if m := deletedLine.FindStringSubmatch(line); m != nil && (m[3] == "" || m[3] == c.a.k.NS) {
		// What kubectl took away somewhere else leaves what it applied here. Only applied names count, each once.
		if name := m[1] + "/" + m[2]; slices.Contains(c.all, name) && !slices.Contains(c.gone, name) {
			c.gone = append(c.gone, name)
		}
	} else if m := stepLine.FindStringSubmatch(line); m != nil && slices.Contains(c.steps, m[2]) {
		c.step = m[2]
	}
	if len(c.unsent) > 0 {
		select {
		case c.more <- struct{}{}:
		default: // the write that is waiting takes these along
		}
	}
}

// back takes a name off those that were taken away: it is there again.
func (c *collector) back(name string) {
	c.gone = slices.DeleteFunc(c.gone, func(gone string) bool { return gone == name })
}

// applied gives the names of what the commands applied and left in the environment, in the order of the first line
// that names one.
func (c *collector) applied() []string {
	return slices.DeleteFunc(slices.Clone(c.all), func(name string) bool { return slices.Contains(c.gone, name) })
}

// failedStep names the deploy command that was going on when the commands ended, in the words of their error.
func (c *collector) failedStep() string {
	if c.step == "" {
		return ""
	}
	return fmt.Sprintf(" %q", c.step)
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
	c.line.rest(c.read)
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
