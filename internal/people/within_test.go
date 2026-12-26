package people_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: a loop of the server that waits for ever on the people: by its own call, with the lock taken, or on a call of
// the page that it shares. And a limit that the page gets too.
func TestTheCacheWithinALimit(t *testing.T) {
	dir := kubetest.Hanging(t, `if [ -e hang ]; then echo x >> asked; hang; fi; echo '{"items":[]}'`)
	if err := os.WriteFile(filepath.Join(dir, "hang"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	page := &people.Cache{}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = page.Read() // hangs, and whoever asks page now waits for it
	}()
	defer func() { <-ended }()
	kubetest.Eventually(t, "the question of the page", func() bool { _, err := os.Stat(filepath.Join(dir, "asked")); return err == nil })
	loop := page.Within(2 * time.Second)
	if _, err := loop.Read(); !kube.TimedOut(err) {
		t.Error("read", err)
	}
	nothing := func(people.Directory) error { return nil }
	if err := loop.Hold(context.Background(), people.Itself, nothing); !kube.TimedOut(err) {
		t.Error("hold", err)
	}
	if err := os.Remove(filepath.Join(dir, "hang")); err != nil {
		t.Fatal(err)
	}
	if err := loop.Hold(context.Background(), people.Itself, nothing); err != nil {
		t.Error("the lock isn't free", err)
	}
	if page.K.Limit != 0 || page.Within(0) != page {
		t.Error("the page has a limit", page.K.Limit)
	}
}
