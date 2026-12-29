package api

// The standard limits of the values of the chart, held at every way to get more of something.

import (
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// standardIs is the case of a fake cluster whose values of the chart give this.
func standardIs(data string) string {
	return `*"get -o json configmap ploceus-defaults"*) echo '{"data":{` + data + `}}';;`
}

const noStandard = `*"get -o json configmap ploceus-defaults"*) echo 'MARK: no values' >&2; exit 1;;`

// Catches: a standard that nobody is held to; a team with an exception held to it; and a refusal that sends who reads it
// to a global admin for a fault in the values, or that shows what the cluster said.
func TestTheStandardNumberOfATeam(t *testing.T) {
	const inValues = "teamLimits.environments in the values of the chart: a team can have 0 to 1000 environments; correct it there and upgrade"
	for name, c := range map[string]struct {
		entry, values string
		code          int
		said          string
	}{
		"the standard":        {`{}`, standardIs(`"team-environments":"1"`), 409, "it has 1, and its limit is 1"},
		"0 as the standard":   {`{}`, standardIs(`"team-environments":"0"`), 409, "its limit is 0"},
		"an exception":        {`{"environments":2}`, standardIs(`"team-environments":"1"`), 200, ""},
		"wrong values":        {`{}`, standardIs(`"team-environments":"9999"`), 409, "so it gets nothing new; " + inValues},
		"wrong, but its own":  {`{"environments":2}`, standardIs(`"team-environments":"9999"`), 200, ""},
		"broken and standard": {`x`, standardIs(`"team-environments":"9"`), 409, "a global admin sets them anew"},
	} {
		t.Run(name, func(t *testing.T) {
			_, made := making(t, limited("", c.entry), c.values, ofBlue(one))
			res := create(inBlue(), 20*time.Second)
			if res.Code != c.code || !strings.Contains(res.Body.String(), c.said) || (made() == "") != (c.code != 200) || strings.Contains(res.Body.String(), "MARK") {
				t.Errorf("%d %s, made %s", res.Code, res.Body, made())
			}
		})
	}
}

// Catches: a new environment that starts above the standard, or with times of one that the team doesn't follow.
func TestANewEnvironmentStartsWithinTheStandard(t *testing.T) {
	for entry, want := range map[string]struct{ sleep, asleep string }{
		`{}`:                  {"2h", "1d"},
		`{"sleepAfter":"3h"}`: {"3h", ""},
	} {
		_, made := making(t, limited("", entry), standardIs(`"team-sleep-after":"2h","team-delete-after":"1d"`))
		res := create(inBlue(), 20*time.Second)
		namespace := made()
		for key, text := range map[string]string{kube.SleepAnnotation: want.sleep, kube.DeleteAnnotation: want.asleep} {
			if strings.Contains(namespace, key+`: "`+text+`"`) != (text != "") || text == "" && strings.Contains(namespace, key) {
				t.Errorf("%s: %d %s in %s", entry, res.Code, key, namespace)
			}
		}
	}
}

// Catches: a keep or a longer time than the standard allows; and the refusal of a fault in the values that says that a
// global admin sets the limits anew.
func TestTheStandardTimesHold(t *testing.T) {
	const keep, longer = `{"action":"persist"}`, `{"action":"times","sleepAfter":"9h"}`
	for name, c := range map[string]struct {
		values, body, said string
		code               int
	}{
		"keep":                {`"team-sleep-after":"8h"`, keep, "nothing in it is made persistent", 409},
		"too long":            {`"team-sleep-after":"8h"`, longer, "allows sleep after 8h at most", 409},
		"keep, wrong values":  {`"team-sleep-after":"soon"`, keep, "nothing in it is made persistent; teamLimits.sleepAfter in the values", 409},
		"times, wrong values": {`"team-sleep-after":"soon"`, longer, "no times are set in it; teamLimits.sleepAfter in the values", 409},
		"no limit on time":    {`"team-memory-gi":"x"`, keep, "nothing in it is made persistent", 0},
	} {
		s, calls := timed(t, limitedBlue(people.Limits{}), alphaNow(keys["owner"], "blue", ""))
		put(t, "defaults", `{"data":{`+c.values+`}}`)
		res := timesOf(s, "admin", c.body)
		made := calls()
		refused := c.code != 0
		// A wrong limit on memory leaves the team without any new thing too.
		if !refused {
			c.code, refused = 409, true
		}
		if res.Code != c.code || !strings.Contains(res.Body.String(), c.said) || strings.Contains(made, "patch namespace alpha") == refused {
			t.Errorf("%s: %d %s, calls %s", name, res.Code, res.Body, made)
		}
	}
}

// Catches: a list that doesn't say which limits the values give, which the team has none of, or what the values give.
func TestTheListShowsWhatTheValuesGive(t *testing.T) {
	cluster(t)
	s := with(func(d *people.Directory) {
		five := 5
		d.Standard = people.Limits{Environments: &five}
		d.Teams = map[string]people.Team{"blue": {Limits: people.Limits{Environments: &five, FromValues: []string{"environments"}, NoLimit: []string{"memoryGi"}}}}
	}, &notes{})
	res := bare(s, "GET", "/api/teams", "", "Bearer "+token)
	want := `[{"name":"blue","environments":0,"limits":{"environments":5,"fromValues":["environments"],"noLimit":["memoryGi"]},"standard":{"environments":5},"members":[]}]` + "\n"
	if res.Code != 200 || res.Body.String() != want {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a noLimit that isn't one of the three, or stands beside a number, or is null and reads as left out.
func TestNoLimitTakesThreeNames(t *testing.T) {
	for field, said := range map[string]string{
		`"noLimit":["deleteAfter"]`:                   "noLimit takes environments, memoryGi, sleepAfter",
		`"noLimit":["cpu"]`:                           "noLimit takes",
		`"environments":1,"noLimit":["environments"]`: "give one of the two",
		`"sleepAfter":"1h","noLimit":["sleepAfter"]`:  "give one of the two",
		`"sleepAfter":"never"`:                        "name sleepAfter in noLimit",
		`"noLimit":null`:                              "can't be null",
	} {
		calls := cluster(t, `*"get -o json configmaps -l ploceus.dev/people"*) echo '`+limited("", `{"environments":3}`)+`';;`)
		s := with(func(d *people.Directory) { d.Teams = map[string]people.Team{"blue": {}} }, &notes{})
		res := send(s, change{"/api/teams/blue", `{"action":"limit",` + field + `,"shown":{"environments":3}}`})
		if made := calls(); res.Code != 400 || !strings.Contains(res.Body.String(), said) || strings.Contains(made, "patch") {
			t.Errorf("%s: %d %s, calls %s", field, res.Code, res.Body, made)
		}
	}
}

// Catches: a standard that can't be read holding up what has nothing to do with limits: somebody who has to be blocked
// stays in.
func TestSomebodyIsBlockedWhileTheStandardCantBeRead(t *testing.T) {
	s, _, _ := taking(t, everybody(), blockedOne("member"))
	world(t, noStandard, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`)
	put(t, "people", stored(t))
	s.People = &people.Cache{}
	if code, body := block(s, "member"); code != 200 {
		t.Errorf("%d %s", code, body)
	}
}
