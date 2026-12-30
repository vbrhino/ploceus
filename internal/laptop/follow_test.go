package laptop

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// oneService is an environment with a service "web": no pod until "up" exists, and a second port once "more" does.
// The process ids of its port-forwards are in "pids".
func oneService(t *testing.T) (dir string, calls func() string) {
	t.Helper()
	dir = t.TempDir()
	calls = forwardsTo(t, `case "$*" in
  *port-forward*) echo $$ >> "`+dir+`/pids"; exec sleep 600;;
  *"get -o json services"*) more=; [ -e "`+dir+`/more" ] && more=',{"port":9000}'; echo '{"items":[{"metadata":{"name":"web"},"spec":{"selector":{"a":"b"},"ports":[{"port":7000}'"$more"']}}]}';;
  *"get -o json pods"*) if [ -e "`+dir+`/up" ]; then echo '{"items":[{"metadata":{"name":"web-0","labels":{"a":"b"}},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}'; else echo '{"items":[]}'; fi;;
  *"get -o json"*) echo '{"items":[]}';;
  *) cat >/dev/null;;
esac`, "login_key.yaml")
	was := pollEvery
	pollEvery = 10 * time.Millisecond
	t.Cleanup(func() { pollEvery = was })
	return dir, calls
}

func touch(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Catches: a port that a service gets while it is connected, told but never forwarded, or forwarded without a word.
func TestAPortThatAServiceGetsIsToldAndForwarded(t *testing.T) {
	dir, calls := oneService(t)
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	var said lines
	_, closeAll, err := Open(k, context.Background(), &said, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeAll()
	touch(t, filepath.Join(dir, "up"))
	kubetest.Eventually(t, "the first port-forward", func() bool { return strings.Contains(calls(), "pod/web-0 ") })
	touch(t, filepath.Join(dir, "more"))
	kubetest.Eventually(t, "a port-forward with both ports", func() bool { return strings.Contains(calls(), ":9000") })
	port := ReadConnection("alpha").Ports[portKey("web", 9000)]
	if want := "new: web:9000 on localhost:" + strconv.Itoa(port); port == 0 || !strings.Contains(said.String(), want) {
		t.Errorf("want %q in %q", want, said.String())
	}
}

// Catches: a Ctrl-C, a kill or a terminal that closes that leaves a port-forward, or a file that says it is connected.
func TestEveryWayToEndConnectLeavesNothing(t *testing.T) {
	// So that a signal that Connect doesn't take fails the test instead of ending it.
	ignored := make(chan os.Signal, 8)
	signal.Notify(ignored, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(ignored)
	for _, ask := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(ask.String(), func(t *testing.T) {
			dir, _ := oneService(t)
			var said lines
			ended := make(chan error, 1)
			go func() { ended <- Connect(&said, "alpha") }()
			kubetest.Eventually(t, "connected", func() bool { return strings.Contains(said.String(), "is on localhost") })
			touch(t, filepath.Join(dir, "up"))
			var pid int
			kubetest.Eventually(t, "a port-forward", func() bool {
				raw, _ := os.ReadFile(filepath.Join(dir, "pids"))
				pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
				return pid > 0
			})
			if err := syscall.Kill(os.Getpid(), ask); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-ended:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("connect goes on")
			}
			if syscall.Kill(pid, 0) == nil {
				t.Error("the port-forward goes on")
			}
			if c := ReadConnection("alpha"); c.Alive() || c.PID != 0 {
				t.Errorf("still connected: %+v", c)
			}
		})
	}
}

// Catches: a second connect beside one that runs, which says neither where the services are nor who has them.
func TestConnectSaysWhenItIsConnectedAlready(t *testing.T) {
	oneService(t)
	if err := (Connection{PID: os.Getpid(), Ports: map[string]int{portKey("web", 7000): 7001}}).write("alpha"); err != nil {
		t.Fatal(err)
	}
	var said lines
	err := Connect(&said, "alpha")
	if err == nil || !strings.Contains(err.Error(), "alpha is already connected by process "+strconv.Itoa(os.Getpid())) {
		t.Error(err)
	}
	if got := said.String(); !strings.Contains(got, "web ") || !strings.Contains(got, "localhost:7001") {
		t.Error(got)
	}
}

// Catches: what sleeps in a closed environment left asleep without a word why, behind a connection that leads nowhere.
func TestAClosedEnvironmentSaysWhyItCantWake(t *testing.T) {
	calls := forwardsTo(t, `case "$*" in
  *"get -o json deployments,statefulsets"*) echo '{"items":[{"kind":"Deployment","metadata":{"name":"web","annotations":{"ploceus.dev/replicas":"1"}},"spec":{"replicas":0}}]}';;
  *"get -o json"*) echo '{"items":[]}';;
  *patch*|*annotate*) echo "error: ValidatingAdmissionPolicy 'ploceus-closed' denied it: the environment is closed" >&2; exit 1;;
  *) cat >/dev/null;;
esac`, "login_key.yaml")
	var said lines
	err := Connect(&said, "alpha")
	if err == nil || !strings.Contains(err.Error(), "the environment is closed") {
		t.Errorf("%v\n%s", err, calls())
	}
	if c := ReadConnection("alpha"); c.PID != 0 {
		t.Error("connected all the same", c)
	}
}

// Catches: the connection held back until everything is awake, and a Ctrl-C that nothing hears meanwhile.
func TestConnectDoesNotWaitForWhatWakes(t *testing.T) {
	// Once queued it stays so: nothing here wakes it.
	mark := filepath.Join(t.TempDir(), "queued")
	calls := forwardsTo(t, `case "$*" in
  *"get -o json deployments,statefulsets"*) q=; [ -f `+mark+` ] && q=',"ploceus.dev/wake-requested":"2026-01-01T00:00:00Z"'
    echo '{"items":[{"kind":"Deployment","metadata":{"name":"web","annotations":{"ploceus.dev/replicas":"1"'"$q"'}},"spec":{"replicas":0}}]}';;
  *"get -o json"*) echo '{"items":[]}';;
  *patch*|*annotate*) : > `+mark+`; cat >/dev/null;;
  *) cat >/dev/null;;
esac`, "login_key.yaml")
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	defer signal.Stop(signals)
	var said lines
	ended := make(chan error, 1)
	go func() { ended <- Connect(&said, "alpha") }()
	kubetest.Eventually(t, "a connection while web still sleeps", func() bool { return strings.Contains(said.String(), "is on localhost") })
	if got := said.String(); !strings.Contains(got, "waking alpha") {
		t.Errorf("%q\n%s", got, calls())
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("connect goes on")
	}
}
