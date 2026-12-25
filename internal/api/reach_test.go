package api

// What a block, a drop, a demotion and a taken back share reach.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// keyed is a log in which End finds its own entry: a block ends after the clean-ups that it started.
type keyed struct{ notes }

func (l *keyed) Begin(e audit.Entry) (string, error) {
	e.Outcome = "asked"
	l.entries = append(l.entries, e)
	return strconv.Itoa(len(l.entries) - 1), nil
}

func (l *keyed) End(key string, e audit.Entry) {
	i, _ := strconv.Atoi(key)
	l.entries[i] = e
}

// taking is a cluster where alpha, of owner in blue, is open, and the change that is made leaves the people as after.
func taking(t *testing.T, before, after people.Directory) (*Service, func() string, *keyed) {
	t.Helper()
	s, written := cleaning(t, before, closedAs("", keys["owner"]))
	put(t, "after", storedAs(t, after))
	log := &keyed{}
	s.Audit = log
	return s, written, log
}

func reached(t *testing.T, body []byte) (r Reach) {
	t.Helper()
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return r
}

func block(s *Service, of string) (int, []byte) {
	res := as(s, "global", "POST", "/api/people/"+keys[of], `{"action":"block","login":"`+of+`","confirm":"`+of+`"}`)
	return res.Code, res.Body.Bytes()
}

func blockedOne(of string) people.Directory {
	d := everybody()
	p := d.People[keys[of]]
	p.State = people.Blocked
	d.People[keys[of]] = p
	return d
}

// Catches: their own environment left open after a block, an answer that doesn't name it or what they could change, and
// the closing without its entry, or with two.
func TestABlockNamesWhatItClosesAndWhatMayBeLeft(t *testing.T) {
	for of, want := range map[string]Reach{
		"owner":  {Closed: []string{"alpha"}},
		"admin":  {Could: []string{"alpha"}},
		"shared": {Could: []string{"alpha"}},
		"global": {Could: []string{"alpha", "beta"}},
		"member": {},
	} {
		before := everybody()
		if of == "global" { // blocked by another
			before.Admins[keys["admin"]] = true
		}
		after := blockedOne(of)
		after.Admins = before.Admins
		s, written, log := taking(t, before, after)
		by := "global"
		if of == "global" {
			by = "admin"
		}
		res := as(s, by, "POST", "/api/people/"+keys[of], `{"action":"block","login":"`+of+`","confirm":"`+of+`"}`)
		got := reached(t, res.Body.Bytes())
		if res.Code != 200 || len(got.Left) != 2 || !slices.Equal(got.Closed, want.Closed) || !slices.Equal(got.Could, want.Could) {
			t.Errorf("%s: %d %s", of, res.Code, res.Body)
		}
		made := written()
		closed := strings.Contains(made, `"`+kube.ClosedLabel+`":"cleaning"`) && strings.Contains(made, `"`+kube.CleanByNote+`":"-"`)
		entries := 0
		for _, e := range log.entries {
			if e.Action == "clean" {
				entries++
				if e.Who != "ploceus" || e.Env != "alpha" || e.Detail != "its owner is blocked" || e.Outcome != "done" {
					t.Errorf("%s: %+v", of, e)
				}
			}
		}
		if closed != (want.Closed != nil) || entries != len(want.Closed) {
			t.Errorf("%s: %s %+v", of, made, log.entries)
		}
	}
}

// Catches: a block that fails, or says nothing of it, because the clean-up after it can't start.
func TestABlockStandsWhenClosingFails(t *testing.T) {
	s, written, _ := taking(t, everybody(), blockedOne("owner"))
	put(t, "stuck", "x")
	code, body := block(s, "owner")
	got := reached(t, body)
	if code != 200 || got.Closed != nil || !strings.Contains(strings.Join(got.Left, "|"), "goes on by itself") || !strings.Contains(written(), "patch configmap person-"+keys["owner"]) {
		t.Errorf("%d %s", code, body)
	}
}

