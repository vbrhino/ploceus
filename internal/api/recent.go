package api

import (
	"cmp"
	"context"
	"sync"
	"time"
)

const (
	keptFor  = 2 * time.Second  // shorter than the page waits before it asks again
	atOnce   = 8                // questions to the cluster; each starts a few kubectl processes
	askLimit = 30 * time.Second // for one question, however many of its calls are slow
)

// recent asks the cluster once for everybody who asks the same at about the same time. The zero value works.
type recent struct {
	kept    time.Duration // keptFor, unless a test says otherwise
	mu      sync.Mutex
	flights map[string]*flight
	slots   chan struct{}
}

type flight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiting int
	v       any
	err     error
}

func (c *recent) get(ctx context.Context, key string, ask func(context.Context) (any, error)) (any, error) {
	c.mu.Lock()
	f := c.flights[key]
	if f == nil {
		// Its own context: the question goes on as long as anybody waits for it, not only the first who asked.
		own, cancel := context.WithTimeout(context.WithoutCancel(ctx), askLimit)
		f = &flight{done: make(chan struct{}), cancel: cancel}
		if c.flights == nil {
			c.flights = map[string]*flight{}
		}
		c.flights[key] = f
		go c.fly(own, key, f, ask)
	}
	f.waiting++
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.v, f.err
	case <-ctx.Done():
		c.mu.Lock()
		defer c.mu.Unlock()
		if f.waiting--; f.waiting == 0 {
			select {
			case <-f.done:
			default:
				f.cancel()
				c.forget(key, f)
			}
		}
		return nil, ctx.Err()
	}
}

func (c *recent) fly(ctx context.Context, key string, f *flight, ask func(context.Context) (any, error)) {
	defer f.cancel()
	release, err := c.slot(ctx)
	if err == nil {
		f.v, err = ask(ctx)
		release()
	}
	f.err = err
	close(f.done)
	time.AfterFunc(cmp.Or(c.kept, keptFor), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.forget(key, f)
	})
}

// forget is called with the lock held. A newer question under the same key stays.
func (c *recent) forget(key string, f *flight) {
	if c.flights[key] == f {
		delete(c.flights, key)
	}
}

// drop makes every question that follows a new one; after a change no answer of before counts.
func (c *recent) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flights = nil
}

// slot waits until one of the few questions at a time may start; release gives it back.
func (c *recent) slot(ctx context.Context) (release func(), err error) {
	c.mu.Lock()
	if c.slots == nil {
		c.slots = make(chan struct{}, atOnce)
	}
	slots := c.slots
	c.mu.Unlock()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
