package people

// Who asks to be let in, and who lets them.

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// openRequests is how many may wait at once: anybody with an account at the provider can ask.
const openRequests = 50

// The actions that change the state of a person.
const (
	ask     = "ask"
	approve = "approve"
)

// ErrFull is who asks while openRequests wait already.
var ErrFull = errors.New("too many people are waiting")

// Denial is why an approval isn't made, in words for the admin.
type Denial string

func (d Denial) Error() string { return string(d) }

// transition is what an action makes of a person: the fields to write. Of who asks only the account is known.
func transition(d Directory, p Person, action, by string, now time.Time) (map[string]string, error) {
	at := now.UTC().Format(time.RFC3339)
	if action == ask {
		if len(d.Waiting(p.Issuer)) >= openRequests {
			return nil, ErrFull
		}
		return map[string]string{"issuer": p.Issuer, "subject": p.Subject, "state": Waiting, "asked": at}, nil
	}
	switch _, named := d.grants[p.Key]; {
	case p.State == Approved:
		return nil, Denial(fmt.Sprintf("%s was approved by %s on %s", p.Login, cmp.Or(d.People[p.By].Login, kube.OneLine(p.By, 40), "somebody"),
			cmp.Or(kube.OneLine(p.Decided, 40), "an unknown day")))
	case p.State != Waiting:
		return nil, Denial(fmt.Sprintf("%s doesn't wait: the state is %q", p.Login, p.State))
	case named: // an entry that was left behind would count again with the approval
		return nil, Denial(fmt.Sprintf("%s is still named a global admin in configmap %s of %s, so approving would make them one: remove the entry %q there first",
			p.Login, kindAdmins, Namespace, p.Key))
	}
	return map[string]string{"state": Approved, "decided": at, "by": by}, nil
}

// Waiting are those of a provider who wait, the longest first.
func (d Directory) Waiting(issuer string) []Person {
	var list []Person
	for _, p := range d.People {
		if p.State == Waiting && p.Issuer == issuer {
			list = append(list, p)
		}
	}
	slices.SortFunc(list, func(a, b Person) int { return cmp.Or(strings.Compare(a.Asked, b.Asked), strings.Compare(a.Key, b.Key)) })
	return list
}

// Asks says whether a sign-in of this account would add a request.
func (d Directory) Asks(issuer, subject string) bool {
	_, known := d.People[Key(issuer, subject)]
	return !known && d.HasAdmin(issuer) && len(d.Waiting(issuer)) < openRequests
}

// Approve lets in who waits. login is the name that the admin saw, by the key of the admin.
func Approve(k kube.Cluster, key, login, by string, now time.Time) error {
	return Change(k, func(d Directory) ([]Write, error) {
		p, known := d.People[key]
		switch {
		case !known:
			return nil, Denial("there is no such person")
		case p.State == Waiting && p.Login != login:
			return nil, Denial(fmt.Sprintf("the name of this account is %s now, not %s; look at the list again", p.Login, login))
		}
		fields, err := transition(d, p, approve, by, now)
		return []Write{{Name: "person-" + key, Kind: kindPerson, version: p.version, Fields: fields}}, err
	})
}
