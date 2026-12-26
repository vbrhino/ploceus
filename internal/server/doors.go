package server

// The two ports of the server, and what a stranger can take of them.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// doors are the port of the page and the API, and that of the readiness probe.
type doors struct {
	web, probe  *http.Server
	connections int // of web at most, so that they can't take all memory
}

// doorsOf has no WriteTimeout: making an environment takes minutes. ReadTimeout is for what a request sends, and doesn't
// end what was read.
func doorsOf(pages http.Handler) doors {
	ok := http.NewServeMux()
	ok.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	limited := func(addr string, handler http.Handler) *http.Server {
		return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
			IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10}
	}
	// The probe has a port of its own, so that it is answered when every connection of the other one is taken.
	return doors{web: limited(":8080", pages), probe: limited(":8081", ok), connections: 512}
}

// answer serves both until ctx ends or one fails, and then finishes the requests in progress.
func (d doors) answer(ctx context.Context) error {
	web, err := net.Listen("tcp", d.web.Addr)
	if err != nil {
		return err
	}
	probe, err := net.Listen("tcp", d.probe.Addr)
	if err != nil {
		return errors.Join(err, web.Close())
	}
	failed := make(chan error, 2)
	go func() { failed <- d.web.Serve(limit(web, d.connections)) }()
	go func() { failed <- d.probe.Serve(probe) }()
	select {
	case err := <-failed:
		return errors.Join(err, d.web.Close(), d.probe.Close())
	case <-ctx.Done():
	}
	end, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return errors.Join(d.web.Shutdown(end), d.probe.Close())
}

// limit accepts a connection only while fewer than n are open.
func limit(l net.Listener, n int) net.Listener {
	return &limited{Listener: l, free: make(chan struct{}, n), closed: make(chan struct{})}
}

type limited struct {
	net.Listener
	free, closed chan struct{}
	once         sync.Once
}

func (l *limited) Accept() (net.Conn, error) {
	select {
	case l.free <- struct{}{}:
	case <-l.closed:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.free
		return nil, err
	}
	// Once: net/http closes some connections twice.
	return &taken{Conn: c, release: sync.OnceFunc(func() { <-l.free })}, nil
}

// Close also ends an Accept that waits for room.
func (l *limited) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

type taken struct {
	net.Conn
	release func()
}

func (c *taken) Close() error {
	defer c.release()
	return c.Conn.Close()
}
