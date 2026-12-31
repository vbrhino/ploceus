package server

// The first global admin: the settings can name the account, and it is one while nobody else is.

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

const firstEvery = 5 * time.Second

// directory is what people.Cache does here.
type directory interface {
	Read() (people.Directory, error)
	Environments() ([]kube.Namespace, error)
	First(context.Context, people.Account, time.Time) (bool, error)
}

type firstLog interface {
	Begin(audit.Entry) (key string, err error)
	End(key string, e audit.Entry)
	Drop(key string, e audit.Entry) error
}

// first names the admin of the settings. One goroutine at a time uses it.
type first struct {
	settings func() (login.Settings, error)
	people   directory
	log      firstLog

	// The entry of a naming that isn't known to have happened: the next try writes the same one, or one that keeps
	// failing would push everything else out of the log.
	begun  string
	entry  audit.Entry
	failed bool // the entry says so already
	said   string
}

// tend looks until ctx ends.
func (f *first) tend(ctx context.Context, out io.Writer) {
	for {
		f.look(ctx, out, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(firstEvery):
		}
	}
}

// look says a trouble that the look before didn't have.
func (f *first) look(ctx context.Context, out io.Writer, now time.Time) {
	line := ""
	if err := f.round(ctx, now); err != nil {
		line = err.Error()
	}
	if line != "" && line != f.said {
		fmt.Fprintln(out, "first admin:", line)
	}
	f.said = line
}

// round writes, and takes the lock, only when the people as kept have no admin and the account can be one.
func (f *first) round(ctx context.Context, now time.Time) error {
	settings, err := f.settings()
	if err != nil {
		return nil //nolint:nilerr // sign-in is off, which the server says to whoever asks
	}
	a, err := settings.FirstAdmin()
	if err != nil || a == nil {
		return err
	}
	d, err := f.people.Read()
	if err != nil {
		return err
	}
	writes, err := d.First(*a, f.people.Environments, now)
	if err != nil {
		return err
	}
	if len(writes) == 0 {
		return f.settle(d)
	}
	key := people.Key(a.Issuer, a.Subject)
	if f.begun == "" || f.entry.Detail != key {
		f.entry = audit.Entry{Who: "installation", Checked: true, Action: people.Appoint, What: a.Login, Detail: key}
		f.failed = false
		if f.begun, err = f.log.Begin(f.entry); err != nil {
			return fmt.Errorf("the audit log can't be written, so nobody is named: %w", err)
		}
	}
	named, err := f.people.First(ctx, *a, now)
	switch {
	case err != nil && !f.failed: // once, or the output gets it every round
		f.end("failed") // it can have arrived: a later look says so
		f.failed = true
	case err != nil:
	case named:
		f.end("done")
		f.begun = ""
	}
	return err // neither: somebody was first, which the next look settles
}

func (f *first) end(outcome string) {
	e := f.entry
	e.Outcome = outcome
	f.log.End(f.begun, e)
}

// settle closes an entry that is left open once there is an admin: done when it is the one of the entry.
func (f *first) settle(d people.Directory) error {
	if f.begun == "" {
		return nil
	}
	if d.Admins[f.entry.Detail] {
		f.end("done")
	} else if err := f.log.Drop(f.begun, f.entry); err != nil {
		return err
	}
	f.begun = ""
	return nil
}
