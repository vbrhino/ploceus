package people

import (
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// holding is what holds for team blue with these entries of its own and these values of the chart.
func holding(t *testing.T, entries, values map[string]string, broken string) (Limits, Directory) {
	t.Helper()
	c := teams(Approved, map[string]string{"2": TeamAdmin})
	for name, text := range entries {
		c.Objects["team-blue"].Data[name] = text
	}
	c.Values, c.Broken = values, broken
	k, _, _ := fake(t, c)
	d, err := Read(k)
	if err != nil {
		t.Fatal("nobody could sign in:", err)
	}
	return d.Teams["blue"].Limits, d
}

// told is limits in words: a number of nil is left out, so that 0 reads as 0.
func told(l Limits) string {
	var said []string
	if l.Environments != nil {
		said = append(said, "env "+strconv.Itoa(*l.Environments))
	}
	if l.MemoryGi != nil {
		said = append(said, "mem "+strconv.Itoa(*l.MemoryGi))
	}
	if l.SleepAfter != "" || l.DeleteAfter != "" {
		said = append(said, "times "+l.SleepAfter+"/"+l.DeleteAfter)
	}
	if len(l.FromValues) > 0 {
		said = append(said, "values "+strings.Join(l.FromValues, " "))
	}
	if len(l.NoLimit) > 0 {
		said = append(said, "none "+strings.Join(l.NoLimit, " "))
	}
	if l.Unreadable {
		said = append(said, "unreadable")
	}
	return strings.Join(said, ", ")
}

var given = map[string]string{"team-environments": "5", "team-memory-gi": "16", "team-sleep-after": "12h", "team-delete-after": "14d"}

// Catches: the order own, none, standard, none broken for one limit; the two times taken apart, so that a delete after
// stands without its sleep after; "none" winning over a number; 0 read as absent; and a name of a later version that
// breaks the entry.
func TestTheStandardHoldsWhereATeamDecidesNothing(t *testing.T) {
	const all = "values environments memoryGi sleepAfter deleteAfter"
	for name, c := range map[string]struct {
		limits, none string
		values       map[string]string
		want         string
	}{
		"nothing of its own":          {"", "", given, "env 5, mem 16, times 12h/14d, " + all},
		"own numbers":                 {`{"environments":2,"memoryGi":8}`, "", given, "env 2, mem 8, times 12h/14d, values sleepAfter deleteAfter"},
		"own 0":                       {`{"environments":0}`, "", given, "env 0, mem 16, times 12h/14d, values memoryGi sleepAfter deleteAfter"},
		"only its own sleep after":    {`{"sleepAfter":"2h"}`, "", given, "env 5, mem 16, times 2h/, values environments memoryGi"},
		"both times of its own":       {`{"sleepAfter":"2h","deleteAfter":"1d"}`, "", given, "env 5, mem 16, times 2h/1d, values environments memoryGi"},
		"none of anything":            {"", "environments, memoryGi,sleepAfter", given, "none environments memoryGi sleepAfter"},
		"none of one":                 {"", "memoryGi", given, "env 5, times 12h/14d, values environments sleepAfter deleteAfter, none memoryGi"},
		"a number wins over none":     {`{"environments":3,"sleepAfter":"1h"}`, "environments,sleepAfter", given, "env 3, mem 16, times 1h/, values memoryGi"},
		"a name that isn't known":     {"", "cpu,deleteAfter,memoryGi", given, "env 5, times 12h/14d, values environments sleepAfter deleteAfter, none memoryGi"},
		"0 as the standard":           {"", "", map[string]string{"team-environments": "0"}, "env 0, values environments"},
		"a sleep after alone":         {"", "", map[string]string{"team-sleep-after": "12h"}, "times 12h/, values sleepAfter"},
		"no object":                   {"", "", nil, ""},
		"none without any standard":   {"", "memoryGi", nil, "none memoryGi"},
		"keys that aren't of a limit": {"", "", map[string]string{"sleep-after": "1h", "team-cpu": "2"}, ""},
	} {
		entries := map[string]string{}
		if c.limits != "" {
			entries["limits"] = c.limits
		}
		if c.none != "" {
			entries["no-limit"] = c.none
		}
		got, d := holding(t, entries, c.values, "")
		if told(got) != c.want || len(d.Problems) != 0 {
			t.Errorf("%s: %q, %q", name, told(got), d.Problems)
		}
	}
}

// Catches: a standard that is wrong or unread taken for none, or for one that can't be; one wrong limit making the
// others wrong; a team that decides it all touched; the problem said per team; and what a team set itself lost with it,
// which a save would then wipe.
func TestAStandardThatCantBeUsed(t *testing.T) {
	with := func(key, value string) map[string]string {
		m := maps.Clone(given)
		m[key] = value
		return m
	}
	for name, c := range map[string]struct {
		limits, none string
		values       map[string]string
		want, why    string
		problems     int
	}{
		"wrong":                                 {"", "", with("team-environments", "1001"), "mem 16, times 12h/14d, values memoryGi sleepAfter deleteAfter, unreadable", "teamLimits.environments in the values of the chart: a team can have 0 to 1000 environments; correct it there and upgrade", 1},
		"no number":                             {"", "", with("team-memory-gi", ""), "env 5, times 12h/14d, values environments sleepAfter deleteAfter, unreadable", "teamLimits.memoryGi", 1},
		"too little memory":                     {"", "", with("team-memory-gi", "3"), "env 5, times 12h/14d, values environments sleepAfter deleteAfter, unreadable", "4 to 1000Gi", 1},
		"never":                                 {"", "", with("team-sleep-after", "never"), "env 5, mem 16, values environments memoryGi, unreadable", "teamLimits.sleepAfter", 1},
		"an empty sleep":                        {"", "", map[string]string{"team-sleep-after": ""}, "unreadable", "teamLimits.sleepAfter", 1},
		"a wrong delete":                        {"", "", with("team-delete-after", "1m"), "env 5, mem 16, values environments memoryGi, unreadable", "teamLimits.deleteAfter", 1},
		"a delete alone":                        {"", "", map[string]string{"team-delete-after": "14d"}, "unreadable", "needs one on sleep after", 1},
		"an empty delete":                       {"", "", map[string]string{"team-delete-after": ""}, "unreadable", "teamLimits.deleteAfter", 1},
		"none beside limits that can't be read": {`x`, "memoryGi", given, "none memoryGi, unreadable", "", 1},
		"decided by the team":                   {`{"environments":2}`, "", with("team-environments", "x"), "env 2, mem 16, times 12h/14d, values memoryGi sleepAfter deleteAfter", "", 1},
		"none of the wrong one":                 {"", "environments", with("team-environments", "x"), "mem 16, times 12h/14d, values memoryGi sleepAfter deleteAfter, none environments", "", 1},
		"own beside a wrong one":                {`{"environments":2}`, "sleepAfter", with("team-memory-gi", "x"), "env 2, none sleepAfter, unreadable", "teamLimits.memoryGi", 1},
	} {
		entries := map[string]string{}
		if c.limits != "" {
			entries["limits"] = c.limits
		}
		if c.none != "" {
			entries["no-limit"] = c.none
		}
		got, d := holding(t, entries, c.values, "")
		if told(got) != c.want || !strings.Contains(got.Why, c.why) || (got.Why == "") != (c.why == "") || len(d.Problems) != c.problems {
			t.Errorf("%s: %q %q %q", name, told(got), got.Why, d.Problems)
		}
	}
}

// Catches: no answer read as "the values give nothing", which takes the memory limit off every quota; a read that fails
// with it, so that nobody is blocked; the details of the call shown to who asks; and a team that decides it all held up.
func TestAStandardThatGivesNoAnswer(t *testing.T) {
	got, d := holding(t, nil, given, "values")
	if told(got) != "unreadable" || got.Why != unanswered || strings.Contains(got.Why, "MARK") || len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "MARK") {
		t.Errorf("%q %q %q", told(got), got.Why, d.Problems)
	}
	got, _ = holding(t, map[string]string{"limits": `{"environments":2,"memoryGi":8,"sleepAfter":"1h"}`}, given, "values")
	if told(got) != "env 2, mem 8, times 1h/" {
		t.Error("decides it all:", told(got))
	}
	got, _ = holding(t, map[string]string{"no-limit": "environments,memoryGi,sleepAfter"}, given, "values")
	if got.Unreadable {
		t.Error("wants none of it:", told(got))
	}
	bob := Key(GitHub, "2")
	c := teams(Approved, map[string]string{"2": Member})
	c.Broken = "values"
	k, state, _ := fake(t, c)
	change := TeamChange{Action: Drop, Team: "blue", Key: bob, Login: "n2", By: Key(GitHub, "1001"), Issuer: GitHub}
	if err := ChangeTeam(t.Context(), k, change, now); err != nil || state().Writes != 1 {
		t.Error("nobody can be taken out of a team:", err)
	}
	if token, err := NewSession(t.Context(), k, GitHub, "1001", "n1", false, now); err != nil || token == "" {
		t.Error("nobody can sign in:", err)
	}
}

