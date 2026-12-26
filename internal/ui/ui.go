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
	"net/netip"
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
	pages, err := page(service)
	if err != nil {
		return nil, err
	}
	return guard(known(func(host string) bool { return host == addr || host == "localhost:"+port }), pages), nil
}

// ClusterHandler is what the server in the cluster serves. A person reaches it through a port-forward, so the port of
// the address is theirs to choose.
//
// With named on, and settings that give the page a named address, the server is reached through a proxy at that address
// only, and by nothing in pods, the range of the pods. With named on and settings that can't be read, it answers nobody.
func ClusterHandler(service *api.Service, named bool, pods netip.Prefix) (http.Handler, error) {
	pages, err := page(service)
	if err != nil {
		return nil, err
	}
	local := known(func(host string) bool {
		name, _, err := net.SplitHostPort(host)
		if err != nil {
			name = host
		}
		return name == "127.0.0.1" || name == "localhost"
	})
	proxy := &behindProxy{pods: pods, busy: map[string]int{}}
	return guard(func(r *http.Request) (*http.Request, func(), error) {
		if named {
			address, isName, err := service.Address()
			if err != nil {
				return nil, nil, err
			}
			if isName {
				return proxy.admit(r, address)
			}
		}
		return local(r)
	}, pages), nil
}

// page is the page and the API.
func page(service *api.Service) (http.Handler, error) {
	static, err := fs.Sub(uiFiles, "static")
	if err != nil {
		return nil, err
	}
	mux := api.Mux(service.Routes())
	mux.Handle("GET /", http.FileServerFS(static))
	return mux, nil
}

// admission says whether a request gets in. done is called when it is over.
type admission func(r *http.Request) (let *http.Request, done func(), err error)

// known admits the hosts of this machine.
func known(host func(string) bool) admission {
	return func(r *http.Request) (*http.Request, func(), error) {
		if !host(r.Host) {
			return nil, nil, api.Problem{Status: http.StatusForbidden, Text: "unknown host"}
		}
		return r, func() {}, nil
	}
}

// guard keeps other websites out: a known Host stops DNS rebinding, the custom header stops cross-site posts.
func guard(admit admission, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done, err := admit(r)
		if err != nil {
			status := http.StatusForbidden
			var p api.Problem
			if errors.As(err, &p) {
				status = p.Status
			}
			http.Error(w, err.Error(), status)
			return
		}
		defer done()
		if r.Method != http.MethodGet && r.Header.Get("X-Ploceus") != "1" {
			http.Error(w, "missing header", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer") // a sign-in comes back with its code in the address
		next.ServeHTTP(w, r)
	})
}
