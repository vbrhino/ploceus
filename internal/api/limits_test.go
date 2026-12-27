package api

// The number of environments that a team can have, held at every way to get one more.

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// limited is what the lock reads, with this entry "limits" in team blue.
func limited(role, entry string) string {
	list := blueList("bea", "approved", role)
	team := `"labels":{"ploceus.dev/people":"team"}},"data":{`
	sep := ","
	if strings.Contains(list, team+"}") {
		sep = ""
	}
	return strings.Replace(list, team, team+`"limits":"`+strings.ReplaceAll(entry, `"`, `\"`)+`"`+sep, 1)
}

// ofBlue is the case of a fake cluster in which team blue has these environments.
func ofBlue(items string) string {
	return `*"get -o json namespaces -l ploceus.dev/team=blue"*) echo '{"items":[` + items + `]}';;`
}

const (
	one     = `{"metadata":{"name":"alpha"}}`
	going   = `{"metadata":{"name":"alpha","deletionTimestamp":"2030-01-01T00:00:00Z"}}`
	kept    = `{"metadata":{"name":"gamma","labels":{"` + kube.KeepLabel + `":"true"}}}`
	cleaned = `{"metadata":{"name":"delta","labels":{"` + kube.ClosedLabel + `":"clean"}}}`
)

// Catches: a full team that gets one more, by a global admin too; one that is being deleted not counted; doubt about the
// limit or the list taken for room; and a list asked for where there is no limit.
func TestTheNumberOfATeam(t *testing.T) {
	for name, c := range map[string]struct {
		role, entry, list string
		code              int
		said              string
	}{
		"no limit":          {"member", `{}`, ofBlue(one), 200, ""},
		"room":              {"member", `{"environments":2}`, ofBlue(one), 200, ""},
		"full":              {"member", `{"environments":1}`, ofBlue(one), 409, "it has 1, and its limit is 1; delete one first"},
		"a limit of none":   {"admin", `{"environments":0}`, ofBlue(""), 409, "it has 0, and its limit is 0; ask a global admin"},
		"a global admin":    {"", `{"environments":1}`, ofBlue(one), 409, "its limit is 1"},
		"one being deleted": {"member", `{"environments":1}`, ofBlue(going), 409, "wait, alpha is being deleted"},
		"kept and closed":   {"member", `{"environments":2}`, ofBlue(kept + "," + cleaned), 409, "it has 2, and its limit is 2"},
		// Waiting for the one that goes isn't enough here.
		"far above":  {"member", `{"environments":1}`, ofBlue(going + "," + kept + "," + cleaned), 409, "it has 3, and its limit is 1; delete 2 first"},
		"unreadable": {"", `no limit`, ofBlue(""), 409, "can't be read"},
		"no list":    {"member", `{"environments":5}`, `*"get -o json namespaces -l ploceus.dev/team"*) echo 'MARK' >&2; exit 1;;`, 503, "can't be counted"},
	} {
		t.Run(name, func(t *testing.T) {
			calls, made := making(t, limited(c.role, c.entry), c.list)
			res := create(inBlue(), 20*time.Second)
			asked := calls()
			if res.Code != c.code || !strings.Contains(res.Body.String(), c.said) || (made() == "") != (c.code != 200) || strings.Contains(res.Body.String(), "MARK") {
				t.Errorf("%d %s, made %s", res.Code, res.Body, made())
			}
			if strings.Contains(asked, "namespaces -l ploceus.dev/team") == (name == "no limit" || name == "unreadable") {
				t.Errorf("calls %s", asked)
			}
		})
	}
}

// Catches: a create that stopped halfway and can't be finished in a full team, and a name that is taken answered with
// the number.
func TestAFullTeamFinishesWhatItHas(t *testing.T) {
	for person, want := range map[string]string{bea: "environment beta ready", "somebody else": "another person"} {
		beta := `{"metadata":{"name":"beta","uid":"1","labels":{"` + kube.EnvLabel + `":"true","` + kube.PersonLabel + `":"` + person + `","` + kube.TeamLabel + `":"blue"}}}`
		making(t, limited("", `{"environments":1}`), ofBlue(`{"metadata":{"name":"beta"}}`), `*"get -o json namespace beta"*) echo '`+beta+`';;`)
		res := create(inBlue(), 20*time.Second)
		if (res.Code == 200) != (person == bea) || !strings.Contains(res.Body.String(), want) || strings.Contains(res.Body.String(), "limit") {
			t.Errorf("%s: %d %s", person, res.Code, res.Body)
		}
	}
}

