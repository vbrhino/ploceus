package people

// Who asks to be let in, and what admins decide about people.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// openRequests is how many may wait at once: anybody with an account at the provider can ask.
const openRequests = 50

// The actions that change the state of a person. All but ask are those of an admin: approve and refuse also of an admin
// of the team that who waits asked for, the others of global admins only. Appoint and Dismiss give and take the right
// of a global admin, and leave the person as they are.
const (
	ask     = "ask"
	Approve = "approve"
	Refuse  = "refuse"
	Block   = "block"
	Unblock = "unblock"
	Appoint = "appoint"
	Dismiss = "dismiss"
)

// OnlyAdmins is what who isn't a global admin is told.
const OnlyAdmins = "only a global admin may do that"

// onlyAdmin is why the last global admin keeps the right.
const onlyAdmin = "you are the only global admin; a cluster admin names another one with: ploceus people add <name> --admin"

// AddAdmin is the command by which a cluster admin names a global admin of a provider. Only GitHub can be asked for the
// number of a name, and without the issuer the command takes the account of GitHub.
func AddAdmin(issuer string) string {
	command := "ploceus people add <name>"
	if issuer != GitHub {
		command += " --id <number or sub> --issuer " + Quoted(issuer)
	}
	return command + " --admin"
}

// Quoted is for a shell, where the words of a provider end up.
func Quoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ErrFull is who asks while openRequests wait already.
var ErrFull = errors.New("too many people are waiting")

// Denial is why a decision isn't made, in words for the admin.
type Denial string

func (d Denial) Error() string { return string(d) }

// Decision is what an admin decided about a person. Login is the name that the admin saw, Team for an approval the one
// that the admin saw, By the key of the admin, and Issuer the provider that signs in now.
type Decision struct{ Action, Key, Login, Team, By, Issuer string }

// transition is what an action makes of a person: the fields to write. Of who asks only the account is known.
func transition(d Directory, p Person, action, by string, now time.Time) (map[string]string, error) {
	at := now.UTC().Format(time.RFC3339)
	if action == ask {
		if len(d.Waiting(p.Issuer, now)) >= openRequests {
			return nil, ErrFull
		}
		return map[string]string{"issuer": p.Issuer, "subject": p.Subject, "state": Waiting, "asked": at}, nil
	}
	var to string
	var from []string
	switch action {
	case Approve:
		to, from = Approved, []string{Waiting, Refused}
	case Refuse:
		to, from = Refused, []string{Waiting}
	case Block:
		to, from = Blocked, []string{Waiting, Refused, Approved}
	case Unblock:
		to, from = Approved, []string{Blocked}
	}
	switch _, named := d.grants[p.Key]; {
	case p.Gone(now):
		return nil, Denial("this request has expired; they can sign in again")
	case !slices.Contains(from, p.State):
		return nil, d.done(p, action)
	case named && to == Approved: // an entry that was left behind would count again
		doing := "approving"
		if action == Unblock {
			doing = "unblocking"
		}
		return nil, Denial(fmt.Sprintf("%s is still named a global admin in configmap %s of %s, so %s would make them one: remove the entry %q there first",
			p.Login, kindAdmins, Namespace, doing, p.Key))
	}
	return map[string]string{"state": to, "decided": at, "by": by}, nil
}

// done says why an action is too late: mostly what another admin did first.
func (d Directory) done(p Person, action string) Denial {
	if action == Unblock {
		return Denial(fmt.Sprintf("%s isn't blocked: the state is %q", p.Login, p.State))
	}
	switch p.State {
	case Approved, Refused, Blocked:
		why := fmt.Sprintf("%s was %s by %s on %s", p.Login, p.State, cmp.Or(d.People[p.By].Login, kube.OneLine(p.By, 40), "somebody"),
			cmp.Or(kube.OneLine(p.Decided, 40), "an unknown day"))
		if p.State == Blocked && action != Block {
			why += "; Unblock is the way to let them in again"
		}
		return Denial(why)
	}
	return Denial(fmt.Sprintf("%s has the state %q in configmap person-%s of %s, which means nothing; correct it first", p.Login, p.State, p.Key, Namespace))
}

// Waiting are those of a provider who wait, the longest first.
func (d Directory) Waiting(issuer string, now time.Time) []Person {
	return d.list(issuer, now, true, func(p Person) string { return p.Asked })
}

// Others are those of a provider who don't wait, by name.
func (d Directory) Others(issuer string, now time.Time) []Person {
	return d.list(issuer, now, false, func(p Person) string { return p.Login })
}

func (d Directory) list(issuer string, now time.Time, waiting bool, by func(Person) string) []Person {
	var list []Person
	for _, p := range d.People {
		if (p.State == Waiting) == waiting && p.Issuer == issuer && !p.Gone(now) {
			list = append(list, p)
		}
	}
	slices.SortFunc(list, func(a, b Person) int { return cmp.Or(strings.Compare(by(a), by(b)), strings.Compare(a.Key, b.Key)) })
	return list
}

// admin says whether this key is that of a global admin of the provider.
func (d Directory) admin(key, issuer string) bool {
	return d.Admins[key] && d.People[key].Issuer == issuer
}

// otherAdmin says whether a global admin of the provider is left without the one with this key.
func (d Directory) otherAdmin(key, issuer string) bool {
	for other := range d.Admins {
		if other != key && d.admin(other, issuer) {
			return true
		}
	}
	return false
}

