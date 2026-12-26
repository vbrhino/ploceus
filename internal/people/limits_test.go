package people

import (
	"errors"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
)

// Catches: doubt read as "no limit", and limits that can't be read stopping the clean-up of who is blocked or the roles.
func TestLimitsThatCantBeRead(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	closed := kube.Namespace{}
	closed.Metadata.Labels = map[string]string{kube.EnvLabel: "true", kube.PersonLabel: bob, kube.TeamLabel: "blue"}
	for raw, readable := range map[string]bool{
		`{"environments":0,"by":"x","at":"y"}`: true, `{"environments":1000}`: true, `{}`: true,
		``: false, `no limit`: false, `null`: false, `[]`: false, `{"environments":null}`: false, `{"sleepAfter":null}`: false, `{"sleepAfter":""}`: false, `{"sleepAfter":8}`: false,
		`{"sleepAfter":"soon"}`: false, `{"sleepAfter":"1s"}`: false, `{"sleepAfter":"never"}`: false, `{"sleepAfter":"36500d"}`: false,
		`{"sleepAfter":"8h","deleteAfter":"never"}`: false, `{"sleepAfter":"8h","deleteAfter":"1m"}`: false,
		`{"sleepAfter":"1m","deleteAfter":"1h"}`: true, `{"environments":-1}`: false,
		`{"environments":1001}`: false, `{"environments":1.5}`: false, `{"environments":"5"}`: false, `{"environments":5} {}`: false,
		`{"environments":5,"cpu":16}`: false,
		`{"memoryGi":4}`:              true, `{"environments":5,"memoryGi":1000}`: true, `{"memoryGi":3}`: false, `{"memoryGi":1001}`: false,
		`{"memoryGi":null}`: false, `{"memoryGi":"16"}`: false, `{"memoryGi":4.5}`: false, `{"deleteAfter":"14d"}`: false, `{"Environments":5}`: false,
	} {
		c := teams(Blocked, map[string]string{"1001": TeamAdmin, "2": Member})
		c.Objects["team-blue"].Data["limits"] = raw
		k, state, _ := fake(t, c)
		d, err := Read(k)
		if err != nil {
			t.Fatal(raw, err)
		}
		if got := d.Teams["blue"].Limits; got.Unreadable == readable || (len(d.Problems) == 0) != readable {
			t.Errorf("%q: %+v %q", raw, got, d.Problems)
		}
		if why := d.Closes(GitHub, closed); why != "its owner is blocked" {
			t.Errorf("%q: closes %q", raw, why)
		}
		change := TeamChange{Action: Drop, Team: "blue", Key: bob, Login: "n2", By: alice, Issuer: GitHub}
		if err := ChangeTeam(t.Context(), k, change, now); err != nil || state().Objects["team-blue"].Data["limits"] != raw {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

// Catches: a team admin who raises their own limit, a limit written over one that changed since it was looked at, a
// broken one that nobody can write over, one out of range that is written, and a limit that can't be taken off.
func TestSettingTheLimitsOfATeam(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	n := func(i int) Limits { return Limits{Environments: &i} }
	broken := Limits{Unreadable: true}
	gi := func(i int) Limits { return Limits{MemoryGi: &i} }
	for name, c := range map[string]struct {
		was, by     string // the entry; empty: none
		set, shown  Limits
		want, entry string // the answer, and how the entry begins afterwards
		writes      int
	}{
		"set":               {"", alice, n(5), Limits{}, "", `{"at":`, 1},
		"to none at all":    {"", alice, n(0), Limits{}, "", `{"at":`, 1},
		"by a team admin":   {"", bob, n(5), Limits{}, OnlyAdmins, "", 0},
		"changed meanwhile": {`{"environments":3}`, alice, n(5), n(2), "changed meanwhile", `{"environments":3}`, 0},
		"one set meanwhile": {`{"environments":3}`, alice, n(5), Limits{}, "changed meanwhile", `{"environments":3}`, 0},
		"gone meanwhile":    {"", alice, n(5), n(3), "changed meanwhile", "", 0},
		"broken meanwhile":  {`x`, alice, n(5), Limits{}, "changed meanwhile", `x`, 0},
		"over a broken one": {`x`, alice, n(5), broken, "", `{"at":`, 1},
		"take a broken one": {`x`, alice, Limits{}, broken, "", "", 1},
		"take away":         {`{"environments":3}`, alice, Limits{}, n(3), "", "", 1},
		"times only":        {"", alice, Limits{SleepAfter: "8h", DeleteAfter: "14d"}, Limits{}, "", `{"at":`, 1},
		// Each of the two is compared with what the list showed.
		"sleep set meanwhile":  {`{"sleepAfter":"2h"}`, alice, n(5), Limits{SleepAfter: "1h"}, "changed meanwhile", `{"sleepAfter":"2h"}`, 0},
		"delete set meanwhile": {`{"sleepAfter":"2h","deleteAfter":"2d"}`, alice, n(5), Limits{SleepAfter: "2h"}, "changed meanwhile", `{"sleepAfter":"2h","deleteAfter":"2d"}`, 0},
		"memory only":          {"", alice, gi(16), Limits{}, "", `{"at":`, 1},
		"memory set meanwhile": {`{"memoryGi":8}`, alice, gi(16), gi(32), "changed meanwhile", `{"memoryGi":8}`, 0},
		"too little memory":    {"", alice, gi(3), Limits{}, "4 to 1000Gi", "", 0},
		"nothing to take":      {"", alice, Limits{}, Limits{}, "", "", 0},
		"too many":             {"", alice, n(1001), Limits{}, "a team can have 0 to 1000 environments", "", 0},
		"fewer than none":      {"", alice, n(-1), Limits{}, "a team can have 0 to 1000 environments", "", 0},
	} {
		in := teams(Approved, map[string]string{"2": TeamAdmin})
		if c.was != "" {
			in.Objects["team-blue"].Data["limits"] = c.was
		}
		k, state, _ := fake(t, in)
		err := ChangeTeam(t.Context(), k, TeamChange{Action: Limit, Team: "blue", By: c.by, Issuer: GitHub, Limits: c.set, Shown: c.shown}, now)
		got := state().Objects["team-blue"].Data["limits"]
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(got, c.entry) ||
			(c.entry == "") != (got == "") || state().Writes != c.writes {
			t.Errorf("%s: %v, %q, %d writes", name, err, got, state().Writes)
		}
		var stale Changed
		if errors.As(err, &stale) != (c.want == "changed meanwhile") {
			t.Errorf("%s: %T", name, err)
		}
		if c.want != "" || got == "" {
			continue
		}
		if d, err := Read(k); err != nil || !d.Teams["blue"].Limits.same(c.set) || !strings.Contains(got, `"by":"`+alice+`"`) {
			t.Errorf("%s: read back %+v from %s", name, d.Teams["blue"].Limits, got)
		}
	}
}

// Catches: "it sleeps after never", which doesn't read.
func TestAboveSaysNeverInWords(t *testing.T) {
	l := Limits{SleepAfter: "8h", DeleteAfter: "14d"}
	endless, _ := lifetime.ParsePeriod("never")
	got := l.Above(endless, endless, false)
	if want := "it never sleeps by itself, and its team allows 8h at most; it is never deleted by itself, and its team allows 14d at most"; got != want {
		t.Error(got)
	}
}
