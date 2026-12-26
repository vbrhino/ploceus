// Package server is the web UI as it runs in the cluster.
package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/limits"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
	"github.com/vbrhino/ploceus/internal/ui"
)

// Run serves until it is told to stop, and then finishes the requests in progress.
func Run() error {
	if !kube.InCluster() { // it listens to everybody: only in the cluster, where a network policy keeps every pod out
		return errors.New("server runs inside the cluster; on your machine: ploceus ui")
	}
	pods, err := podRange()
	if err != nil {
		return err
	}
	log := audit.New(os.Stdout)
	service, err := service(log)
	if err != nil {
		return err
	}
	pages, err := handler(service, pods)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, doorsOf(pages), log, service.Closer(), service.Rights(), &limits.Writer{People: service.People}, 2*time.Second)
}

// podRange is that of the cluster, as the chart gives it; none without it.
func podRange() (netip.Prefix, error) {
	given := os.Getenv("PLOCEUS_PODS")
	if given == "" {
		return netip.Prefix{}, nil
	}
	pods, err := netip.ParsePrefix(given)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("PLOCEUS_PODS, the setting network.pods of the chart, is %q and no range such as 10.244.0.0/16", given)
	}
	return pods, nil
}

// handler answers at a loopback address only: the parts that a named address needs as well aren't all there.
func handler(service *api.Service, pods netip.Prefix) (http.Handler, error) {
	return ui.ClusterHandler(service, false, pods)
}

// service is what the server answers with: it lets in who signed in, as the settings and the people say.
func service(log *audit.Log) (*api.Service, error) {
	k, err := kube.Admin()
	// The server has no right to the trial create by which the cluster tells its time.
	k.Steady, k.OwnClock = true, true
	return &api.Service{Audit: log, Login: login.Mounted, People: &people.Cache{K: k}}, err
}

// serve works and listens once the fence stands, and until ctx ends.
func serve(ctx context.Context, at doors, log *audit.Log, closer *clean.Closer, writer *rights.Writer, memory *limits.Writer, every time.Duration) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	if !fence(ctx, k, every, os.Stderr) {
		return nil
	}
	go log.Keep(ctx)
	go jobs.Tend(ctx, os.Stderr)
	go clean.Tend(ctx, os.Stderr, closer)
	go rights.Tend(ctx, os.Stderr, writer) // a loop of its own: a pass of a clean-up can make many deletions
	go limits.Tend(ctx, os.Stderr, memory)
	return at.answer(ctx)
}
