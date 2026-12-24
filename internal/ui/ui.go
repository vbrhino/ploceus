// Package ui serves the page of the web UI, and the API it asks, on this machine only.
package ui

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
)

//go:embed static
var uiFiles embed.FS

func Serve(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return fmt.Errorf("the UI only listens on 127.0.0.1, not %q", addr)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	service := api.New(ctx, exe)
	defer service.Close()
	pages, err := handler(addr, service)
	if err != nil {
		return err
	}
	fmt.Printf("Ploceus UI: http://%s\n", addr)
	server := &http.Server{Addr: addr, Handler: pages, ReadHeaderTimeout: 5 * time.Second}
	go func() { <-ctx.Done(); server.Close() }()
	err = server.ListenAndServe()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// handler is everything the UI serves: the page and the API, behind the guard.
func handler(addr string, service *api.Service) (http.Handler, error) {
	static, err := fs.Sub(uiFiles, "static")
	if err != nil {
		return nil, err
	}
	mux := api.Mux(service.Routes())
	mux.Handle("GET /", http.FileServerFS(static))
	return guard(addr, mux), nil
}

// guard keeps other websites out: a fixed Host stops DNS rebinding, the custom header stops cross-site posts.
func guard(addr string, next http.Handler) http.Handler {
	_, port, _ := net.SplitHostPort(addr)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr && r.Host != "localhost:"+port {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("X-Ploceus") != "1" {
			http.Error(w, "missing header", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}
