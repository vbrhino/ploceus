package people

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	said   string // the last failure of the values of the chart
}

type asking struct {
	done  chan struct{}
	d     Directory
	err   error
	stale bool // something changed while it was asked, so it may be from before
}

// say writes why the values of the chart can't be read, once while it stays so. The server has nowhere else to say it.
func (c *Cache) say(why string) {
	if why != "" && why != c.said {
		fmt.Fprintln(os.Stderr, why)
	}
	c.said = why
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
			c.say(a.d.unanswered)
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
func (c *Cache) Hold(ctx context.Context, by Waiter, do func(Directory) error) error {
	return Hold(ctx, c.K, by, do)
}

// NewSession is that of this package, after which the next read asks again.
func (c *Cache) NewSession(ctx context.Context, issuer, subject, login string, logged bool, now time.Time) (string, error) {
	token, err := NewSession(ctx, c.K, issuer, subject, login, logged, now)
	// Nothing was written for these, and whoever signs in over and over must not keep everybody reading.
	if !errors.Is(err, ErrNoAdmin) && !errors.Is(err, ErrNotApproved) && !errors.Is(err, ErrRequest) && !errors.Is(err, ErrFull) {
		c.changed(err)
	}
	return token, err
}

// changed is drop after what may have written: who got no turn did not.
func (c *Cache) changed(err error) {
	if !errors.Is(err, ErrBusy) {
		c.drop()
	}
}

// Grant is that of this package, after which the next read asks again: the code comes back within milliseconds.
func (c *Cache) Grant(ctx context.Context, issuer, token, challenge string, now time.Time) (string, error) {
	code, err := Grant(ctx, c.K, issuer, token, challenge, now)
	c.changed(err)
	return code, err
}

// Redeem is that of this package. Anybody can send this, so what is kept refuses first, without the lock; after a write
// the next read asks again.
func (c *Cache) Redeem(ctx context.Context, issuer, code, secret string, now time.Time) (token, login string, seconds int, err error) {
	d, err := c.Read()
	if err == nil {
		_, err = d.redeemable(issuer, code, secret, now)
	}
	if err != nil {
		return "", "", 0, err
	}
	token, login, seconds, err = Redeem(ctx, c.K, issuer, code, secret, now)
	c.changed(err)
	return token, login, seconds, err
}

// IssueKey is that of this package: nothing of the person changes, so what is kept stays. That refuses first, so that
// who may have no key, such as who was just blocked, takes no turn.
func (c *Cache) IssueKey(ctx context.Context, issuer, token string, now time.Time) (string, int, error) {
	d, err := c.Read()
	if err == nil {
		_, err = d.keyHolder(issuer, token, now)
	}
	if err != nil {
		return "", 0, err
	}
	return IssueKey(ctx, c.K, issuer, token, now)
}

// Decide is that of this package, after which the next read asks again.
func (c *Cache) Decide(ctx context.Context, d Decision, now time.Time) error {
	err := Decide(ctx, c.K, d, now)
	c.changed(err)
	return err
}

// LetIn is that of this package, after which the next read asks again.
func (c *Cache) LetIn(ctx context.Context, a Account, team, by string, now time.Time) (Admitted, error) {
	got, err := LetIn(ctx, c.K, a, team, by, now)
	c.changed(err)
	return got, err
}

// Environments are those of the cluster.
func (c *Cache) Environments() ([]kube.Namespace, error) { return c.K.Environments() }

// First is that of this package, after which the next read asks again.
func (c *Cache) First(ctx context.Context, a Account, now time.Time) (bool, error) {
	named, err := First(ctx, c.K, a, now)
	c.changed(err)
	return named, err
}

// ChangeTeam is that of this package, after which the next read asks again.
func (c *Cache) ChangeTeam(ctx context.Context, t TeamChange, now time.Time) error {
	err := ChangeTeam(ctx, c.K, t, now)
	c.changed(err)
	return err
}

// PickTeam is that of this package, after which the next read asks again when something was written.
func (c *Cache) PickTeam(ctx context.Context, issuer, key, team string, now time.Time) error {
	wrote, err := PickTeam(ctx, c.K, issuer, key, team, now)
	var denied Denial
	if wrote || err != nil && !errors.As(err, &denied) {
		c.changed(err)
	}
	return err
}

// SignOut is that of this package, after which the next read asks again. A session that is kept nowhere is over, and
// takes no turn.
func (c *Cache) SignOut(ctx context.Context, token string, now time.Time) error {
	d, err := c.Read()
	if err != nil {
		return err
	}
	if _, i := d.kept(token); i < 0 {
		return nil
	}
	err = SignOut(ctx, c.K, token, now)
	c.changed(err)
	return err
}
