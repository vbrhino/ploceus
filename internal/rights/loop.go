package rights

// The repair: it puts right what no handler wrote, such as a change with kubectl or one that stopped halfway.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

const (
	every         = 5 * time.Second
	accountsEvery = time.Minute
)

// Tend repairs until ctx ends. What it put right and what goes wrong is said once, not every round.
func Tend(ctx context.Context, log io.Writer, w *Writer) {
	said := map[string]bool{}
	for w != nil {
		k, err := kube.Admin()
		k.Steady, k.OwnClock = true, true
		k.Limit = kube.RunLimit
		var lines []string
		if err == nil {
			lines = w.round(k, time.Now())
		} else {
			lines = []string{err.Error()}
		}
		said = say(log, said, lines)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// say writes the lines that the round before didn't have, and gives those of this one.
func say(log io.Writer, before map[string]bool, lines []string) map[string]bool {
	now := map[string]bool{}
	for _, line := range lines {
		if !before[line] && !now[line] {
			fmt.Fprintln(log, "rights:", line)
		}
		now[line] = true
	}
	return now
}

// round looks without the lock whether anything is wrong, and only then takes it. Its calls are the same for any number
// of environments. It gives what to say.
func (w *Writer) round(k kube.Cluster, now time.Time) []string {
	issuer, unknown := w.Issuer()
	envs, err := k.Environments()
	if err != nil {
		return []string{err.Error()}
	}
	// Each of these takes its own lock and stops in it at a call that times out. The others still run.
	lines, err := w.retire(k, envs)
	if err != nil {
		lines = append(lines, err.Error())
	}
	if unknown != nil {
		return append(lines, unknown.Error())
	}
	return append(lines, w.keep(k, envs, issuer, now)...)
}

// keep puts right the bindings that say who may change, and removes the accounts of who may not sign in.
func (w *Writer) keep(k kube.Cluster, envs []kube.Namespace, issuer string, now time.Time) (lines []string) {
	d, err := w.People.Within(k.Limit).Read()
	if err != nil {
		return []string{err.Error()}
	}
	if err := doubt(d, issuer); err != nil {
		return []string{err.Error()}
	}
	bindings, err := named(k, Binding)
	if err != nil {
		return []string{err.Error()}
	}
	if len(plan(envs, bindings, d.Changers(issuer))) > 0 {
		left, done, err := w.repair(k)
		if err != nil {
			return []string{err.Error()}
		}
		for _, ns := range done {
			lines = append(lines, "rolebinding "+Binding+" of "+ns+" put right")
		}
		for _, l := range left {
			lines = append(lines, l.Err.Error())
		}
	}
	if now.Sub(w.accountsAt) < accountsEvery {
		return lines
	}
	all, err := w.accounts(k, d, issuer)
	if err != nil {
		return append(lines, err.Error())
	}
	if all {
		w.accountsAt = now
	}
	return lines
}

// accounts removes those of who isn't approved: a key may still be good. all is false while some are left for the next
// round. Accounts of invitations are never touched.
func (w *Writer) accounts(k kube.Cluster, d people.Directory, issuer string) (all bool, err error) {
	var list struct {
		Items []struct{ Metadata struct{ Name string } }
	}
	if err := k.In(people.Namespace).Get(&list, "serviceaccounts"); err != nil {
		return false, err
	}
	gone := func(d people.Directory, account string) bool {
		key, ok := people.KeyOf(account)
		return ok && d.Actor(key, issuer).Key == ""
	}
	var found []string
	for _, a := range list.Items {
		if gone(d, a.Metadata.Name) {
			found = append(found, a.Metadata.Name)
		}
	}
	if len(found) == 0 {
		return true, nil
	}
	all = len(found) <= atOnce
	// Under the lock that a key is made under, and by who is just read: they may have been approved meanwhile.
	err = w.People.Within(k.Limit).Hold(context.Background(), people.Itself, func(d people.Directory) error {
		if err := doubt(d, issuer); err != nil {
			return err
		}
		var failed []error
		for _, account := range found[:min(len(found), atOnce)] {
			if !gone(d, account) {
				continue
			}
			err := people.RemoveAccount(k, account)
			failed = append(failed, err)
			if timedOut(err) {
				break
			}
		}
		return errors.Join(failed...)
	})
	return all && err == nil, err
}
