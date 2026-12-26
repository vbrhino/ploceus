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

// Catches: whoever waits for ever on the people: by their own call, with the lock taken, or on a question that the page
// asked and that they share.
func TestACacheWithALimit(t *testing.T) {
	dir := kubetest.Hanging(t, `if [ -e hang ]; then echo x >> asked; hang; fi; echo '{"items":[]}'`)
	if err := os.WriteFile(filepath.Join(dir, "hang"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := &people.Cache{K: kube.Cluster{Limit: 2 * time.Second}}
	ended := make(chan error)
	go func() {
		_, err := c.Read() // hangs, and whoever asks now waits for it
		ended <- err
	}()
	kubetest.Eventually(t, "the question of the page", func() bool { _, err := os.Stat(filepath.Join(dir, "asked")); return err == nil })
	if _, err := c.Read(); !kube.TimedOut(err) {
		t.Error("shared", err)
	}
	if err := <-ended; !kube.TimedOut(err) {
		t.Error("read", err)
	}
	nothing := func(people.Directory) error { return nil }
	if err := c.Hold(context.Background(), people.Itself, nothing); !kube.TimedOut(err) {
		t.Error("hold", err)
	}
	if err := os.Remove(filepath.Join(dir, "hang")); err != nil {
		t.Fatal(err)
	}
	if err := c.Hold(context.Background(), people.Itself, nothing); err != nil {
		t.Error("the lock isn't free", err)
	}
}
