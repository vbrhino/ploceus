package api

// What the appointment and the removal of a global admin reach, and what of them is written down.

import (
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

func dismiss(t *testing.T, s *Service, by, of string) (int, []byte) {
	t.Helper()
	res := posted(t, s, by, "/api/people/"+keys[of], `{"action":"dismiss","login":"`+of+`","confirm":"`+of+`"}`)
	return res.Code, res.Body.Bytes()
}

// admins is everybody where these are global admins too.
func admins(names ...string) people.Directory {
	return changed(func(d people.Directory) {
		for _, name := range names {
			d.Admins[keys[name]] = true
		}
	})
}

// Catches: an environment named that a role in a team still lets them change, or one of others left out; their own
// outside their teams left open, or one inside closed; and a right that holds on after the answer.
func TestARemovalNamesWhatItClosesAndWhatMayBeLeft(t *testing.T) {
	for name, c := range map[string]struct {
		by, of, owner string
		want          Reach
	}{
		"their own in their team":    {"global", "owner", "owner", Reach{Could: []string{"beta"}}},
		"their own outside":          {"global", "left", "left", Reach{Closed: []string{"alpha"}, Could: []string{"beta"}}},
		"a team admin":               {"global", "admin", "owner", Reach{Could: []string{"beta"}}},
		"a member":                   {"global", "member", "owner", Reach{Could: []string{"alpha", "beta"}}},
		"by themselves, in no team":  {"global", "global", "owner", Reach{Could: []string{"alpha", "beta"}}},
		"the admin of the other one": {"global", "elsewhere", "owner", Reach{Could: []string{"alpha"}}},
	} {
		s, written := cleaning(t, admins(c.of, "shared"), closedAs("", keys[c.owner]))
		put(t, "after", storedAs(t, admins("shared", "global")))
		if c.of == "global" {
			put(t, "after", storedAs(t, changed(func(d people.Directory) { delete(d.Admins, keys["global"]); d.Admins[keys["shared"]] = true })))
		}
		code, body := dismiss(t, s, c.by, c.of)
		got := reached(t, body)
		closed := strings.Contains(written(), `"`+kube.ClosedLabel+`":"cleaning"`)
		if code != 200 || len(got.Left) != 2 || !slices.Equal(got.Closed, c.want.Closed) || !slices.Equal(got.Could, c.want.Could) || got.NotClosed != nil ||
			closed != (c.want.Closed != nil) {
			t.Errorf("%s: %d %s", name, code, body)
		}
		if res := as(s, c.of, "POST", "/api/people/"+keys["eve"], `{"action":"unblock","login":"eve"}`); c.of != "global" && res.Code != 403 {
			t.Errorf("%s: still a global admin: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: an answer that reads as if nothing could be left when the environments couldn't be read, an environment of
// theirs that runs on for a doubt and stands in no list, and rights in Kubernetes that stay without a word.
func TestARemovalSaysWhatItDidNotReach(t *testing.T) {
	remove := func(prepare func(after people.Directory)) Reach {
		t.Helper()
		s, _ := cleaning(t, admins("left"), closedAs("", keys["left"]))
		prepare(everybody())
		code, body := dismiss(t, s, "global", "left")
		if code != 200 {
			t.Fatal(code, string(body))
		}
		return reached(t, body)
	}
	got := remove(func(after people.Directory) { put(t, "after", storedAs(t, after)); put(t, "alpha", "{") })
	const unread = "The environments couldn't be read: look over those that they could change. Their own in teams that they aren't in are cleaned up by themselves"
	if !slices.Contains(got.Left, unread) {
		t.Errorf("%q", got.Left)
	}
	got = remove(func(after people.Directory) {
		list := strings.Replace(storedAs(t, after), `"`+keys["admin"]+`":"{`, `"`+keys["admin"]+`":"`, 1) // an entry of blue
		put(t, "after", list)
	})
	if got.Closed != nil || !slices.Equal(got.NotClosed, []string{"alpha"}) {
		t.Errorf("%+v", got)
	}

	s, _ := binding(t, admins("member"), alphaNow(keys["owner"], "blue", ""))
	put(t, "after", stored(t))
	put(t, "bindings", bindingOf("admin", "global", "member", "owner"))
	put(t, "stuck", "x")
	_, body := dismiss(t, s, "global", "member")
	if got := reached(t, body); !slices.ContainsFunc(got.Left, func(line string) bool { return strings.HasPrefix(line, stillLets+"alpha") }) {
		t.Errorf("%q", got.Left)
	}
}

// Catches: an appointment or a removal that one click makes; and a refusal of one that the audit log doesn't keep.
func TestARefusedAppointmentOrRemovalIsWrittenDown(t *testing.T) {
	for action, of := range map[string]string{"appoint": "member", "dismiss": "global"} {
		for name, c := range map[string]struct {
			by, confirm string
			code        int
			said        string
		}{
			"unconfirmed":     {"global", "another", 400, "type the name of the person to confirm"},
			"by a team admin": {"admin", of, 403, ""},
		} {
			s, written := cleaning(t, everybody(), closedAs("", keys["owner"]))
			log := &keyed{}
			s.Audit = log
			res := as(s, c.by, "POST", "/api/people/"+keys[of], `{"action":"`+action+`","login":"`+of+`","confirm":"`+c.confirm+`"}`)
			if res.Code != c.code || c.code == 400 && res.Body.String() != c.said+"\n" || strings.TrimSpace(written()) != "" {
				t.Errorf("%s, %s: %d %s", action, name, res.Code, res.Body)
			}
			if c.code == 403 && (len(log.entries) != 1 || log.entries[0].Action != action || log.entries[0].What != of || log.entries[0].Outcome != "refused") {
				t.Errorf("%s, %s: %+v", action, name, log.entries)
			}
		}
	}
}
