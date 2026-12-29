package api

// Giving an environment to somebody: who may, to whom, from what, and the two writes.

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// servers is the case of a fake cluster in which the server has its binding.
const servers = `*"get -o json rolebinding ploceus-server"*) echo '{"kind":"RoleBinding","metadata":{"name":"ploceus-server"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"ploceus-server-environment"},"subjects":[{"kind":"ServiceAccount","name":"server","namespace":"ploceus-system"}]}';;`

// gift is a cluster of d where alpha is as given. Of the n-th write on its Namespace, a file fail<n> is the error that it
// gets, and a file alpha<n> is what alpha is afterwards, also when it failed. wrote gives the writes that came through.
func gift(t *testing.T, d people.Directory, alpha string) (s *Service, log *notes, wrote func() []string) {
	t.Helper()
	world(t,
		`*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"get -o json rolebinding ploceus-server"*) cat "$PLOCEUS_HOME/binding" 2>/dev/null || { echo 'Error from server (NotFound): rolebindings not found' >&2; exit 1; };;`,
		`*"get -o json namespace alpha"*) echo x >> "$PLOCEUS_HOME/reads"; if [ -e "$PLOCEUS_HOME/after" ] && [ "$(wc -l < "$PLOCEUS_HOME/reads")" -ge 2 ]; then cp "$PLOCEUS_HOME/after" "$PLOCEUS_HOME/people"; fi; cat "$PLOCEUS_HOME/alpha";;`,
		`*"get -o json configmap ploceus-activity"*) cat "$PLOCEUS_HOME/record" 2>/dev/null || echo '{}';;`,
		`*"patch configmap ploceus-activity"*) for last; do :; done; if [ -e "$PLOCEUS_HOME/untouchable" ]; then cat "$PLOCEUS_HOME/untouchable" >&2; exit 1; fi; printf '%s' "$last" > "$PLOCEUS_HOME/activity"; cat "$PLOCEUS_HOME/record" 2>/dev/null || echo '{}';;`,
		`*"patch namespace alpha"*) for last; do :; done; echo x >> "$PLOCEUS_HOME/tries"; n=$(wc -l < "$PLOCEUS_HOME/tries" | tr -d ' '); failed=0
			if [ -e "$PLOCEUS_HOME/fail$n" ]; then cat "$PLOCEUS_HOME/fail$n" >&2; failed=1; else printf '%s\n' "$last" >> "$PLOCEUS_HOME/patches"; fi
			if [ -e "$PLOCEUS_HOME/alpha$n" ]; then cp "$PLOCEUS_HOME/alpha$n" "$PLOCEUS_HOME/alpha"; fi; exit $failed;;`)
	_, mine, _ := strings.Cut(strings.TrimSuffix(servers, `';;`), `echo '`)
	put(t, "binding", mine)
	put(t, "alpha", alpha)
	put(t, "people", storedAs(t, d))
	s, _ = populated()
	s.People = &people.Cache{} // as the server reads them, under the lock too
	log = &notes{}
	s.Audit = log
	return s, log, func() []string {
		path := filepath.Join(os.Getenv("PLOCEUS_HOME"), "patches")
		raw, _ := os.ReadFile(path)
		_ = os.Remove(path)
		return strings.Fields(strings.ReplaceAll(string(raw), " ", "_"))
	}
}

func giveTo(s *Service, role, to, team string) *httptest.ResponseRecorder {
	return as(s, role, "POST", "/api/environments/alpha", `{"action":"give","confirm":"alpha","person":"`+keys[to]+`","login":"`+to+`","team":"`+team+`"}`)
}

// atVersion is alpha with another resourceVersion.
func atVersion(alpha, version string) string {
	return strings.Replace(alpha, `"resourceVersion":"7"`, `"resourceVersion":"`+version+`"`, 1)
}

// given says whether a write is the second one, whole, to member in blue on this resourceVersion.
func given(patch, version string) bool {
	for _, part := range []string{`"` + kube.PersonLabel + `":"` + keys["member"] + `"`, `"` + kube.TeamLabel + `":"blue"`, `"` + kube.OwnerLabel + `":"member"`,
		`"` + kube.SharedAnnotation + `":null`, `"resourceVersion":"` + version + `"`} {
		if !strings.Contains(patch, part) {
			return false
		}
	}
	return !strings.Contains(patch, kube.ClosedLabel)
}

