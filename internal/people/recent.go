package people

import (
	"errors"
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
	done  chan struct{}
	d     Directory
	err   error
	stale bool // something changed while it was asked, so it may be from before
}

// Read gives everybody.
func (c *Cache) Read() (Directory, error) {
	for {
		if a := c.read(); !a.stale {
			return a.d, a.err
		}
	}
}

func (c *Cache) read() *asking {
	c.mu.Lock()
	if !c.at.IsZero() && time.Since(c.at) < keptFor {
		defer c.mu.Unlock()
		return &asking{d: c.d}
	}
	a := c.asking
	if a != nil {
		c.mu.Unlock()
		<-a.done
		return a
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
	if !a.stale {
		c.asking = nil
		if a.err == nil {
			c.d, c.at = a.d, start
		}
	}
	close(a.done)
	return a
}

// drop makes every read that follows ask again, and one that goes on worthless.
func (c *Cache) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.asking != nil {
		c.asking.stale = true
	}
	c.at, c.asking = time.Time{}, nil
}

// Hold is that of this package: do gets what was just read, never what is kept.
func (c *Cache) Hold(do func(Directory) error) error { return Hold(c.K, do) }

// NewSession is that of this package, after which the next read asks again.
func (c *Cache) NewSession(issuer, subject, login string, logged bool, now time.Time) (string, error) {
	token, err := NewSession(c.K, issuer, subject, login, logged, now)
	// Nothing was written for these, and whoever signs in over and over must not keep everybody reading.
	if !errors.Is(err, ErrNoAdmin) && !errors.Is(err, ErrNotApproved) && !errors.Is(err, ErrRequest) && !errors.Is(err, ErrFull) {
		c.drop()
	}
	return token, err
}

// Grant is that of this package, after which the next read asks again: the code comes back within milliseconds.
func (c *Cache) Grant(issuer, token, challenge string, now time.Time) (string, error) {
	defer c.drop()
	return Grant(c.K, issuer, token, challenge, now)
}

// Redeem is that of this package. Anybody can send this, so what is kept refuses first, without the lock; after a write
// the next read asks again.
func (c *Cache) Redeem(issuer, code, secret string, now time.Time) (token, login string, seconds int, err error) {
	d, err := c.Read()
	if err == nil {
		_, err = d.redeemable(issuer, code, secret, now)
	}
	if err != nil {
		return "", "", 0, err
	}
	defer c.drop()
	return Redeem(c.K, issuer, code, secret, now)
}

// IssueKey is that of this package: nothing of the person changes, so what is kept stays.
func (c *Cache) IssueKey(issuer, token string, now time.Time) (string, int, error) {
	return IssueKey(c.K, issuer, token, now)
}

// Decide is that of this package, after which the next read asks again.
func (c *Cache) Decide(d Decision, now time.Time) error {
	defer c.drop()
	return Decide(c.K, d, now)
}

// ChangeTeam is that of this package, after which the next read asks again.
func (c *Cache) ChangeTeam(t TeamChange, now time.Time) error {
	defer c.drop()
	return ChangeTeam(c.K, t, now)
}

// PickTeam is that of this package, after which the next read asks again when something was written.
func (c *Cache) PickTeam(issuer, key, team string, now time.Time) error {
	wrote, err := PickTeam(c.K, issuer, key, team, now)
	var denied Denial
	if wrote || err != nil && !errors.As(err, &denied) {
		c.drop()
	}
	return err
}

// SignOut is that of this package, after which the next read asks again.
func (c *Cache) SignOut(token string, now time.Time) error {
	defer c.drop()
	return SignOut(c.K, token, now)
}