// Catches: a count outside the lock, so that two who ask at once both get the last place.
func TestTwoForTheLastPlace(t *testing.T) {
	making(t, limited("", `{"environments":1}`),
		`*"create -f -"*) doc=$(cat); sleep 0.5; echo "$doc" >> "$PLOCEUS_HOME/made";;`,
		`*"get -o json namespaces -l ploceus.dev/team=blue"*) if [ -e "$PLOCEUS_HOME/made" ]; then echo '{"items":[`+one+`]}'; else echo '{"items":[]}'; fi;;`,
		`*"get -o json namespace gamma"*) echo 'Error from server (NotFound): namespaces "gamma" not found' >&2; exit 1;;`)
	s := inBlue()
	answers := make(chan *httptest.ResponseRecorder)
	for _, ns := range []string{"beta", "gamma"} {
		go func() { answers <- send(s, change{"/api/environments/" + ns, `{"action":"create","team":"blue"}`}) }()
	}
	first, second := <-answers, <-answers
	if first.Code+second.Code != 200+409 {
		t.Errorf("%d %s, %d %s", first.Code, first.Body, second.Code, second.Body)
	}
}

// Catches: a full team that is given one more, or whose clean-up starts before that is seen; and a number asked for
// within a team, where nothing is added.
func TestGivingToAFullTeam(t *testing.T) {
	none := 0
	for to, want := range map[[2]string]int{{"elsewhere", "green"}: 409, {"member", "blue"}: 200} {
		d := everybody()
		for name, team := range d.Teams {
			team.Limits = people.Limits{Environments: &none}
			d.Teams[name] = team
		}
		s, _, wrote := gift(t, d, closedAs("", keys["owner"]))
		put(t, "alpha1", atVersion(closedAs("cleaning", keys["owner"]), "8"))
		res, made := giveTo(s, "global", to[0], to[1]), wrote()
		if res.Code != want || (len(made) == 0) != (want == 409) || want == 409 && !strings.Contains(res.Body.String(), "its limit is 0") {
			t.Errorf("%v: %d %s %q", to, res.Code, res.Body, made)
		}
	}
}

