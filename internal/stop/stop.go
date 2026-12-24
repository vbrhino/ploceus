package stop

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// stopping is set by Ctrl-C, a kill, Ask or the end of what WhenClosed reads. A deploy then ends after the step it is in, so locks and copies are cleaned up.
var stopping atomic.Bool

// overtaken is apart from stopping: it ends one deploy, not the process.
var overtaken atomic.Bool

var ErrStopped = errors.New("stopped")

func Gently() func() {
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, os.Interrupt, syscall.SIGTERM)
	go func() {
		for range asked {
			stopping.Store(true)
		}
	}()
	return func() { signal.Stop(asked); close(asked) }
}

// Asked tells whether something asked to stop.
func Asked() bool { return stopping.Load() || overtaken.Load() }

// Overtaken asks the deploy that runs to stop, as another one came after it.
func Overtaken() { overtaken.Store(true) }

// OvertakenEnded is for when that deploy has ended: what else asked to stop stays.
func OvertakenEnded() { overtaken.Store(false) }

// WhenClosed asks to stop once r ends. Whoever started this process holds the other end, so that also counts for a kill -9.
func WhenClosed(r io.Reader) {
	go func() { _, _ = io.Copy(io.Discard, r); stopping.Store(true) }()
}

// Ask stops this process like Ctrl-C does.
func Ask() { stopping.Store(true) }
