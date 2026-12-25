package people

import (
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

const closingIssuer, closingKey = "https://provider", "0123456789abcdef0123"

// theirs is an open environment of that person in blue.
func theirs() (n kube.Namespace) {
	n.Metadata.Name = "alpha"
	n.Metadata.Labels = map[string]string{kube.EnvLabel: "true", kube.PersonLabel: closingKey, kube.TeamLabel: "blue"}
	return n
}

// Catches: a clean-up of what somebody still uses, started by anything that is in doubt. A mistake here ends everything.
func TestWhoseEnvironmentsClose(t *testing.T) {
	is := func(state string) Directory {
		return Directory{admins: true, Admins: map[string]bool{}, People: map[string]Person{closingKey: {Issuer: closingIssuer, State: state}},
			Teams: map[string]Team{"blue": {Roles: map[string]string{}}}}
	}
	member := func() Directory {
		d := is(Approved)
		d.Teams["blue"] = Team{Roles: map[string]string{closingKey: Member}}
		return d
	}
	for name, c := range map[string]struct {
		d      func() Directory
		change func(*Directory, *kube.Namespace)
		closes string
	}{
		"blocked":         {func() Directory { return is(Blocked) }, nil, "its owner is blocked"},
		"out of the team": {func() Directory { return is(Approved) }, nil, "its owner is out of team blue"},
		"a member":        {member, nil, ""},
		"an unknown role": {member, func(d *Directory, _ *kube.Namespace) {
			d.Teams["blue"] = Team{entries: map[string]string{closingKey: "{}"}}
		}, ""},
		"a global admin":   {func() Directory { return is(Approved) }, func(d *Directory, _ *kube.Namespace) { d.Admins[closingKey] = true }, ""},
		"waiting":          {func() Directory { return is(Waiting) }, nil, ""},
		"refused":          {func() Directory { return is(Refused) }, nil, ""},
		"an unknown state": {func() Directory { return is("blokced") }, nil, ""},
		"another provider": {func() Directory { return is(Approved) }, func(d *Directory, _ *kube.Namespace) {
			d.People[closingKey] = Person{Issuer: "https://other", State: Approved}
		}, ""},
		"blocked at another provider": {func() Directory { return is(Blocked) }, func(d *Directory, _ *kube.Namespace) {
			d.People[closingKey] = Person{Issuer: "https://other", State: Blocked}
		}, ""},
		"no person":           {func() Directory { return is(Blocked) }, func(d *Directory, _ *kube.Namespace) { delete(d.People, closingKey) }, ""},
		"no team":             {func() Directory { return is(Approved) }, func(d *Directory, _ *kube.Namespace) { delete(d.Teams, "blue") }, ""},
		"no team, blocked":    {func() Directory { return is(Blocked) }, func(d *Directory, _ *kube.Namespace) { delete(d.Teams, "blue") }, ""},
		"no admins":           {func() Directory { return is(Approved) }, func(d *Directory, _ *kube.Namespace) { d.admins = false }, ""},
		"an entry unreadable": {func() Directory { return is(Approved) }, func(d *Directory, _ *kube.Namespace) { d.unread = map[string]bool{"blue": true} }, ""},
		"nothing read":        {func() Directory { return Directory{} }, nil, ""},
		"no person label":     {func() Directory { return is(Blocked) }, func(_ *Directory, n *kube.Namespace) { delete(n.Metadata.Labels, kube.PersonLabel) }, ""},
		"no team label":       {func() Directory { return is(Blocked) }, func(_ *Directory, n *kube.Namespace) { delete(n.Metadata.Labels, kube.TeamLabel) }, ""},
		"no environment":      {func() Directory { return is(Blocked) }, func(_ *Directory, n *kube.Namespace) { delete(n.Metadata.Labels, kube.EnvLabel) }, ""},
		"closed by an admin":  {func() Directory { return is(Blocked) }, func(_ *Directory, n *kube.Namespace) { n.Metadata.Labels[kube.ClosedLabel] = "true" }, ""},
		"closed, empty value": {func() Directory { return is(Blocked) }, func(_ *Directory, n *kube.Namespace) { n.Metadata.Labels[kube.ClosedLabel] = "" }, ""},
		"clean":               {func() Directory { return is(Blocked) }, func(_ *Directory, n *kube.Namespace) { n.Metadata.Labels[kube.ClosedLabel] = kube.Clean }, ""},
		"being deleted":       {func() Directory { return is(Blocked) }, func(_ *Directory, n *kube.Namespace) { n.Metadata.DeletionTimestamp = new(string) }, ""},
	} {
		d, n := c.d(), theirs()
		if c.change != nil {
			c.change(&d, &n)
		}
		if got := d.Closes(closingIssuer, n); got != c.closes {
			t.Errorf("%s: %q", name, got)
		}
		// What is closed by itself has to be openable by a team admin.
		if at := SpotOf(closingKey, "blue", ""); c.closes != "" && d.Standing(closingKey, closingIssuer, at) != Left {
			t.Errorf("%s: closes, and its owner didn't leave", name)
		}
	}
	d := is(Blocked)
	d.People[closingKey] = Person{State: Blocked}
	if got := d.Closes("", theirs()); got != "" {
		t.Error("no provider:", got)
	}
}

// Catches: the reading of the cluster not noting that the admins weren't there, or that an entry of a team can't be read.
func TestWhatIsReadInDoubtClosesNothing(t *testing.T) {
	key := Key(closingIssuer, "1")
	n := theirs()
	n.Metadata.Labels[kube.PersonLabel] = key
	all := map[string]stored{
		"admins":        {Kind: "admins", Version: 1},
		"person-" + key: {Kind: "person", Version: 1, Data: map[string]string{"issuer": closingIssuer, "subject": "1", "login": "bob", "state": Approved}},
		"team-blue":     {Kind: "team", Version: 1},
	}
	for name, c := range map[string]struct {
		change func(map[string]stored)
		closes bool
	}{
		"as it is":  {func(map[string]stored) {}, true},
		"no admins": {func(o map[string]stored) { delete(o, "admins") }, false},
		"an entry of somebody else": {func(o map[string]stored) {
			o["team-blue"] = stored{Kind: "team", Version: 1, Data: map[string]string{"abcdefabcdefabcdefab": "{"}}
		}, false},
		"the team passed over": {func(o map[string]stored) { o["team-blue"] = stored{Kind: "person", Version: 1} }, false},
		"nothing at all":       {func(o map[string]stored) { clear(o) }, false},
	} {
		objects := map[string]stored{}
		for o, s := range all {
			objects[o] = s
		}
		c.change(objects)
		k, _, _ := Fake(t, cluster{Objects: objects})
		d, err := Read(k)
		if err != nil {
			t.Fatal(name, err)
		}
		if got := d.Closes(closingIssuer, n); (got != "") != c.closes {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Catches: an environment named that the person could never change or still can, their own one named beside those that
// are closed, or a team admin of another team taken to lose something.
func TestWhoLosesChange(t *testing.T) {
	const me = closingKey
	roles := func(r map[string]string) Actor { return Actor{Key: me, Roles: r} }
	lead, member, two := roles(map[string]string{"blue": TeamAdmin}), roles(map[string]string{"blue": Member}),
		roles(map[string]string{"blue": TeamAdmin, "green": TeamAdmin})
	global := Actor{Key: me, Admin: true, Roles: map[string]string{}}
	plain, shared, own := Spot{Person: "other", Team: "blue"}, Spot{Person: "other", Team: "blue", Shared: []string{me}}, Spot{Person: me, Team: "blue"}
	green, nobody := Spot{Person: "other", Team: "green"}, Spot{}
	for name, c := range map[string]struct {
		who          Actor
		action, team string
		at           Spot
		loses        bool
	}{
		"a member, not shared":          {member, Drop, "blue", plain, false},
		"a member, shared, dropped":     {member, Drop, "blue", shared, true},
		"a member, shared, blocked":     {member, Block, "", shared, true},
		"a team admin, dropped":         {lead, Drop, "blue", plain, true},
		"a team admin, demoted":         {lead, MakeMember, "blue", plain, true},
		"demoted, shared with them":     {lead, MakeMember, "blue", shared, false},
		"demoted, their own":            {lead, MakeMember, "blue", own, false},
		"blocked, their own":            {lead, Block, "", own, false},
		"of a second team, dropped":     {two, Drop, "blue", green, false},
		"of a second team, blocked":     {two, Block, "", green, true},
		"a global admin, dropped":       {global, Drop, "blue", plain, false},
		"removed as global admin":       {global, Dismiss, "", green, true},
		"removed, their own":            {global, Dismiss, "", own, false},
		"removed, still a team admin":   {Actor{Key: me, Admin: true, Roles: lead.Roles}, Dismiss, "", plain, false},
		"a global admin, blocked":       {global, Block, "", nobody, true},
		"a member made a member":        {member, MakeMember, "blue", shared, false},
		"not in the team, made nothing": {two, MakeMember, "red", plain, false},
	} {
		if got := Loses(c.who, c.who.After(c.action, c.team), c.at, c.at); got != c.loses {
			t.Errorf("%s: %v", name, got)
		}
	}
	// Taken back from a member, who then loses it, and from a team admin, who doesn't.
	if !Loses(member, member, shared, plain) || Loses(lead, lead, shared, plain) || Loses(member, member, plain, plain) {
		t.Error("a share that is taken back")
	}
	if lead.After(Drop, "blue"); lead.Roles["blue"] != TeamAdmin {
		t.Error("the actor of before is changed")
	}
}
