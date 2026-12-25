package people

import (
	"errors"
	"testing"
	"time"
)

// withTeam is that cluster with a team blue, of which bob is the admin.
func withTeam(c cluster) cluster {
	c.Objects["team-blue"] = stored{kindTeam, 1, map[string]string{Key(GitHub, "2"): `{"role":"admin"}`}}
	return c
}

// Catches: a member or a team admin who appoints or removes, or who lost the right after the page was drawn; a global
// admin made of who waits, is blocked or signs in with another provider; an entry written twice or removed where there
// is none; and a decision about somebody else than the name that was read.
func TestWhoAppointsAndRemoves(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	foreign := standing(Approved)
	name, o := person(other, "7", Approved)
	foreign.Objects[name] = o
	taken := withTeam(standing(Approved))
	taken.Objects[kindAdmins] = admins("2")
	const notApproved = " isn't approved, so can't be a global admin"
	for what, c := range map[string]struct {
		in   cluster
		do   Decision
		said string
	}{
		"by a member":           {standing(Approved), Decision{Action: Appoint, Key: bob, Login: "n2", By: bob}, OnlyAdmins},
		"by a team admin":       {withTeam(standing(Approved)), Decision{Action: Dismiss, Key: alice, Login: "n1001", By: bob}, OnlyAdmins},
		"a team admin, itself":  {withTeam(standing(Approved)), Decision{Action: Appoint, Key: bob, Login: "n2", By: bob}, OnlyAdmins},
		"lost the right":        {taken, byAlice(Appoint, bob, "n2"), OnlyAdmins},
		"who waits":             {standing(Waiting), byAlice(Appoint, bob, "n2"), "n2" + notApproved},
		"who is blocked":        {standing(Blocked), byAlice(Appoint, bob, "n2"), "n2" + notApproved},
		"of another provider":   {foreign, byAlice(Appoint, Key(other, "7"), "n7"), "n7" + notApproved},
		"is one already":        {admins2(Approved), byAlice(Appoint, bob, "n2"), "n2 is a global admin already"},
		"isn't one":             {standing(Approved), byAlice(Dismiss, bob, "n2"), "n2 isn't a global admin"},
		"appointed, a new name": {standing(Approved), byAlice(Appoint, bob, "rob"), "the name of this account is n2 now, not rob; look at the list again"},
		"removed, a new name":   {admins2(Approved), byAlice(Dismiss, bob, "rob"), "the name of this account is n2 now, not rob; look at the list again"},
	} {
		c.do.Issuer = GitHub
		k, state, _ := fake(t, c.in)
		var denied Denial
		if err := Decide(t.Context(), k, c.do, now); !errors.As(err, &denied) || err.Error() != c.said || state().Writes != 0 {
			t.Errorf("%s: %v, %d writes", what, err, state().Writes)
		}
	}
}

// Catches: an appointment that doesn't say who made it and when, or that ends the sessions; a removal that takes more
// than the right, so that sessions or roles in teams go with it.
func TestAnAppointmentAndARemovalChangeTheRightOnly(t *testing.T) {
	bob := Key(GitHub, "2")
	in := withTeam(standing(Approved))
	in.Objects["person-"+bob].Data["sessions"] = `[{"hash":"h","until":"2031-01-01T00:00:00Z"}]`
	k, state, _ := fake(t, in)
	if err := Decide(t.Context(), k, byAlice(Appoint, bob, "n2"), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	want := `{"at":"2030-05-06T07:01:00Z","by":"` + Key(GitHub, "1001") + `"}`
	if got := state(); got.Objects[kindAdmins].Data[bob] != want || got.Writes != 1 {
		t.Error(got.Objects[kindAdmins].Data, got.Writes)
	}
	if err := Decide(t.Context(), k, byAlice(Dismiss, bob, "n2"), now); err != nil {
		t.Fatal(err)
	}
	got := state()
	if _, named := got.Objects[kindAdmins].Data[bob]; named || got.Writes != 2 || got.Objects["person-"+bob].Version != 1 || got.Objects["team-blue"].Version != 1 {
		t.Error(got.Objects, got.Writes)
	}
}

// Catches: the last global admin who gives the right up, also beside one who is blocked or of another provider, who
// can't do anything with it; and one of two who can't give it up.
func TestOneAdminRemainsAfterARemoval(t *testing.T) {
	alice := Key(GitHub, "1001")
	foreign := standing(Approved)
	name, o := person(other, "7", Approved)
	foreign.Objects[name] = o
	foreign.Objects[kindAdmins] = admins("1001")
	foreign.Objects[kindAdmins].Data[Key(other, "7")] = "{}"
	for what, c := range map[string]cluster{"alone": standing(Approved), "beside one who is blocked": admins2(Blocked), "beside one of another provider": foreign} {
		k, state, _ := fake(t, c)
		if err := Decide(t.Context(), k, byAlice(Dismiss, alice, "n1001"), now); err == nil || err.Error() != onlyAdmin || state().Writes != 0 {
			t.Errorf("%s: %v, %d writes", what, err, state().Writes)
		}
	}
	k, state, _ := fake(t, admins2(Approved))
	if err := Decide(t.Context(), k, byAlice(Dismiss, alice, "n1001"), now); err != nil {
		t.Fatal(err)
	}
	if _, named := state().Objects[kindAdmins].Data[alice]; named {
		t.Error("still named")
	}
}

// Catches: two who remove each other at the same time and leave nobody: the second one is written over what the first
// one did, or decides without looking again who asks.
func TestOfTwoWhoRemoveEachOtherOneStays(t *testing.T) {
	alice, bob := Key(GitHub, "1001"), Key(GitHub, "2")
	c := admins2(Approved)
	without := admins("2") // bob removed alice between the read and the write
	without.Version = 2
	c.Meanwhile = map[int]map[string]stored{1: {kindAdmins: without}}
	k, state, _ := fake(t, c)
	err := Decide(t.Context(), k, byAlice(Dismiss, bob, "n2"), now)
	got := state().Objects[kindAdmins].Data
	if _, stays := got[bob]; err == nil || err.Error() != OnlyAdmins || !stays || len(got) != 1 || got[alice] != "" {
		t.Error(err, got)
	}
}
