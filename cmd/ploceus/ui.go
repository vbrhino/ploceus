package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/checkout"
	"github.com/vbrhino/ploceus/internal/laptop"
	"github.com/vbrhino/ploceus/internal/ui"
)

// thisMachine is the laptop the UI runs on: its checkouts and what it has on localhost.
type thisMachine struct {
	*checkout.Workspace
	*laptop.Links
}

var _ api.Laptop = thisMachine{}

// openServer keeps the server of the cluster on addr until it is interrupted.
func openServer(out io.Writer, addr string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return laptop.OpenServer(ctx, out, os.Stderr, addr)
}

// serveUI serves the web UI until it is interrupted. The connections to environments then end; deploys go on.
func serveUI(addr string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	links := laptop.NewLinks(ctx)
	defer links.Close()
	return ui.Serve(ctx, addr, &api.Service{Laptop: thisMachine{checkout.NewWorkspace(exe), links}})
}
