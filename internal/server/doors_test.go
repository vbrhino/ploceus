package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: a server without one of its limits, or with a time to write that cuts off the making of an environment.
func TestTheLimitsOfTheServer(t *testing.T) {
	d := doorsOf(http.NotFoundHandler())
	if d.web.Addr != ":8080" || d.probe.Addr != ":8081" || d.connections != 512 {
		t.Error(d.web.Addr, d.probe.Addr, d.connections)
	}
	for _, s := range []*http.Server{d.web, d.probe} {
		if s.ReadHeaderTimeout != 5*time.Second || s.ReadTimeout != 15*time.Second || s.IdleTimeout != time.Minute || s.MaxHeaderBytes != 64<<10 || s.WriteTimeout != 0 {
			t.Errorf("%+v", s)
		}
	}
}

// started serves with limits that a test can wait for, and gives the two addresses, and how to stop.
func started(t *testing.T, pages http.HandlerFunc, change func(*doors)) (web, probe string, stop func() error) {
	t.Helper()
	d := doorsOf(pages)
	web, probe = freeAddr(t), freeAddr(t)
	d.web.Addr, d.probe.Addr = web, probe
	change(&d)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- d.answer(ctx) }()
	stop = func() error {
		cancel()
		select {
		case err := <-ended:
			ended <- err
			return err
		case <-time.After(30 * time.Second):
			t.Error("the server doesn't stop")
			return nil
		}
	}
	t.Cleanup(func() { _ = stop() })
	for range 500 {
		if c, err := net.Dial("tcp", probe); err == nil {
			_ = c.Close()
			return web, probe, stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no server")
	return "", "", nil
}

// ask sends a request on a connection of its own and gives the status line; nothing when there is no answer in time.
func ask(t *testing.T, addr, request string, within time.Duration) (string, net.Conn) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := io.WriteString(c, request); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(within))
	line, _ := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line), c
}

const get = "GET /healthz HTTP/1.1\r\nHost: x\r\n\r\n"

// Catches: a stranger who holds a connection with a body that never ends.
func TestABodyThatNeverEndsIsCutOff(t *testing.T) {
	web, _, _ := started(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.ReadAll(r.Body) }, func(d *doors) { d.web.ReadTimeout = 200 * time.Millisecond })
	c, err := net.Dial("tcp", web)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 9\r\n\r\n{")
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.ReadAll(c); err != nil {
		t.Error("still open:", err)
	}
}

// Catches: a time to read that also ends what takes long, such as making an environment.
func TestARequestThatTakesLongerThanItsReadingEndsWell(t *testing.T) {
	web, _, _ := started(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		select {
		case <-r.Context().Done():
			w.WriteHeader(500)
		case <-time.After(600 * time.Millisecond):
		}
	}, func(d *doors) { d.web.ReadTimeout = 200 * time.Millisecond })
	for _, request := range []string{get, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{}"} {
		if got, _ := ask(t, web, request, 20*time.Second); got != "HTTP/1.1 200 OK" {
			t.Errorf("%q: %q", request, got)
		}
	}
}

// Catches: connections without a maximum, a probe that fails when it is reached, so that the pod is taken out of service,
// and a full server that can't stop.
func TestWithEveryConnectionTakenTheProbeAnswers(t *testing.T) {
	web, probe, stop := started(t, func(http.ResponseWriter, *http.Request) {}, func(d *doors) { d.connections = 1 })
	got, first := ask(t, web, get, 20*time.Second)
	if got != "HTTP/1.1 200 OK" {
		t.Fatal(got)
	}
	got, second := ask(t, web, get, 500*time.Millisecond)
	if got != "" {
		t.Error("more than the maximum:", got)
	}
	if got, _ := ask(t, probe, get, 20*time.Second); got != "HTTP/1.1 200 OK" {
		t.Error("the probe:", got)
	}
	_ = first.Close()
	_ = second.SetReadDeadline(time.Now().Add(20 * time.Second))
	if line, err := bufio.NewReader(second).ReadString('\n'); err != nil {
		t.Error("no room after one closed:", line, err)
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
}

// Catches: a connection that is closed twice and makes room twice, or waits for ever for what it gave back already.
func TestAConnectionGivesItsPlaceBackOnce(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := limit(inner, 1).(*limited)
	defer l.Close()
	dialed, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer dialed.Close()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		_ = c.Close()
		_ = c.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the second Close waits")
	}
	if len(l.free) != 0 {
		t.Error("taken:", len(l.free))
	}
}

// Catches: a server that goes on with half of itself, so that nothing starts it again.
func TestAPortThatCantBeOpenedEndsTheServer(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	d := doorsOf(http.NotFoundHandler())
	d.web.Addr, d.probe.Addr = freeAddr(t), taken.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := d.answer(ctx); err == nil {
		t.Error("serves without a probe")
	}
	if l, err := net.Listen("tcp", d.web.Addr); err != nil {
		t.Error("the other port is still open:", err)
	} else {
		_ = l.Close()
	}
}

