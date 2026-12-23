package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// portForward behaves like kubectl port-forward and the container runtime behind it: it accepts also when nobody answers,
// and closes a connection completely soon after either side stops sending.
type portForward struct {
	net.Listener
	mu     sync.Mutex
	target string
	open   []net.Conn
	mute   bool // the network is gone without anybody being told
}

func forwardTo(t *testing.T, target string) *portForward {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &portForward{Listener: l, target: target}
	t.Cleanup(func() { f.breakAll(); l.Close() })
	go func() { _ = serve(l, f.carry) }()
	return f
}

func (f *portForward) carry(c net.Conn) {
	f.mu.Lock()
	target := f.target
	f.mu.Unlock()
	to, err := net.Dial("tcp4", target)
	if err != nil {
		c.Close()
		return
	}
	f.mu.Lock()
	f.open = append(f.open, c, to)
	f.mu.Unlock()
	ended := make(chan bool, 2)
	pump := func(a, b net.Conn) {
		buffer := make([]byte, 32<<10)
		for {
			n, err := b.Read(buffer)
			f.mu.Lock()
			mute := f.mute
			f.mu.Unlock()
			if mute {
				time.Sleep(time.Hour)
			}
			if n > 0 {
				if _, err := a.Write(buffer[:n]); err != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		ended <- true
	}
	go pump(to, c)
	go pump(c, to)
	<-ended
	select {
	case <-ended:
	case <-time.After(100 * time.Millisecond):
	}
	c.Close()
	to.Close()
}

func (f *portForward) breakAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.open {
		c.Close()
	}
	f.open = nil
}

// rig is a relay with one service port, a laptop and an app on that laptop.
type rig struct {
	*relay
	control, service net.Listener
	forward          *portForward
	laptop           *laptopEnd
	leave            context.CancelFunc
}

func newRig(t *testing.T, app func(*net.TCPConn)) *rig {
	t.Helper()
	listen := func() net.Listener {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	r := &rig{relay: newRelay()}
	r.relay.ping, r.relay.silence = 100*time.Millisecond, time.Second
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go r.watch(ctx)
	r.control, r.service = listen(), listen()
	go func() { _ = serve(r.control, r.link) }()
	go func() { _ = serve(r.service, func(c net.Conn) { r.receive(c, 8080) }) }()
	r.forward = forwardTo(t, r.control.Addr().String())
	local := listen()
	go func() { _ = serve(local, func(c net.Conn) { app(c.(*net.TCPConn)) }) }()
	r.laptop = &laptopEnd{ports: map[int]int{8080: local.Addr().(*net.TCPAddr).Port}, silence: time.Second,
		dial: func() (net.Conn, error) { return net.Dial("tcp4", r.forward.Addr().String()) }}
	r.join(t)
	return r
}

func (r *rig) join(t *testing.T) {
	ctx, leave := context.WithCancel(context.Background())
	done := make(chan bool)
	go func() { r.laptop.run(ctx); close(done) }()
	r.leave = func() { leave(); <-done }
	t.Cleanup(r.leave)
	eventually(t, "a connected laptop", r.connected)
}

func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !is(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}

func (r *rig) dial(t *testing.T) *net.TCPConn {
	c, err := net.Dial("tcp4", r.service.Addr().String())
	if err != nil {
		t.Error(err)
		return nil
	}
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	return c.(*net.TCPConn)
}

// echoAtEnd answers only after the other side finished sending, so it needs a working half-close.
func echoAtEnd(c *net.TCPConn) {
	all, _ := io.ReadAll(c)
	time.Sleep(300 * time.Millisecond) // longer than a port-forward waits
	_, _ = c.Write(all)
	c.Close()
}

func TestRelayKeepsHalfClosedConnectionsWhole(t *testing.T) {
	r := newRig(t, echoAtEnd)
	c := r.dial(t)
	sent := bytes.Repeat([]byte("ploceus "), 200_000)
	go func() { _, _ = c.Write(sent); _ = c.CloseWrite() }()
	if got, err := io.ReadAll(c); err != nil || !bytes.Equal(got, sent) {
		t.Errorf("sent %d bytes, got %d back, %v", len(sent), len(got), err)
	}
}

func TestRelayCarriesManyConnectionsAtOnce(t *testing.T) {
	r := newRig(t, func(c *net.TCPConn) { _, _ = io.Copy(c, c); c.Close() })
	var all sync.WaitGroup
	for i := range 200 {
		c := r.dial(t) // one after the other: the test machine refuses too many at the same instant
		if c == nil {
			return
		}
		all.Go(func() {
			defer c.Close()
			sent := bytes.Repeat([]byte{byte(i), byte(i >> 8)}, 1+rand.IntN(100_000))
			go func() { _, _ = c.Write(sent); _ = c.CloseWrite() }()
			if got, err := io.ReadAll(c); err != nil || sha256.Sum256(got) != sha256.Sum256(sent) {
				t.Errorf("connection %d: %d of %d bytes, %v", i, len(got), len(sent), err)
			}
		})
	}
	all.Wait()
}

func hello(c *net.TCPConn) { fmt.Fprint(c, "hello"); c.Close() }

func (r *rig) greeting(t *testing.T) string {
	c, err := net.Dial("tcp4", r.service.Addr().String())
	if err != nil { // a refusal can arrive this early
		return err.Error()
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		return err.Error()
	}
	return string(got)
}

func TestRelaySurvivesATunnelRestart(t *testing.T) {
	r := newRig(t, hello)
	for range 5 {
		r.forward.breakAll() // the relay still thinks its spare links work
		if got := r.greeting(t); got != "hello" {
			t.Fatalf("right after the tunnel broke: %q", got)
		}
	}
	other := newRig(t, hello) // the pod was replaced: another relay, the same laptop
	other.leave()
	eventually(t, "laptop that left", func() bool { return !other.connected() })
	r.forward.mu.Lock()
	r.forward.target = other.control.Addr().String()
	r.forward.mu.Unlock()
	r.forward.breakAll()
	eventually(t, "laptop on the new relay", other.connected)
	if got := other.greeting(t); got != "hello" {
		t.Errorf("through the new pod: %q", got)
	}
}

func TestABrokenTunnelIsNotACompleteAnswer(t *testing.T) {
	r := newRig(t, func(c *net.TCPConn) { fmt.Fprint(c, "half an ans"); time.Sleep(time.Minute) })
	c := r.dial(t)
	if _, err := io.ReadFull(c, make([]byte, 11)); err != nil {
		t.Fatal(err)
	}
	r.forward.breakAll()
	if _, err := io.ReadAll(c); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("the client isn't told that its answer was cut off: %v", err)
	}
}

func TestAVanishedLaptop(t *testing.T) {
	r := newRig(t, func(c *net.TCPConn) { _, _ = io.Copy(c, c) })
	c := r.dial(t)
	fmt.Fprint(c, "x")
	if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err := askReady(r.control.Addr().String()); err != nil {
		t.Errorf("ready with a laptop: %v", err)
	}
	r.forward.mu.Lock()
	r.forward.mute = true
	r.forward.mu.Unlock()
	began := time.Now()
	if _, err := io.ReadAll(c); err == nil || time.Since(began) > 5*time.Second {
		t.Errorf("an open connection ended with %v after %s", err, time.Since(began))
	}
	if err := askReady(r.control.Addr().String()); err == nil {
		t.Error("still ready")
	}
	began = time.Now()
	if got := r.greeting(t); !strings.Contains(got, "reset") || time.Since(began) > 5*time.Second {
		t.Errorf("a new connection got %q after %s", got, time.Since(began))
	}
}

func TestRelayRefuses(t *testing.T) {
	r := newRig(t, hello)
	port := r.laptop.ports[8080]
	r.leave()
	r.laptop.ports = map[int]int{8080: 1} // nobody listens there
	r.join(t)
	if got := r.greeting(t); !strings.Contains(got, "reset") {
		t.Errorf("an app that doesn't listen: %q", got)
	}
	r.leave()
	r.laptop.ports = map[int]int{9090: port} // the relay asks for a port that wasn't offered
	r.join(t)
	if got := r.greeting(t); !strings.Contains(got, "reset") {
		t.Errorf("a port that wasn't offered: %q", got)
	}
	for range cap(r.slots) {
		r.slots <- struct{}{}
	}
	if got := r.greeting(t); !strings.Contains(got, "reset") {
		t.Errorf("more connections than allowed: %q", got)
	}
}
