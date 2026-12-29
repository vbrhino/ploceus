package ui

import (
	"context"
	"testing"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: the page without a login, with the key of the admin, of a cluster elsewhere.
func TestThePageWithoutLoginNeedsAClusterOnThisMachine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // a page that is served ends at once
	kubetest.OnlyHere(t, "ui", func() error { return Serve(ctx, "127.0.0.1:0", &api.Service{}) })
}
