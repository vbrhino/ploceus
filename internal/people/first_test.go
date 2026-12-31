package people

import (
	"os"
	"strings"
	"testing"
)

// named is an account of the settings.
func named(issuer, subject string) Account {
	return Account{Issuer: issuer, Subject: subject, Login: "n" + subject}
}

// Catches: an installation that names its admin in the values and has none, of who never signed in, waits or is in.
func TestTheValuesNameTheFirstAdmin(t *testing.T) {
	for what, c := range map[string]cluster{
		"nobody is there": {},
		"who waits":       {Objects: objects([2]string{"7", Waiting})},
		"who is approved": {Objects: objects([2]string{"7", Approved})},
	} {
		k, state, _ := fake(t, c)
		made, err := First(t.Context(), k, named(GitHub, "7"), now)
		if err != nil || !made {
			t.Fatalf("%s: %v %v", what, made, err)
		}
		key := Key(GitHub, "7")
		got := state().Objects
		if got["person-"+key].Data["state"] != Approved || !strings.Contains(got[kindAdmins].Data[key], `"by":"installation"`) {
			t.Errorf("%s: %v", what, got)
		}
	}
}

// Catches: a setting that brings an admin back beside the one who is there, or that takes the lock for it.
func TestAnAdminThereKeepsTheValuesOut(t *testing.T) {
	k, state, calls := fake(t, standing(Approved))
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if writes, err := d.First(named(GitHub, "7"), k.Environments, now); err != nil || len(writes) != 0 {
		t.Error(writes, err)
	}
	if made, err := First(t.Context(), k, named(GitHub, "7"), now); err != nil || made || state().Writes != 0 {
		t.Error(made, err, state().Writes, calls())
	}
}

// Catches: a blocked or refused account that comes in by the values, and a command that names an account of GitHub at an
// installation of another provider.
func TestTheValuesLetNoBlockedOrRefusedAccountIn(t *testing.T) {
	const command = "ploceus people add <name> --admin"
	at := "ploceus people add <name> --id <number or sub> --issuer '" + other + "' --admin"
	for what, c := range map[string]struct{ issuer, held, said, command string }{
		"blocked":             {GitHub, Blocked, "n7 is blocked,", command},
		"refused":             {GitHub, Refused, "n7 is refused,", command},
		"nonsense":            {GitHub, "nonsense", `n7 has the state "nonsense", which means nothing,`, command},
		"of another provider": {other, Blocked, "n7 is blocked,", at},
	} {
		name, o := person(c.issuer, "7", c.held)
		k, state, _ := fake(t, cluster{Objects: map[string]stored{name: o}})
		made, err := First(t.Context(), k, named(c.issuer, "7"), now)
		if err == nil || made || state().Writes != 0 || !strings.HasPrefix(err.Error(), c.said) || !strings.HasSuffix(err.Error(), "or with: "+c.command) {
			t.Errorf("%s: %v %v %d", what, made, err, state().Writes)
		}
	}
}

// Catches: a first admin at an installation whose list of people is lost in part or whole, which ends the doubt that
// keeps environments and rights as they are.
func TestNobodyIsNamedWhereTheListIsLost(t *testing.T) {
	blue := func(subject string) map[string][2]string {
		return map[string][2]string{"alpha": {Key(GitHub, subject), "blue"}}
	}
	for what, c := range map[string]struct {
		in    cluster
		named bool
	}{
		"the object of admins alone":        {cluster{Objects: objects([2]string{"1", Approved})}, false},
		"only the account itself is in":     {cluster{Objects: objects([2]string{"7", Approved})}, true},
		"others only wait":                  {cluster{Objects: objects([2]string{"1", Waiting})}, true},
		"an environment of who is gone":     {cluster{Environments: blue("1")}, false},
		"gone, and the account has its own": {cluster{Environments: blue("7")}, false},
		"an environment of who is there":    {cluster{Objects: objects([2]string{"7", Approved}), Environments: blue("7")}, true},
		"the environments can't be read":    {cluster{Broken: "namespaces"}, false},
	} {
		k, state, _ := fake(t, c.in)
		made, err := First(t.Context(), k, named(GitHub, "7"), now)
		if made != c.named || (err == nil) != c.named || !c.named && state().Writes != 0 {
			t.Errorf("%s: %v %v %d", what, made, err, state().Writes)
		}
	}
}

// Catches: an admin who is named while something that may say there is one can't be read.
func TestNobodyIsNamedWhilePeopleCantBeRead(t *testing.T) {
	c := cluster{Objects: objects([2]string{"2", Approved})}
	c.Objects["person-wrong"] = stored{kindPerson, 1, map[string]string{"issuer": GitHub, "subject": "9", "state": Approved}}
	k, state, _ := fake(t, c)
	if made, err := First(t.Context(), k, named(GitHub, "7"), now); err == nil || made || state().Writes != 0 {
		t.Error(made, err, state().Writes)
	}
}

// Catches: an admin of another provider, who can't sign in, that keeps the admin of the values out.
func TestAnAdminOfAnotherProviderCountsNot(t *testing.T) {
	k, state, _ := fake(t, standing(Approved))
	if made, err := First(t.Context(), k, named(other, "u-7"), now); err != nil || !made || state().Objects[kindAdmins].Data[Key(other, "u-7")] == "" {
		t.Error(made, err, state().Objects[kindAdmins].Data)
	}
}

// Catches: an admin who appears between the look and the lock, and gets a second one beside them.
func TestAnAdminWhoAppearsMeanwhileStaysAlone(t *testing.T) {
	k, state, _ := fake(t, cluster{})
	before, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if writes, err := before.First(named(GitHub, "7"), k.Environments, now); err != nil || len(writes) == 0 {
		t.Fatal(writes, err)
	}
	c := state()
	there := standing(Approved)
	c.Objects = there.Objects
	save(os.Getenv("FAKE_CLUSTER"), c)
	if made, err := First(t.Context(), k, named(GitHub, "7"), now); err != nil || made || state().Writes != 0 {
		t.Error(made, err, state().Writes)
	}
}
