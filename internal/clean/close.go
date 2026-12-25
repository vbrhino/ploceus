package clean

// Closing by itself: an environment whose owner is blocked or out of its team is cleaned up without anybody asking.

import (
	"context"
	"errors"
	"fmt"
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
	// The entries of closings that failed, by the UID of the Namespace: the next try writes the same one, or one that
	// keeps failing would push everything else out of the log.
	begun sync.Map
}

// Close decides about one environment on what is just read, and starts its clean-up when its owner left. closed says
// that it is being cleaned up, or was, by itself. by is who it is for.
func (c *Closer) Close(k kube.Cluster, ns string, by people.Waiter) (closed bool, err error) {
	issuer, err := c.Issuer()
	if err != nil {
		return false, err
	}
	// Not inside Change, and no Change inside: both take the same lock.
	err = c.People.Hold(context.Background(), by, func(d people.Directory) error {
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
				return 0, nil
			}
			entry = audit.Entry{Who: "ploceus", Checked: true, Action: "clean", Env: ns, Team: n.Metadata.Labels[kube.TeamLabel], Detail: why}
			var err error
			if key, err = c.begin(n.Metadata.UID, entry); err != nil {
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
				c.begun.Delete(n.Metadata.UID)
			}
			c.Log.End(key, entry)
		}
		return err
	})
	return closed, err
}

func (c *Closer) begin(uid string, e audit.Entry) (string, error) {
	if key, again := c.begun.Load(uid); again {
		return key.(string), nil
	}
	key, err := c.Log.Begin(e)
	if err == nil {
		c.begun.Store(uid, key)
	}
	return key, err
}

// sweep closes what the block or the leave didn't, such as after the server stopped right after it. The people as kept
// are only asked about open environments of a person, and only what they name is read again and decided anew.
func (c *Closer) sweep(k kube.Cluster, envs []kube.Namespace) error {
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
	d, err := c.People.Read()
	if err != nil {
		return err
	}
	var failed []error
	for _, n := range open {
		if d.Closes(issuer, n) == "" {
			continue
		}
		if _, err := c.Close(k, n.Metadata.Name, people.Itself); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", n.Metadata.Name, err))
		}
	}
	return errors.Join(failed...)
}
