package laptop

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: a global admin, or somebody of whom the server says nothing, taken for no global admin; a session that is
// over without the way back; and a question that picks a team.
func TestTheServerSaysWhoIsAGlobalAdmin(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		me            string
		status        int
		over          time.Duration
		admin         bool
		says, nothing string
	}{
		"nobody special":     {me: `{"login":"bea"}`, over: time.Hour},
		"a global admin":     {me: `{"login":"bea","admin":true}`, over: time.Hour, admin: true},
		"an empty answer":    {me: `{}`, over: time.Hour, says: "doesn't say that you are let in"},
		"who waits":          {me: `{"login":"bea","state":"waiting"}`, over: time.Hour, says: "doesn't say that you are let in"},
		"a refused session":  {status: 401, over: time.Hour, says: "your session is over: run ploceus login"},
		"a session that ran": {me: `{"login":"bea"}`, over: -time.Second, says: "your session is over: run ploceus login"},
		"an error":           {status: 503, over: time.Hour, says: "MARK said no"},
	} {
		t.Run(name, func(t *testing.T) {
			server, dir, _ := loginWorld(t)
			server.me = c.me
			if c.status != 0 {
				server.status["me"] = c.status
			}
			keep(t, dir, signedIn{Session: "SESSION-MARK", Login: "bea", Until: now.Add(c.over), Key: "KEPT", Asked: now, Renew: now.Add(time.Minute)})
			who, err := Account(context.Background(), here, func() time.Time { return now })
			login, admin := who.Name, who.GlobalAdmin
			switch {
			case c.says != "":
				if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "SESSION-MARK") {
					t.Errorf("%s %v %v", login, admin, err)
				}
			case err != nil || login != "bea" || admin != c.admin || who.Key != "KEPT" || !who.Ends.Equal(now.Add(time.Minute+keyMargin)) || server.got() != "me Bearer SESSION-MARK":
				t.Errorf("%s %v %v, asked %s", login, admin, err, server.got())
			}
		})
	}
}

// Catches: a key of who signed in meanwhile, handed out as that of who was asked about.
func TestASignInThatChangesBetweenWhoAndKey(t *testing.T) {
	server, dir, _ := loginWorld(t)
	now := time.Now()
	in := signedIn{Session: "SESSION-MARK", Login: "bea", Until: now.Add(time.Hour), Key: "KEPT", Asked: now, Renew: now.Add(time.Minute)}
	keep(t, dir, in)
	server.me = `{"login":"bea"}`
	server.during = func() {
		in.Session, in.Key = "SESSION-OTHER", "OTHER"
		keep(t, dir, in)
	}
	who, err := Account(context.Background(), here, func() time.Time { return now })
	if err == nil || !strings.Contains(err.Error(), "try again") || who.Key != "" {
		t.Errorf("%+v %v", who, err)
	}
}

// Catches: the kept key handed to a command that it doesn't last through, and a new one asked for each time.
func TestTheKeyOfADeployLastsFiveMinutesMore(t *testing.T) {
	server, dir, _ := loginWorld(t)
	now := time.Now().Truncate(time.Second)
	keep(t, dir, signedIn{Session: "SESSION-MARK", Login: "bea", Until: now.Add(time.Hour), Key: "KEPT", Asked: now, Renew: now.Add(time.Minute)})
	key, ends, err := Key(context.Background(), here, func() time.Time { return now })
	if err != nil || key != "KEPT" || !ends.Equal(now.Add(time.Minute+keyMargin)) || server.got() != "" {
		t.Errorf("%s until %v, %v; asked %s", key, ends, err, server.got())
	}
	key, ends, err = Key(context.Background(), here, func() time.Time { return now.Add(time.Minute) })
	if err != nil || key != "KEY-1" || !ends.Equal(now.Add(time.Minute+time.Hour)) {
		t.Errorf("%s until %v, %v", key, ends, err)
	}
}

// Catches: connect and run that want a file of an environment that has none, and an ended session without what to do.
func TestConnectAndRunUseTheSignIn(t *testing.T) {
	calls := forwardsTo(t, `case "$*" in
  *) echo "error: your session is over: run ploceus login" >&2; exit 1;;
esac`, "login_key.yaml")
	for name, start := range map[string]func() error{
		"connect": func() error { return Connect(io.Discard, "alpha") },
		"run":     func() error { return Run(io.Discard, "alpha", "web", "", []string{"true"}, false, nil) },
	} {
		if err := start(); err == nil || !strings.Contains(err.Error(), "run ploceus login") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if asked := calls(); !strings.HasPrefix(asked, "login_key.yaml ") || !strings.Contains(asked, "-n alpha") {
		t.Errorf("not asked in the environment:\n%s", calls())
	}
}

// Catches: a connection that outlives its session and says the same every other second for ever.
func TestAConnectionSaysOnceWhyItCantFollow(t *testing.T) {
	over := filepath.Join(t.TempDir(), "over")
	calls := forwardsTo(t, `case "$*" in
  *"get -o json services"*) if [ -e "`+over+`" ]; then echo "error: your session is over: run ploceus login" >&2; exit 1; fi; echo '{"items":[]}';;
  *) cat >/dev/null;;
esac`, "login_key.yaml")
	was := pollEvery
	pollEvery = 10 * time.Millisecond
	t.Cleanup(func() { pollEvery = was })
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	var said lines
	_, closeAll, err := Open(k, context.Background(), &said, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(over, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	asked := func() int { return strings.Count(calls(), "get -o json services") }
	for start, deadline := asked(), time.Now().Add(10*time.Second); asked() < start+4 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	closeAll()
	if n := strings.Count(said.String(), "run ploceus login"); n != 1 {
		t.Errorf("said %d times:\n%s", n, said.String())
	}
}
