package api

// Who gets a turn for the lock of the people.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// floods counts the answers of requests that are sent at once, by status.
type floods struct {
	mu   sync.Mutex
	said map[int]int
	wg   sync.WaitGroup
}

// flooded holds the lock of s. However the test ends, it is let go and then every request is waited for: one that runs on
// past its test would find the real kubectl.
func flooded(t *testing.T, s *Service) (f *floods, release func()) {
	t.Helper()
	f = &floods{said: map[int]int{}}
	t.Cleanup(f.wg.Wait)
	holds, free := make(chan struct{}), make(chan struct{})
	f.wg.Go(func() {
		err := s.People.Hold(context.Background(), people.Itself, func(people.Directory) error {
			close(holds)
			<-free
			return nil
		})
		if err != nil {
			t.Error(err)
			close(holds)
		}
	})
	<-holds
	release = sync.OnceFunc(func() { close(free) })
	t.Cleanup(release)
	return f, release
}

func (f *floods) send(t *testing.T, request func() *httptest.ResponseRecorder) {
	f.wg.Go(func() {
		res := request()
		// Of one person only so many are in progress at all.
		if said := res.Body.String(); res.Code == http.StatusTooManyRequests && said != people.ErrBusy.Error()+"\n" && said != tooManyRunning.Text+"\n" {
			t.Error(res.Body)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.said[res.Code]++
	})
}

func (f *floods) count(status int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.said[status]
}

// Catches: creations of one person that all wait for the lock, or that are told the people can't be read.
func TestManyCreationsGetAFewTurns(t *testing.T) {
	making(t, blueList("bea", "approved", ""))
	s := inBlue()
	f, release := flooded(t, s)
	for range 200 {
		f.send(t, func() *httptest.ResponseRecorder { return create(s, time.Minute) })
	}
	kubetest.Eventually(t, "the refusals", func() bool { return f.count(429) == 197 })
	release()
	f.wg.Wait()
	if f.count(200) != 3 {
		t.Error(f.said)
	}
}

// Catches: an unshare that waits with the rest, so that who is taken out of an environment keeps it as long as that
// person's other requests take.
func TestAShareIsTakenBackAheadOfTheRest(t *testing.T) {
	s, _ := sharing(t, everybody(), keys["member"])
	f, release := flooded(t, s)
	to := func(action string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return shareWith(s, "owner", action, keys["member"], "member") }
	}
	for range 4 {
		f.send(t, to("share"))
	}
	kubetest.Eventually(t, "the places for the rest are taken", func() bool { return f.count(429) == 1 })
	taken := &floods{said: map[int]int{}}
	t.Cleanup(taken.wg.Wait)
	for range 4 {
		taken.send(t, to("unshare"))
	}
	kubetest.Eventually(t, "one too many", func() bool { return taken.count(429) > 0 })
	release()
	taken.wg.Wait()
	if taken.count(200) != 3 {
		t.Error("taken back:", taken.said)
	}
}

// Catches: a person who shares and takes back over and over keeping somebody else waiting for many turns.
func TestSharesThatKeepComingTakeFewTurns(t *testing.T) {
	// Every holder reads the people once; 4 is up to and with the read of who waits.
	s, _ := sharing(t, everybody(), keys["member"])
	reads := func() int {
		raw, err := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "calls"))
		if err != nil {
			t.Error(err)
		}
		return strings.Count(string(raw), "configmaps -l ploceus.dev/people")
	}
	f, release := flooded(t, s)
	var stop atomic.Bool
	t.Cleanup(func() { stop.Store(true) }) // before the lock is let go and the requests are waited for
	for _, action := range []string{"share", "unshare"} {
		for range 6 {
			f.wg.Go(func() {
				for !stop.Load() {
					if res := shareWith(s, "owner", action, keys["member"], "member"); res.Code == http.StatusTooManyRequests {
						time.Sleep(5 * time.Millisecond)
					} else if res.Code != http.StatusOK {
						t.Error(res.Code, res.Body)
						return
					}
				}
			})
		}
	}
	queued := func(first, rest int) func() bool {
		return func() bool { a, b := people.Queued(); return a == first && b == rest }
	}
	kubetest.Eventually(t, "the flood in the queue", queued(1, 1))
	had := make(chan int, 1)
	f.wg.Go(func() {
		n := 0
		if err := s.People.Hold(context.Background(), people.For("other"), func(people.Directory) error { n = reads(); return nil }); err != nil {
			t.Error(err)
		}
		had <- n
	})
	kubetest.Eventually(t, "somebody else in the queue", queued(1, 2))
	before := reads()
	release()
	if got := <-had - before; got > 4 {
		t.Error("turns until theirs:", got)
	}
}

