package people

import (
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// keptFor is how old the directory of the server may be: a change with kubectl counts after this.
const keptFor = 2 * time.Second

// Cache is the directory as the server asks it, at every request: at most 2 s old, one question at a time, and never an
// old one when it can't be read. It shares nothing with what is kept of other answers.
type Cache struct {
	K kube.Cluster
	// Load replaces Read of K in a test.
	Load func() (Directory, error)

	mu     sync.Mutex
	d      Directory
	at     time.Time // zero: nothing is kept
	asking *asking
}

type asking struct {
	done chan struct{}
	d    Directory
	err  error
}

// Read gives everybody.
func (c *Cache) Read() (Directory, error) {
	c.mu.Lock()
	if !c.at.IsZero() && time.Since(c.at) < keptFor {
		defer c.mu.Unlock()
		return c.d, nil
	}
	a := c.asking
	if a != nil {
		c.mu.Unlock()
		<-a.done
		return a.d, a.err
	}
	a = &asking{done: make(chan struct{})}
	c.asking = a
	c.mu.Unlock()
	start := time.Now()
	load := c.Load
	if load == nil {
		load = func() (Directory, error) { return Read(c.K) }
	}
	a.d, a.err = load()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.asking == a { // else something changed while it was asked, and it may be from before
		c.asking = nil
		if a.err == nil {
			c.d, c.at = a.d, start
		}
	}
	close(a.done)
	return a.d, a.err
}

// drop makes every read that follows ask again.
func (c *Cache) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.asking = time.Time{}, nil
}

// NewSession is that of this package, after which the next read asks again.
func (c *Cache) NewSession(issuer, subject, login string, now time.Time) (string, error) {
	defer c.drop()
	return NewSession(c.K, issuer, subject, login, now)
}

// Approve is that of this package, after which the next read asks again.
func (c *Cache) Approve(key, login, by string, now time.Time) error {
	defer c.drop()
	return Approve(c.K, key, login, by, now)
}

// SignOut is that of this package, after which the next read asks again.
func (c *Cache) SignOut(token string, now time.Time) error {
	defer c.drop()
	return SignOut(c.K, token, now)
}
