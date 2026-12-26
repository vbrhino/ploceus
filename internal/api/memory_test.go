package api

// The memory of the environments of a team: written when one is made or opened, and shown when one is above it.

import (
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

const quotaRead = `*"get -o json resourcequota ceiling"*) echo '{"metadata":{"resourceVersion":"7"},"spec":{"hard":{}}}';;`

func memoryBlue(gi int, sleepAfter string) people.Directory {
	l := limits(-1, sleepAfter, "")
	l.MemoryGi = &gi
	return limitedBlue(l)
}

func keeping(s *Service, d people.Directory) *Service {
	s.People = &people.Cache{K: s.People.K, Load: func() (people.Directory, error) { return d, nil }}
	return s
}

// Catches: a new environment that has no limit until the loop comes by, and can be filled until then; and one that isn't
// made because the quota couldn't be written.
func TestANewEnvironmentGetsTheMemoryOfItsTeam(t *testing.T) {
	for name, patch := range map[string]string{"written": "", "refused": `*"patch resourcequota ceiling"*) exit 1;;`} {
		calls, _ := making(t, limited("", `{"memoryGi":16}`), quotaRead, patch)
		gi := 16
		s := with(func(d *people.Directory) {
			d.Teams = map[string]people.Team{"blue": {Limits: people.Limits{MemoryGi: &gi}}}
		}, &notes{})
		res := create(s, 20*time.Second)
		if made := calls(); res.Code != 200 || !strings.Contains(made, `-n beta patch resourcequota ceiling`) || !strings.Contains(made, `"limits.memory":"16Gi"`) {
			t.Errorf("%s: %d %s, calls %s", name, res.Code, res.Body, made)
		}
	}
}

// Catches: an environment that is opened without the limit, or gets it only after it can be filled again.
func TestAnOpenedEnvironmentGetsTheMemoryFirst(t *testing.T) {
	d := memoryBlue(16, "")
	s, _ := cleaning(t, d, closedAs("clean", keys["owner"]))
	// What "cleaning" answers for the rest, with a quota that is there.
	calls := world(t, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"apply -f -"*) cat >/dev/null;;`, quotaRead)
	put(t, "people", storedAs(t, d))
	put(t, "alpha", closedAs("clean", keys["owner"]))
	res := opening(keeping(s, d), "owner")
	made := calls()
	written, opened := strings.Index(made, "patch resourcequota ceiling"), strings.Index(made, `"ploceus.dev/closed":null`)
	if res.Code != 200 || written < 0 || opened < written {
		t.Errorf("%d %s, calls %s", res.Code, res.Body, made)
	}
}

// Catches: who is above the limit not shown, or over one reason only; an environment shown as above by a quota that
// counts nothing; the quotas asked per environment, or where no team has a limit; and a list of environments that fails
// with them.
func TestTheListShowsWhoIsAboveTheMemory(t *testing.T) {
	used := func(text string) string {
		return `*"get -o json resourcequotas --all-namespaces"*) echo '{"items":[{"metadata":{"namespace":"alpha"},"status":{"used":{"limits.memory":"` + text + `"}}},{"metadata":{"namespace":"beta"},"status":{"used":{}}}]}';;`
	}
	const says = `its containers have memory limits of 20.1Gi together, and its team allows 16Gi at most`
	for name, c := range map[string]struct {
		d     people.Directory
		list  string
		above string
		count int // environments that are above
		asks  int
	}{
		"above":            {memoryBlue(16, ""), used("20500Mi"), `"aboveLimit":"` + says + `"`, 1, 1},
		"at the limit":     {memoryBlue(16, ""), used("16Gi"), "", 0, 1},
		"and in its times": {memoryBlue(16, "1h"), used("20500Mi"), `"aboveLimit":"it sleeps after 8h, and its team allows 1h at most; ` + says + `"`, 2, 1},
		"no limit":         {limitedBlue(people.Limits{}), used("20500Mi"), "", 0, 0},
		"no list":          {memoryBlue(16, ""), `*"get -o json resourcequotas"*) exit 1;;`, "", 0, 1},
	} {
		alpha := strings.Replace(alphaNow(keys["owner"], "blue", ""), `"annotations":{`, `"annotations":{"ploceus.dev/sleep-after":"8h",`, 1)
		calls := world(t, c.list)
		put(t, "alpha", alpha)
		put(t, "beta", env("beta", "5678abcd-0000", keys["member"], "blue", ""))
		s, _ := populated()
		res := as(keeping(s, c.d), "global", "GET", "/api/environments", "")
		body := res.Body.String()
		if res.Code != 200 || !strings.Contains(body, `"name":"alpha"`) || strings.Count(body, `"aboveLimit"`) != c.count ||
			!strings.Contains(body, c.above) {
			t.Errorf("%s: %d %s", name, res.Code, body)
		}
		if made := calls(); strings.Count(made, "get -o json resourcequotas") != c.asks {
			t.Errorf("%s: calls %s", name, made)
		}
	}
}

// Catches: memory told where the team of an environment has no limit on it, what isn't known told as none or none as
// unknown, rounding down to the limit, and a list of memory that fails taking the list of environments with it.
func TestTheListTellsTheMemoryOfATeamWithALimit(t *testing.T) {
	used := func(beta string) string {
		return `*"get -o json resourcequotas --all-namespaces"*) echo '{"items":[{"metadata":{"namespace":"alpha"},"status":{"used":{"limits.memory":"16385Mi"}}},{"metadata":{"namespace":"beta"},"status":{"used":{` + beta + `}}}]}';;`
	}
	for name, c := range map[string]struct {
		d         people.Directory
		list      string
		team      string // of beta
		told      []string
		memoryGis int
	}{
		"both":              {memoryBlue(16, ""), used(`"limits.memory":"0"`), "blue", []string{`"memoryGi":16.1`, `"memoryGi":0`}, 2},
		"one unknown":       {memoryBlue(16, ""), used(""), "blue", []string{`"memoryGi":16.1`}, 1},
		"one without":       {memoryBlue(16, ""), used(`"limits.memory":"1Gi"`), "green", []string{`"memoryGi":16.1`}, 1},
		"no limit":          {limitedBlue(people.Limits{}), used(`"limits.memory":"1Gi"`), "blue", nil, 0},
		"a list that fails": {memoryBlue(16, ""), `*"get -o json resourcequotas"*) exit 1;;`, "blue", nil, 0},
	} {
		world(t, c.list)
		put(t, "alpha", alphaNow(keys["owner"], "blue", ""))
		put(t, "beta", env("beta", "5678abcd-0000", keys["member"], c.team, ""))
		s, _ := populated()
		res := as(keeping(s, c.d), "global", "GET", "/api/environments", "")
		body := res.Body.String()
		if res.Code != 200 || !strings.Contains(body, `"name":"alpha"`) || !strings.Contains(body, `"name":"beta"`) || strings.Count(body, `"memoryGi"`) != c.memoryGis {
			t.Errorf("%s: %d %s", name, res.Code, body)
		}
		for _, want := range c.told {
			if !strings.Contains(body, want) {
				t.Errorf("%s: no %s in %s", name, want, body)
			}
		}
	}
}

// Catches: the settings and the people read again for every environment of a list.
func TestAListReadsWhatItComparesWithOnce(t *testing.T) {
	asked := func(beta string) (times int) {
		world(t)
		put(t, "beta", env("beta", "5678abcd-0000", keys["member"], beta, ""))
		s, _ := populated()
		settings := s.Login
		s.Login = func() (login.Settings, error) { times++; return settings() }
		if res := as(s, "global", "GET", "/api/environments", ""); res.Code != 200 {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
		return times
	}
	if one, two := asked(""), asked("blue"); one != two {
		t.Errorf("%d reads with one environment of a team, %d with two", one, two)
	}
}