// mayDecide says why who asks may not decide this about p, the zero value for a key that nobody has. The team of the
// right is the one that somebody who waits asked for, as just read: who was refused asked for no team any more.
func (d Directory) mayDecide(c Decision, p Person) error {
	a := d.Actor(c.By, c.Issuer)
	if c.Action != Approve && c.Action != Refuse {
		if !May(a, RightGlobal, Spot{}) {
			return Denial(OnlyAdmins)
		}
		return nil
	}
	team := ""
	if p.State == Waiting {
		team = d.Asked(p)
	}
	switch {
	case May(a, RightPeople, Spot{Team: team}):
		return nil
	case May(a, RightPeopleList, Spot{}):
		return NoPerson(NoSuchPerson)
	}
	return NoRight(OnlyAdminsOrTeam)
}

// Decide makes what an admin decided, when who asks may still do so and it still can be done.
func Decide(ctx context.Context, k kube.Cluster, c Decision, now time.Time) error {
	by := For(c.By)
	if c.Action == Block || c.Action == Refuse || c.Action == Dismiss {
		by = by.First()
	}
	return Change(ctx, k, by, func(d Directory) ([]Write, error) {
		p, known := d.People[c.Key]
		if err := d.mayDecide(c, p); err != nil {
			return nil, err
		}
		switch {
		case !known:
			return nil, Denial(NoSuchPerson)
		case p.Login != c.Login && !p.Gone(now):
			return nil, Denial(fmt.Sprintf("the name of this account is %s now, not %s; look at the list again", p.Login, c.Login))
		// Stopped between the two writes of a block of oneself, nobody could finish it: no admin any more, and still in.
		case c.Action == Block && c.By == c.Key && d.otherAdmin(c.Key, c.Issuer):
			return nil, Denial("you can't block yourself; ask another admin")
		case c.Action == Block && c.By == c.Key:
			return nil, Denial(onlyAdmin)
		case c.Action == Appoint:
			return d.appoint(p, c, now)
		case c.Action == Dismiss:
			return d.dismiss(p, c)
		}
		fields, err := transition(d, p, c.Action, c.By, now)
		if err != nil {
			return nil, err
		}
		person := Write{Name: "person-" + c.Key, Kind: kindPerson, version: p.version, Fields: fields}
		// Only who waited for this approval keeps their sessions.
		if c.Action != Approve || p.State != Waiting {
			person.Null = []string{"sessions"}
		}
		switch c.Action {
		case Block:
			return d.block(person, p), nil
		case Approve:
			return d.approve(person, p, c, now)
		}
		return []Write{person}, nil
	})
}

// appoint makes a global admin of who is approved.
func (d Directory) appoint(p Person, c Decision, now time.Time) ([]Write, error) {
	switch {
	case p.State != Approved || p.Issuer != c.Issuer:
		return nil, Denial(p.Login + " isn't approved, so can't be a global admin")
	case d.Admins[p.Key]:
		return nil, Denial(p.Login + " is a global admin already")
	}
	w, err := d.grant(p.Key, c.By, now.UTC().Format(time.RFC3339))
	return []Write{w}, err
}

// dismiss takes the right of a global admin away, in the one write that sees who else is one.
func (d Directory) dismiss(p Person, c Decision) ([]Write, error) {
	_, named := d.grants[p.Key]
	switch {
	case !named:
		return nil, Denial(p.Login + " isn't a global admin")
	case !d.otherAdmin(p.Key, c.Issuer):
		return nil, Denial(onlyAdmin)
	}
	return []Write{d.ungrant(p.Key)}, nil
}

// grant is the one place that names a global admin.
func (d Directory) grant(key, by, at string) (Write, error) {
	entry, err := json.Marshal(map[string]string{"by": by, "at": at})
	return Write{Name: kindAdmins, Kind: kindAdmins, version: d.adminsVersion, Fields: map[string]string{key: string(entry)}}, err
}

func (d Directory) ungrant(key string) Write {
	return Write{Name: kindAdmins, Kind: kindAdmins, version: d.adminsVersion, Null: []string{key}}
}

// approve gives the team that the admin saw: the object decides, never what was sent. The team is written first, so that
// stopped there they still wait, and approving again finishes it. What other teams hold of them goes.
func (d Directory) approve(person Write, p Person, c Decision, now time.Time) ([]Write, error) {
	team := d.Asked(p)
	switch _, seen := d.Teams[c.Team]; {
	case team == c.Team:
	case team != "":
		return nil, Denial(fmt.Sprintf("%s asked for team %s meanwhile; look at the list again", p.Login, team))
	case !seen:
		return nil, Denial(fmt.Sprintf("there is no team %s any more; look at the list again", c.Team))
	default:
		return nil, Denial(p.Login + " asks for no team now; look at the list again")
	}
	var writes []Write
	if team != "" {
		w, err := give(team, d.Teams[team], p.Key, Member, c.By, now)
		if err != nil {
			return nil, err
		}
		writes = append(writes, w)
	}
	return append(append(writes, d.leave(p.Key, team)...), person), nil
}

// block writes in this order: the right of a global admin goes first. Stopped there, they are in and no admin, and
// blocking again finishes it; the other way round the right would come back with an unblock. Who asks is an admin and
// somebody else, so one remains. It also takes away what was left behind for who isn't approved, such as the role of an
// approval that stopped halfway, which an unblock would make count.
func (d Directory) block(person Write, p Person) []Write {
	var writes []Write
	if _, named := d.grants[p.Key]; named {
		writes = append(writes, d.ungrant(p.Key))
	}
	if p.State != Approved {
		writes = append(writes, d.leave(p.Key, "")...)
	}
	// Right before the person: nothing can make a key in between, and stopped there they are in and blocking again finishes it.
	return append(writes, accountGone(p.Key), person)
}
