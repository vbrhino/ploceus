package catalog

// What a team chose for itself in place of the organisations of the values.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/people"
)

func chose(repositories ...string) people.Choice { return people.Choice{Repositories: repositories} }

// gets is what one team may deploy, a short text each.
func gets(entries []Entry, team, web string) string {
	var its []Entry
	for _, e := range entries {
		if e.Allows(team) {
			e.Teams = []string{team} // which others get it is another check
			its = append(its, e)
		}
	}
	got := given(its, web)
	for i := range got {
		got[i] = strings.Replace(got[i], " main "+team, "", 1)
	}
	return strings.Join(got, "; ")
}

// Catches: the default beside what a team chose, a repository that was not chosen, a choice of blue that reaches green,
// a name that two of them have taken from the first, and a choice that can't be read followed by the default.
func TestWhatATeamGets(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["example"] = []map[string]any{public("example", "shop"), public("example", "docs")}
	g.repos["other"] = []map[string]any{public("other", "shop"), public("other", "Web")}
	data := g.values("example")
	const same = " ! /example/shop and /other/shop have the same name here; a cluster admin gives one of them another name in ploceus-catalog, or an admin of the team chooses only one"
	for name, c := range map[string]struct {
		blue people.Choice
		want string
	}{
		"nothing":               {people.Choice{}, "docs /example/docs; shop /example/shop"},
		"another":               {chose("other"), "shop /other/shop; web /other/Web"},
		"one repository":        {chose("example/SHOP"), "shop /example/shop"},
		"another spelling":      {chose("Example/shop", "other/WEB"), "shop /example/shop; web /other/Web"},
		"one that is not there": {chose("example/gone"), ""},
		"both with a shop":      {chose("example", "other"), "docs /example/docs; shop /example/shop main blue" + same + "; shop /other/shop main blue" + same + "; web /other/Web"},
		"both, one solved":      {chose("example", "other/web"), "docs /example/docs; shop /example/shop; web /other/Web"},
		"can't be read":         {people.Choice{Unreadable: true}, ""},
	} {
		o, _ := start()
		teams := map[string]people.Choice{"blue": c.blue, "green": {}}
		step(o, data, 0)
		for range 4 {
			o.Step(t.Context(), data, teams)
		}
		entries, unread := o.With(nil, data, teams)
		got := gets(entries, "blue", g.url)
		if name == "both with a shop" {
			got = strings.ReplaceAll(got, "shop /example/shop ! ", "shop /example/shop main blue ! ")
			got = strings.ReplaceAll(got, "shop /other/shop ! ", "shop /other/shop main blue ! ")
		}
		if got != c.want {
			t.Errorf("%s: %q", name, got)
		}
		if green := gets(entries, "green", g.url); green != "docs /example/docs; shop /example/shop" || unread.Of("green") != nil {
			t.Errorf("%s, green: %q %v", name, green, unread.Of("green"))
		}
		if err := unread.Of("blue"); (err != nil) != c.blue.Unreadable {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Catches: [all] on what one team does not get, a team of the name "all" that reads as every team, and an entry of
// ploceus-catalog that stops deciding about its repository for a team that chose it.
func TestWhichTeamsAnEntryNames(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["example"] = []map[string]any{public("example", "shop")}
	g.repos["other"] = []map[string]any{public("other", "web")}
	data := g.values("example")
	teams := map[string]people.Choice{"all": {}, "blue": chose("other"), "green": {}, "red": chose("example")}
	o, _ := start()
	for range 3 {
		o.Step(t.Context(), data, teams)
	}
	entries, _ := o.With(nil, data, teams)
	if got, want := given(entries, g.url), []string{"shop /example/shop main green,red", "web /other/web main blue"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	entries, _ = o.With([]Entry{entry("front", g.url+"/other/web", "green")}, data, teams)
	if got := gets(entries, "blue", g.url); got != "" {
		t.Error("blue chose what ploceus-catalog gives to green:", got)
	}
	// Who chose nothing and what everybody gets.
	entries, _ = o.With(nil, data, map[string]people.Choice{"green": {}})
	if got := given(entries, g.url); !slices.Equal(got, []string{"shop /example/shop main all"}) {
		t.Errorf("%q", got)
	}
}

// Catches: after a start a name taken as sure before what the team named then has answered, another team held up by it,
// and a team that chooses later held back from all it has.
func TestATeamWaitsForItsOwnOnly(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["example"], g.repos["other"], g.repos["later"] = many("example", 1), []map[string]any{public("other", "web")}, []map[string]any{public("later", "new")}
	data := g.values("example")
	teams := map[string]people.Choice{"blue": chose("example", "other"), "green": {}}
	o, _ := start()
	o.Step(t.Context(), data, teams) // example
	entries, unread := o.With(nil, data, teams)
	if err := unread.Of("blue"); err == nil || !strings.HasPrefix(err.Error(), "the repositories of other aren't read yet") || unread.Of("green") != nil || unread.Of("a new one") != nil {
		t.Errorf("%v / %v", err, unread.Of("green"))
	}
	if blue, green := gets(entries, "blue", g.url), gets(entries, "green", g.url); blue != "" || green != "r0000 /example/r0000" {
		t.Errorf("%q %q", blue, green)
	}
	o.Step(t.Context(), data, teams) // other
	teams["green"] = chose("example", "later")
	entries, unread = o.With(nil, data, teams)
	if err := unread.Of("green"); err != nil || gets(entries, "green", g.url) != "r0000 /example/r0000" {
		t.Errorf("one that is chosen later: %v %q", err, gets(entries, "green", g.url))
	}
}

// Catches: values that name no organisation any more, or never did, and take from a team what it chose by name; a team
// without a choice that keeps what the values named before.
func TestAChoiceStaysWhenTheValuesNameNone(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["example"] = []map[string]any{public("example", "shop")}
	g.repos["other"] = []map[string]any{public("other", "web")}
	teams := map[string]people.Choice{"blue": chose("other"), "green": {}}
	for name, before := range map[string]string{"never named": "", "one taken out": "example", "the chosen one taken out": "other"} {
		o, c := start()
		for range 3 {
			o.Step(t.Context(), g.values(before), teams)
		}
		data, asked := g.values(""), g.count()
		c.t = c.t.Add(time.Hour)
		o.Step(t.Context(), data, teams)
		if g.count() == asked {
			t.Errorf("%s: the list of blue isn't read again", name)
		}
		entries, unread := o.With(nil, data, teams)
		if blue, err := gets(entries, "blue", g.url), unread.Of("blue"); blue != "web /other/web" || err != nil {
			t.Errorf("%s, blue: %q %v", name, blue, err)
		}
		if green, err := gets(entries, "green", g.url), unread.Of("green"); green != "" || err != nil {
			t.Errorf("%s, green: %q %v", name, green, err)
		}
	}
}

// Catches: fifty teams with new organisations that ask more than 40 an hour or keep the default from being read, a new
// one that waits behind a list that is read again, and an organisation that nobody names kept.
func TestNewOnesOfTeamsLeaveTheDefaultItsTurn(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	standard := &organisation{name: "standard", standard: true, readAt: now.Add(-time.Hour), questions: 1, need: 1}
	due := &organisation{name: "due", readAt: now.Add(-2 * time.Hour), questions: 1, need: 1}
	fresh := &organisation{name: "fresh", need: mostPages}
	first := &organisation{name: "unread-of-the-values", standard: true, need: mostPages}
	for name, c := range map[string]struct {
		all     []*organisation
		newLast bool
		want    *organisation
	}{
		"a new one first":                   {[]*organisation{standard, due, fresh}, false, fresh},
		"after a new one the default":       {[]*organisation{standard, due, fresh}, true, standard},
		"after a new one, none of the rest": {[]*organisation{due, fresh}, true, fresh},
		"one of the values before a team's": {[]*organisation{fresh, first}, true, first},
	} {
		if got := next(now, pace{}, c.all, c.newLast); got != c.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
	g := fakeGitHub(t)
	teams := map[string]people.Choice{}
	for i := range 50 {
		name := "o" + strings.Repeat("x", i%7) + time.Duration(i).String()
		g.repos[name] = many(name, 1)
		teams[name[:len(name)-2]] = chose(name)
	}
	g.repos["example"] = many("example", 1)
	o, c := start()
	data := g.values("example")
	var longest time.Duration
	read := c.t
	for range 240 { // an hour
		o.Step(t.Context(), data, teams)
		if got := o.State(data, teams)[0]; !got.ReadAt.IsZero() {
			longest, read = max(longest, got.ReadAt.Sub(read)), got.ReadAt
		}
		c.t = c.t.Add(look)
	}
	if n := g.count(); n > perHour || n < 30 || longest > 11*time.Minute || c.t.Sub(read) > 11*time.Minute {
		t.Errorf("%d questions, the default waited %s, read %s ago", n, longest, c.t.Sub(read))
	}
	o.Step(t.Context(), data, nil)
	if len(o.known) != 1 {
		t.Errorf("kept %d", len(o.known))
	}
}
