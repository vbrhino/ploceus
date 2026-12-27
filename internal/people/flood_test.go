package people_test

// Many requests of one person at once, through the whole API.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// taken holds the lock until release is called.
func taken(t *testing.T) (release func()) {
	t.Helper()
	holds, free, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- people.Hold(context.Background(), kube.Cluster{}, people.Itself, func(people.Directory) error {
			close(holds)
			<-free
			return nil
		})
	}()
	select {
	case <-holds:
	case err := <-done:
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() {
		close(free)
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(release)
	return release
}

func calls(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(os.Getenv("FAKE_CLUSTER"), "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// answers counts what the requests that are over were told.
type answers struct {
	mu   sync.Mutex
	said map[int]int // by status
	wg   sync.WaitGroup
}

// answered is made before the lock is taken: however a test ends, the lock is let go and then every request is waited
// for. One that runs on past its test would find the real kubectl.
func answered(t *testing.T) *answers {
	a := &answers{said: map[int]int{}}
	t.Cleanup(a.wg.Wait)
	return a
}

func (a *answers) send(at terminal, session, path, body string) {
	a.wg.Go(func() {
		status, said := at.post(session, path, body)
		// Of one person only so many changes are in progress at all.
		if status == http.StatusTooManyRequests && said != people.ErrBusy.Error() && !strings.HasPrefix(said, "you have 20 changes in progress") {
			at.t.Error(path, said)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.said[status]++
	})
}

func (a *answers) count(status int) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.said[status]
}

// Catches: many sign-outs, keys, codes or approvals of one person that a block waits behind, or that hold it up in any
// other way: by a route that doesn't count them, or by an admin's own ordinary requests.
func TestAFloodDoesntHoldUpABlock(t *testing.T) {
	at := bobAt(t)
	_, terminal := at.login()
	alice := at.signIn("alice:1001")
	at.change(func(c *people.FakeCluster) {
		c.Objects["person-"+people.Key(at.issuer, "3")] = people.Stored{Kind: "person", Version: 1, Data: map[string]string{
			"issuer": at.issuer, "subject": "3", "login": "carl", "state": people.Waiting, "asked": "2999-01-01T00:00:00Z"}}
	})
	at.restart()
	got := answered(t)
	release := taken(t)

	const each, places = 200, 3 // one in the queue and two outside
	for range each {
		got.send(at, at.page, "/api/signout", "{}")
		got.send(at, terminal, "/api/key", "{}")
		got.send(at, at.page, "/api/terminal", `{"challenge":"`+people.Challenge(secretOfTheCommand)+`"}`)
		got.send(at, alice, "/api/people/"+people.Key(at.issuer, "3"), `{"action":"approve","login":"carl"}`)
	}
	// All but those with a place are refused while the lock is held: bob's three routes share his.
	kubetest.Eventually(t, "the refusals", func() bool { return got.count(429) == 4*each-2*places })

	blocked := make(chan string, 1)
	got.wg.Go(func() {
		status, said := at.post(alice, "/api/people/"+at.bob, `{"action":"block","login":"bob","confirm":"bob"}`)
		if status != 200 {
			t.Error(status, said)
		}
		blocked <- said
	})
	kubetest.Eventually(t, "the block in the queue", func() bool { first, _ := people.Queued(); return first == 1 })
	before := len(calls(t))
	release()
	<-blocked
	got.wg.Wait()

	// The holder's read may have been counted or not; after it come the block's own: its read, the account, the person.
	var made []string
	for _, call := range calls(t)[before:] {
		if strings.Contains(call, "ploceus-defaults") { // asked beside every read, in no fixed order
			continue
		}
		made = append(made, call)
		if strings.Contains(call, "patch configmap "+"person-"+at.bob) {
			break
		}
	}
	if len(made) != 3 || !strings.Contains(made[1], "delete --raw") {
		t.Error("the block waited for:", made)
	}
	if got.count(503) != 0 || got.count(502) != 0 {
		t.Error(got.said)
	}
}

// Catches: a key or a code for a request that nobody waits for any more.
func TestWhoHungUpStartsNothing(t *testing.T) {
	at := bobAt(t)
	_, terminal := at.login()
	got := answered(t)
	release := taken(t)
	ctx, hangUp := context.WithCancel(t.Context())
	done := make(chan struct{})
	got.wg.Go(func() {
		req := httptest.NewRequestWithContext(ctx, "POST", "/api/key", strings.NewReader("{}"))
		req.Host = here
		req.Header.Set("Authorization", "Bearer "+terminal)
		at.server.ServeHTTP(httptest.NewRecorder(), req)
		close(done)
	})
	kubetest.Eventually(t, "the question in the queue", func() bool { _, rest := people.Queued(); return rest == 1 })
	before := len(calls(t))
	hangUp()
	<-done // while the lock is still held
	release()
	for _, call := range calls(t)[before:] {
		if strings.Contains(call, "create ") {
			t.Error(call)
		}
	}
}

// Catches: sign-ins of one person that hold the places for the provider while they wait for the lock, so that others are
// told to try again, and a sign-in that is refused with anything but 429.
func TestASignInThatWaitsHoldsUpNoOtherSignIn(t *testing.T) {
	at := bobAt(t)
	var bob, others []attempt
	for range 4 {
		bob = append(bob, at.approve("bob:2"))
	}
	for range 2 {
		others = append(others, at.approve("alice:1001"))
	}
	got := answered(t)
	release := taken(t)
	send := func(a attempt) {
		got.wg.Go(func() {
			status, body, _ := at.finish(a)
			if status == 429 && strings.TrimSpace(body) != people.ErrBusy.Error() {
				t.Error(body)
			}
			got.mu.Lock()
			defer got.mu.Unlock()
			got.said[status]++
		})
	}
	// One after the other has reached the lock, or the four places for the provider are what refuses.
	for i, a := range bob[:3] {
		send(a)
		if i == 0 {
			kubetest.Eventually(t, "the first in the queue", func() bool { _, rest := people.Queued(); return rest == 1 })
		}
	}
	kubetest.Eventually(t, "the exchanges", func() bool { at.mu.Lock(); defer at.mu.Unlock(); return len(at.exchanged) == 1+3 })
	send(bob[3])
	kubetest.Eventually(t, "the fourth refused", func() bool { return got.count(429) == 1 })
	for _, a := range others {
		send(a)
	}
	kubetest.Eventually(t, "the others at the provider", func() bool { at.mu.Lock(); defer at.mu.Unlock(); return len(at.exchanged) == 1+6 })
	release()
	got.wg.Wait()
	if got.count(503) != 0 || got.count(200) != 5 {
		t.Error(got.said)
	}
}

// Catches: a block whose bindings wait behind everything else, so that Kubernetes keeps saying yes to who is blocked.
func TestWhatFollowsABlockGoesFirstToo(t *testing.T) {
	at := bobAt(t)
	alice := at.signIn("alice:1001")
	got := answered(t)
	release := taken(t)
	got.send(at, alice, "/api/people/"+at.bob, `{"action":"block","login":"bob","confirm":"bob"}`)
	kubetest.Eventually(t, "the block in the queue", func() bool { first, _ := people.Queued(); return first == 1 })
	holds, free := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(free) })
	t.Cleanup(letGo) // before the wait for the requests, also when this fails
	got.wg.Go(func() {
		err := people.Hold(context.Background(), kube.Cluster{}, people.Itself, func(people.Directory) error {
			close(holds)
			<-free
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	})
	kubetest.Eventually(t, "the next in the queue", func() bool { _, rest := people.Queued(); return rest == 1 })
	release() // the block, and then that one
	<-holds
	kubetest.Eventually(t, "the bindings ahead of the rest", func() bool { first, _ := people.Queued(); return first == 1 })
	letGo()
}
