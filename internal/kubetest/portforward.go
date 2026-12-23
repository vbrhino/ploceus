// Package kubetest holds what tests of several packages share.
package kubetest

import (
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

// Accept hands every connection of l to handle, until l is closed.
func Accept(l net.Listener, handle func(net.Conn)) error {
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go handle(c)
	}
}

// PortForward behaves like kubectl port-forward and the container runtime behind it: it accepts also when nobody answers,
// and closes a connection completely soon after either side stops sending.
type PortForward struct {
	net.Listener
	mu     sync.Mutex
	target string
	open   []net.Conn
	mute   bool // the network is gone without anybody being told
}

func Forward(t *testing.T, target string) *PortForward {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &PortForward{Listener: l, target: target}
	t.Cleanup(func() { f.BreakAll(); l.Close() })
	go func() { _ = Accept(l, f.carry) }()
	return f
}

// Redirect sends the connections that follow to another target.
func (f *PortForward) Redirect(target string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.target = target
}

// Silence takes the network away without telling anybody.
func (f *PortForward) Silence() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mute = true
}

// CarryTo carries every connection to target, like the port-forward of a fake kubectl.
func CarryTo(target string) func(net.Conn) { return (&PortForward{target: target}).carry }

func (f *PortForward) carry(c net.Conn) {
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

func (f *PortForward) BreakAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.open {
		c.Close()
	}
	f.open = nil
}

func Eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !is(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}