// started says whether a write closes it for a clean-up and leaves whose it is.
func started(patch string) bool {
	return strings.Contains(patch, `"`+kube.ClosedLabel+`":"cleaning"`) && strings.Contains(patch, `"`+kube.CleanByNote+`":"global"`) &&
		!strings.Contains(patch, kube.PersonLabel) && !strings.Contains(patch, kube.TeamLabel)
}

// Catches: an environment of the new person that is open, or still shared, with what the old one left; a second write on
// what was read before the first; and one of the four fields forgotten.
func TestGivingClosesFirstAndThenNamesTheNewOwner(t *testing.T) {
	d := everybody()
	s, _, wrote := gift(t, d, closedAs("", keys["owner"]))
	put(t, "alpha1", atVersion(closedAs("cleaning", keys["owner"]), "8"))
	res, made := giveTo(s, "global", "member", "blue"), wrote()
	if res.Code != 200 || len(made) != 2 || !started(made[0]) || !given(made[1], "8") {
		t.Errorf("%d %s %q", res.Code, res.Body, made)
	}
}

// Catches: a write of the loop between the two that ends the giving, or is written over.
func TestGivingDecidesAgainAfterAWriteOfTheLoop(t *testing.T) {
	d := everybody()
	s, _, wrote := gift(t, d, closedAs("", keys["owner"]))
	put(t, "alpha1", atVersion(closedAs("cleaning", keys["owner"]), "8"))
	put(t, "fail2", "Error from server (Conflict): the object has been modified")
	put(t, "alpha2", atVersion(closedAs("cleaning", keys["owner"]), "9"))
	res, made := giveTo(s, "global", "member", "blue"), wrote()
	if res.Code != 200 || len(made) != 2 || !started(made[0]) || !given(made[1], "9") {
		t.Errorf("%d %s %q", res.Code, res.Body, made)
	}
}

// Catches: a failed first write that leaves half of it, or is told as if the environment were closed; a failed second
// one that isn't said, or with what only the cluster's admin may read; and one that giving again doesn't finish.
func TestAHalfGivenEnvironment(t *testing.T) {
	d := everybody()
	s, _, wrote := gift(t, d, closedAs("", keys["owner"]))
	put(t, "fail1", "error: the server is away")
	res, made := giveTo(s, "global", "member", "blue"), wrote()
	if res.Code == 200 || len(made) != 0 || strings.Contains(res.Body.String(), "closed") {
		t.Errorf("the first: %d %s %q", res.Code, res.Body, made)
	}
	put(t, "tries", "")
	put(t, "fail1", "")
	put(t, "alpha1", closedAs("cleaning", keys["owner"]))
	put(t, "fail2", "Error from server (Forbidden): secret-reason")
	res, made = giveTo(s, "global", "member", "blue"), wrote()
	if res.Code != 409 || len(made) != 1 || !started(made[0]) || !strings.Contains(res.Body.String(), "closed, and still of who had it") ||
		!strings.Contains(res.Body.String(), "give it again") || strings.Contains(res.Body.String(), "secret-reason") {
		t.Errorf("the second: %d %s %q", res.Code, res.Body, made)
	}
	put(t, "fail2", "")
	res, made = giveTo(s, "global", "member", "blue"), wrote()
	if res.Code != 200 || len(made) != 1 || !given(made[0], "7") {
		t.Errorf("again: %d %s %q", res.Code, res.Body, made)
	}
}

// Catches: a second write over what a cluster admin did between the two.
func TestAClusterAdminWhoClosesBetweenTheTwoKeepsIt(t *testing.T) {
	d := everybody()
	s, _, wrote := gift(t, d, closedAs("", keys["owner"]))
	put(t, "alpha1", closedAs("true", keys["owner"]))
	res, made := giveTo(s, "global", "member", "blue"), wrote()
	if res.Code != 409 || len(made) != 1 || !started(made[0]) || !strings.Contains(res.Body.String(), "was closed by a cluster admin") {
		t.Errorf("%d %s %q", res.Code, res.Body, made)
	}
}

