package laptop

import (
	"context"
	"errors"
	"os"
	"sync"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/wake"
)

// Links keeps environments on localhost for a program that goes on, such as the web UI.
type Links struct {
	ctx  context.Context
	mu   sync.Mutex
	ends map[string]func() // how to end each
}

// NewLinks gives links that live as long as ctx at most. Close ends them.
func NewLinks(ctx context.Context) *Links { return &Links{ctx: ctx, ends: map[string]func(){}} }

func (l *Links) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, end := range l.ends {
		end()
	}
}

// Local says what of an environment is on localhost, whoever keeps it there.
func (l *Links) Local(ns string) api.Local {
	c := ReadConnection(ns)
	return api.Local{On: c.Alive(), Here: c.PID == os.Getpid(), Ports: c.Ports}
}

// Connect puts an environment on localhost, or ends that. Services that sleep follow once awake.
func (l *Links) Connect(ns string, on bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	end := l.ends[ns]
	if !on {
		if end == nil {
			return errors.New("this connection was made in a terminal; end it there with Ctrl-C")
		}
		delete(l.ends, ns)
		end()
		return nil
	}
	if end != nil {
		return nil
	}
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if err := use(k); err != nil {
		return err
	}
	if _, err := wake.Request(k, ""); err != nil {
		return err
	}
	if ReadConnection(ns).Alive() {
		return nil
	}
	_, end, err = Open(k, l.ctx, os.Stderr, nil)
	if err == nil {
		l.ends[ns] = end
	}
	return err
}
