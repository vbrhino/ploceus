package stop

import (
	"errors"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// stopping is set by Ctrl-C or a kill. A deploy then ends after the step it is in, so locks and copies are cleaned up.
var stopping atomic.Bool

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

// Asked tells whether Ctrl-C or a kill asked to stop.
func Asked() bool { return stopping.Load() }
