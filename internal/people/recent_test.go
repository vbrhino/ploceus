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
		var old atomic.Int32
		for range 10 {
			wg.Go(func() {
				if d, _ := c.Read(); len(d.Problems) != 2 {
					old.Add(1)
				}
			})
		}
		synctest.Wait() // every one of the ten is blocked: waiting for the read, or asking by itself
		asked := n.Load()
		c.drop() // something changed while the read ran
		close(release)
		wg.Wait()
		if asked != 1 {
			t.Error("ten asked,", asked, "questions")
		}
		if old.Load() != 0 {
			t.Error(old.Load(), "got what was read before the change")
		}
		if d, _ := c.Read(); n.Load() != 2 || len(d.Problems) != 2 {
			t.Error("the answer of after the change isn't kept", n.Load(), len(d.Problems))
		}
	})
}

// Catches: a reading that began before a block, that lands after it and lets them in for two seconds more.
func TestAReadThatBeganBeforeTheBlock(t *testing.T) {
	k, _, _ := fake(t, standing(Approved))
	read, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	c := &Cache{K: k, Load: func() (Directory, error) {
		d, err := Read(k)
		once.Do(func() {
			close(read)
			<-release
		})
		return d, err
	}}
	bob, got := Key(GitHub, "2"), make(chan string, 1)
	go func() {
		d, _ := c.Read()
		got <- d.People[bob].State
	}()
	<-read
	if err := c.Decide(t.Context(), byAlice(Block, bob, "n2"), now); err != nil {
		t.Fatal(err)
	}
	close(release)
	if state := <-got; state != Blocked {
		t.Error("who asked before the block reads", state)
	}
	if d, err := c.Read(); err != nil || d.People[bob].State != Blocked {
		t.Error("after it", d.People[bob].State, err)
	}
}

// Catches: a sign-in that writes nothing and still throws away what is read, so that one who is blocked and keeps trying
// keeps everybody waiting.
func TestASignInThatWritesNothingKeepsWhatWasRead(t *testing.T) {
	k, _, _ := fake(t, standing(Blocked))
	var n atomic.Int32
	c := &Cache{K: k, Load: func() (Directory, error) {
		n.Add(1)
		return Read(k)
	}}
	read := func() {
		if _, err := c.Read(); err != nil {
			t.Fatal(err)
		}
	}
	read()
	for subject, want := range map[string]error{"2": ErrNotApproved, "900": ErrRequest} {
		if _, err := c.NewSession(t.Context(), GitHub, subject, "x", false, now); !errors.Is(err, want) {
			t.Fatal(err)
		}
		read()
	}
	if n.Load() != 1 {
		t.Error("read", n.Load(), "times")
	}
}

// Catches: what was read while a decision was written, before the patch, kept and given to who asks after it.
func TestAReadDuringADecisionIsNotKept(t *testing.T) {
	c := standing(Approved)
	c.Hold = "patch"
	k, _, _ := fake(t, c)
	cache := &Cache{K: k}
	bob := Key(GitHub, "2")
	done := make(chan error, 1)
	go func() { done <- cache.Decide(t.Context(), byAlice(Block, bob, "n2"), now) }()
	release := held(t)
	if d, err := cache.Read(); err != nil || d.People[bob].State != Approved {
		t.Error("before the patch", d.People[bob].State, err)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if d, err := cache.Read(); err != nil || d.People[bob].State != Blocked {
		t.Error("after it", d.People[bob].State, err)
	}
}
