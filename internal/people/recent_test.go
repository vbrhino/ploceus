package people

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// loads counts the reads of a cache, and gives the directory of the moment: its number of problems says which.
type loads struct {
	n      atomic.Int32
	broken atomic.Bool
}

func (l *loads) load() (Directory, error) {
	n := l.n.Add(1)
	if l.broken.Load() {
		return Directory{}, errors.New("no list")
	}
	return Directory{Problems: make([]string, n)}, nil
}

// Catches: a question to the cluster for every request, one who is blocked with kubectl staying in, or an old list that
// answers when the new one can't be read.
func TestTheDirectoryIsAtMostTwoSecondsOld(t *testing.T) {
	l := &loads{}
	c := &Cache{Load: l.load}
	ask := func() int {
		d, err := c.Read()
		if err != nil {
			return -1
		}
		return len(d.Problems)
	}
	if a, b := ask(), ask(); a != 1 || b != 1 {
		t.Error("asked again at once", a, b)
	}
	c.mu.Lock()
	c.at = time.Now().Add(-keptFor) // two seconds later
	c.mu.Unlock()
	if got := ask(); got != 2 {
		t.Error("an old one after two seconds", got)
	}
	c.mu.Lock()
	c.at = time.Now().Add(-keptFor)
	c.mu.Unlock()
	l.broken.Store(true)
	if a, b := ask(), ask(); a != -1 || b != -1 {
		t.Error("answered without reading", a, b)
	}
	l.broken.Store(false)
	if got := ask(); got != 5 {
		t.Error("after it works again", got)
	}
}

// Catches: every request that starts its own kubectl, and an answer of before a change that is kept after it, so that a
// session that was ended still counts.
func TestOneReadAtATimeAndNoneFromBeforeAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		release := make(chan struct{})
		c := &Cache{Load: func() (Directory, error) {
			i := n.Add(1)
			if i == 1 {
				<-release
			}
			return Directory{Problems: make([]string, i)}, nil
		}}
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { _, _ = c.Read() })
		}
		synctest.Wait() // every one of the ten is blocked: waiting for the read, or asking by itself
		asked := n.Load()
		c.drop() // something changed while the read ran
		close(release)
		wg.Wait()
		if asked != 1 {
			t.Error("ten asked,", asked, "questions")
		}
		before := n.Load()
		if d, _ := c.Read(); n.Load() != before+1 || len(d.Problems) != int(before)+1 {
			t.Error("kept what was read before the change", n.Load(), len(d.Problems))
		}
	})
}