// Catches: who could change it keeping admin in an environment that is closed, but still of who had it.
func TestAHalfGivenEnvironmentLosesItsBindingToo(t *testing.T) {
	s, _ := binding(t, everybody(), closedAs("", keys["owner"]))
	put(t, "alphaAfter", closedAs("cleaning", keys["owner"]))
	put(t, "bindings", bindingOf("owner"))
	// The first write closes it; from then on the fake takes no more.
	put(t, "once", "x")
	res := posted(t, s, "global", "/api/environments/alpha", `{"action":"give","confirm":"alpha","person":"`+keys["member"]+`","login":"member","team":"blue"}`)
	if made := madeBindings(); res.Code != 409 || !strings.Contains(made, "delete --raw") {
		t.Errorf("%d %s %q", res.Code, res.Body, made)
	}
}

// Catches: somebody who lost the right between the page and the write who still gives it away.
func TestWhoIsNoGlobalAdminAnyMoreGivesNothing(t *testing.T) {
	d := everybody()
	s, _, wrote := gift(t, d, closedAs("", keys["owner"]))
	demoted := everybody()
	delete(demoted.Admins, keys["global"])
	put(t, "after", storedAs(t, demoted))
	res, made := giveTo(s, "global", "member", "blue"), wrote()
	if res.Code == 200 || len(made) != 0 {
		t.Errorf("%d %s %q", res.Code, res.Body, made)
	}
}

// Catches: an environment of somebody who can't have it: who waits or is blocked, has no role in that team, a global
// admin without one, or in a team that is gone; and one for another account than the
// one that was picked from the list.
func TestToWhomItIsGiven(t *testing.T) {
	inBlue := func(name string) func(*people.Directory) {
		return func(d *people.Directory) { d.Teams["blue"].Roles[keys[name]] = people.Member }
	}
	for name, c := range map[string]struct {
		to, team string
		before   func(*people.Directory)
		written  [2]string // what is changed in the stored people, which storedAs can't say
		said     string
	}{
		"waiting":          {to: "eve", team: "blue", before: inBlue("eve"), said: "approved"},
		"blocked":          {to: "blocked", team: "blue", before: inBlue("blocked"), said: "approved"},
		"no role there":    {to: "outsider", team: "blue", said: "in team blue"},
		"a global admin":   {to: "global", team: "blue", said: "in team blue"},
		"a team is gone":   {to: "member", team: "red", said: "there is no team red"},
		"another account":  {to: "member", team: "blue", written: [2]string{`"login":"member"`, `"login":"renamed"`}, said: "is renamed now"},
		"theirs already":   {to: "owner", team: "blue", said: "is theirs in team blue already"},
		"their other team": {to: "owner", team: "green", before: func(d *people.Directory) { d.Teams["green"].Roles[keys["owner"]] = people.Member }},
		"of another team":  {to: "elsewhere", team: "green"},
	} {
		d := everybody()
		if c.before != nil {
			c.before(&d)
		}
		s, _, wrote := gift(t, d, closedAs("clean", keys["owner"]))
		if c.written[0] != "" {
			stored := storedAs(t, d)
			if !strings.Contains(stored, c.written[0]) {
				t.Fatal(name, "can't be changed:", stored)
			}
			put(t, "people", strings.Replace(stored, c.written[0], c.written[1], 1))
		}
		res, made := giveTo(s, "global", c.to, c.team), wrote()
		if (res.Code == 200) != (c.said == "") || (len(made) == 1) != (c.said == "") || !strings.Contains(res.Body.String(), c.said) {
			t.Errorf("%s: %d %s %q", name, res.Code, res.Body, made)
		}
	}
}

// Catches: an environment for somebody of a provider of before, whose role still stands in the team.
func TestSomebodyOfAProviderOfBeforeGetsNone(t *testing.T) {
	d := everybody()
	s, _, wrote := gift(t, d, closedAs("clean", keys["owner"]))
	old := people.Key("https://old.example", "102")
	stored := strings.Replace(storedAs(t, d), `"issuer":"`+issuer+`","login":"member"`, `"issuer":"https://old.example","login":"member"`, 1)
	stored = strings.ReplaceAll(stored, keys["member"], old)
	put(t, "people", stored)
	read, err := people.Read(kube.Cluster{})
	if err != nil || read.Teams["blue"].Roles[old] == "" {
		t.Fatal("they have no role there:", err, stored)
	}
	res := as(s, "global", "POST", "/api/environments/alpha", `{"action":"give","confirm":"alpha","person":"`+old+`","login":"member","team":"blue"}`)
	if made := wrote(); res.Code == 200 || len(made) != 0 || !strings.Contains(res.Body.String(), "approved") {
		t.Errorf("%d %s %q", res.Code, res.Body, made)
	}
}