// Catches: a binding that stays, or a clean-up that doesn't start, for as long as everything that was asked before takes.
func TestWhatFollowsADecisionGoesFirst(t *testing.T) {
	for name, c := range map[string]struct {
		follows func(s *Service)
		asks    bool // it is a request, with a turn of its own: the one who waits has had theirs when what follows comes
	}{
		"an environment that was closed": {func(s *Service) { s.lingering(context.Background(), "alpha") }, false},
		"an environment of who lost it":  {func(s *Service) { _, _ = s.closeNow(context.Background(), "alpha") }, false},
		"a share that was taken back":    {func(s *Service) { shareWith(s, "owner", "unshare", keys["member"], "member") }, true},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := sharing(t, everybody(), keys["member"])
			f, release := flooded(t, s)
			holds, free := make(chan struct{}), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(free) })
			t.Cleanup(letGo) // before the wait for the requests, also when this fails
			f.wg.Go(func() {
				if err := s.People.Hold(context.Background(), people.Itself, func(people.Directory) error {
					close(holds)
					<-free
					return nil
				}); err != nil {
					t.Error(err)
				}
			})
			queued := func(first, rest int) func() bool {
				return func() bool { a, b := people.Queued(); return a == first && b == rest }
			}
			kubetest.Eventually(t, "somebody else in the queue", queued(0, 1))
			f.wg.Go(func() { c.follows(s) })
			if c.asks {
				kubetest.Eventually(t, "the request ahead of them", queued(1, 1))
				release()
				<-holds
			}
			waiting := 1
			if c.asks {
				waiting = 0
			}
			kubetest.Eventually(t, "what follows ahead of them", queued(1, waiting))
			letGo()
			release()
		})
	}
}

// Catches: an environment that is made again and stays closed, because the page was closed meanwhile.
func TestAnOpenThatMadeItFinishesWithoutWhoAsked(t *testing.T) {
	s, written := cleaning(t, everybody(), closedAs("clean", keys["owner"]))
	put(t, "slow", "x")
	ctx, hangUp := context.WithCancel(t.Context())
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		res := httptest.NewRecorder()
		req := request("POST", "/api/environments/alpha", strings.NewReader(`{"action":"open"}`)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+keys["owner"]+".t")
		Mux(s.Routes()).ServeHTTP(res, req)
		done <- res
	}()
	kubetest.Eventually(t, "the environment on its way", func() bool {
		_, err := os.Stat(filepath.Join(os.Getenv("PLOCEUS_HOME"), "applying"))
		return err == nil
	})
	hangUp()
	put(t, "go", "x")
	if res, made := <-done, written(); res.Code != 200 || !strings.Contains(made, `"ploceus.dev/closed":null`) {
		t.Errorf("%d %s %s", res.Code, res.Body, made)
	}
}

// Catches: a choice of a team that holds a place of the sign-ins while it waits, so that a few who wait keep others from
// signing in.
func TestAPickThatWaitsTakesNoPlaceOfASignIn(t *testing.T) {
	cluster(t)
	s := teamed(&notes{}, func(d *people.Directory) {
		p := d.People[bea]
		p.State, p.Asked = people.Waiting, time.Now().UTC().Format(time.RFC3339)
		d.People[bea] = p
		d.Admins = map[string]bool{"carl": true}
	})
	f, release := flooded(t, s)
	f.send(t, func() *httptest.ResponseRecorder {
		return bare(s, "POST", "/api/me", `{"team":"blue"}`, "Bearer "+token)
	})
	kubetest.Eventually(t, "the pick on its way", func() bool { return s.picks.Load() == 1 })
	if n := s.signIns.asking(); n != 0 {
		t.Error("places of the sign-ins taken:", n)
	}
	release()
}
