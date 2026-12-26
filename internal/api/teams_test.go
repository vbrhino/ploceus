package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/people"
)

// teamed is a server of bea with eve, who asked for blue, carl, a member of blue, and teams blue and green. change can
// alter what is there.
func teamed(log *notes, change func(*people.Directory)) *Service {
	s := signed(&Service{Audit: log})
	d := directory()
	d.People[eve] = people.Person{Key: eve, Issuer: issuer, Subject: "666", Login: "eve", State: people.Waiting, Team: "blue",
		Asked: time.Now().UTC().Format(time.RFC3339)}
	d.People["carl"] = people.Person{Key: "carl", Issuer: issuer, Subject: "3", Login: "carl", State: people.Approved}
	d.People["dan"] = people.Person{Key: "dan", Issuer: "http://other.test", Subject: "4", Login: "dan", State: people.Approved}
	d.Teams = map[string]people.Team{
		"blue":  {Roles: map[string]string{"carl": people.Member, bea: people.TeamAdmin, "dan": people.TeamAdmin}},
		"green": {Roles: map[string]string{}},
	}
	if change != nil {
		change(&d)
	}
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	return s
}

// Catches: a refused change without the team it was about, an approval that gets one that nobody showed, and a team
// that is gone or isn't asked for any more written down as if it were.
func TestARefusedChangeHasItsTeam(t *testing.T) {
	cluster(t)
	was := allowed
	t.Cleanup(func() { allowed = was })
	var looked string // the team of the place, which is the one asked for and not always that of the entry
	allowed = func(_ Person, _ Route, at where) error {
		looked = at.Team
		return Problem{http.StatusForbidden, "not yours"}
	}
	for name, c := range map[string]struct {
		body, state, asked, want string
	}{
		"the one shown":       {`{"action":"approve","login":"eve","team":"green"}`, people.Waiting, "blue", "green"},
		"none shown":          {`{"action":"approve","login":"eve"}`, people.Waiting, "blue", ""},
		"a refusal":           {`{"action":"refuse","login":"eve"}`, people.Waiting, "blue", "blue"},
		"a block of refused":  {`{"action":"block","login":"eve","confirm":"eve"}`, people.Refused, "blue", "blue"},
		"a block of approved": {`{"action":"block","login":"eve","confirm":"eve"}`, people.Approved, "blue", ""},
		"a team that is gone": {`{"action":"refuse","login":"eve"}`, people.Waiting, "red", ""},
		"picked none":         {`{"action":"refuse","login":"eve"}`, people.Waiting, "", ""},
	} {
		log := &notes{}
		s := teamed(log, func(d *people.Directory) {
			p := d.People[eve]
			p.State, p.Team = c.state, c.asked
			d.People[eve] = p
		})
		res := send(s, change{"/api/people/" + eve, c.body})
		place := "" // of who doesn't wait, the team that they asked for counts for no right
		if c.state == people.Waiting && c.asked == "blue" {
			place = "blue"
		}
		if res.Code != 403 || len(log.entries) != 1 || log.entries[0].Team != c.want || looked != place {
			t.Errorf("%s: %d %s %+v, place %q", name, res.Code, res.Body, log.entries, looked)
		}
	}
	log := &notes{}
	res := send(teamed(log, nil), change{"/api/teams/green", `{"action":"member","person":"` + eve + `","login":"eve"}`})
	want := audit.Entry{Who: "bea", ID: bea, Checked: true, Action: "member", Team: "green", What: "eve", Detail: eve, Outcome: "refused"}
	if res.Code != 403 || len(log.entries) != 1 || log.entries[0] != want {
		t.Errorf("a team: %d %s %+v", res.Code, res.Body, log.entries)
	}
}

// Catches: an entry with the team that was found in place of the one that the request names.
func TestTheTeamOfTheRequestGoesFirst(t *testing.T) {
	for asked, want := range map[string]string{"blue": "blue", "": "green"} {
		c := call{team: asked, there: func(context.Context) (where, string, error) { return where{}, "green", nil }}
		if _, err := c.possible(t.Context(), ""); err != nil || c.team != want {
			t.Errorf("%q: %q %v", asked, c.team, err)
		}
	}
}

