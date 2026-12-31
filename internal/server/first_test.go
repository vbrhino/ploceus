package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

// firstPeople are the people as kept, and what First answers, once for each call.
type firstPeople struct {
	d       people.Directory
	named   []bool
	failed  []error
	written int
	read    int
	envs    []kube.Namespace
	listed  int
}

func (p *firstPeople) Environments() ([]kube.Namespace, error) { p.listed++; return p.envs, nil }

func (p *firstPeople) Read() (people.Directory, error) { p.read++; return p.d, nil }

func (p *firstPeople) First(context.Context, people.Account, time.Time) (bool, error) {
	n := p.written
	p.written++
	var named bool
	var err error
	if n < len(p.named) {
		named = p.named[n]
	}
	if n < len(p.failed) {
		err = p.failed[n]
	}
	return named, err
}

type firstRing struct{ lines []string }

func (r *firstRing) Begin(e audit.Entry) (string, error) {
	r.lines = append(r.lines, "begin "+e.Who+" "+e.Action+" "+e.What)
	return "1", nil
}
func (r *firstRing) End(_ string, e audit.Entry) { r.lines = append(r.lines, "end "+e.Outcome) }
func (r *firstRing) Drop(string, audit.Entry) error {
	r.lines = append(r.lines, "drop")
	return nil
}

func naming(admin *login.Admin, p *firstPeople, ring *firstRing) *first {
	return &first{people: p, log: ring, settings: func() (login.Settings, error) {
		return login.Settings{Issuer: people.GitHub, Admin: admin}, nil
	}}
}

func looks(f *first, n int) string {
	var said strings.Builder
	for range n {
		f.look(context.Background(), &said, time.Now())
	}
	return said.String()
}

var octocat = &login.Admin{Name: "octocat", ID: "7"}

func adminKey() string { return people.Key(people.GitHub, "7") }

func with(state string, admin bool) people.Directory {
	d := people.Directory{People: map[string]people.Person{}, Admins: map[string]bool{}}
	d.People[adminKey()] = people.Person{Key: adminKey(), Issuer: people.GitHub, Subject: "7", Login: "octocat", State: state}
	if admin {
		d.Admins[adminKey()] = true
	}
	return d
}

// Catches: a look that writes or locks without a setting, with sign-in off or while there is an admin.
func TestTheLoopLeavesAloneWhatIsDone(t *testing.T) {
	ring := &firstRing{}
	for what, f := range map[string]*first{
		"no setting":     naming(nil, &firstPeople{}, ring),
		"an admin there": naming(octocat, &firstPeople{d: with(people.Approved, true)}, ring),
		"sign-in off": {log: ring, people: &firstPeople{}, settings: func() (login.Settings, error) {
			return login.Settings{Admin: octocat}, errors.New("sign-in is off")
		}},
	} {
		p := f.people.(*firstPeople)
		if said := looks(f, 2); said != "" || p.written != 0 || len(ring.lines) != 0 || what != "an admin there" && p.read != 0 || p.listed != 0 {
			t.Errorf("%s: %q, %d writes, %d reads, %v", what, said, p.written, p.read, ring.lines)
		}
	}
}

// Catches: trouble that is said every round, or not at all.
func TestTheLoopSaysATroubleOnce(t *testing.T) {
	for what, f := range map[string]*first{
		"blocked": naming(octocat, &firstPeople{d: with(people.Blocked, false)}, &firstRing{}),
		"refused": naming(octocat, &firstPeople{d: with(people.Refused, false)}, &firstRing{}),
		"wrong":   naming(&login.Admin{Name: "octocat", ID: "octocat"}, &firstPeople{}, &firstRing{}),
	} {
		said := looks(f, 2)
		if strings.Count(said, "first admin: ") != 1 || f.people.(*firstPeople).written != 0 {
			t.Errorf("%s: %q", what, said)
		}
	}
}

// Catches: a naming that the log doesn't have, or has more than once, or that a failing write pushes the rest out with.
func TestTheNamingIsInTheLogOnce(t *testing.T) {
	const begin = "begin installation appoint octocat"
	ring := &firstRing{}
	f := naming(octocat, &firstPeople{named: []bool{true}}, ring)
	looks(f, 1)
	f.people.(*firstPeople).d = with(people.Approved, true)
	looks(f, 1)
	if want := []string{begin, "end done"}; !slices.Equal(ring.lines, want) {
		t.Error(ring.lines)
	}

	// A write that fails keeps its entry, and one that arrived all the same is done.
	ring = &firstRing{}
	no := errors.New("no answer")
	p := &firstPeople{failed: []error{no, no}}
	f = naming(octocat, p, ring)
	looks(f, 2)
	p.d = with(people.Approved, true)
	looks(f, 2)
	if want := []string{begin, "end failed", "end done"}; !slices.Equal(ring.lines, want) {
		t.Error(ring.lines)
	}

	// Somebody else was first: nothing happened here.
	ring = &firstRing{}
	p = &firstPeople{}
	f = naming(octocat, p, ring)
	looks(f, 1)
	p.d = people.Directory{People: map[string]people.Person{"other": {Issuer: people.GitHub}}, Admins: map[string]bool{"other": true}}
	looks(f, 1)
	if want := []string{begin, "drop"}; !slices.Equal(ring.lines, want) {
		t.Error(ring.lines)
	}
}
