package api

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vbrhino/ploceus/internal/login"
)

// atProvider answers every sign-in the same way, after hold is closed when there is one.
type atProvider struct {
	hold chan struct{}
	err  error
}

func (atProvider) SignInURL(string) string { return "" }

func (p atProvider) Identify(ctx context.Context, _, _, _ string) (login.Identity, error) {
	if p.hold != nil {
		select {
		case <-p.hold:
		case <-ctx.Done():
			return login.Identity{}, ctx.Err()
		}
	}
	return login.Identity{}, p.err
}

// comes starts a sign-in and gives how it ends.
func comes(ctx context.Context, s *signIns, place string, p atProvider) chan error {
	ended := make(chan error, 1)
	go func() {
		_, err := s.identify(ctx, place, p, inSession{})
		ended <- err
	}()
	synctest.Wait()
	return ended
}

// over says how a sign-in ended, or that it goes on.
func over(ended chan error) (error, bool) {
	synctest.Wait()
	select {
	case err := <-ended:
		return err, true
	default:
		return nil, false
	}
}

// Catches: a place that takes every turn so that others wait, or whose third sign-in is refused at once instead of
// waiting for one of its own.
func TestAPlaceHasTwoTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, hangs := &signIns{}, atProvider{hold: make(chan struct{})}
		first, one := context.WithCancel(t.Context())
		a := comes(first, s, "a", hangs)
		comes(t.Context(), s, "a", hangs)
		third := comes(t.Context(), s, "a", hangs)
		if err, ended := over(comes(t.Context(), s, "b", atProvider{})); !ended || err != nil {
			t.Error("another place waits", err)
		}
		if _, ended := over(third); ended || len(s.all) != 2 {
			t.Error("the third of a place doesn't wait", len(s.all))
		}
		one()
		<-a
		if _, ended := over(third); ended || len(s.all) != 2 {
			t.Error("the third doesn't get the turn that is free", len(s.all))
		}
		close(hangs.hold)
		if err := <-third; err != nil {
			t.Error(err)
		}
	})
}

// Catches: a sign-in that waits for ever, or goes on waiting although who asked is gone, and a turn that is given back by
// who never had it.
func TestAWaitForATurnEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, hangs := &signIns{}, atProvider{hold: make(chan struct{})}
		for _, place := range []string{"a", "a", "b", "b"} {
			comes(t.Context(), s, place, hangs)
		}
		start := time.Now()
		if err := <-comes(t.Context(), s, "c", hangs); !errors.Is(err, signingIn) || time.Since(start) != 5*time.Second {
			t.Error("waited", time.Since(start), err)
		}
		gone, hangUp := context.WithCancel(t.Context())
		start = time.Now()
		ofEverybody, ofItsPlace := comes(gone, s, "c", hangs), comes(gone, s, "a", hangs)
		time.Sleep(time.Second)
		hangUp()
		<-ofEverybody
		<-ofItsPlace
		if time.Since(start) != time.Second || len(s.all) != 4 || len(s.places["a"].turns) != 2 || s.places["c"] != nil {
			t.Error("after they hang up", time.Since(start), len(s.all), s.places)
		}
		close(hangs.hold)
		synctest.Wait()
		if len(s.all) != 0 || len(s.places) != 0 {
			t.Error("kept when all are done", len(s.all), s.places)
		}
	})
}

// Catches: somebody who tries codes without end, or a limit that shuts out others, lasts for ever, or lets who was
// waiting already go past it.
func TestTwentyRefusedSignInsShutAPlaceForAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, refuses := &signIns{}, atProvider{err: login.Refused("no")}
		try := func(place string) error { return <-comes(t.Context(), s, place, refuses) }
		for range badSignIns - 1 {
			if err := try("a"); errors.Is(err, tooManyBad) {
				t.Fatal(err)
			}
		}
		slow := atProvider{hold: make(chan struct{}), err: login.Refused("no")}
		first, _, queued := comes(t.Context(), s, "a", slow), comes(t.Context(), s, "a", slow), comes(t.Context(), s, "a", slow)
		close(slow.hold)
		<-first
		if err := <-queued; !errors.Is(err, tooManyBad) {
			t.Error("who waited goes past it", err)
		}
		if err := try("a"); !errors.Is(err, tooManyBad) {
			t.Error("after twenty", err)
		}
		if err := try("b"); errors.Is(err, tooManyBad) {
			t.Error("another place", err)
		}
		time.Sleep(badWithin - time.Second)
		if err := try("a"); !errors.Is(err, tooManyBad) {
			t.Error("within the minute", err)
		}
		time.Sleep(time.Second)
		if err := try("a"); errors.Is(err, tooManyBad) {
			t.Error("after the minute", err)
		}
	})
}

// Catches: an outage of the provider that shuts everybody out after it, and a limit on the one place that everybody has
// on a loopback address.
func TestWhatIsNotCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &signIns{}
		for name, c := range map[string]struct {
			place string
			err   error
		}{"a provider that fails": {"a", errors.New("down")}, "without places": {noPlaceName, login.Refused("no")}} {
			for range badSignIns + 1 {
				if err := <-comes(t.Context(), s, c.place, atProvider{err: c.err}); errors.Is(err, tooManyBad) {
					t.Fatal(name, err)
				}
			}
		}
		hangs := atProvider{hold: make(chan struct{})}
		for range signInsAtOnce {
			comes(t.Context(), s, noPlaceName, hangs)
		}
		if len(s.all) != 4 {
			t.Error("without places,", len(s.all), "at once")
		}
		close(hangs.hold)
	})
}

// Catches: a map that grows with every address a stranger has, or a full one that lets newcomers in uncounted, or forgets
// who is shut out.
func TestOnlySoManyPlacesAreKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &signIns{}
		try := func(place string) error {
			return <-comes(t.Context(), s, place, atProvider{err: login.Refused("no")})
		}
		for i := range placesAtMost {
			try(strconv.Itoa(i))
		}
		for i := range badSignIns {
			try("new" + strconv.Itoa(i))
		}
		if len(s.places) != placesAtMost+1 {
			t.Error("kept", len(s.places))
		}
		if err := try("one more"); !errors.Is(err, tooManyBad) {
			t.Error("newcomers don't share a place", err)
		}
		time.Sleep(badWithin)
		try("later")
		if len(s.places) != 1 {
			t.Error("kept after their minute:", len(s.places))
		}
	})
}
