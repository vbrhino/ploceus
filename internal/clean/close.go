package clean

// Closing by itself: an environment whose owner is blocked or out of its team is cleaned up without anybody asking.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Log is where the audit entry of a closing goes.
type Log interface {
	Begin(audit.Entry) (key string, err error)
	End(key string, e audit.Entry)
}

// Closer closes what people.Directory.Closes names. The loop of the server and its handlers share one.
type Closer struct {
	People *people.Cache
	Issuer func() (string, error)
	Log    Log
	// The entries of closings that failed, by the name of the environment: while it has to close, the next try writes
	// the same one, or one that keeps failing would push everything else out of the log.
	begun sync.Map
}

// attempt is such an entry. The UID tells the environment from a later one of the same name.
type attempt struct{ uid, key string }

// Close decides about one environment on what is just read, and starts its clean-up when its owner left. closed says
// that it is being cleaned up, or was, by itself. by is who it is for.
func (c *Closer) Close(k kube.Cluster, ns string, by people.Waiter) (closed bool, err error) {
	issuer, err := c.Issuer()
	if err != nil {
		return false, err
	}
	// Not inside Change, and no Change inside: both take the same lock.
	err = c.People.Within(k.Limit).Hold(context.Background(), by, func(d people.Directory) error {
		var n kube.Namespace
		var entry audit.Entry
		var key string
		_, err := kube.UntilSettled(func() (int, error) {
			n = kube.Namespace{}
			if err := k.Get(&n, "namespace", ns); err != nil && !strings.Contains(err.Error(), "NotFound") {
				return 0, err
			}
			why := d.Closes(issuer, n)
			if why == "" {
				closed = Started(n) && n.Metadata.Annotations[kube.CleanByNote] == kube.ByItself
				// A later closing is another event, and gets an entry of its own.
				c.begun.Delete(ns)
				return 0, nil
			}
			entry = audit.Entry{Who: "ploceus", Checked: true, Action: "clean", Env: ns, Team: n.Metadata.Labels[kube.TeamLabel], Detail: why}
			var err error
			if key, err = c.begin(ns, n.Metadata.UID, entry); err != nil {
				return 0, fmt.Errorf("the audit log can't be written, so it isn't cleaned up: %w", err)
			}
			err = Start(k, n, kube.ByItself)
			closed = err == nil
			return 0, err
		})
		if key != "" {
			entry.Outcome = "failed"
			if err == nil && closed {
				entry.Outcome = "done"
				c.begun.Delete(ns)
			}
			c.Log.End(key, entry)
		}
		return err
	})
	return closed, err
}

func (c *Closer) begin(ns, uid string, e audit.Entry) (string, error) {
	if last, again := c.begun.Load(ns); again && last.(attempt).uid == uid {
		return last.(attempt).key, nil
	}
	key, err := c.Log.Begin(e)
	if err == nil {
		c.begun.Store(ns, attempt{uid, key})
	}
	return key, err
}

// sweep closes what the block or the leave didn't, such as after the server stopped right after it. The people as kept
// are only asked about open environments of a person, and only what they name is read again and decided anew. So is every
// environment whose closing failed, as that may no longer have to close, or be gone.
func (c *Closer) sweep(k kube.Cluster, envs []kube.Namespace) error {
	due := map[string]bool{}
	c.begun.Range(func(ns, _ any) bool {
		due[ns.(string)] = true
		return true
	})
	if err := c.left(k, envs, due); err != nil {
		return err
	}
	var failed []error
	for _, ns := range slices.Sorted(maps.Keys(due)) {
		if _, err := c.Close(k, ns, people.Itself); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", ns, err))
		}
	}
	return errors.Join(failed...)
}

// left adds to due the open environments whose owner left, by the people as kept.
func (c *Closer) left(k kube.Cluster, envs []kube.Namespace, due map[string]bool) error {
	var open []kube.Namespace
	for _, n := range envs {
		if !n.Closed() && n.Metadata.DeletionTimestamp == nil && n.Metadata.Labels[kube.PersonLabel] != "" {
			open = append(open, n)
		}
	}
	if len(open) == 0 {
		return nil
	}
	issuer, err := c.Issuer()
	if err != nil {
		return err
	}
	d, err := c.People.Within(k.Limit).Read()
	if err != nil {
		return err
	}
	for _, n := range open {
		if d.Closes(issuer, n) != "" {
			due[n.Metadata.Name] = true
		}
	}
	return nil
}
