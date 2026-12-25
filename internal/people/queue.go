package people

// The lock of everything about people. The server is one process: without it two who ask at once would both find room
// for one more. Each holder asks Kubernetes several things, so what one person can have waiting is limited, and what
// takes something away doesn't wait behind the rest.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

const (
	// Beside the one of a person that holds the lock or is queued for it, so many wait outside the queue, and no longer
	// than this. A laptop sends one question for a key at a time, so this is two terminals and a page.
	outsideMost = 2
	outsideWait = 5 * time.Second // well within what the command line waits for an answer
	// After so many that take something away, one of the others goes.
	firstInARow = 4
)

// ErrBusy is who got no turn, so nothing was read or written for them: too much of theirs waits already, or they hung up.
var ErrBusy = errors.New("too many of your requests are being worked on; try again in a moment")

// Waiter is who the lock is waited for. The zero value is a person without a key, and is limited like any.
type Waiter struct {
	key                  string
	first, begun, itself bool
}

// For is a request of the person with this key, before it wrote anything.
func For(key string) Waiter { return Waiter{key: key} }

// Begun is a request of the person with this key that has written, and finishes: it is never refused, and waits also
// when they hung up. It takes the place of the person like any request, or what follows their requests would pile up.
func Begun(key string) Waiter { return Waiter{key: key, begun: true} }

// Itself is the server, for its loops: nobody sends those, so they are never refused.
var Itself = Waiter{begun: true, itself: true}

// First is for what takes something away: it waits for the one that holds the lock and for others that take something
// away, not for the rest of the queue.
func (w Waiter) First() Waiter {
	w.first = true
	return w
}

// queue is a lock that is taken in an order. The zero value is free.
type queue struct {
	mu          sync.Mutex
	taken       bool
	first, rest []chan struct{} // closed when it is their turn
	inARow      int             // of first, while one of rest waited
	// A person has one place for what takes away and one for the rest, or their own questions would hold up their block.
	// The key is there while the place is taken; the value are those who wait for it, the begun ones ahead.
	places map[place][]waiting
}

// Queued is how many wait for the lock in its queue: those that go first, and the rest. Only tests ask, also those of
// the API, which can't see the order in any other way.
func Queued() (first, rest int) {
	changing.mu.Lock()
	defer changing.mu.Unlock()
	return len(changing.first), len(changing.rest)
}

type place struct {
	key   string
	first bool
}

type waiting struct {
	turn  chan struct{} // closed when the place is theirs
	begun bool
}

var changing queue

// take waits for the turn of w; release gives it on. Without one the error is ErrBusy.
func (q *queue) take(ctx context.Context, w Waiter) (release func(), err error) {
	if w.begun {
		ctx = context.WithoutCancel(ctx)
	}
	leave := func() {}
	if !w.itself {
		if leave, err = q.place(ctx, place{w.key, w.first}, w.begun); err != nil {
			return nil, err
		}
	}
	if err := q.join(ctx, w.first); err != nil {
		leave()
		return nil, err
	}
	return func() {
		// In this order: the next request of this person isn't queued yet when the next turn is chosen, so they never
		// take two turns in a row while somebody else waits in the same part of the queue, or two of those that go first.
		q.next()
		leave()
	}, nil
}

// place takes the one place of a person, or waits for it: shortly, and only a few, unless the request has begun.
func (q *queue) place(ctx context.Context, p place, begun bool) (leave func(), err error) {
	leave = func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if line := q.places[p]; len(line) == 0 {
			delete(q.places, p)
		} else {
			close(line[0].turn)
			q.places[p] = line[1:]
		}
	}
	q.mu.Lock()
	line, taken := q.places[p]
	if !taken {
		if q.places == nil {
			q.places = map[place][]waiting{}
		}
		q.places[p] = nil
		q.mu.Unlock()
		return leave, nil
	}
	ahead := slices.IndexFunc(line, func(w waiting) bool { return !w.begun })
	if ahead < 0 {
		ahead = len(line)
	}
	if !begun && len(line)-ahead >= outsideMost {
		q.mu.Unlock()
		return nil, ErrBusy
	}
	turn := make(chan struct{})
	at := len(line)
	if begun {
		at = ahead
	}
	q.places[p] = slices.Insert(line, at, waiting{turn, begun})
	q.mu.Unlock()
	if begun {
		<-turn
		return leave, nil
	}
	select {
	case <-turn:
		return leave, nil
	case <-ctx.Done():
	case <-time.After(outsideWait):
	}
	q.mu.Lock()
	i := slices.IndexFunc(q.places[p], func(w waiting) bool { return w.turn == turn })
	if i >= 0 {
		q.places[p] = slices.Delete(q.places[p], i, i+1)
	}
	q.mu.Unlock()
	if i < 0 { // the place was given just now
		leave()
	}
	return nil, errors.Join(ErrBusy, ctx.Err())
}

// join waits in the queue for the lock. Who hung up gets none.
func (q *queue) join(ctx context.Context, first bool) error {
	turn := make(chan struct{})
	q.mu.Lock()
	switch {
	case !q.taken:
		q.taken = true
		close(turn)
	case first:
		q.first = append(q.first, turn)
	default:
		q.rest = append(q.rest, turn)
	}
	q.mu.Unlock()
	select {
	case <-turn:
	case <-ctx.Done():
	}
	if ctx.Err() == nil {
		return nil
	}
	q.mu.Lock()
	waits := func(c chan struct{}) bool { return c == turn }
	n := len(q.first) + len(q.rest)
	q.first, q.rest = slices.DeleteFunc(q.first, waits), slices.DeleteFunc(q.rest, waits)
	mine := n == len(q.first)+len(q.rest) // it was given, so it goes on to the next
	q.mu.Unlock()
	if mine {
		q.next()
	}
	return errors.Join(ErrBusy, ctx.Err())
}

// next gives the lock to who is next, or lets it go.
func (q *queue) next() {
	q.mu.Lock()
	defer q.mu.Unlock()
	var turn chan struct{}
	switch {
	case len(q.first) > 0 && (len(q.rest) == 0 || q.inARow < firstInARow):
		turn, q.first = q.first[0], q.first[1:]
		if len(q.rest) > 0 {
			q.inARow++
		} else {
			q.inARow = 0
		}
	case len(q.rest) > 0:
		turn, q.rest, q.inARow = q.rest[0], q.rest[1:], 0
	default:
		q.taken, q.inARow = false, 0
		return
	}
	close(turn)
}
