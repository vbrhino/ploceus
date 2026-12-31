package people

// The first global admin, whom the settings of an installation name.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Environments are those of the cluster, asked only when somebody is about to be named.
type Environments func() ([]kube.Namespace, error)

// First gives the writes that make the account a global admin, none while there is one of its provider. It refuses
// where nobody can say that there is none, where there was a list of people that is lost, and for an account that may
// not come in.
func (d Directory) First(a Account, environments Environments, now time.Time) ([]Write, error) {
	if err := check(a.Issuer, a.Subject); err != nil {
		return nil, err
	}
	if d.HasAdmin(a.Issuer) {
		return nil, nil
	}
	// An object that was passed over can be that of the admin, or the list of them.
	if len(d.skipped) > 0 {
		return nil, errors.New("something of the people can't be read, so nobody can say that there is no global admin; " +
			"ploceus people says what")
	}
	if p, known := d.People[Key(a.Issuer, a.Subject)]; known && p.State != Approved && p.State != Waiting {
		why := fmt.Sprintf("has the state %q, which means nothing", p.State)
		if p.State == Blocked || p.State == Refused {
			why = "is " + p.State
		}
		return nil, fmt.Errorf("%s %s, so isn't named a global admin; name another account in login.admin of the values, "+
			"or with: %s", a.Login, why, AddAdmin(a.Issuer))
	}
	writes, err := planAdd(d, a, addition{by: installation, admin: true}, now)
	if err != nil || len(writes) == 0 {
		return writes, err
	}
	if err := d.lost(a, environments); err != nil {
		return nil, err
	}
	return writes, nil
}

// lost says why this can be an installation whose list is gone, and not a new one. A first admin would end the doubt
// that keeps the rights in Kubernetes and the environments as they are.
func (d Directory) lost(a Account, environments Environments) error {
	refused := func(why string) error {
		return fmt.Errorf("%s, so there was a list of people and nobody is named a global admin; put it back with "+
			"ploceus restore, or name one with: %s", why, AddAdmin(a.Issuer))
	}
	if !d.admins {
		for key, p := range d.People {
			// The account itself can be approved by a naming that stopped before its entry was written.
			if p.State == Approved && p.Issuer == a.Issuer && key != Key(a.Issuer, a.Subject) {
				return refused(fmt.Sprintf("people are approved and configmap %s of %s is missing", kindAdmins, Namespace))
			}
		}
	}
	envs, err := environments()
	if err != nil {
		return err
	}
	for _, n := range envs {
		key := n.Metadata.Labels[kube.PersonLabel]
		if _, known := d.People[key]; key != "" && !known {
			return refused("environment " + n.Metadata.Name + " is of a person who isn't on the list")
		}
	}
	return nil
}

// First makes the account a global admin when Directory.First still says so under the lock. named says that it wrote.
func First(ctx context.Context, k kube.Cluster, a Account, now time.Time) (named bool, err error) {
	err = Change(ctx, k, Itself, func(d Directory) ([]Write, error) {
		writes, err := d.First(a, k.Environments, now)
		named = len(writes) > 0
		return writes, err
	})
	return named && err == nil, err
}
