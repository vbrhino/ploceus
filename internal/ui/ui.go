// Package ui serves the page of the web UI and the API it asks: on this machine only, or as the server in the cluster.
package ui

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
)

//go:embed static
var uiFiles embed.FS

// Serve serves until ctx ends.
func Serve(ctx context.Context, addr string, service *api.Service) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return fmt.Errorf("the UI only listens on 127.0.0.1, not %q", addr)
	}
	pages, err := handler(addr, service)
	if err != nil {
		return err
	}
	fmt.Printf("Ploceus UI: http://%s\n", addr)
	server := &http.Server{Addr: addr, Handler: pages, ReadHeaderTimeout: 5 * time.Second}
	go func() { <-ctx.Done(); server.Close() }()
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// handler is what the UI on a laptop serves: only at its own address.
func handler(addr string, service *api.Service) (http.Handler, error) {
	_, port, _ := net.SplitHostPort(addr)
	return guarded(service, func(host string) bool { return host == addr || host == "localhost:"+port })
}

// ClusterHandler is what the server in the cluster serves. A person reaches it through a port-forward, so the port of
// the address is theirs to choose.
func ClusterHandler(service *api.Service) (http.Handler, error) {
	pages, err := guarded(service, func(host string) bool {
		name, _, err := net.SplitHostPort(host)
		if err != nil {
			name = host
		}
		return name == "127.0.0.1" || name == "localhost"
	})
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	// The kubelet asks by the address of the pod, so this answers before the guard, and tells nothing.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	mux.Handle("/", pages)
	return mux, nil
}

// guarded is the page and the API behind the guard.
func guarded(service *api.Service, known func(host string) bool) (http.Handler, error) {
	static, err := fs.Sub(uiFiles, "static")
	if err != nil {
		return nil, err
	}
	mux := api.Mux(service.Routes())
	mux.Handle("GET /", http.FileServerFS(static))
	return guard(known, mux), nil
}

// guard keeps other websites out: a known Host stops DNS rebinding, the custom header stops cross-site posts.
func guard(known func(host string) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !known(r.Host) {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("X-Ploceus") != "1" {
			http.Error(w, "missing header", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer") // a sign-in comes back with its code in the address
		next.ServeHTTP(w, r)
	})
}
