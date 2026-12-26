package audit

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: an entry that waits for ever, by its own call or on the lock of the ring that another call holds, such as the
// tidying of every day.
func TestAnEntryEndsWhenTheRingHangs(t *testing.T) {
	dir := kubetest.Hanging(t, `case "$*" in
*"config view"*) printf https://127.0.0.1:1;;
*) echo x >> asked; hang;;
esac`)
	t.Setenv("PLOCEUS_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "admin.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l := New(io.Discard)
	l.Limit = time.Second
	tidied := make(chan error, 1)
	go func() { tidied <- l.Expire() }()
	kubetest.Eventually(t, "call of the tidying", func() bool { _, err := os.Stat(filepath.Join(dir, "asked")); return err == nil })
	begun := time.Now()
	if _, err := l.Begin(Entry{Action: "clean"}); !kube.TimedOut(err) {
		t.Error("begin", err)
	}
	if took := time.Since(begun); took > 10*time.Second {
		t.Error("begin took", took)
	}
	if err := <-tidied; !kube.TimedOut(err) {
		t.Error("tidying", err)
	}
}