// Catches: names that lead nowhere filling the log, and a name of a team or a person that reaches kubectl unchecked.
func TestATeamThatIsNotThereIsNotLogged(t *testing.T) {
	calls := cluster(t)
	log := &notes{}
	for name, c := range map[string]struct {
		change change
		status int
		said   string
	}{
		"no such team":        {change{"/api/teams/red", `{"action":"member","person":"` + eve + `","login":"eve"}`}, 404, "there is no team red"},
		"no such person":      {change{"/api/teams/blue", `{"action":"drop","person":"` + strings.Repeat("0", 20) + `","login":"eve"}`}, 404, "there is no such person"},
		"a long name":         {change{"/api/teams/" + strings.Repeat("a", 41), `{"action":"make","person":"` + eve + `","login":"eve"}`}, 400, "a team has a name"},
		"no key":              {change{"/api/teams/blue", `{"action":"drop","person":"--all","login":"eve"}`}, 400, "invalid request"},
		"a team to take":      {change{"/api/people/" + eve, `{"action":"approve","login":"eve","team":"--all"}`}, 400, "invalid team"},
		"a share of none":     {change{"/api/environments/alpha", `{"action":"share","person":"--all","login":"eve"}`}, 400, "invalid request"},
		"a take back of none": {change{"/api/environments/alpha", `{"action":"unshare","person":"--all","login":"eve"}`}, 400, "invalid request"},
	} {
		res := send(teamed(log, nil), c.change)
		if res.Code != c.status || !strings.Contains(res.Body.String(), c.said) {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
	if made := calls(); made != "" || len(log.entries) != 0 {
		t.Errorf("calls %s, log %+v", made, log.entries)
	}
}

// Catches: who is approved told of teams they have no role in, and a global admin or who waits not told of one.
func TestMeNamesTheTeamsOfWhoAsks(t *testing.T) {
	cluster(t)
	for name, c := range map[string]struct {
		state string
		admin bool
		want  string
	}{
		"global admin": {people.Approved, true, `{"login":"carl","teams":["blue","green"],"admin":true}`},
		"member":       {people.Approved, false, `{"login":"carl","teams":["blue"]}`},
		"refused":      {people.Refused, false, `"state":"refused"`},
		"blocked":      {people.Blocked, false, `"state":"blocked"`},
		"a typo":       {"a typo", false, `"state":"a typo"`},
	} {
		s := teamed(&notes{}, func(d *people.Directory) {
			p := d.People["carl"]
			p.State, p.Team, p.Asked, p.Decided = c.state, "green", time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)
			p.Sessions = []people.Session{{Hash: hashed("carl.token"), Until: time.Now().Add(time.Hour)}}
			d.People["carl"] = p
			if c.admin {
				d.Admins["carl"] = true
			}
		})
		res := bare(s, "GET", "/api/me", "", "Bearer carl.token")
		body := strings.TrimSpace(res.Body.String())
		if res.Code != 200 || !strings.Contains(body, c.want) || !strings.HasPrefix(c.want, "{") && strings.Contains(body, "team") {
			t.Errorf("%s: %d %s", name, res.Code, body)
		}
	}
	// Who waits is told which of them they asked for.
	res := bare(teamed(&notes{}, func(d *people.Directory) {
		p := d.People[bea]
		p.State, p.Team, p.Asked = people.Waiting, "green", "2030-05-06T07:00:00Z"
		d.People[bea] = p
		d.Admins = map[string]bool{"carl": true}
	}), "GET", "/api/me", "", "Bearer "+token)
	if want := `"team":"green","teams":["blue","green"]}`; res.Code != 200 || !strings.Contains(res.Body.String(), want) {
		t.Errorf("waiting: %d %s", res.Code, res.Body)
	}
}

// Catches: a pick by who doesn't wait, one that takes a place in the ring of the log, picks without a limit, and a
// failure that says what the cluster said.
func TestPickingATeam(t *testing.T) {
	cluster(t, `*"get -o json configmaps"*) echo 'MARK: no list' >&2; exit 1;;`)
	log := &notes{}
	waits := func(state string) *Service {
		return teamed(log, func(d *people.Directory) {
			p := d.People[bea]
			p.State, p.Asked, p.Decided = state, time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)
			d.People[bea] = p
			d.Admins = map[string]bool{"carl": true}
		})
	}
	const busy = "many are choosing a team at once; try again\n"
	for name, c := range map[string]struct {
		state  string
		status int
		said   string
		others int32
	}{
		"approved": {people.Approved, 400, "you are approved already; an admin puts you in a team\n", 0},
		"blocked":  {people.Blocked, 403, notApproved + "\n", 0},
		"refused":  {people.Refused, 403, notApproved + "\n", 0},
		"cluster":  {people.Waiting, 503, "the choice can't be written down; try again\n", picksAtOnce - 1},
		"too many": {people.Waiting, 503, busy, picksAtOnce},
	} {
		s := waits(c.state)
		s.picks.Store(c.others)
		all, _ := s.signIns.join(noPlaceName)
		for range signInsAtOnce {
			all <- struct{}{} // who signs in takes no place from who picks
		}
		res := bare(s, "POST", "/api/me", `{"team":"blue"}`, "Bearer "+token)
		if res.Code != c.status || res.Body.String() != c.said || s.picks.Load() != c.others || s.signIns.asking() != signInsAtOnce {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
	// Catches: one account that waits takes every place of the picks, with a team that it asks for already, one that
	// isn't there, or many picks at once.
	for team, want := range map[string]string{"green": "you ask for team green already\n", "red": "there is no such team; pick another one\n",
		"blue": "your choice is still being written; try again\n"} {
		s := waits(people.Waiting)
		d, err := s.People.Read()
		if err != nil {
			t.Fatal(err)
		}
		p := d.People[bea]
		p.Team = "green"
		d.People[bea] = p
		if team == "blue" {
			s.picking.Store(bea, true)
		}
		s.picks.Store(picksAtOnce)
		if res := bare(s, "POST", "/api/me", `{"team":"`+team+`"}`, "Bearer "+token); res.Body.String() != want || s.picks.Load() != picksAtOnce {
			t.Errorf("%s: %d %s", team, res.Code, res.Body)
		}
	}
	if len(log.entries) != 0 {
		t.Errorf("%+v", log.entries)
	}
}

// Catches: a pick that shows in the output without its team, or a second pick of the same person refused for the first.
func TestAPickShowsItsTeam(t *testing.T) {
	asked := `"state":"waiting","asked":"` + time.Now().UTC().Format(time.RFC3339) + `"`
	cluster(t, `*"get -o json configmaps"*) echo '`+strings.Replace(blueList("bea", "waiting", "none"), `"state":"waiting"`, asked, 1)+`';;`)
	log := &notes{}
	s := teamed(log, func(d *people.Directory) {
		p := d.People[bea]
		p.State, p.Asked = people.Waiting, time.Now().UTC().Format(time.RFC3339)
		d.People[bea] = p
		d.Admins = map[string]bool{"carl": true}
	})
	// The list of the cluster has no team in bea's request, so the pick writes.
	for range 2 {
		res := bare(s, "POST", "/api/me", `{"team":"blue"}`, "Bearer "+token)
		want := audit.Entry{Who: "bea", ID: bea, Checked: true, Action: "team", Team: "blue", Outcome: "done"}
		if res.Code != 200 || len(log.lines) == 0 || log.lines[len(log.lines)-1] != want {
			t.Fatalf("%d %s %+v", res.Code, res.Body, log.lines)
		}
	}
}

// Catches: a list with who is of another provider or has no role, and an empty one that isn't a list.
func TestTheListOfTeams(t *testing.T) {
	cluster(t)
	// Several, or the order of a map is the right one by chance.
	more := []string{"dora", "emil", "finn", "gwen"}
	s := teamed(&notes{}, func(d *people.Directory) {
		for _, name := range more {
			d.People[name] = people.Person{Key: name, Issuer: issuer, Login: name, State: people.Approved}
			d.Teams["blue"].Roles[name] = people.Member
		}
		d.People["hal"] = people.Person{Key: "hal", Issuer: issuer, Login: "hal", State: people.Blocked}
		team := d.Teams["blue"]
		team.Blocked = map[string]string{"hal": people.TeamAdmin}
		d.Teams["blue"] = team
	})
	// Who is in a team sees that one; who decides about it sees who is blocked, too.
	d, err := s.People.Read()
	if err != nil {
		t.Fatal(err)
	}
	for name, role := range map[string]string{"a member": people.Member, "a team admin": people.TeamAdmin} {
		delete(d.Admins, bea)
		d.Admins["dora"], d.Teams["blue"].Roles[bea] = true, role
		body := bare(s, "GET", "/api/teams", "", "Bearer "+token).Body.String()
		if !strings.HasPrefix(body, `[{"name":"blue"`) || strings.Contains(body, "green") || strings.Contains(body, "hal") != (role == people.TeamAdmin) {
			t.Errorf("%s: %s", name, body)
		}
	}
	d.Admins[bea], d.Teams["blue"].Roles[bea] = true, people.TeamAdmin
	delete(d.Admins, "dora")
	res := bare(s, "GET", "/api/teams", "", "Bearer "+token)
	members := `{"key":"` + bea + `","name":"bea","role":"admin"},{"key":"carl","name":"carl","role":"member"}`
	for _, name := range more {
		members += `,{"key":"` + name + `","name":"` + name + `","role":"member"}`
	}
	members += `,{"key":"hal","name":"hal","role":"admin","blocked":true}`
	want := `[{"name":"blue","environments":0,"members":[` + members + `]},{"name":"green","environments":0,"members":[]}]` + "\n"
	if res.Code != 200 || res.Body.String() != want {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a page that offers "Block" on the row of who looks, or takes somebody else for them.
func TestTheListSaysWhoAsks(t *testing.T) {
	cluster(t)
	res := bare(teamed(&notes{}, nil), "GET", "/api/people/decided", "", "Bearer "+token)
	if body := res.Body.String(); res.Code != 200 || strings.Count(body, `"you":true`) != 1 || !strings.Contains(body, `"name":"bea","number":"","state":"approved","since":"","admin":true,"you":true`) {
		t.Errorf("%d %s", res.Code, body)
	}
}

// Catches: who asked for a team listed without it, so that an approval can't be for it.
func TestTheListHasTheTeamAskedFor(t *testing.T) {
	cluster(t)
	for asked, want := range map[string]bool{"blue": true, "red": false} {
		s := teamed(&notes{}, func(d *people.Directory) {
			p := d.People[eve]
			p.Team = asked
			d.People[eve] = p
		})
		res := bare(s, "GET", "/api/people", "", "Bearer "+token)
		if res.Code != 200 || strings.Contains(res.Body.String(), `"team":"`+asked+`"`) != want {
			t.Errorf("%s: %d %s", asked, res.Code, res.Body)
		}
	}
}

// Catches: a block that leaves a team without an admin without a word, or one that is reported as failed because the
// teams couldn't be read afterwards.
func TestABlockNamesTeamsWithoutAnAdmin(t *testing.T) {
	object := func(name, kind, data string) string {
		return `{"metadata":{"name":"` + name + `","resourceVersion":"1","labels":{"ploceus.dev/people":"` + kind + `"}},"data":{` + data + `}}`
	}
	person := func(key, subject, state string) string {
		return object("person-"+key, "person", `"issuer":"`+issuer+`","subject":"`+subject+`","login":"eve","state":"`+state+`"`)
	}
	list := func(state string) string {
		return `{"items":[` + person(bea, "1", people.Approved) + `,` + person(eve, "666", state) + `,` + object("admins", "admins", `"`+bea+`":"{}"`) + `,` +
			object("team-blue", "team", `"`+eve+`":"{\"role\":\"admin\"}"`) + `]}`
	}
	for name, c := range map[string]struct{ then, want string }{
		"read again": {`cp "$PLOCEUS_HOME/after" "$PLOCEUS_HOME/people"`, `"teams":["Team blue has no admin now: name one under \"Teams\""]`},
		"unreadable": {`rm "$PLOCEUS_HOME/people"`, `"teams":["The teams couldn't be read: look under \"Teams\" for one without an admin"]`},
	} {
		cluster(t, `*"get -o json configmaps"*) cat "$PLOCEUS_HOME/people";;`, `*"patch configmap person-"*) `+c.then+`;;`)
		for file, text := range map[string]string{"people": list(people.Approved), "after": list(people.Blocked)} {
			if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), file), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s := signed(&Service{Audit: &notes{}})
		s.People = &people.Cache{}
		s.People.Load = func() (people.Directory, error) {
			// The door and the look for the person ask before the block; bea's session is only in the directory of signed.
			d, err := people.Read(s.People.K)
			if err == nil {
				d.People[bea] = directory().People[bea]
			}
			return d, err
		}
		res := send(s, change{"/api/people/" + eve, `{"action":"block","login":"eve","confirm":"eve"}`})
		if res.Code != 200 || !strings.Contains(res.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: a page told of no teams to decide about, or of one by a role that doesn't count: a member's, one of who is
// blocked there, or all teams because somebody is a global admin.
func TestMeSaysWhichTeamsSomebodyIsAnAdminOf(t *testing.T) {
	cluster(t)
	team := func(role string) people.Team { return people.Team{Roles: map[string]string{bea: role}} }
	for name, c := range map[string]struct {
		global bool
		teams  map[string]people.Team
		want   string
	}{
		"a member":                     {false, map[string]people.Team{"blue": team(people.Member)}, ""},
		"an admin of two teams":        {false, map[string]people.Team{"red": team(people.TeamAdmin), "blue": team(people.TeamAdmin), "green": team(people.Member)}, `"adminOf":["blue","red"]`},
		"blocked in the team":          {false, map[string]people.Team{"blue": {Blocked: map[string]string{bea: people.TeamAdmin}}}, ""},
		"a global admin without one":   {true, map[string]people.Team{"blue": {}}, ""},
		"a global admin with one role": {true, map[string]people.Team{"blue": {}, "red": team(people.TeamAdmin)}, `"adminOf":["red"]`},
	} {
		s := teamed(&notes{}, func(d *people.Directory) {
			d.Teams = c.teams
			d.Admins = map[string]bool{bea: c.global, "carl": true}
		})
		body := bare(s, "GET", "/api/me", "", "Bearer "+token).Body.String()
		if c.want == "" && strings.Contains(body, "adminOf") || !strings.Contains(body, c.want) || !strings.Contains(body, `"login":"bea"`) {
			t.Errorf("%s: %s", name, body)
		}
	}
}
