package api

// The times that a team admin gives an environment, and keeping it, within the limits of its team.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// limits are those of a team; a negative number is no limit on environments.
func limits(environments int, sleepAfter, deleteAfter string) people.Limits {
	l := people.Limits{SleepAfter: sleepAfter, DeleteAfter: deleteAfter}
	if environments >= 0 {
		l.Environments = &environments
	}
	return l
}

// limitedBlue is everybody, with these limits on team blue.
func limitedBlue(l people.Limits) people.Directory {
	d := everybody()
	team := d.Teams["blue"]
	team.Limits = l
	d.Teams["blue"] = team
	return d
}

// timed is a cluster where the lock reads d and finds alpha as given, while the door knows everybody without any limit,
// as of before it was set. With a file "meanwhile" the first patch of alpha meets a conflict, and alpha is that file from
// then on. With a file "gone" there is no record of use.
func timed(t *testing.T, d people.Directory, alpha string) (s *Service, calls func() string) {
	t.Helper()
	read := world(t, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"get -o json configmap ploceus-policy"*) echo '{"data":{}}';;`,
		`*"get -o json configmap ploceus-activity"*) if [ -e "$PLOCEUS_HOME/gone" ]; then echo 'Error from server (NotFound)' >&2; exit 1; fi; echo '{}';;`,
		`*"patch configmap ploceus-activity"*) if [ -e "$PLOCEUS_HOME/gone" ]; then echo 'Error from server (NotFound)' >&2; exit 1; fi; echo '{}';;`,
		`*"create configmap ploceus-activity"*) ;;`,
		`*"patch namespace alpha"*) if [ -e "$PLOCEUS_HOME/meanwhile" ]; then mv "$PLOCEUS_HOME/meanwhile" "$PLOCEUS_HOME/alpha"; echo 'Error from server (Conflict): the object has been modified' >&2; exit 1; fi;;`)
	put(t, "people", storedAs(t, d))
	put(t, "alpha", alpha)
	s, _ = populated()
	s.Audit = &notes{}
	return s, read
}

func timesOf(s *Service, role, body string) *httptest.ResponseRecorder {
	return as(s, role, "POST", "/api/environments/alpha", body)
}

// Catches: a team admin who gets more time than the limit, by a time, by "never", by following a longer policy or by
// keeping; one who is refused what is within it; a global admin held to it; doubt about the limit taken for none; and a
// limit or a right taken from before the lock.
func TestWhoGivesWhichTimes(t *testing.T) {
	const times = `{"action":"times"`
	most := limits(-1, "8h", "14d")
	demoted := limitedBlue(most)
	demoted.Admins = map[string]bool{}
	demoted.Teams["blue"].Roles[keys["global"]] = people.TeamAdmin
	for name, c := range map[string]struct {
		role  string
		d     people.Directory
		body  string
		code  int
		wrote string // in the patch of the Namespace
		said  string
	}{
		"within":      {"admin", limitedBlue(most), times + `,"sleepAfter":"4h","deleteAfter":"7d"}`, 200, `"ploceus.dev/delete-after":"7d","ploceus.dev/sleep-after":"4h"`, "sleep after 4h"},
		"at the most": {"admin", limitedBlue(most), times + `,"sleepAfter":"8h","deleteAfter":"14d"}`, 200, `"ploceus.dev/sleep-after":"8h"`, ""},
		// A time that was typed isn't said to follow the policy.
		"sleep above":    {"admin", limitedBlue(most), times + `,"sleepAfter":"9h"}`, 409, "", "allows sleep after 8h and delete after 14d at most; a global admin"},
		"delete follows": {"admin", limitedBlue(limits(-1, "8h", "3d")), times + `,"sleepAfter":"1h"}`, 409, "", "delete after was left out, so it follows the policy, whose 7d is above"},
		"delete above":   {"admin", limitedBlue(most), times + `,"deleteAfter":"15d"}`, 409, "", "at most"},
		"never":          {"admin", limitedBlue(most), times + `,"sleepAfter":"never"}`, 409, "", "at most"},
		"never delete":   {"admin", limitedBlue(limits(-1, "8h", "")), times + `,"deleteAfter":"never"}`, 200, `"ploceus.dev/delete-after":"never"`, ""},
		// The policy of the cluster sleeps after 8h.
		"follows":         {"admin", limitedBlue(most), times + `}`, 200, `"ploceus.dev/delete-after":null,"ploceus.dev/sleep-after":null`, ""},
		"follows above":   {"admin", limitedBlue(limits(-1, "4h", "")), times + `}`, 409, "", "allows sleep after 4h at most; sleep after was left out, so it follows the policy, whose 8h is above the limit"},
		"keeps":           {"admin", limitedBlue(most), `{"action":"persist"}`, 409, "", "made persistent"},
		"lets go":         {"admin", limitedBlue(most), `{"action":"unpersist"}`, 200, `"` + kube.KeepLabel + `":null`, "persistent: false"},
		"no limit":        {"admin", limitedBlue(people.Limits{}), times + `,"sleepAfter":"never"}`, 200, `"ploceus.dev/sleep-after":"never"`, ""},
		"global above":    {"global", limitedBlue(most), times + `,"sleepAfter":"never"}`, 200, `"ploceus.dev/sleep-after":"never"`, ""},
		"global keeps":    {"global", limitedBlue(most), `{"action":"persist"}`, 200, `"` + kube.KeepLabel + `":"true"`, "persistent: true"},
		"global no more":  {"global", demoted, times + `,"sleepAfter":"9h"}`, 409, "", "at most"},
		"global kept not": {"global", demoted, `{"action":"persist"}`, 409, "", "made persistent"},
		"unreadable":      {"admin", limitedBlue(people.Limits{Unreadable: true}), times + `,"sleepAfter":"1h"}`, 409, "", "can't be read"},
		"the owner":       {"owner", limitedBlue(most), times + `,"sleepAfter":"1h"}`, 403, "", "decides when environment alpha sleeps"},
		"too short":       {"admin", limitedBlue(most), times + `,"sleepAfter":"1s"}`, 400, "", "at least 1m"},
	} {
		s, calls := timed(t, c.d, alphaNow(keys["owner"], "blue", ""))
		res := timesOf(s, c.role, c.body)
		made := calls()
		patched := strings.Contains(made, "patch namespace alpha")
		if res.Code != c.code || patched != (c.code == 200) || !strings.Contains(made, c.wrote) || !strings.Contains(res.Body.String(), c.said) ||
			patched && !strings.Contains(made, `"resourceVersion":"7"`) {
			t.Errorf("%s: %d %s, calls %s", name, res.Code, res.Body, made)
		}
		// Shorter times must count from now, or they delete at once.
		if patched && strings.Index(made, "patch configmap ploceus-activity") > strings.Index(made, "patch namespace alpha") {
			t.Errorf("%s: the times before the use: %s", name, made)
		}
	}
}

// Catches: a second save that overwrites the first, also one that came between reading and writing; times as they are
// refused; and a script that shows none refused.
func TestWhoSavesSecondIsTold(t *testing.T) {
	own := strings.Replace(alphaNow(keys["owner"], "blue", ""), `"annotations":{`, `"annotations":{"`+kube.SleepAnnotation+`":"2h",`, 1)
	for name, c := range map[string]struct {
		shown, meanwhile string
		code             int
	}{
		"as shown":       {`,"shown":{"sleepAfter":"2h"}`, "", 200},
		"others now":     {`,"shown":{}`, "", 409},
		"not compared":   {"", "", 200},
		"came in within": {`,"shown":{"sleepAfter":"2h"}`, strings.Replace(own, `:"2h"`, `:"3h"`, 1), 409},
	} {
		s, calls := timed(t, everybody(), own)
		if c.meanwhile != "" {
			put(t, "meanwhile", c.meanwhile)
		}
		res := timesOf(s, "admin", `{"action":"times","sleepAfter":"4h"`+c.shown+`}`)
		made := calls()
		if res.Code != c.code || strings.Count(made, "patch namespace alpha") != map[bool]int{true: 1}[c.code == 200 || c.meanwhile != ""] {
			t.Errorf("%s: %d %s, calls %s", name, res.Code, res.Body, made)
		}
	}
}

// Catches: a write over a change that came between, such as to another team, and one that isn't judged again.
func TestTimesAreDecidedAgainAfterAConflict(t *testing.T) {
	for team, want := range map[string]int{"blue": 200, "green": 404} {
		for _, body := range []string{`{"action":"times","sleepAfter":"4h"}`, `{"action":"persist"}`} {
			s, calls := timed(t, everybody(), alphaNow(keys["owner"], "blue", ""))
			put(t, "meanwhile", strings.Replace(alphaNow(keys["owner"], team, ""), `"resourceVersion":"7"`, `"resourceVersion":"8"`, 1))
			res := timesOf(s, "admin", body)
			if made := calls(); res.Code != want || strings.Contains(made, `"resourceVersion":"8"`) != (want == 200) {
				t.Errorf("%s %s: %d %s, calls %s", team, body, res.Code, res.Body, made)
			}
		}
	}
}

// Catches: a kept or a let go environment, or new times, that fail or delete early because the record of use is gone.
func TestWithoutARecordOfUseItIsMadeAnew(t *testing.T) {
	for _, body := range []string{`{"action":"times","sleepAfter":"4h"}`, `{"action":"persist"}`, `{"action":"unpersist"}`} {
		s, calls := timed(t, everybody(), alphaNow(keys["owner"], "blue", ""))
		put(t, "gone", "x")
		res := timesOf(s, "admin", body)
		if made := calls(); res.Code != 200 || !strings.Contains(made, "create configmap ploceus-activity") || !strings.Contains(made, "patch namespace alpha") {
			t.Errorf("%s: %d %s, calls %s", body, res.Code, res.Body, made)
		}
	}
}

// Catches: times written by the page of a laptop, which holds nobody to a limit.
func TestTimesAreSetOnTheServerOnly(t *testing.T) {
	calls := cluster(t)
	res := ask(&Service{Laptop: &laptop{}}, "POST", "/api/environments/alpha", `{"action":"times","sleepAfter":"4h"}`)
	if made := calls(); res.Code != 409 || strings.Contains(made, "patch") {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: an environment above the limit that isn't shown so, one within it that is, "Keep forever" offered to who is
// refused it, and taken from who isn't.
func TestTheListShowsWhoIsAboveTheLimit(t *testing.T) {
	item := func(name, annotations string, kept bool) string {
		n := env(name, "1", keys["owner"], "blue", "")
		n = strings.Replace(n, `"annotations":{`, `"annotations":{`+annotations, 1)
		if kept {
			n = strings.Replace(n, `"labels":{`, `"labels":{"`+kube.KeepLabel+`":"true",`, 1)
		}
		return n
	}
	list := item("fits", "", false) + "," + item("long", `"ploceus.dev/delete-after":"30d",`, false) + "," + item("forever", "", true)
	for role, noKeep := range map[string]bool{"admin": true, "global": false, "member": false} {
		world(t, `*"get -o json namespaces -l"*) echo '{"items":[`+list+`]}';;`)
		s, _ := populated()
		d := limitedBlue(limits(-1, "8h", "14d"))
		s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
		res := as(s, role, http.MethodGet, "/api/environments", "")
		var got []Listed
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
			t.Fatal(res.Code, res.Body, err)
		}
		above := map[string]string{}
		for _, e := range got {
			// Catches: a dialog of times filled with what is followed instead of what was given, or sent to who can't set them.
			want := Times{Policy: OwnTimes{"8h", "7d"}}
			if e.Name == "long" {
				want.Own.DeleteAfter = "30d"
			}
			if (e.Times != nil) != (role != "member") || e.Times != nil && *e.Times != want {
				t.Errorf("%s: %s: times %+v", role, e.Name, e.Times)
			}
			above[e.Name] = e.AboveLimit
			if e.NoKeep != noKeep {
				t.Errorf("%s: %s: noKeep %t", role, e.Name, e.NoKeep)
			}
		}
		if len(got) != 3 || above["fits"] != "" || !strings.Contains(above["long"], "deleted after 30d asleep, and its team allows 14d") ||
			!strings.Contains(above["forever"], "kept for ever") {
			t.Errorf("%s: %d %s", role, res.Code, res.Body)
		}
	}
}

// Catches: a new environment that sleeps or lives longer than its team may, one that gets times although the policy is
// within the limit, and one whose answer tells other times than it has.
func TestANewEnvironmentStartsWithinTheLimit(t *testing.T) {
	for entry, want := range map[string]struct{ sleep, asleep, said string }{
		`{"sleepAfter":"2h","deleteAfter":"1d"}`: {"2h", "1d", "sleep after 2h without use, delete after 1d asleep"},
		`{"sleepAfter":"2h"}`:                    {"2h", "", "sleep after 2h without use, delete after 7d asleep"},
		`{"sleepAfter":"9h","deleteAfter":"8d"}`: {"", "", "sleep after 8h without use, delete after 7d asleep"},
	} {
		_, made := making(t, limited("", entry))
		res := create(inBlue(), 20*time.Second)
		namespace := made()
		for key, text := range map[string]string{kube.SleepAnnotation: want.sleep, kube.DeleteAnnotation: want.asleep} {
			if strings.Contains(namespace, key+`: "`+text+`"`) != (text != "") || text == "" && strings.Contains(namespace, key) {
				t.Errorf("%s: %s in %s", entry, key, namespace)
			}
		}
		if res.Code != 200 || !strings.Contains(res.Body.String(), want.said) {
			t.Errorf("%s: %d %s", entry, res.Code, res.Body)
		}
	}
}
