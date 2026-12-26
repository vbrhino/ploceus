package api

// Turns at the provider. Asking it takes a while, and whoever can reach the page can ask for it, so only a few ask at
// once, and of one place only some of those: whoever keeps trying keeps others waiting no longer than that.

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/login"
)

const (
	signInsAtOnce  = 4 // ask the provider at once
	signInsOfPlace = 2 // of those, at most from one place
	signInWait     = 5 * time.Second
	badSignIns     = 20 // refused in badWithin, and a place gets no new session until that is over
	badWithin      = time.Minute
	placesAtMost   = 4096
	everyOther     = "others" // the place that newcomers share when no more are kept
)

var (
	signingIn  = Problem{http.StatusServiceUnavailable, "many are signing in at once; try again"}
	tooManyBad = Problem{http.StatusTooManyRequests, "too many sign-ins from this place failed; try again in a minute"}
)

// noPlaceName is that of everybody where places aren't told apart: nothing is counted.
const noPlaceName = ""

// place is what is kept of where sign-ins come from: its turns, and what was refused of late.
type place struct {
	name  string
	turns chan struct{}
	users int // that hold a turn or wait for one
	bad   int
	since time.Time // of the first of the bad ones
}

func (p *place) live(now time.Time) bool { return p.bad > 0 && now.Sub(p.since) < badWithin }

func (p *place) shut(now time.Time) bool { return p.live(now) && p.bad >= badSignIns }

// signIns is ready as its zero value.
type signIns struct {
	mu     sync.Mutex
	all    chan struct{} // the turns of everybody
	places map[string]*place
	swept  time.Time
}

// join gives the turns of everybody and the place of a request, which is kept until leave.
func (s *signIns) join(name string) (chan struct{}, *place) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.all == nil {
		s.all, s.places = make(chan struct{}, signInsAtOnce), map[string]*place{}
	}
	if name == noPlaceName {
		return s.all, nil
	}
	p := s.places[name]
	if p == nil {
		now := time.Now()
		if now.Sub(s.swept) >= badWithin || len(s.places) >= placesAtMost {
			s.sweep(now)
		}
		if len(s.places) >= placesAtMost {
			name = everyOther
			p = s.places[name]
		}
		if p == nil {
			p = &place{name: name, turns: make(chan struct{}, signInsOfPlace)}
			s.places[name] = p
		}
	}
	p.users++
	return s.all, p
}

func (s *signIns) sweep(now time.Time) {
	s.swept = now
	for name, p := range s.places {
		if p.users == 0 && !p.live(now) {
			delete(s.places, name)
		}
	}
}

// leave forgets a place that has nothing to keep it.
func (s *signIns) leave(p *place) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.users--; p.users == 0 && !p.live(time.Now()) {
		delete(s.places, p.name)
	}
}

func (s *signIns) shut(p *place) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return p != nil && p.shut(time.Now())
}

func (s *signIns) refused(p *place) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p == nil {
		return
	}
	now := time.Now()
	if !p.live(now) {
		p.bad, p.since = 0, now
	}
	p.bad++
}

// take waits for a turn in c.
func take(wait context.Context, c chan struct{}) bool {
	select {
	case c <- struct{}{}:
		return true
	case <-wait.Done():
		return false
	}
}

// identify asks the provider who signed in, a few at a time. The turn is given back before anything else is waited for:
// who waits for the lock of the people mustn't keep others from the provider.
func (s *signIns) identify(ctx context.Context, name string, provider login.Provider, in inSession) (login.Identity, error) {
	all, p := s.join(name)
	if p != nil {
		defer s.leave(p)
	}
	if s.shut(p) {
		return login.Identity{}, tooManyBad
	}
	wait, cancel := context.WithTimeout(ctx, signInWait)
	defer cancel()
	// The turn of the place first: who waits for one of theirs holds none of everybody's.
	if p != nil {
		if !take(wait, p.turns) {
			return login.Identity{}, signingIn
		}
		defer func() { <-p.turns }()
	}
	if !take(wait, all) {
		return login.Identity{}, signingIn
	}
	defer func() { <-all }()
	// Once more: the wait can have been long, and others of the place were refused meanwhile.
	if s.shut(p) {
		return login.Identity{}, tooManyBad
	}
	who, err := provider.Identify(ctx, in.Code, in.State, in.Key)
	var refused login.Refused
	if errors.As(err, &refused) {
		s.refused(p)
	}
	return who, err
}
