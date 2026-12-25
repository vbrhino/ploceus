package deploy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	maxSteps    = 20 // of one deploy that is kept; what comes after goes in the last one
	maxStepName = 40
	tenth       = 100 * time.Millisecond
)

// stopwatch divides a deploy into steps. A step lasts until the next one begins, so nothing falls in between.
type stopwatch struct {
	begun time.Time
	names []string
	at    []time.Duration
	line  []byte
	step  func() // told of each step that a command announces
}

// watch follows the deploy that runs, as output does.
var watch = &stopwatch{}

func (s *stopwatch) begin(name string, at time.Duration) {
	if len(s.at) == 0 {
		at = 0 // what happened before the first step belongs to it
	}
	s.names, s.at = append(s.names, name), append(s.at, at.Round(tenth))
}

var stepLine = regexp.MustCompile(`^==> (\S+) (.+)$`)

// Write follows the steps that deployScript announces, on the clock of this machine: that of a container can differ.
func (s *stopwatch) Write(p []byte) (int, error) {
	s.line = append(s.line, p...)
	for {
		line, rest, whole := bytes.Cut(s.line, []byte("\n"))
		if !whole {
			return len(p), nil
		}
		if m := stepLine.FindSubmatch(line); m != nil {
			if _, err := time.Parse(time.RFC3339, string(m[1])); err == nil { // Helm and others print arrows too
				s.begin(string(m[2]), time.Since(s.begun))
				if s.step != nil {
					s.step()
				}
			}
		}
		s.line = rest
	}
}

func (s *stopwatch) steps(end time.Duration) []kube.Step {
	steps := []kube.Step{}
	for i, name := range s.names {
		until := end.Round(tenth)
		if i+1 < len(s.at) {
			until = s.at[i+1]
		}
		ms := (until - s.at[i]).Milliseconds()
		if i >= maxSteps {
			steps[maxSteps-1].Name = "Other steps"
			steps[maxSteps-1].MS += ms
			continue
		}
		if r := []rune(name); len(r) > maxStepName {
			name = string(r[:maxStepName])
		}
		steps = append(steps, kube.Step{Name: name, MS: ms})
	}
	return steps
}

func seconds(ms int64) string { return fmt.Sprintf("%.1f s", float64(ms)/1000) }

func printTimes(out io.Writer, now kube.Took, before []kube.Took) {
	line := "took " + seconds(now.Total())
	if len(before) > 0 {
		line += ", and " + seconds(before[0].Total()) + " the time before"
	}
	fmt.Fprintln(out, line)
	for _, s := range now.Steps {
		fmt.Fprintf(out, "%8s  %s\n", seconds(s.MS), s.Name)
	}
}

// timed runs a deploy, ends its attempt and, when it succeeded, keeps where its time went. The earlier times are read
// while it runs. The new ones are written after the end, which tells whether the deploy still has its entry: one that was
// taken over or removed meanwhile would undo what came after it. Neither can make the deploy fail.
func timed(a *attempt, deploy func() error) (took kube.Took, before []kube.Took, err error) {
	k := a.k // steady: these calls end in time, so that a cluster that is gone doesn't hold up the end
	var unread, unwritten error
	var beside sync.WaitGroup
	beside.Go(func() { before, unread = k.Times(a.repo) })
	err = deploy()
	beside.Wait()
	took = kube.Took{At: kube.Now(), Steps: watch.steps(time.Since(watch.begun))}
	a.end(err)
	if err == nil && unread == nil && !a.lost { // writing after a failed read would wipe the older ones
		unwritten = k.RecordTimes(a.repo, kube.Remember(before, took))
	}
	if why := errors.Join(unread, unwritten); err == nil && why != nil {
		fmt.Fprintf(output, "note: the environment doesn't keep the times of this deploy: %v\n", why)
	}
	return took, before, err
}