// Catches: an entry written that a version before refuses, a standard written as the team's own, an entry left behind
// when a team goes back to the standard, and a change over a standard that changed since it was looked at.
func TestWhatIsWrittenBesideAStandard(t *testing.T) {
	alice := Key(GitHub, "1001")
	shownStandard := Limits{Environments: number(5), MemoryGi: number(16), SleepAfter: "12h", DeleteAfter: "14d",
		FromValues: []string{"deleteAfter", "environments", "memoryGi", "sleepAfter"}} // in any order
	earlier := shownStandard
	earlier.MemoryGi = number(8)
	for name, c := range map[string]struct {
		limits, none  string // the entries before
		set, shown    Limits
		entry, noLine string // the entries after; entry without by and at
		writes        int
		want          string
	}{
		"only none":                  {"", "", Limits{NoLimit: []string{"memoryGi", "environments"}}, shownStandard, "", "environments,memoryGi", 1, ""},
		"both":                       {"", "", Limits{Environments: number(2), NoLimit: []string{"sleepAfter"}}, shownStandard, `"environments":2`, "sleepAfter", 1, ""},
		"back to standard":           {`{"environments":2}`, "memoryGi", Limits{}, Limits{Environments: number(2), SleepAfter: "12h", DeleteAfter: "14d", FromValues: []string{"sleepAfter", "deleteAfter"}, NoLimit: []string{"memoryGi"}}, "", "", 1, ""},
		"nothing changed":            {"", "", Limits{}, shownStandard, "", "", 0, ""},
		"a new standard":             {"", "", Limits{Environments: number(2)}, earlier, "", "", 0, "changed meanwhile"},
		"shown without the standard": {"", "", Limits{Environments: number(2)}, Limits{}, "", "", 0, "changed meanwhile"},
		// The same numbers, set on the team and from the values, aren't the same limits.
		"shown as its own":               {"", "", Limits{}, Limits{Environments: number(5), MemoryGi: number(16), SleepAfter: "12h", DeleteAfter: "14d"}, "", "", 0, "changed meanwhile"},
		"shown without none":             {"", "memoryGi", Limits{}, Limits{Environments: number(5), SleepAfter: "12h", DeleteAfter: "14d", FromValues: []string{"environments", "sleepAfter", "deleteAfter"}}, "", "memoryGi", 0, "changed meanwhile"},
		"none kept over a broken one":    {`x`, "memoryGi", Limits{Environments: number(2), NoLimit: []string{"memoryGi"}}, Limits{Unreadable: true, NoLimit: []string{"memoryGi"}}, `"environments":2`, "memoryGi", 1, ""},
		"none dropped over a broken one": {`x`, "memoryGi", Limits{Environments: number(2)}, Limits{Unreadable: true, NoLimit: []string{"memoryGi"}}, `"environments":2`, "", 1, ""},
		"a broken one without none":      {`x`, "", Limits{Environments: number(2)}, Limits{Unreadable: true}, `"environments":2`, "", 1, ""},
		"an unknown name":                {"", "", Limits{NoLimit: []string{"deleteAfter"}}, shownStandard, "", "", 0, "noLimit takes"},
		"none and a value":               {"", "", Limits{MemoryGi: number(8), NoLimit: []string{"memoryGi"}}, shownStandard, "", "", 0, "one of the two"},
	} {
		in := teams(Approved, map[string]string{"2": TeamAdmin})
		for key, text := range map[string]string{"limits": c.limits, "no-limit": c.none} {
			if text != "" {
				in.Objects["team-blue"].Data[key] = text
			}
		}
		in.Values = given
		k, state, _ := fake(t, in)
		err := ChangeTeam(t.Context(), k, TeamChange{Action: Limit, Team: "blue", By: alice, Issuer: GitHub, Limits: c.set, Shown: c.shown}, now)
		data := state().Objects["team-blue"].Data
		entry, hasEntry := data["limits"]
		none, hasNone := data["no-limit"]
		wanted := entry
		if c.entry != "" {
			wanted = `{"at":"` + now.UTC().Format("2006-01-02T15:04:05Z07:00") + `","by":"` + alice + `",` + c.entry + `}`
		}
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) || state().Writes != c.writes ||
			hasEntry != (c.entry != "") || entry != wanted || hasNone != (c.noLine != "") || none != c.noLine {
			t.Errorf("%s: %v, %q %q, %d writes", name, err, entry, none, state().Writes)
		}
	}
}

// Catches: the standard of the directory holding what can't be used.
func TestTheStandardOfTheDirectory(t *testing.T) {
	_, d := holding(t, nil, map[string]string{"team-environments": "0", "team-memory-gi": "x"}, "")
	if told(d.Standard) != "env 0" {
		t.Error(told(d.Standard))
	}
}

func number(n int) *int { return &n }

// Catches: a call that failed and is said nowhere on the server, or at every read of every two seconds.
func TestTheServerSaysOnceWhyTheStandardCantBeRead(t *testing.T) {
	c := teams(Approved, nil)
	c.Broken = "values"
	k, _, _ := fake(t, c)
	out := filepath.Join(t.TempDir(), "out")
	file, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	t.Cleanup(func() { os.Stderr = was })
	os.Stderr = file
	cache := &Cache{K: k}
	for range 2 {
		cache.drop()
		if _, err := cache.Read(); err != nil {
			t.Error(err)
		}
	}
	os.Stderr = was
	said, err := os.ReadFile(out)
	if err != nil || strings.Count(string(said), "MARK: no values") != 1 {
		t.Errorf("%v: %q", err, said)
	}
}