// Catches: a server that goes on with one of its ports after the other stopped accepting.
func TestAPortThatStopsAcceptingEndsTheServer(t *testing.T) {
	for name, stops := range map[string]func(doors) *http.Server{
		"page":  func(d doors) *http.Server { return d.web },
		"probe": func(d doors) *http.Server { return d.probe },
	} {
		t.Run(name, func(t *testing.T) {
			d := doorsOf(http.NotFoundHandler())
			d.web.Addr, d.probe.Addr = freeAddr(t), freeAddr(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- d.answer(ctx) }()
			// Asked until it answers: it can't be closed before it serves.
			client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
			for _, addr := range []string{d.web.Addr, d.probe.Addr} {
				kubetest.Eventually(t, "an answer", func() bool {
					res, err := client.Get("http://" + addr)
					if err == nil {
						_ = res.Body.Close()
					}
					return err == nil
				})
			}
			_ = stops(d).Close()
			select {
			case err := <-ended:
				if err == nil {
					t.Error("ended without saying why")
				}
			case <-time.After(20 * time.Second):
				t.Fatal("goes on")
			}
			for _, addr := range []string{d.web.Addr, d.probe.Addr} {
				if c, err := net.Dial("tcp", addr); err == nil {
					_ = c.Close()
					t.Error("still open:", addr)
				}
			}
		})
	}
}

// Catches: a named address that nobody gets an answer at, or one that answers another host, a request that the ingress
// controller didn't pass on, or a pod; settings that can't be read letting somebody in; and a loopback address that no
// longer answers a port-forward.
func TestTheServerAnswersAtItsAddressAlone(t *testing.T) {
	t.Setenv("PLOCEUS_PODS", "10.42.0.0/16")
	pods, err := podRange()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_INSIDE", "198.51.100.0/24,::ffff:10.224.0.0/112")
	inside, err := insideRanges()
	if err != nil {
		t.Fatal(err)
	}
	settings, broken := login.Settings{Address: "http://ui.example:8088"}, error(nil)
	pages, err := handler(&api.Service{
		People: &people.Cache{},
		Login:  func() (login.Settings, error) { return settings, broken },
	}, pods, inside)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(host, from string) int {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = host
		if from != "" {
			r.Header.Set("X-Forwarded-For", from)
		}
		res := httptest.NewRecorder()
		pages.ServeHTTP(res, r)
		return res.Code
	}
	const outside = "203.0.113.7"
	if got := ask("ui.example:8088", outside); got != 200 {
		t.Error("its address:", got)
	}
	for name, c := range map[string]struct{ host, from string }{
		"another host":    {"other.example:8088", outside},
		"another port":    {"ui.example", outside},
		"this machine":    {"127.0.0.1:18091", outside},
		"no header":       {"ui.example:8088", ""},
		"a pod":           {"ui.example:8088", "10.42.1.7"},
		"a pod that lies": {"ui.example:8088", "203.0.113.7, 10.42.1.7"},
		"another range":   {"ui.example:8088", "198.51.100.7"},
		"a range in IPv6": {"ui.example:8088", "10.224.0.5"},
	} {
		if got := ask(c.host, c.from); got != 403 {
			t.Errorf("%s: %d", name, got)
		}
	}
	broken = errors.New("unreadable")
	if got := ask("ui.example:8088", outside); got == 200 {
		t.Error("settings that can't be read:", got)
	}
	settings, broken = login.Settings{Address: "http://127.0.0.1:18091"}, nil
	if got := ask("127.0.0.1:18090", ""); got != 200 {
		t.Error("a port-forward:", got)
	}
	if got := ask("ui.example:8088", outside); got != 403 {
		t.Error("a name while the address is of this machine:", got)
	}
}

// Catches: a server that runs with a range that it can't read, and so takes pods for people once it has an address.
func TestARangeOfPodsThatIsNone(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "here")
	t.Setenv("PLOCEUS_PODS", "10.42.0.0")
	refused := make(chan error, 1)
	go func() { refused <- Run() }()
	select {
	case err := <-refused:
		if err == nil || !strings.Contains(err.Error(), "network.pods") {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("serves with it")
	}
	t.Setenv("PLOCEUS_PODS", "10.42.0.0/16")
	if pods, err := podRange(); err != nil || pods.String() != "10.42.0.0/16" {
		t.Error(pods, err)
	}
}

// Catches: a server that passes over a range that it can't use, and so lets in who the admin meant to refuse.
func TestARangeInsideThatIsNone(t *testing.T) {
	for _, given := range []string{"10.0.0.1", "nonsense/8", "10.0.0.7/16", "fd00::1/64", "0.0.0.0/0", "::/0", "::ffff:0:0/96",
		"10.0.0.0/8,", "10.0.0.0/8,,192.0.2.0/24", ",10.0.0.0/8", "10.0.0.0/8, 192.0.2.0/24"} {
		t.Setenv("PLOCEUS_INSIDE", given)
		if inside, err := insideRanges(); err == nil || !strings.Contains(err.Error(), "network.inside") {
			t.Error(given, inside, err)
		}
	}
	for given, want := range map[string]string{
		"": "[]", "10.224.0.0/16,fd00:5::/64": "[10.224.0.0/16 fd00:5::/64]", "::ffff:10.224.0.0/112": "[10.224.0.0/16]",
	} {
		t.Setenv("PLOCEUS_INSIDE", given)
		if inside, err := insideRanges(); err != nil || fmt.Sprint(inside) != want {
			t.Error(given, inside, err)
		}
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "here")
	t.Setenv("PLOCEUS_PODS", "10.42.0.0/16")
	t.Setenv("PLOCEUS_INSIDE", "10.0.0.7/16")
	refused := make(chan error, 1)
	go func() { refused <- Run() }()
	select {
	case err := <-refused:
		if err == nil || !strings.Contains(err.Error(), "network.inside") {
			t.Error(err)
		}
	case <-time.After(30 * time.Second):
		t.Error("serves with it")
	}
}