// Catches: a list without the limit or with the number of another team, one that leaves out what is being deleted, and
// a list of environments that fails shown as none.
func TestTheListShowsTheNumberAndTheLimit(t *testing.T) {
	limit := 1
	lists := `[{"name":"blue",%s"limits":{"environments":1},"members":[]},{"name":"green",%s"limits":{"unreadable":true},"members":[]}]` + "\n"
	for name, c := range map[string]struct{ list, blue, green string }{
		"listed": {`echo '{"items":[{"metadata":{"labels":{"ploceus.dev/team":"blue"}}},{"metadata":{"deletionTimestamp":"2030-01-01T00:00:00Z","labels":{"ploceus.dev/team":"blue"}}}]}'`,
			`"environments":2,`, `"environments":0,`},
		"failed": {`exit 1`, "", ""},
	} {
		cluster(t, `*"get -o json namespaces -l ploceus.dev/team"*) `+c.list+`;;`)
		s := with(func(d *people.Directory) {
			d.Teams = map[string]people.Team{"blue": {Limits: people.Limits{Environments: &limit}}, "green": {Limits: people.Limits{Unreadable: true}}}
		}, &notes{})
		res := bare(s, "GET", "/api/teams", "", "Bearer "+token)
		want := strings.Replace(strings.Replace(lists, "%s", c.blue, 1), "%s", c.green, 1)
		if res.Code != 200 || res.Body.String() != want {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: a limit that isn't written or not as sent, an entry of the log without the new value, and a change on a list
// of before answered as anything but a conflict.
func TestALimitIsWrittenAndLogged(t *testing.T) {
	for name, c := range map[string]struct {
		body, what string
		code       int
		patch      string
	}{
		"set": {`{"action":"limit","environments":5,"shown":{"environments":3}}`, "environments: 5", 200, `\"environments\":5`},
		"times": {`{"action":"limit","environments":5,"sleepAfter":"8h","deleteAfter":"14d","shown":{"environments":3}}`,
			"environments: 5, sleep after: 8h, delete after: 14d", 200, `\"deleteAfter\":\"14d\",\"environments\":5,\"sleepAfter\":\"8h\"`},
		"memory":  {`{"action":"limit","environments":5,"memoryGi":16,"shown":{"environments":3}}`, "environments: 5, memory: 16Gi", 200, `\"memoryGi\":16`},
		"none":    {`{"action":"limit","environments":0,"shown":{"environments":3}}`, "environments: 0", 200, `\"environments\":0`},
		"removed": {`{"action":"limit","shown":{"environments":3}}`, "none of its own", 200, `"limits":null`},
		"stale":   {`{"action":"limit","environments":5}`, "environments: 5", 409, ""},
		"no limit on purpose": {`{"action":"limit","noLimit":["sleepAfter","memoryGi","environments"],"shown":{"environments":3}}`,
			"environments: no limit, memory: no limit, sleep after: no limit", 200, `"no-limit":"environments,memoryGi,sleepAfter"`},
	} {
		calls := cluster(t, `*"get -o json configmaps -l ploceus.dev/people"*) echo '`+limited("", `{"environments":3}`)+`';;`)
		log := &notes{}
		s := with(func(d *people.Directory) { d.Teams = map[string]people.Team{"blue": {}} }, log)
		res := send(s, change{"/api/teams/blue", c.body})
		made := calls()
		outcome := "done"
		if c.code != 200 {
			outcome = "failed"
		}
		want := audit.Entry{Who: "bea", ID: bea, Checked: true, Action: "limit", Team: "blue", What: c.what, Outcome: outcome}
		// A lower limit stops and deletes nothing: no environment is written to.
		if slices.ContainsFunc(strings.Split(made, "\n"), func(call string) bool {
			return changing.MatchString(call) && !strings.Contains(call, "-n ploceus-people")
		}) {
			t.Errorf("%s: calls %s", name, made)
		}
		if res.Code != c.code || len(log.entries) != 1 || log.entries[0] != want || strings.Contains(made, "patch configmap team-blue") != (c.patch != "") || !strings.Contains(made, c.patch) {
			t.Errorf("%s: %d %s %+v, calls %s", name, res.Code, res.Body, log.entries, made)
		}
	}
}

// Catches: a number that no team can have asked of the cluster, and written down as a change that failed.
func TestANumberOutOfRangeIsWrongInput(t *testing.T) {
	calls := cluster(t)
	log := &notes{}
	res := send(with(func(d *people.Directory) { d.Teams = map[string]people.Team{"blue": {}} }, log), change{"/api/teams/blue", `{"action":"limit","environments":1001}`})
	if made := calls(); res.Code != 400 || !strings.Contains(res.Body.String(), "0 to 1000") || len(log.entries) != 0 || made != "" {
		t.Errorf("%d %s %+v, calls %s", res.Code, res.Body, log.entries, made)
	}
}

// Catches: a team admin who keeps one while the limits of the team can't be read, or who is refused without reason.
func TestNothingNewIsKeptInDoubt(t *testing.T) {
	for name, c := range map[string]struct {
		role, action string
		limits       people.Limits
		code         int
	}{
		"a team admin":    {"admin", "persist", people.Limits{Unreadable: true}, 409},
		"readable":        {"admin", "persist", people.Limits{}, 200},
		"a global admin":  {"global", "persist", people.Limits{Unreadable: true}, 200},
		"no more keeping": {"admin", "unpersist", people.Limits{Unreadable: true}, 200},
	} {
		d := everybody()
		team := d.Teams["blue"]
		team.Limits = c.limits
		d.Teams["blue"] = team
		s, calls := timed(t, d, alphaNow(keys["owner"], "blue", ""))
		res := as(s, c.role, "POST", "/api/environments/alpha", `{"action":"`+c.action+`"}`)
		made := calls()
		if res.Code != c.code || strings.Contains(made, "patch namespace alpha") != (c.code == 200) {
			t.Errorf("%s: %d %s, calls %s", name, res.Code, res.Body, made)
		}
	}
}

// Catches: a null or an empty text taken for "left out", which takes a limit away without anybody having asked.
func TestAnEmptyLimitTakesNothingAway(t *testing.T) {
	for _, field := range []string{`"environments":null`, `"Environments":null`, `"memoryGi":null`, `"sleepAfter":null`, `"deleteAfter":null`, `"sleepAfter":""`, `"deleteAfter":""`} {
		calls := cluster(t, `*"get -o json configmaps -l ploceus.dev/people"*) echo '`+limited("", `{"environments":3}`)+`';;`)
		s := with(func(d *people.Directory) { d.Teams = map[string]people.Team{"blue": {Limits: limits(3, "", "")}} }, &notes{})
		res := send(s, change{"/api/teams/blue", `{"action":"limit",` + field + `,"shown":{"environments":3}}`})
		if made := calls(); res.Code != 400 || strings.Contains(made, "apply") || strings.Contains(made, "patch") {
			t.Errorf("%s: %d %s, calls %s", field, res.Code, res.Body, made)
		}
	}
}

// Catches: a refusal of a limit on time that advises what takes the other limit away too, or names a time that wasn't
// given, or whose advice is refused as well.
func TestARefusedLimitOnTimeSaysWhatWorks(t *testing.T) {
	text := func(s string) *string { return &s }
	const none, leave = "name sleepAfter in noLimit, or type none on the page", "leave deleteAfter out"
	const both = "leave sleepAfter and deleteAfter out: sleepAfter in noLimit already takes both limits away"
	noLimit := []string{"sleepAfter"}
	// What somebody does who follows the advice: one for each way that it names.
	without := func(in inLimit) inLimit { in.DeleteAfter = nil; return in }
	nothing := func(in inLimit) inLimit { in.SleepAfter, in.DeleteAfter, in.NoLimit = nil, nil, noLimit; return in }
	standard := func(in inLimit) inLimit { in.SleepAfter = nil; return in }
	noTimes := func(in inLimit) inLimit { in.SleepAfter, in.DeleteAfter = nil, nil; return in }
	noNone := func(in inLimit) inLimit { in.NoLimit = nil; return in }
	aTime := func(in inLimit) inLimit { in.SleepAfter, in.NoLimit = text("8h"), nil; return in }
	type advised = []func(inLimit) inLimit
	for _, c := range []struct {
		name   string
		in     inLimit
		want   string
		follow advised
	}{
		{"never to delete", inLimit{SleepAfter: text("8h"), DeleteAfter: text("never")}, "never can't be a limit; " + leave, advised{without}},
		{"empty to delete", inLimit{SleepAfter: text("8h"), DeleteAfter: text("")}, "a period such as 8h; " + leave, advised{without}},
		{"never to delete, none to sleep", inLimit{DeleteAfter: text("never"), NoLimit: noLimit}, leave, advised{without}},
		{"never to sleep", inLimit{SleepAfter: text("never")}, "never can't be a limit; " + none, advised{nothing}},
		{"never to both", inLimit{SleepAfter: text("never"), DeleteAfter: text("never")}, none, advised{nothing}},
		{"never to delete alone", inLimit{DeleteAfter: text("never")}, none, advised{nothing}},
		{"empty to sleep", inLimit{SleepAfter: text("")}, "a limit is a period such as 8h; leave it out for the standard, or name it in noLimit", advised{standard, nothing}},
		{"never to sleep beside delete after", inLimit{SleepAfter: text("never"), DeleteAfter: text("3d")},
			"give sleepAfter a time, or leave deleteAfter out, or empty on the page, and " + none, advised{aTime, nothing}},
		{"empty to sleep beside delete after", inLimit{SleepAfter: text(""), DeleteAfter: text("3d")},
			"give sleepAfter a time, or leave deleteAfter out, or empty on the page, and leave sleepAfter out for the standard", advised{aTime, noTimes, nothing}},
		{"empty to both", inLimit{SleepAfter: text(""), DeleteAfter: text("")},
			"a period such as 8h; leave deleteAfter out, or empty on the page, and leave sleepAfter out", advised{noTimes, nothing}},
		{"never to sleep, none to sleep", inLimit{SleepAfter: text("never"), NoLimit: noLimit}, both, advised{noTimes}},
		{"never to sleep beside delete after, none to sleep", inLimit{SleepAfter: text("never"), DeleteAfter: text("3d"), NoLimit: noLimit}, both, advised{noTimes}},
		{"empty to sleep beside delete after, none to sleep", inLimit{SleepAfter: text(""), DeleteAfter: text("3d"), NoLimit: noLimit}, both, advised{noTimes}},
		{"never to delete beside sleep after, none to sleep", inLimit{SleepAfter: text("8h"), DeleteAfter: text("never"), NoLimit: noLimit}, both, advised{noTimes}},
		{"empty to delete alone", inLimit{DeleteAfter: text("")}, "leave it out for the standard, or name sleepAfter in noLimit", advised{without, nothing}},
		{"none beside delete after", inLimit{DeleteAfter: text("3d"), NoLimit: noLimit},
			"deleteAfter has a value, and sleepAfter in noLimit, or none for it on the page, stands for both times; leave deleteAfter out, or give sleepAfter a time instead", advised{without, aTime}},
		{"none beside sleep after", inLimit{SleepAfter: text("8h"), NoLimit: noLimit}, "sleepAfter has a value, ", advised{noTimes, noNone}},
		{"none beside both", inLimit{SleepAfter: text("8h"), DeleteAfter: text("3d"), NoLimit: noLimit}, "sleepAfter and deleteAfter have a value, ", advised{noTimes, noNone}},
	} {
		c.in.Team = "blue"
		if err := c.in.check(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
		for i, follow := range c.follow {
			if err := follow(c.in).check(); err != nil {
				t.Errorf("%s, way %d as advised: %v", c.name, i+1, err)
			}
		}
	}
}
