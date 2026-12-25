package people

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// turn is one who asks the queue: what it was told, and how it lets go.
type turn struct {
	release func()
	err     error
	had     bool // it was told something
}

func request(ctx context.Context, q *queue, w Waiter) *turn {
	got := &turn{}
	go func() {
		got.release, got.err = q.take(ctx, w)
		got.had = true
	}()
	synctest.Wait()
	return got
}

// free checks that nothing is left of those who waited: the lock and every place.
func free(t *testing.T, q *queue) {
	t.Helper()
	if q.taken || len(q.first) > 0 || len(q.rest) > 0 || len(q.places) > 0 {
		t.Errorf("not free: taken %v, %d and %d queued, places %v", q.taken, len(q.first), len(q.rest), q.places)
	}
}

// Catches: every request of one person in the queue, a refusal of somebody else for what one person does, and a person
// whose own questions hold up their block.
func TestAPersonHasAFewPlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &queue{}
		holder := request(t.Context(), q, Itself)
		var bob []*turn
		for range 1 + outsideMost + 1 {
			bob = append(bob, request(t.Context(), q, For("bob")))
		}
		over := bob[len(bob)-1]
		if !over.had || !errors.Is(over.err, ErrBusy) || len(q.rest) != 1 {
			t.Fatal("not refused at once:", over.had, over.err, len(q.rest))
		}
		alice, block := request(t.Context(), q, For("alice")), request(t.Context(), q, For("bob").First())
		if alice.had || block.had || len(q.rest) != 2 || len(q.first) != 1 {
			t.Fatal("refused or not queued:", alice.err, block.err, len(q.rest), len(q.first))
		}
		holder.release()
		synctest.Wait()
		block.release()
		synctest.Wait()
		for _, next := range []*turn{bob[0], alice, bob[1], bob[2]} {
			if next.err != nil || next.release == nil {
				t.Fatal("not its turn:", next.had, next.err)
			}
			next.release()
			synctest.Wait()
		}
		free(t, q)
	})
}

// Catches: a request that waits outside the queue for ever, past the end of what the command line waits.
func TestTheWaitOutsideIsShort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &queue{}
		first := request(t.Context(), q, For("bob"))
		start := time.Now()
		if _, err := q.take(t.Context(), For("bob")); !errors.Is(err, ErrBusy) || time.Since(start) != outsideWait {
			t.Error(err, time.Since(start))
		}
		first.release()
		free(t, q)
	})
}

// Catches: a block behind the queue, and a row of blocks that keeps an approval waiting for ever.
func TestWhatTakesAwayGoesFirstButNotForEver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &queue{}
		holder := request(t.Context(), q, Itself)
		var order []string
		wait := func(name string, w Waiter) {
			go func() {
				release, err := q.take(t.Context(), w)
				if err != nil {
					t.Error(name, err)
					return
				}
				order = append(order, name)
				release()
			}()
			synctest.Wait()
		}
		wait("approval", For("a"))
		wait("key", For("b"))
		for i := range 6 {
			wait("block", For(string(rune('c'+i))).First())
		}
		holder.release()
		synctest.Wait()
		if got := strings.Join(order, " "); got != "block block block block approval block block key" {
			t.Error(got)
		}
		free(t, q)
	})
}

// Catches: a turn for who hung up, in the queue or outside it, and a lock that is lost when the turn and the end of the
// request come at once.
func TestWhoHungUpGetsNoTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &queue{}
		holder := request(t.Context(), q, Itself)
		ctx, hangUp := context.WithCancel(t.Context())
		other, hangUpOutside := context.WithCancel(t.Context())
		queued, outside := request(ctx, q, For("bob")), request(other, q, For("bob"))
		told := func(gone *turn) {
			synctest.Wait()
			if !gone.had || !errors.Is(gone.err, ErrBusy) || !errors.Is(gone.err, context.Canceled) {
				t.Error(gone.had, gone.err)
			}
		}
		hangUpOutside() // while the other one keeps the place
		told(outside)
		hangUp()
		told(queued)
		for range 20 { // the turn and the hang-up race, in either order
			ctx, hangUp := context.WithCancel(t.Context())
			late := request(ctx, q, For("bob"))
			hangUp()
			holder.release()
			synctest.Wait()
			if !errors.Is(late.err, ErrBusy) {
				t.Fatal("a turn after the end:", late.had, late.err)
			}
			holder = request(t.Context(), q, Itself)
			if holder.release == nil {
				t.Fatal("the lock is lost")
			}
		}
		holder.release()
		free(t, q)
	})
}

