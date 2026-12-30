package people

import (
	"strings"
	"testing"
	"time"
)

const other = "http://stand-in.test"

// person is a stored one under its right name. Who waits asked, and who is refused was, a day before now.
func person(issuer, subject, state string) (name string, o stored) {
	data := map[string]string{"issuer": issuer, "subject": subject, "login": "n" + subject, "state": state, "decided": "2000-01-02T03:04:05Z"}
	switch state {
	case Waiting:
		delete(data, "decided")
		data["asked"] = now.Add(-24 * time.Hour).Format(time.RFC3339)
	case Refused:
		data["decided"] = now.Add(-24 * time.Hour).Format(time.RFC3339)
	}
	return "person-" + Key(issuer, subject), stored{kindPerson, 1, data}
}

func objects(people ...[2]string) map[string]stored {
	all := map[string]stored{}
	for _, p := range people { // number and state, at GitHub
		name, o := person(GitHub, p[0], p[1])
		all[name] = o
	}
	return all
}

func admins(subjects ...string) stored {
	data := map[string]string{}
	for _, s := range subjects {
		data[Key(GitHub, s)] = `{"by":"installation","at":"2000-01-01T00:00:00Z"}`
	}
	return stored{kindAdmins, 1, data}
}

// Catches: an account of the stand-in that counts at GitHub, and a change of the key that locks everybody out.
func TestTheKeyHoldsTheProvider(t *testing.T) {
	if got := Key(GitHub, "1001"); got != "3e668030742c88cbb94f" {
		t.Error(got)
	}
	if Key(GitHub, "1001") == Key(other, "1001") {
		t.Error("the same person at two providers")
	}
}

// Catches: an object copied or written by hand that gives the rights of somebody else, or of nobody who can be named.
func TestAPersonUnderAnotherKeyIsIgnored(t *testing.T) {
	_, alice := person(GitHub, "1", Approved)
	newline, split := person(GitHub, "1\n2", Approved)
	long, tooLong := person(GitHub, strings.Repeat("1", 256), Approved)
	empty, noNumber := person(GitHub, "", Approved)
	nowhere, noIssuer := person("", "5", Approved)
	twoLines, issuerLines := person("https://a\nb", "6", Approved)
	mislabelled := admins("1")
	k, _, _ := fake(t, cluster{Objects: map[string]stored{"person-" + Key(GitHub, "2"): alice, newline: split, long: tooLong,
		empty: noNumber, nowhere: noIssuer, twoLines: issuerLines, "admins-old": mislabelled, "team-a": {Kind: kindTeam}}})
	d, err := Read(k)
	if err != nil || len(d.People) != 0 || len(d.Admins) != 0 || len(d.Problems) != 7 {
		t.Errorf("%v %+v", err, d)
	}
}

// Catches: a name written by hand that reaches a terminal with its colours and lines.
func TestALoginFromTheClusterIsOneShortLine(t *testing.T) {
	name, o := person(GitHub, "1", Approved)
	o.Data["login"] = "a\x1b[31m\nb" + strings.Repeat("c", 100)
	k, _, _ := fake(t, cluster{Objects: map[string]stored{name: o}})
	d, err := Read(k)
	if got := d.People[Key(GitHub, "1")].Login; err != nil || strings.ContainsAny(got, "\x1b\n") || len(got) > 60 {
		t.Errorf("%v %q", err, got)
	}
}

// Catches: a blocked admin who stays admin.
func TestAnAdminMustBeApproved(t *testing.T) {
	all := objects([2]string{"1", Approved}, [2]string{"2", Blocked}, [2]string{"3", Waiting}, [2]string{"5", "Approved"})
	all[kindAdmins] = admins("1", "2", "3", "4", "5")
	k, _, _ := fake(t, cluster{Objects: all})
	d, err := Read(k)
	if err != nil || len(d.Admins) != 1 || !d.Admins[Key(GitHub, "1")] {
		t.Errorf("%v %v", err, d.Admins)
	}
}

// Catches: a person, a team or the global admins that a backup program of your own doesn't find, and a patch that
// takes the label of the kind away or brings nothing worth keeping.
func TestEveryObjectSaysItIsWorthKeeping(t *testing.T) {
	// The label as it stands in the calls of one write: alone in a patch, so that a merge leaves the rest of the labels
	// alone, and beside that of the kind in what is made.
	const keep = `"labels":{"ploceus.dev/keep":"true"}`
	k, _, calls := fake(t, cluster{})
	alice, bob := Key(GitHub, "1"), Key(GitHub, "2")
	both := func(d Directory) ([]Write, error) {
		if len(d.People) == 0 {
			return []Write{
				{Name: "person-" + alice, Kind: kindPerson, Fields: map[string]string{"issuer": GitHub, "subject": "1", "state": Approved}},
				{Name: kindAdmins, Kind: kindAdmins, Fields: map[string]string{alice: `{"by":"x","at":"2000-01-01T00:00:00Z"}`}},
				{Name: "team-blue", Kind: kindTeam, Fields: map[string]string{alice: `{"role":"admin"}`}},
			}, nil
		}
		return []Write{
			{Name: "person-" + alice, Kind: kindPerson, version: d.People[alice].version, Fields: map[string]string{"login": "n1"}},
			{Name: kindAdmins, Kind: kindAdmins, version: d.adminsVersion, Null: []string{bob}},
			{Name: "team-blue", Kind: kindTeam, version: d.Teams["blue"].version, Fields: map[string]string{bob: `{"role":"member"}`}},
		}, nil
	}
	for range 2 {
		if err := Change(t.Context(), k, Itself, both); err != nil {
			t.Fatal(err)
		}
	}
	made := calls()
	for _, kind := range []string{kindPerson, kindAdmins, kindTeam} {
		if !strings.Contains(made, `"labels":{"ploceus.dev/keep":"true","ploceus.dev/people":"`+kind+`"}`) {
			t.Errorf("no %s is made with both labels: %s", kind, made)
		}
	}
	patched := map[string]bool{}
	for _, line := range strings.Split(made, "\n") {
		for _, name := range []string{"person-" + alice, kindAdmins, "team-blue"} {
			if strings.HasPrefix(line, "-n "+Namespace+" patch configmap "+name+" ") {
				patched[name] = strings.Contains(line, keep)
			}
		}
	}
	for name, holds := range patched {
		if !holds {
			t.Errorf("a patch of %s brings no label worth keeping: %s", name, made)
		}
	}
	if len(patched) != 3 {
		t.Errorf("three objects are patched, not %d: %s", len(patched), made)
	}
	// The label of the kind is what the list of the people goes by: it stays through a patch.
	d, err := Read(k)
	if err != nil || len(d.People) != 1 || len(d.Teams) != 1 || !d.admins {
		t.Errorf("%v %+v", err, d)
	}
}

// Catches: an entry that can't be read taken for "there are no admins".
func TestAdminsThatCantBeReadAreAnError(t *testing.T) {
	k, _, _ := fake(t, cluster{Objects: map[string]stored{kindAdmins: {kindAdmins, 1, map[string]string{"abc": "yes"}}}})
	if _, err := Read(k); err == nil || !strings.Contains(err.Error(), `entry "abc"`) {
		t.Error(err)
	}
}
