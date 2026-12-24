// Package server is the web UI as it runs in the cluster.
package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/ui"
)

// Run serves until it is told to stop, and then finishes the requests in progress.
func Run() error {
	if !kube.InCluster() { // it listens to everybody and has no login: the network policy of the cluster keeps them out
		return errors.New("server runs inside the cluster; on your machine: ploceus ui")
	}
	log := audit.New(os.Stdout)
	pages, err := ui.ClusterHandler(&api.Service{Audit: log})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	web := &http.Server{Addr: ":8080", Handler: pages, ReadHeaderTimeout: 5 * time.Second}
	return serve(ctx, web, log, 2*time.Second)
}

// serve works and listens once the fence stands, and until ctx ends.
func serve(ctx context.Context, web *http.Server, log *audit.Log, every time.Duration) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	if !fence(ctx, k, every, os.Stderr) {
		return nil
	}
	go log.Keep(ctx)
	go jobs.Tend(ctx, os.Stderr)
	failed := make(chan error, 1)
	go func() { failed <- web.ListenAndServe() }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	end, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return web.Shutdown(end)
}