// Catches: a change that wrote something and is refused or dropped before it finishes.
func TestWhatHasBegunAlwaysFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &queue{}
		holder := request(t.Context(), q, Itself)
		others, stop := context.WithCancel(t.Context())
		defer stop()
		queued := request(others, q, For("bob"))
		for range outsideMost {
			request(others, q, For("bob"))
		}
		ctx, hangUp := context.WithCancel(t.Context())
		hangUp()
		follow := request(ctx, q, Begun("bob"))
		if follow.had {
			t.Fatal("refused:", follow.err)
		}
		holder.release()
		synctest.Wait()
		queued.release()
		synctest.Wait()
		if follow.err != nil || follow.release == nil {
			t.Fatal(follow.had, follow.err)
		}
		stop()
		synctest.Wait()
		follow.release()
		free(t, q)
	})
}

// Catches: one person with two or more turns ahead of somebody else, by what follows their writes or by taking things
// away over and over.
func TestRequestsThatKeepComingTakeFewTurns(t *testing.T) {
	// The most that alice waits for, the holder not counted: of the rest one of bob's, one that goes first and what
	// follows it; going first, one of bob's.
	for name, c := range map[string]struct {
		alice Waiter
		most  int
	}{"ordinary": {For("alice"), 3}, "first": {For("alice").First(), 1}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := &queue{}
				ctx, stop := context.WithCancel(t.Context())
				var bob sync.WaitGroup
				var turns atomic.Int32
				hold := func(ctx context.Context, w Waiter) bool {
					release, err := q.take(ctx, w)
					if err != nil {
						time.Sleep(time.Millisecond) // told to try again
						return false
					}
					turns.Add(1)
					time.Sleep(time.Second)
					release()
					return true
				}
				for _, first := range []bool{false, true} {
					asks, then := For("bob"), Begun("bob")
					if first {
						asks, then = asks.First(), then.First()
					}
					for range 6 {
						bob.Go(func() {
							for ctx.Err() == nil {
								if hold(ctx, asks) {
									hold(ctx, then)
								}
							}
						})
					}
				}
				for i := range 20 {
					// Never at the instant at which one of bob's lets go.
					time.Sleep(time.Second + time.Duration(i)*137*time.Millisecond + 500*time.Microsecond)
					before := turns.Load() // the holder of now is in it
					release, err := q.take(t.Context(), c.alice)
					if err != nil {
						t.Fatal(err)
					}
					if got := int(turns.Load() - before); got > c.most {
						t.Error("turns ahead of her:", got)
					}
					release()
				}
				stop()
				bob.Wait()
				free(t, q)
			})
		})
	}
}

// Catches: what follows a write refused, given up, or behind the requests of its person that wait for their place.
func TestWhatHasBegunIsNextOfItsPerson(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &queue{}
		holder := request(t.Context(), q, For("bob"))
		outside := request(t.Context(), q, For("bob"))
		follow := request(t.Context(), q, Begun("bob"))
		time.Sleep(2 * outsideWait)
		synctest.Wait()
		if follow.had || !outside.had {
			t.Fatal("given up:", follow.err, "still waits:", !outside.had)
		}
		outside = request(t.Context(), q, For("bob"))
		another := request(t.Context(), q, For("bob"))
		if another.had {
			t.Fatal("what has begun takes a place outside:", another.err)
		}
		later := request(t.Context(), q, Begun("bob"))
		for _, next := range []*turn{holder, follow, later, outside, another} {
			if next.release == nil {
				t.Fatal("not in this order:", next.had, next.err)
			}
			next.release()
			synctest.Wait()
		}
		free(t, q)
	})
}

