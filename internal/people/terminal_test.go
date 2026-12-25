package people

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const secret = "the-secret-of-a-command"

// bobsPage signs bob in on the page.
func bobsPage(t *testing.T, k kube.Cluster) string {
	t.Helper()
	token, err := NewSession(t.Context(), k, GitHub, "2", "n2", false, now)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// bobsTerminal signs bob in on a command line, and gives the page, the code and the session of the terminal.
func bobsTerminal(t *testing.T, k kube.Cluster) (page, code, terminal string) {
	t.Helper()
	page = bobsPage(t, k)
	code, err := Grant(t.Context(), k, GitHub, page, Challenge(secret), now)
	if err == nil {
		terminal, _, _, err = Redeem(t.Context(), k, GitHub, code, secret, now)
	}
	if err != nil {
		t.Fatal(err)
	}
	return page, code, terminal
}

func who(t *testing.T, k kube.Cluster, token string) bool {
	t.Helper()
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	_, is := d.Who(GitHub, token, now)
	return is
}

// Catches: "Who" that takes every hash, so a caught code is a session, and one that takes a purpose it doesn't know.
func TestACodeIsNoSession(t *testing.T) {
	k, state, _ := fake(t, standing(Approved))
	page := bobsPage(t, k)
	code, err := Grant(t.Context(), k, GitHub, page, Challenge(secret), now)
	if err != nil {
		t.Fatal(err)
	}
	if who(t, k, code) || !who(t, k, page) {
		t.Error("the code is a session, or the page is none")
	}
	token, login, seconds, err := Redeem(t.Context(), k, GitHub, code, secret, now)
	if err != nil || login != "n2" || seconds != 43200 || !who(t, k, token) || who(t, k, code) {
		t.Error(err, login, seconds)
	}
	if all := sessionsOf(t, state(), "2"); len(all) != 2 || all[1].For != "terminal" || !all[1].Until.Equal(now.Add(12*time.Hour)) || all[1].Challenge != "" {
		t.Errorf("%+v", all)
	}
	c := state()
	o := c.Objects["person-"+Key(GitHub, "2")]
	o.Data["sessions"] = `[{"hash":"` + hashOf(token) + `","until":"2031-01-01T00:00:00Z","for":"something-new"}]`
	save(os.Getenv("FAKE_CLUSTER"), c)
	if who(t, k, token) {
		t.Error("a purpose that isn't known lets in")
	}
	o.Data["sessions"] = `[{"hash":"` + hashOf(token) + `","until":"2031-01-01T00:00:00Z","for":"something-new","challenge":"` + Challenge(secret) + `"}]`
	save(os.Getenv("FAKE_CLUSTER"), c)
	if _, _, _, err := Redeem(t.Context(), k, GitHub, token, secret, now); !errors.Is(err, ErrBadCode) {
		t.Error("a purpose that isn't known is traded as a code", err)
	}
}

// Catches: a challenge that isn't compared, a wrong try that uses the code up, a code that is good after its minute,
// twice, or after a newer one; and one for who was blocked or lost their admin meanwhile.
func TestACodeNeedsItsSecret(t *testing.T) {
	k, state, _ := fake(t, standing(Approved))
	page := bobsPage(t, k)
	first, err := Grant(t.Context(), k, GitHub, page, Challenge(secret), now)
	if err != nil {
		t.Fatal(err)
	}
	code, err := Grant(t.Context(), k, GitHub, page, Challenge(secret), now)
	if err != nil {
		t.Fatal(err)
	}
	if all := sessionsOf(t, state(), "2"); len(all) != 2 {
		t.Errorf("codes pile up: %+v", all)
	}
	writes := state().Writes
	for name, c := range map[string]struct {
		issuer, code, secret string
		at                   time.Time
	}{
		"another secret":   {GitHub, code, "another", now},
		"its challenge":    {GitHub, code, Challenge(secret), now},
		"after a minute":   {GitHub, code, secret, now.Add(time.Minute)},
		"an older one":     {GitHub, first, secret, now},
		"the page session": {GitHub, page, secret, now},
		"other provider":   {other, code, secret, now},
	} {
		if token, _, _, err := Redeem(t.Context(), k, c.issuer, c.code, c.secret, c.at); !errors.Is(err, ErrBadCode) || token != "" {
			t.Error(name, err)
		}
	}
	if state().Writes != writes {
		t.Error("a wrong try writes")
	}
	change := func(do func(c cluster)) {
		c := state()
		do(c)
		save(os.Getenv("FAKE_CLUSTER"), c)
	}
	person := "person-" + Key(GitHub, "2")
	change(func(c cluster) { c.Objects[person].Data["state"] = Blocked })
	if _, _, _, err := Redeem(t.Context(), k, GitHub, code, secret, now); !errors.Is(err, ErrBadCode) {
		t.Error("blocked", err)
	}
	var admin stored
	change(func(c cluster) {
		c.Objects[person].Data["state"] = Approved
		admin = c.Objects[kindAdmins]
		delete(c.Objects, kindAdmins)
	})
	if _, _, _, err := Redeem(t.Context(), k, GitHub, code, secret, now); !errors.Is(err, ErrNoAdmin) {
		t.Error("no admin", err)
	}
	change(func(c cluster) { c.Objects[kindAdmins] = admin })
	if _, _, _, err := Redeem(t.Context(), k, GitHub, code, secret, now.Add(59*time.Second)); err != nil {
		t.Error("the right one", err)
	}
	if _, _, _, err := Redeem(t.Context(), k, GitHub, code, secret, now); !errors.Is(err, ErrBadCode) {
		t.Error("twice", err)
	}
}

// Catches: a terminal that gives itself a new session for ever, a code that makes codes, and a code for a session that
// ended or for who isn't approved.
func TestOnlyAPageMakesACode(t *testing.T) {
	k, state, _ := fake(t, standing(Approved))
	page, _, terminal := bobsTerminal(t, k)
	code, err := Grant(t.Context(), k, GitHub, page, Challenge(secret), now)
	if err != nil {
		t.Fatal("the page", err)
	}
	for name, c := range map[string]struct {
		token string
		at    time.Time
		want  error
	}{
		"a terminal":   {terminal, now, ErrNotPage},
		"a code":       {code, now, ErrNotPage},
		"a page, over": {page, now.Add(12 * time.Hour), ErrSessionOver},
		"nothing":      {Key(GitHub, "2") + ".x", now, ErrSessionOver},
	} {
		if got, err := Grant(t.Context(), k, GitHub, c.token, Challenge(secret), c.at); !errors.Is(err, c.want) || got != "" {
			t.Error(name, err)
		}
	}
	c := state()
	c.Objects["person-"+Key(GitHub, "2")].Data["state"] = Blocked // with kubectl, so the sessions stay
	save(os.Getenv("FAKE_CLUSTER"), c)
	if _, err := Grant(t.Context(), k, GitHub, page, Challenge(secret), now); !errors.Is(err, ErrNotApproved) {
		t.Error(err)
	}
}

// Catches: a script in the page that takes a key, a key for a code or a session that is over, an account per key, one
// that is written into the object of the person, and words of the cluster read as a missing account.
func TestOnlyATerminalGetsAKey(t *testing.T) {
	k, state, calls := fake(t, standing(Approved))
	page, _, terminal := bobsTerminal(t, k)
	code, err := Grant(t.Context(), k, GitHub, page, Challenge(secret), now)
	if err != nil {
		t.Fatal(err)
	}
	account := "person-" + Key(GitHub, "2")
	for name, c := range map[string]struct {
		token string
		at    time.Time
		want  error
	}{
		"a page":           {page, now, ErrNotTerminal},
		"a code":           {code, now, ErrNotTerminal},
		"a terminal, over": {terminal, now.Add(12 * time.Hour), ErrSessionOver},
	} {
		if key, _, err := IssueKey(t.Context(), k, GitHub, c.token, c.at); !errors.Is(err, c.want) || key != "" {
			t.Error(name, err)
		}
	}
	change := func(do func(c *cluster)) {
		c := state()
		do(&c)
		save(os.Getenv("FAKE_CLUSTER"), c)
	}
	change(func(c *cluster) { c.TokenFails = "Error from server (Forbidden): MARK" })
	if _, _, err := IssueKey(t.Context(), k, GitHub, terminal, now); err == nil || !strings.Contains(err.Error(), "MARK") || state().Made != 0 {
		t.Error(err, state().Made)
	}
	change(func(c *cluster) {
		c.TokenFails = `error: failed to create token: namespaces "` + Namespace + `" not found`
	})
	if _, _, err := IssueKey(t.Context(), k, GitHub, terminal, now); err == nil || strings.Contains(calls(), "create serviceaccount") {
		t.Error("a missing namespace", err, calls())
	}
	change(func(c *cluster) { c.TokenFails = "" })
	writes := state().Writes
	for range 2 {
		key, seconds, err := IssueKey(t.Context(), k, GitHub, terminal, now)
		if err != nil || key != "KEY-"+account+"-1" || seconds != 3600 {
			t.Fatal(key, seconds, err)
		}
	}
	if c := state(); c.Writes != writes || c.Made != 1 || strings.Count(calls(), "create serviceaccount") != 1 {
		t.Error("writes", c.Writes-writes, "accounts", c.Made, calls())
	}
	change(func(c *cluster) { c.TokenSays = `{"spec":{"expirationSeconds":3600},"status":{"note":"MARK"}}` })
	if key, _, err := IssueKey(t.Context(), k, GitHub, terminal, now); err == nil || key != "" || err.Error() != "the answer of kubectl create token has no key" {
		t.Error(key, err)
	}
	change(func(c *cluster) { c.TokenSays, c.Objects[account].Data["state"] = "", Blocked })
	if _, _, err := IssueKey(t.Context(), k, GitHub, terminal, now); !errors.Is(err, ErrNotApproved) {
		t.Error("blocked with kubectl", err)
	}
}

// Catches: no key for who asks twice at once on two servers, because the account is there by the time it is made.
func TestAnAccountThatAppearsMeanwhileStillGivesAKey(t *testing.T) {
	k, state, calls := fake(t, standing(Approved))
	_, _, terminal := bobsTerminal(t, k)
	c := state()
	c.Races = true
	save(os.Getenv("FAKE_CLUSTER"), c)
	key, _, err := IssueKey(t.Context(), k, GitHub, terminal, now)
	if err != nil || key != "KEY-person-"+Key(GitHub, "2")+"-1" {
		t.Fatal(key, err)
	}
	if c := state(); c.Made != 1 || strings.Count(calls(), "create serviceaccount") != 1 {
		t.Error("accounts", c.Made, calls())
	}
}

// Catches: a key made on what was read before the block, and an account that comes back after the block removed it.
func TestABlockAndAKeyAtOnce(t *testing.T) {
	bob := Key(GitHub, "2")
	blockedWhile := func(t *testing.T, hold string) (cluster, string, error) {
		k, state, _ := fake(t, standing(Approved))
		_, _, terminal := bobsTerminal(t, k)
		cache := &Cache{K: k}
		if _, err := cache.Read(); err != nil { // what an answer of before would be made of
			t.Fatal(err)
		}
		c := state()
		c.Hold, c.Accounts = hold, map[string]int{"person-" + bob: 1}
		save(os.Getenv("FAKE_CLUSTER"), c)
		block := func() error { return cache.Decide(t.Context(), byAlice(Block, bob, "n2"), now) }
		type answer struct {
			key string
			err error
		}
		asked, blocked := make(chan answer, 1), make(chan error, 1)
		ask := func() {
			key, _, err := cache.IssueKey(t.Context(), GitHub, terminal, now)
			asked <- answer{key, err}
		}
		if hold == "token" {
			go ask()
		} else {
			go func() { blocked <- block() }()
		}
		release := held(t)
		if !busy(&changing) {
			t.Error("nothing is locked during", hold)
		}
		if hold == "token" {
			go func() { blocked <- block() }()
		} else {
			go ask()
		}
		release()
		if err := <-blocked; err != nil {
			t.Fatal(err)
		}
		a := <-asked
		return state(), a.key, a.err
	}
	t.Run("the key first", func(t *testing.T) {
		c, key, err := blockedWhile(t, "token")
		if err != nil || key == "" || len(c.Accounts) != 0 {
			t.Error(key, err, c.Accounts)
		}
	})
	t.Run("the block first", func(t *testing.T) {
		c, key, err := blockedWhile(t, "patch")
		if !errors.Is(err, ErrSessionOver) || key != "" || len(c.Accounts) != 0 {
			t.Error(key, err, c.Accounts)
		}
	})
}

// Catches: an account that stays when a block or a logout stops halfway, a logout of the page that ends the keys, and a
// deletion that fails: not tried again, holding the block up, or without a word.
func TestABlockEndsTheKeyBeforeTheState(t *testing.T) {
	bob := Key(GitHub, "2")
	account := "person-" + bob
	with := func(t *testing.T) (kube.Cluster, func() cluster, func() string, string, string) {
		k, state, calls := fake(t, standing(Approved))
		page, _, terminal := bobsTerminal(t, k)
		if _, _, err := IssueKey(t.Context(), k, GitHub, terminal, now); err != nil {
			t.Fatal(err)
		}
		return k, state, calls, page, terminal
	}
	change := func(state func() cluster, do func(c *cluster)) {
		c := state()
		do(&c)
		save(os.Getenv("FAKE_CLUSTER"), c)
	}
	before := func(t *testing.T, calls string) {
		t.Helper()
		removed := strings.LastIndex(calls, "delete --raw /api/v1/namespaces/"+Namespace+"/serviceaccounts/"+account)
		if written := strings.LastIndex(calls, "patch configmap "+account); removed < 0 || written < removed {
			t.Error("the account after the state, or not at all:", calls)
		}
	}
	block := func(k kube.Cluster) error { return Decide(t.Context(), k, byAlice(Block, bob, "n2"), now) }
	t.Run("a block", func(t *testing.T) {
		k, state, calls, _, _ := with(t)
		if err := block(k); err != nil || len(state().Accounts) != 0 {
			t.Fatal(err, state().Accounts)
		}
		before(t, calls())
	})
	t.Run("a block that stops before the person", func(t *testing.T) {
		k, state, _, _, _ := with(t)
		change(state, func(c *cluster) { c.Fail = map[int]string{c.Writes + 1: "MARK"} })
		if err := block(k); err == nil || len(state().Accounts) != 0 || state().Objects[account].Data["state"] != Approved {
			t.Error(err, state().Accounts, state().Objects[account].Data["state"])
		}
	})
	t.Run("a logout", func(t *testing.T) {
		k, state, calls, page, terminal := with(t)
		if err := SignOut(t.Context(), k, page, now); err != nil || len(state().Accounts) != 1 {
			t.Fatal("a logout of the page", err, state().Accounts)
		}
		if err := SignOut(t.Context(), k, terminal, now); err != nil || len(state().Accounts) != 0 || len(sessionsOf(t, state(), "2")) != 0 {
			t.Fatal(err, state().Accounts)
		}
		before(t, calls())
	})
	for name, c := range map[string]struct {
		fails, accounts int
		stays           bool
	}{"fails once": {1, 0, false}, "fails twice": {2, 1, true}} {
		for of, end := range map[string]func(k kube.Cluster, terminal string) error{
			"a block":  func(k kube.Cluster, _ string) error { return block(k) },
			"a logout": func(k kube.Cluster, terminal string) error { return SignOut(t.Context(), k, terminal, now) },
		} {
			t.Run(of+", "+name, func(t *testing.T) {
				k, state, _, _, terminal := with(t)
				change(state, func(cl *cluster) { cl.DeletionsFail = c.fails })
				err := end(k, terminal)
				var stays KeyStays
				if errors.As(err, &stays) != c.stays || !c.stays && err != nil || c.stays && stays.Account != account {
					t.Error(err)
				}
				if len(state().Accounts) != c.accounts || who(t, k, terminal) {
					t.Error("accounts", state().Accounts, "or the session stays")
				}
			})
		}
	}
	t.Run("finds nothing", func(t *testing.T) {
		k, _, _ := fake(t, standing(Approved))
		if err := block(k); err != nil {
			t.Error(err)
		}
	})
}

// Catches: a directory that is kept and doesn't know the code or the session that was just written.
func TestALoginRightAfterARead(t *testing.T) {
	k, _, _ := fake(t, standing(Approved))
	page := bobsPage(t, k)
	c := &Cache{K: k}
	read := func() Directory {
		d, err := c.Read()
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	read()
	code, err := c.Grant(t.Context(), GitHub, page, Challenge(secret), now)
	if err != nil {
		t.Fatal(err)
	}
	token, _, _, err := c.Redeem(t.Context(), GitHub, code, secret, now)
	if err != nil {
		t.Fatal("the code isn't known: ", err)
	}
	if _, is := read().Who(GitHub, token, now); !is {
		t.Fatal("the session isn't known")
	}
	if _, _, err := c.IssueKey(t.Context(), GitHub, token, now); err != nil {
		t.Error(err)
	}
}

// Catches: a flood of codes that holds up every change of the people.
func TestAStrangerNeverTakesTheLock(t *testing.T) {
	k, _, _ := fake(t, standing(Approved))
	c := &Cache{K: k}
	release, err := changing.take(t.Context(), Itself)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	said := make(chan error, 1)
	go func() {
		_, _, _, err := c.Redeem(t.Context(), GitHub, Key(GitHub, "2")+".guess", secret, now)
		said <- err
	}()
	select {
	case err := <-said:
		if !errors.Is(err, ErrBadCode) {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("a wrong code waits for the lock")
	}
}