// Catches: an environment that can't be given although it should be, or one that is given although it isn't one, is
// going away, was closed by a cluster admin or can't be cleaned up; and a second clean-up of one that runs.
func TestWhatCanBeGiven(t *testing.T) {
	open := closedAs("", keys["owner"])
	without := func(alpha string, labels ...string) string {
		for _, label := range labels {
			alpha = strings.Replace(alpha, `"`+label+`":`, `"was":`, 1)
		}
		return alpha
	}
	foreign := `{"kind":"RoleBinding","metadata":{"name":"ploceus-server"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"view"}}`
	for name, c := range map[string]struct {
		alpha, binding string // binding: the server's own, when empty
		writes         int
		said           string
	}{
		"without a person":  {without(open, kube.PersonLabel, kube.TeamLabel), "", 2, ""},
		"clean":             {closedAs("clean", keys["owner"]), "", 1, "open it"},
		"being cleaned up":  {closedAs("cleaning", keys["owner"]), "", 1, ""},
		"almost clean":      {closedAs("settling", keys["owner"]), "", 1, ""},
		"closed by hand":    {closedAs("true", keys["owner"]), "", 0, "was closed by a cluster admin"},
		"being deleted":     {strings.Replace(open, `"uid"`, `"deletionTimestamp":"2026-01-01T00:00:00Z","uid"`, 1), "", 0, "is being deleted"},
		"no environment":    {without(open, kube.EnvLabel), "", 0, "there is no environment"},
		"no binding":        {open, "none", 0, "create rolebinding ploceus-server"},
		"a foreign binding": {open, foreign, 0, "delete rolebinding ploceus-server"},
	} {
		d := everybody()
		s, _, wrote := gift(t, d, c.alpha)
		if c.binding == "none" {
			put(t, "binding", "")
		} else if c.binding != "" {
			put(t, "binding", c.binding)
		}
		put(t, "alpha1", closedAs("cleaning", keys["owner"]))
		res, made := giveTo(s, "global", "member", "blue"), wrote()
		if (res.Code == 200) != (c.writes > 0) || len(made) != c.writes || !strings.Contains(res.Body.String(), c.said) {
			t.Errorf("%s: %d %s %q", name, res.Code, res.Body, made)
		}
		if c.writes == 1 && len(made) == 1 && !given(made[0], "7") {
			t.Errorf("%s: %q", name, made)
		}
	}
}

// Catches: an entry under the team that it goes to, whose people would read what was done before, or one that doesn't
// say to whom it went.
func TestTheEntryOfGivingIsOfTheTeamThatHadIt(t *testing.T) {
	d := everybody()
	s, log, _ := gift(t, d, closedAs("clean", keys["owner"]))
	res := giveTo(s, "global", "elsewhere", "green")
	want := audit.Entry{Who: "global", ID: keys["global"], Checked: true, Action: "give", Env: "alpha", Team: "blue", What: "elsewhere",
		Detail: keys["elsewhere"] + " to team green", Outcome: "done"}
	if res.Code != 200 || !slices.Equal(log.entries, []audit.Entry{want}) {
		t.Errorf("%d %s %+v", res.Code, res.Body, log.entries)
	}
}

// Catches: an environment given without its name typed, or text of anybody's choosing taken for a person or a team and
// written down.
func TestGivingChecksWhatItIsSent(t *testing.T) {
	d := everybody()
	for name, c := range map[string]struct{ confirm, person, team string }{
		"another name": {"beta", keys["member"], "blue"},
		"no key":       {"alpha", "somebody", "blue"},
		"no team name": {"alpha", keys["member"], "No Team"},
	} {
		s, log, wrote := gift(t, d, closedAs("clean", keys["owner"]))
		res := as(s, "global", "POST", "/api/environments/alpha", `{"action":"give","confirm":"`+c.confirm+`","person":"`+c.person+`","login":"member","team":"`+c.team+`"}`)
		if made := wrote(); res.Code != 400 || len(made) != 0 || len(log.entries) != 0 {
			t.Errorf("%s: %d %s %q %+v", name, res.Code, res.Body, made, log.entries)
		}
	}
}