// Catches: a decision that takes something away in the queue with the rest, and a grant that jumps it.
func TestWhichDecisionsGoFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release, err := changing.take(t.Context(), Itself)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		lane := func(name string, first bool, call func(context.Context) error) {
			ctx, hangUp := context.WithCancel(t.Context())
			done := make(chan error)
			go func() { done <- call(ctx) }()
			synctest.Wait()
			if got, want := len(changing.first), map[bool]int{true: 1}[first]; got != want || len(changing.first)+len(changing.rest) != 1 {
				t.Error(name, "queued first", got, "and", len(changing.rest), "with the rest")
			}
			hangUp()
			if err := <-done; !errors.Is(err, ErrBusy) {
				t.Error(name, err)
			}
		}
		for action, first := range map[string]bool{Block: true, Refuse: true, Dismiss: true, Approve: false, Unblock: false, Appoint: false} {
			lane(action, first, func(ctx context.Context) error {
				return Decide(ctx, kube.Cluster{}, Decision{Action: action, By: "alice"}, now)
			})
		}
		for action, first := range map[string]bool{Drop: true, MakeMember: true, MakeAdmin: false, Make: false, Remove: false, Limit: false} {
			lane(action, first, func(ctx context.Context) error {
				return ChangeTeam(ctx, kube.Cluster{}, TeamChange{Action: action, Team: "blue", By: "alice"}, now)
			})
		}
	})
}

// Catches: a sign-out of a session that is gone, or a key for who is blocked, taking a turn.
func TestWhatIsKeptRefusesWithoutATurn(t *testing.T) {
	k, _, _ := fake(t, standing(Approved))
	_, _, terminal := bobsTerminal(t, k)
	c := &Cache{K: k}
	if err := c.Decide(t.Context(), byAlice(Block, Key(GitHub, "2"), "n2"), now); err != nil {
		t.Fatal(err)
	}
	release, err := changing.take(t.Context(), Itself)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, _, err := c.IssueKey(ctx, GitHub, terminal, now); !errors.Is(err, ErrSessionOver) {
		t.Error("a key:", err)
	}
	if err := c.SignOut(ctx, terminal, now); err != nil {
		t.Error("a sign-out:", err)
	}
}

// Catches: requests that are refused a turn and make everybody read the people again.
func TestWhoGotNoTurnKeepsWhatIsKept(t *testing.T) {
	reads := 0
	c := &Cache{Load: func() (Directory, error) { reads++; return Directory{}, nil }}
	ctx, hangUp := context.WithCancel(t.Context())
	hangUp()
	read := func() {
		if _, err := c.Read(); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if err := c.Decide(ctx, Decision{Action: Block, By: "alice"}, now); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if read(); reads != 1 {
		t.Error("read", reads, "times")
	}
}

// Catches: a block that stops halfway because the page was closed, also when its write has to be made again.
func TestAChangeThatBeganFinishesWithoutWhoAsked(t *testing.T) {
	bob := Key(GitHub, "2")
	c := standing(Approved)
	c.Hold, c.Accounts = "delete", map[string]int{"person-" + bob: 1}
	c.Fail = map[int]string{1: "Error from server (Conflict): the object has been modified"}
	k, state, _ := fake(t, c)
	ctx, hangUp := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Decide(ctx, k, byAlice(Block, bob, "n2"), now) }()
	release := held(t)
	hangUp()
	release()
	if err := <-done; err != nil || state().Objects["person-"+bob].Data["state"] != Blocked {
		t.Error(err, state().Objects["person-"+bob].Data)
	}
}

// Catches: a handler or a loop that takes the lock some other way, so that the places of a person don't count for it.
func TestThereIsOneWayToTheLock(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		inPeople, inAPI := filepath.Dir(rel) == filepath.Join("internal", "people"), filepath.Dir(rel) == filepath.Join("internal", "api")
		for _, decl := range file.Decls {
			in := ""
			if f, is := decl.(*ast.FuncDecl); is {
				in = f.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Ident:
					if inPeople && n.Name == "changing" && !slices.Contains([]string{"Hold", "Change", "Queued", ""}, in) {
						t.Errorf("%s: %s reaches the lock; Hold and Change do", rel, in)
					}
				case *ast.SelectorExpr:
					x, is := n.X.(*ast.Ident)
					if !is || x.Name != "people" {
						return true
					}
					if n.Sel.Name == "Hold" || n.Sel.Name == "Change" {
						t.Errorf("%s: %s calls people.%s: go through the Cache", rel, in, n.Sel.Name)
					}
					if inAPI && n.Sel.Name == "Begun" && in != "after" {
						t.Errorf("%s: %s says that something is written already: only after does", rel, in)
					}
					if inAPI && n.Sel.Name == "Itself" {
						t.Errorf("%s: %s asks as the server itself, which is never refused: that is for its loops", rel, in)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