// Catches: a drop or a demotion that says nothing, closes what it shouldn't, or keeps the environment of who left open.
func TestADropAndADemotionNameWhatTheyReach(t *testing.T) {
	// A second admin, so that the first can be taken out.
	base := func() people.Directory {
		d := everybody()
		d.Teams["blue"].Roles[keys["member"]] = people.TeamAdmin
		return d
	}
	without := func(of string) people.Directory {
		d := base()
		delete(d.Teams["blue"].Roles, keys[of])
		return d
	}
	demoted := func(of string) people.Directory {
		d := base()
		d.Teams["blue"].Roles[keys[of]] = people.Member
		return d
	}
	for name, c := range map[string]struct {
		action, of    string
		after         people.Directory
		closed, could []string
		said          bool
	}{
		"the owner taken out":  {"drop", "owner", without("owner"), []string{"alpha"}, nil, true},
		"an admin taken out":   {"drop", "admin", without("admin"), nil, []string{"alpha"}, true},
		"an admin made member": {"member", "admin", demoted("admin"), nil, []string{"alpha"}, true},
		"a member made member": {"member", "owner", base(), nil, nil, false},
		"a member made admin":  {"admin", "shared", base(), nil, nil, false},
	} {
		s, written, _ := taking(t, base(), c.after)
		res := as(s, "member", "POST", "/api/teams/blue", `{"action":"`+c.action+`","person":"`+keys[c.of]+`","login":"`+c.of+`"}`)
		got := reached(t, res.Body.Bytes())
		if res.Code != 200 || !slices.Equal(got.Closed, c.closed) || !slices.Equal(got.Could, c.could) || (got.Left != nil) != c.said ||
			strings.Contains(written(), `"`+kube.ClosedLabel+`":"cleaning"`) != (c.closed != nil) {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: a taken back share that names an environment which they can still change, or none at all.
func TestTakingAShareBackNamesWhatTheyCouldChange(t *testing.T) {
	for of, could := range map[string]bool{"shared": true, "admin": false, "member": false} {
		s, _ := sharing(t, everybody(), keys["shared"]+","+keys["admin"])
		res := shareWith(s, "owner", "unshare", keys[of], "")
		if res.Code != 200 || strings.Contains(res.Body.String(), `"could":["alpha"]`) != could {
			t.Errorf("%s: %d %s", of, res.Code, res.Body)
		}
	}
}

// Catches: a name of an environment given to who may not see it, and thousands of names in one answer.
func TestNotEveryEnvironmentIsNamed(t *testing.T) {
	lead := Person{Actor: people.Actor{Key: "k", Roles: map[string]string{"blue": people.TeamAdmin}}}
	ctx := context.WithValue(t.Context(), askedKey{}, asked{who: lead, route: Route{Right: people.RightPeople}})
	all := []where{{ns: "a-hidden", Spot: people.Spot{Person: "p", Team: "green"}}}
	for i := range 60 {
		all = append(all, where{ns: fmt.Sprintf("e%02d", 59-i), Spot: people.Spot{Person: "p", Team: "blue"}})
	}
	names, more := named(ctx, all)
	if len(names) != 50 || more != 11 || names[0] != "e00" || slices.Contains(names, "a-hidden") {
		t.Errorf("%d %d %v", len(names), more, names)
	}
}

// Catches: an environment that is being cleaned up, or deleted, named as one where something may go on.
func TestNothingGoesOnInWhatIsCleanedUp(t *testing.T) {
	for name, alpha := range map[string]string{
		"being cleaned": closedAs("cleaning", keys["owner"]),
		"being deleted": strings.Replace(closedAs("", keys["owner"]), `"uid"`, `"deletionTimestamp":"2026-01-01T00:00:00Z","uid"`, 1),
	} {
		s, _, _ := taking(t, everybody(), blockedOne("admin"))
		put(t, "alpha", alpha)
		code, body := block(s, "admin")
		if got := reached(t, body); code != 200 || got.Could != nil {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}

// Catches: an answer that reads as if nothing could be left when the environments couldn't be read, or that says that
// their own are cleaned up when they aren't: after a demotion, or of a global admin who is taken out of a team.
func TestABlockSaysWhenItCouldNotLook(t *testing.T) {
	const look = "The environments couldn't be read: look over those that they could change"
	for name, c := range map[string]struct {
		action, of string
		global     bool
		want       string
	}{
		"blocked":            {people.Block, "owner", false, look + ". Their own are cleaned up by themselves"},
		"taken out":          {people.Drop, "admin", false, look + ". Their own in team blue are cleaned up by themselves"},
		"a global admin out": {people.Drop, "admin", true, look},
		"made member":        {people.MakeMember, "admin", false, look},
	} {
		d := everybody()
		d.Teams["blue"].Roles[keys["member"]] = people.TeamAdmin // so that the first can be taken out
		if c.global {
			d.Admins[keys[c.of]] = true
		}
		s, _, _ := taking(t, d, d)
		put(t, "alpha", "{")
		var code int
		var body []byte
		if c.action == people.Block {
			code, body = block(s, c.of)
		} else {
			res := as(s, "member", "POST", "/api/teams/blue", `{"action":"`+c.action+`","person":"`+keys[c.of]+`","login":"`+c.of+`"}`)
			code, body = res.Code, res.Body.Bytes()
		}
		if got := reached(t, body); code != 200 || !slices.Contains(got.Left, c.want) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	// The people couldn't be read either, so whoever is taken out may be a global admin.
	if got := ownClose(people.Directory{}, keys["admin"], people.Drop, "blue"); got != "" {
		t.Errorf("nobody read: %q", got)
	}
}

// Catches: an environment of who left that runs on for a doubt, in no list of the answer, so that whoever decides
// believes it stopped; or one of a global admin, who keeps theirs when taken out, named as such.
func TestWhatRunsOnForADoubtIsNamed(t *testing.T) {
	for name, c := range map[string]struct {
		action string
		global bool
		want   []string
	}{
		"blocked":            {people.Block, false, []string{"alpha"}},
		"taken out":          {people.Drop, false, []string{"alpha"}},
		"global and blocked": {people.Block, true, []string{"alpha"}},
		"a global admin out": {people.Drop, true, nil},
	} {
		before := everybody()
		before.Teams["blue"].Roles[keys["member"]] = people.TeamAdmin
		if c.global {
			before.Admins[keys["owner"]] = true
		}
		after := blockedOne("owner")
		after.Admins = before.Admins
		if c.action == people.Drop {
			after = everybody()
			delete(after.Teams["blue"].Roles, keys["owner"])
			after.Teams["blue"].Roles[keys["member"]] = people.TeamAdmin
			after.Admins = before.Admins
		}
		s, written, _ := taking(t, before, after)
		// The entry of somebody else in their team can't be read.
		list := strings.Replace(storedAs(t, after), `"`+keys["admin"]+`":"{`, `"`+keys["admin"]+`":"`, 1)
		if list == storedAs(t, after) {
			t.Fatal("can't be damaged:", list)
		}
		put(t, "after", list)
		var code int
		var body []byte
		if c.action == people.Block {
			code, body = block(s, "owner")
		} else {
			res := as(s, "member", "POST", "/api/teams/blue", `{"action":"drop","person":"`+keys["owner"]+`","login":"owner"}`)
			code, body = res.Code, res.Body.Bytes()
		}
		got := reached(t, body)
		if code != 200 || got.Closed != nil || !slices.Equal(got.NotClosed, c.want) || strings.Contains(written(), `"`+kube.ClosedLabel+`":"cleaning"`) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}