// Catches: a refusal written down under the team that it would have gone to, whose people would read who tried.
func TestARefusedGivingIsOfTheTeamThatHasIt(t *testing.T) {
	d := everybody()
	s, log, _ := gift(t, d, closedAs("", keys["owner"]))
	res := giveTo(s, "admin", "elsewhere", "green")
	if res.Code != 403 || len(log.entries) != 1 || log.entries[0].Team != "blue" || log.entries[0].Outcome != "refused" {
		t.Errorf("%d %s %+v", res.Code, res.Body, log.entries)
	}
}

// Catches: a deletion that was announced while it was clean, which takes the volumes before the new owner opens it; and
// a write of the new person although calling it off failed. A record that the loop is replacing holds nothing up.
func TestGivingACleanOneCallsOffAnAnnouncedDeletion(t *testing.T) {
	d := everybody()
	for name, c := range map[string]struct {
		said          string
		code, written int
	}{
		"called off":    {"", 200, 1},
		"not writable":  {"error: the server is away", 409, 0},
		"being renewed": {`Error from server (NotFound): configmaps "ploceus-activity" not found`, 200, 1},
	} {
		s, _, wrote := gift(t, d, closedAs("clean", keys["owner"]))
		if c.said != "" {
			put(t, "untouchable", c.said)
		}
		res, made := giveTo(s, "global", "member", "blue"), wrote()
		touched, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "activity"))
		if res.Code != c.code || len(made) != c.written || c.said == "" && !strings.Contains(string(touched), `"delete-at":null`) {
			t.Errorf("%s: %d %s %q %s", name, res.Code, res.Body, made, touched)
		}
	}
}

// Catches: the new owner who may not open what is clean, or who had it before who still may.
func TestAfterGivingTheNewOwnerOpensIt(t *testing.T) {
	d := everybody()
	d.Teams["green"].Roles[keys["elsewhere"]] = people.Member
	gone := strings.Replace(closedAs("clean", keys["elsewhere"]), `"`+kube.TeamLabel+`":"blue"`, `"`+kube.TeamLabel+`":"green"`, 1)
	for role, may := range map[string]bool{"elsewhere": true, "owner": false, "admin": false} {
		s, _, wrote := gift(t, d, gone)
		res, made := opening(s, role), wrote()
		if (res.Code == 200) != may || (len(made) == 1) != may {
			t.Errorf("%s: %d %s %q", role, res.Code, res.Body, made)
		}
	}
}

// Catches: "Extend", "Persistent", new times or giving it away accepted or half done in an environment that the janitor
// claimed, and said without the status or the words that tell what to do.
func TestWhoComesTooLateIsTold(t *testing.T) {
	const gone = "environment alpha is being deleted; make a new one once it is gone"
	for name, c := range map[string]struct{ namespace, body string }{
		"extend":      {"", `{"action":"extend"}`},
		"persist":     {"", `{"action":"persist"}`},
		"times":       {"", `{"action":"times","sleepAfter":"1h","deleteAfter":"2h"}`},
		"give":        {"", `{"action":"give","confirm":"alpha","person":"` + keys["member"] + `","login":"member","team":"blue"}`},
		"give, begun": {kube.Cleaning, `{"action":"give","confirm":"alpha","person":"` + keys["member"] + `","login":"member","team":"blue"}`},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, wrote := gift(t, everybody(), closedAs(c.namespace, keys["owner"]))
			put(t, "record", `{"data":{"last":"2030-01-01T00:00:00Z","deleting":"`+kube.Now()+`"}}`)
			res := as(s, "global", "POST", "/api/environments/alpha", c.body)
			if made := wrote(); res.Code != 409 || !strings.Contains(res.Body.String(), gone) || len(made) != 0 {
				t.Errorf("%d %s %q", res.Code, res.Body, made)
			}
		})
	}
}
