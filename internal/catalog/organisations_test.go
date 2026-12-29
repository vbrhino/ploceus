package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/people"
)

// gitHub answers like the list of the repositories of an organisation.
type gitHub struct {
	mu     sync.Mutex
	url    string
	repos  map[string][]map[string]any // by organisation; one that isn't here gets 404
	answer func(w http.ResponseWriter, r *http.Request) bool
	asked  []string
}

func fakeGitHub(t *testing.T) *gitHub {
	g := &gitHub{repos: map[string][]map[string]any{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.asked = append(g.asked, r.URL.String()+r.Header.Get("Authorization"))
		if g.answer != nil && g.answer(w, r) {
			return
		}
		all, is := g.repos[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/orgs/"), "/repos")]
		if !is {
			http.Error(w, `{"message":"Not Found, says GitHub"}`, http.StatusNotFound)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		from := min((page-1)*100, len(all))
		to := min(from+100, len(all))
		if to < len(all) {
			w.Header().Set("Link", `<https://elsewhere.example/next>; rel="next"`)
		}
		_ = json.NewEncoder(w).Encode(all[from:to])
	}))
	t.Cleanup(server.Close)
	g.url = server.URL
	return g
}

func (g *gitHub) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.asked)
}

// public is a repository that is offered, with what differs.
func public(owner, name string, more ...any) map[string]any {
	r := map[string]any{"name": name, "private": false, "visibility": "public", "owner": map[string]any{"login": owner}, "default_branch": "main"}
	for i := 0; i < len(more); i += 2 {
		r[more[i].(string)] = more[i+1]
	}
	return r
}

func many(owner string, n int) []map[string]any {
	all := []map[string]any{}
	for i := range n {
		all = append(all, public(owner, fmt.Sprintf("r%04d", i)))
	}
	return all
}

// clock is a time that a test moves.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func (g *gitHub) values(organisations string) map[string]string {
	return map[string]string{organisationsKey: organisations, githubKey: g.url}
}

func start() (*Organisations, *clock) {
	c := &clock{time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)}
	return &Organisations{now: c.now}, c
}

// step looks once for each of so many organisations.
func step(o *Organisations, data map[string]string, times int) {
	for range times {
		o.Step(context.Background(), data, nil)
	}
}

// given are the entries as a short text each.
func given(entries []Entry, web string) []string {
	got := []string{}
	for _, e := range entries {
		text := e.Name + " " + strings.TrimPrefix(e.Repository, web) + " " + e.Branch + " " + strings.Join(e.Teams, ",")
		if err := e.Problem(); err != nil {
			text += " ! " + strings.ReplaceAll(err.Error(), web, "")
		}
		got = append(got, text)
	}
	return got
}

func with(t *testing.T, o *Organisations, entries []Entry, data map[string]string) []Entry {
	t.Helper()
	all, unread := o.With(entries, data, nil)
	if err := unread.Of(""); err != nil {
		t.Fatal(err)
	}
	return all
}

// Catches: a private, internal, archived or disabled repository offered, one of another owner, a name that changes the
// address, an address or a key taken from the answer, or a branch that becomes an option of git.
func TestOnlyThePublicRepositoriesOfTheOrganisation(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["Example"] = []map[string]any{
		public("example", "shop", "clone_url", "https://elsewhere.example/shop.git", "html_url", "https://elsewhere.example/shop"),
		public("Example", "branchless", "default_branch", "--upload-pack=x"),
		public("Example", "hidden", "private", true),
		public("Example", "inside", "visibility", "internal"),
		public("Example", "unsaid", "visibility", nil),
		public("Example", "old", "archived", true),
		public("Example", "off", "disabled", true),
		public("somebody", "theirs"),
		public("Example", "a/../../b"),
		public("Example", "what?"),
		public("Example", ".."),
		public("Example", strings.Repeat("a", 101)),
	}
	o, _ := start()
	data := g.values("Example")
	step(o, data, 1)
	want := []Entry{
		{Name: "branchless", Repository: g.url + "/Example/branchless", Insecure: true, Teams: []string{"all"}},
		{Name: "shop", Repository: g.url + "/Example/shop", Branch: "main", Insecure: true, Teams: []string{"all"}},
	}
	if got := with(t, o, nil, data); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if want := []string{"/orgs/Example/repos?type=public&sort=full_name&per_page=100&page=1"}; !slices.Equal(g.asked, want) {
		t.Errorf("asked %q", g.asked)
	}
}

// Catches: an address of github.com that comes from the answer, or one over http in a real installation.
func TestTheAddressIsAtGitHub(t *testing.T) {
	o, _ := start()
	data := map[string]string{organisationsKey: "example"}
	one := &organisation{name: "example", repositories: []repository{{"shop", "main"}}}
	o.known = map[string]*organisation{"example": one}
	o.awaited = map[string]bool{}
	got := with(t, o, nil, data)
	if len(got) != 1 || got[0].Repository != "https://github.com/example/shop" || got[0].Insecure || got[0].Credential != "" || got[0].Problem() != nil {
		t.Errorf("%+v", got)
	}
}

// Catches: a name that can't be that of an organisation put into the address that is asked, one that is asked twice, and
// more of them than the limit on questions was made for.
func TestWhichOrganisationsAreAsked(t *testing.T) {
	names, passed := named(map[string]string{organisationsKey: " a, b ,A,, x/../y,c,d,e,f,g,h,i,j,k"})
	var out []string
	for _, p := range passed {
		out = append(out, p.Name+": "+p.Problem)
	}
	if strings.Join(names, " ") != "a b c d e f g h i j" || len(out) != 2 ||
		!strings.HasPrefix(out[0], "x/../y: this can't be the name of an organisation") || out[1] != "k: the values name more than 10 organisations; take some out" {
		t.Errorf("%q %q", names, out)
	}
}

// Catches: half a list in place of a whole one, the words of GitHub repeated, or a failure asked again at once.
func TestAFailureKeepsTheListOfBefore(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["example"] = many("example", 150)
	o, c := start()
	data := g.values("example")
	step(o, data, 1)
	read := c.t
	if n := len(with(t, o, nil, data)); n != 150 || g.count() != 2 {
		t.Fatal(n, g.count())
	}
	g.repos["example"] = many("example", 120)
	for name, broken := range map[string]struct {
		answer func(w http.ResponseWriter)
		want   string
	}{
		"an error":    {func(w http.ResponseWriter) { http.Error(w, "secret words", 500) }, "GitHub answers with status 500"},
		"no JSON":     {func(w http.ResponseWriter) { fmt.Fprint(w, "secret words") }, "the answer of GitHub can't be read"},
		"too long":    {func(w http.ResponseWriter) { fmt.Fprint(w, "["+strings.Repeat(" ", mostPageBytes)+"]") }, "the answer of GitHub is too long"},
		"page 2 gone": {func(w http.ResponseWriter) { w.WriteHeader(404) }, "GitHub answers with status 404"},
		"broken off":  {func(w http.ResponseWriter) { w.Header().Set("Content-Length", "100"); fmt.Fprint(w, "[") }, "the answer of GitHub broke off"},
	} {
		g.answer = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("page") != "2" {
				return false
			}
			broken.answer(w)
			return true
		}
		c.t = c.t.Add(2 * time.Hour)
		step(o, data, 1)
		got := o.State(data, nil)[0]
		if n := len(with(t, o, nil, data)); n != 150 || got.Problem != broken.want || !got.ReadAt.Equal(read) || !got.NextAt.Equal(c.t.Add(5*time.Minute)) {
			t.Errorf("%s: %d repositories, %+v", name, n, got)
		}
		before := g.count()
		c.t = c.t.Add(5*time.Minute - time.Second)
		step(o, data, 1)
		if g.count() != before {
			t.Errorf("%s: asked again within 5 minutes", name)
		}
	}
	g.answer = nil
	c.t = c.t.Add(time.Hour)
	step(o, data, 1)
	if got := o.State(data, nil)[0]; len(with(t, o, nil, data)) != 120 || got.Problem != "" || got.Repositories != 120 || !got.ReadAt.Equal(c.t) {
		t.Errorf("%+v", got)
	}
}

// Catches: a question that is sent on to another server.
func TestARedirectIsNotFollowed(t *testing.T) {
	g, other := fakeGitHub(t), fakeGitHub(t)
	g.answer = func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, other.url+r.URL.String(), http.StatusMovedPermanently)
		return true
	}
	other.repos["example"] = many("example", 1)
	o, _ := start()
	step(o, g.values("example"), 1)
	if got := o.State(g.values("example"), nil)[0]; other.count() != 0 || got.Problem != "GitHub answers with status 301" {
		t.Error(other.count(), got.Problem)
	}
}

// Catches: a list cut off without a word, a complete one called cut off, or pages without an end.
func TestAtMostAThousandRepositories(t *testing.T) {
	const cut = "it has more than 1000 public repositories; only the first 1000 are offered"
	for n, want := range map[int]string{999: "", 1000: "", 1001: cut, 1500: cut} {
		g := fakeGitHub(t)
		g.repos["example"] = many("example", n)
		o, _ := start()
		data := g.values("example")
		step(o, data, 1)
		if got := o.State(data, nil)[0]; got.Repositories != min(n, 1000) || got.Problem != want || g.count() != 10 {
			t.Errorf("%d: %+v after %d questions", n, got, g.count())
		}
	}
}

// Catches: a personal account or a name that GitHub doesn't have, asked for ever or holding back the others.
func TestNoSuchOrganisationIsAnAnswer(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["example"] = many("example", 1)
	o, _ := start()
	data := g.values("nobody,example")
	step(o, data, 2)
	got := o.State(data, nil)[0]
	if got.Repositories != 0 || got.Problem != "GitHub shows no organisation of this name; a personal account isn't one" || got.ReadAt.IsZero() {
		t.Errorf("%+v", got)
	}
	if n := len(with(t, o, nil, data)); n != 1 {
		t.Error(n)
	}
}

// Catches: more than 40 questions in an hour, also while organisations come and go or grow, and a limit that stops
// reading altogether.
func TestNeverMoreThanFortyQuestionsInAnHour(t *testing.T) {
	g := fakeGitHub(t)
	names := []string{"a", "b", "c", "d", "e", "f"}
	for i, name := range names {
		g.repos[name] = many(name, []int{10, 1000, 350, 1, 1000, 250}[i])
	}
	o, c := start()
	var at []time.Time
	for i := range 4 * 60 * 10 { // ten hours, a look every 15 s
		values := names
		switch {
		case i%960 < 240:
			values = names[:3]
		case i%960 < 480:
			values = names[2:]
		}
		before := g.count()
		step(o, g.values(strings.Join(values, ",")), 1)
		for range g.count() - before {
			at = append(at, c.t)
		}
		c.t = c.t.Add(15 * time.Second)
	}
	most := 0
	for i := range at {
		n := 0
		for _, later := range at[i:] {
			if later.Sub(at[i]) < time.Hour {
				n++
			}
		}
		most = max(most, n)
	}
	if most > 40 || len(at) < 200 {
		t.Errorf("%d in an hour, %d in all", most, len(at))
	}
}

// Catches: the order of the turns, a list read again too soon, or too late.
func TestWhichOrganisationIsNext(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	read := func(name string, minutes, questions int) *organisation {
		return &organisation{name: name, readAt: ago(minutes), questions: questions, need: questions}
	}
	full := pace{}
	for range 40 {
		full.asked = append(full.asked, ago(30))
	}
	for name, c := range map[string]struct {
		p    pace
		all  []*organisation
		want string
	}{
		"nothing to do":                  {pace{}, []*organisation{read("a", 9, 1)}, ""},
		"after ten minutes":              {pace{}, []*organisation{read("a", 10, 1)}, "a"},
		"the oldest":                     {pace{}, []*organisation{read("a", 11, 1), read("b", 12, 1)}, "b"},
		"one that was never read":        {pace{}, []*organisation{read("a", 60, 1), {name: "b", need: 10}}, "b"},
		"90 s a question":                {pace{}, []*organisation{read("a", 29, 10), read("b", 29, 10)}, ""},
		"90 s a question, over":          {pace{}, []*organisation{read("a", 30, 10), read("b", 29, 10)}, "a"},
		"a failure waits":                {pace{}, []*organisation{{name: "a", retry: now.Add(time.Second), need: 1}, read("b", 20, 1)}, "b"},
		"a failure is tried":             {pace{}, []*organisation{{name: "a", retry: now, need: 1}}, "a"},
		"quiet":                          {pace{quiet: now.Add(time.Second)}, []*organisation{read("a", 60, 1)}, ""},
		"quiet is over":                  {pace{quiet: now}, []*organisation{read("a", 60, 1)}, "a"},
		"the hour is full":               {full, []*organisation{read("a", 60, 1)}, ""},
		"a big one waits for its room":   {pace{asked: full.asked[:31]}, []*organisation{read("a", 90, 10), read("b", 80, 1)}, ""},
		"and gets it":                    {pace{asked: full.asked[:30]}, []*organisation{read("a", 90, 10)}, "a"},
		"questions of an hour ago count": {pace{asked: slices.Repeat([]time.Time{ago(59)}, 40)}, []*organisation{read("a", 60, 1)}, ""},
		"older ones don't":               {pace{asked: slices.Repeat([]time.Time{ago(60)}, 40)}, []*organisation{read("a", 60, 1)}, "a"},
	} {
		got := ""
		if o := next(now, c.p, c.all, false); o != nil {
			got = o.name
		}
		if got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Catches: the last 20 questions of the hour used up after a restart, which forgets the count, or GitHub asked before
// the moment that it named.
func TestGitHubSaysWhenToBeQuiet(t *testing.T) {
	for name, c := range map[string]struct {
		status  int
		headers map[string]string
		wait    time.Duration
	}{
		"20 left":            {200, map[string]string{"x-ratelimit-remaining": "20", "x-ratelimit-reset": "+1800"}, 30 * time.Minute},
		"403":                {403, map[string]string{"x-ratelimit-reset": "+1200"}, 20 * time.Minute},
		"429 and a moment":   {429, map[string]string{"retry-after": "5"}, time.Minute},
		"429 and a long one": {429, map[string]string{"retry-after": "90000"}, time.Hour},
		"403 without a word": {403, nil, time.Minute},
		"a reset in the past": {403, map[string]string{"x-ratelimit-reset": "+-500"},
			time.Minute},
		"a reset far away": {403, map[string]string{"x-ratelimit-reset": "+999999"}, time.Hour},
	} {
		g := fakeGitHub(t)
		g.repos["a"], g.repos["b"] = many("a", 1), many("b", 1)
		o, c2 := start()
		g.answer = func(w http.ResponseWriter, _ *http.Request) bool {
			for header, value := range c.headers {
				if seconds, is := strings.CutPrefix(value, "+"); is {
					n, _ := strconv.Atoi(seconds)
					value = strconv.FormatInt(c2.t.Unix()+int64(n), 10)
				}
				w.Header().Set(header, value)
			}
			if c.status != 200 {
				w.WriteHeader(c.status)
				return true
			}
			return false
		}
		data := g.values("a,b")
		step(o, data, 1)
		g.answer = nil
		c2.t = c2.t.Add(c.wait - time.Second)
		step(o, data, 2)
		before := g.count()
		c2.t = c2.t.Add(time.Second)
		step(o, data, 1)
		if before != 1 || g.count() != 2 || !strings.HasPrefix(g.asked[1], "/orgs/b/") {
			t.Errorf("%s: %d before, asked %q", name, before, g.asked)
		}
	}
}

// Catches: 21 left, or an answer without that count, read as a reason to stop.
func TestMoreThanTwentyLeftGoesOn(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"], g.repos["b"] = many("a", 1), many("b", 1)
	g.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("x-ratelimit-remaining", "21")
		return false
	}
	o, _ := start()
	step(o, g.values("a,b"), 2)
	if g.count() != 2 {
		t.Error(g.asked)
	}
}

// Catches: half a list because the count of GitHub ran low between two pages.
func TestNoHalfListWhenTheCountRunsLow(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"] = many("a", 150)
	g.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("x-ratelimit-remaining", "20")
		return false
	}
	o, _ := start()
	data := g.values("a")
	step(o, data, 1)
	if got := o.State(data, nil)[0]; got.Repositories != 0 || got.Problem != noMore || g.count() != 1 {
		t.Errorf("%+v after %d", got, g.count())
	}
}

// Catches: one that GitHub always refuses, never read, keeping those that were read from their turn.
func TestOneThatIsAlwaysRefusedDoesNotStarveTheOthers(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"] = many("a", 1)
	g.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/orgs/b/repos" {
			return false
		}
		w.WriteHeader(403)
		return true
	}
	o, c := start()
	step(o, g.values("a"), 1)
	for range 100 {
		c.t = c.t.Add(time.Minute)
		step(o, g.values("a,b"), 1)
	}
	if got := o.State(g.values("a,b"), nil)[0]; c.t.Sub(got.ReadAt) > 20*time.Minute {
		t.Errorf("a was read %v ago", c.t.Sub(got.ReadAt))
	}
}

// Catches: a repository that moved to the next page while the list was read, which then clashes with itself.
func TestOneThatComesTwiceIsOne(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"] = many("a", 101)
	g.answer = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("page") == "2" {
			g.repos["a"] = append([]map[string]any{public("a", "first")}, many("a", 101)...)
		}
		return false
	}
	o, _ := start()
	data := g.values("a")
	step(o, data, 1)
	entries := with(t, o, nil, data)
	if len(entries) != 101 || slices.ContainsFunc(entries, func(e Entry) bool { return e.Problem() != nil }) {
		t.Errorf("%d: %q", len(entries), given(entries, g.url))
	}
}

// Catches: a typing error in an entry of ploceus-catalog that gives its repository to every team, also one that leaves no
// address to go by, or one that names a server without a repository, and organisations that stay away after it is
// corrected, or without any to hold back.
func TestAnEntryThatCanNotBeReadStillWins(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"] = []map[string]any{public("a", "shop")}
	o, _ := start()
	data := g.values("a")
	step(o, data, 1)
	address := g.url + "/a/shop"
	wrong := read("shop-of-blue", "repository: "+address+"\nteams: blue")
	if got := with(t, o, []Entry{wrong}, data); len(got) != 1 || got[0].Name != "shop-of-blue" || got[0].Link() != "" {
		t.Errorf("%+v", got)
	}
	for _, text := range []string{
		"repository: " + address + "\nteams: [blue",
		"repository: [" + address + "]\nteams: [blue]",
		"repo: " + address + "\nteams: [blue]",
		"repository: github.com\nteams: [blue]",
		"repository: https://github.com\nteams: [blue]",
		"repository: https://git.example/\nteams: [blue]",
		"teams: [blue]",
	} {
		own := []Entry{read("shop-of-blue", text)}
		got, unread := o.With(own, data, nil)
		err := unread.Of("")
		if len(got) != 1 || err == nil || err.Error() != held || Held(own, data, nil) != held {
			t.Errorf("%q: %v, %q", text, err, given(got, g.url))
		}
		// Whoever is told that the organisations are held back also sees what in the entry is wrong.
		if problem := own[0].Problem(); problem == nil {
			t.Errorf("%q: the entry itself says nothing", text)
		}
		if got, unread := new(Organisations).With(own, g.values(""), nil); len(got) != 1 || unread.Of("") != nil {
			t.Errorf("%q without an organisation: %v", text, err)
		}
	}
	if got := with(t, o, nil, data); len(got) != 1 || got[0].Name != "shop" {
		t.Errorf("after the correction: %+v", got)
	}
}

// Catches: an address written otherwise that doesn't win, and two repositories taken as one.
func TestAnAddressHoweverItIsWritten(t *testing.T) {
	const want = "github.com/example/shop"
	for _, address := range []string{
		"https://github.com/example/shop", "https://github.com:443/example/shop", "http://github.com:80/example/shop",
		"https://github.com//example/shop", "https://github.com/./example/shop", "https://GitHub.com./Example/Shop.git/",
		"https://github.com/example/%73hop", "https://somebody@github.com/example/shop", "git@github.com:example/shop.git",
	} {
		if got, ok := same(address); got != want || !ok {
			t.Errorf("%s: %q", address, got)
		}
	}
	for _, address := range []string{"https://github.com:8443/example/shop", "https://git.example/example/shop", "https://github.com/example/shop2"} {
		if got, ok := same(address); got == want || !ok {
			t.Errorf("%s: %q", address, got)
		}
	}
	for _, address := range []string{"", "github.com/example/shop", "https://github.com", "https:///example/shop", "https://github.com/%zz"} {
		if got, ok := same(address); ok {
			t.Errorf("%q: %q", address, got)
		}
	}
}

// Catches: the limit that holds a list back without a word on why and when, on the page or in a refusal.
func TestTheLimitSaysWhyAndWhen(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"], g.repos["b"] = many("a", 1), many("b", 1)
	o, c := start()
	reset := c.t.Add(time.Hour)
	g.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("x-ratelimit-remaining", "20")
		w.Header().Set("x-ratelimit-reset", strconv.FormatInt(reset.Unix(), 10))
		return false
	}
	data := g.values("a,b")
	step(o, data, 2)
	got := o.State(data, nil)
	if got[0].Problem != noMore || !got[0].NextAt.Equal(reset) || got[1].Problem != noMore || !got[1].NextAt.Equal(reset) {
		t.Errorf("%+v", got)
	}
	_, unread := o.With(nil, data, nil)
	if err := unread.Of(""); err == nil || err.Error() != "the repositories of b aren't read yet (b: "+noMore+", asked again at 13:00 UTC)" {
		t.Error(err)
	}
	// Also a list that is overdue says why it is old.
	c.t = c.t.Add(20 * time.Minute)
	if got := o.State(data, nil); got[0].Problem != noMore || !got[0].NextAt.Equal(reset) {
		t.Errorf("overdue: %+v", got[0])
	}
}

// Catches: the same for the 40 of an hour that the server gives itself.
func TestTheOwnLimitSaysWhyToo(t *testing.T) {
	g := fakeGitHub(t)
	o, c := start()
	data := g.values("a")
	o.follow(data, nil, false)
	o.pace.asked = slices.Repeat([]time.Time{c.t}, perHour)
	if got := o.State(data, nil)[0]; got.Problem != noMore || !got.NextAt.Equal(c.t.Add(time.Hour)) {
		t.Errorf("%+v", got)
	}
}

// Catches: the loop and a request that touch the same without the lock; go test -race sees it.
func TestRequestsBesideTheLoop(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"] = many("a", 1)
	// Every look is hours after the one before, so that each asks.
	var hours atomic.Int64
	o := &Organisations{now: func() time.Time { return time.Unix(hours.Load()*3600, 0) }}
	data := g.values("a")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 300 {
			hours.Add(2)
			o.Step(context.Background(), data, nil)
		}
	}()
	for {
		select {
		case <-done:
			return
		default:
			o.State(data, nil)
			_, _ = o.With(nil, data, nil)
		}
	}
}

// entry is one of ploceus-catalog.
func entry(name, address string, teams ...string) Entry {
	return Entry{Name: name, Repository: address, Insecure: true, Teams: teams}
}

// Catches: an entry of ploceus-catalog that doesn't win, so that every team deploys what it gives to one, or a member who
// learns of an entry that isn't theirs.
func TestAnEntryOfTheCatalogWins(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["Example"] = []map[string]any{public("Example", "Shop"), public("Example", "web"), public("Example", "api"), public("Example", "docs")}
	o, _ := start()
	data := g.values("Example")
	step(o, data, 1)
	all, _ := o.With([]Entry{
		entry("shop-of-blue", strings.ToUpper(g.url)+"/example/SHOP.git/", "blue"),
		entry("www", g.url+"/Example/web.git", "blue"),
		entry("front", g.url+"/Example/api/", "blue"),
		entry("docs", "http://elsewhere.example/docs", "secret"),
	}, data, map[string]people.Choice{"blue": {}, "secret": {}})
	got := given(all, g.url)
	want := []string{
		"docs http://elsewhere.example/docs  secret",
		"docs /Example/docs main blue",
		"docs /Example/docs main  ! ploceus-catalog has another repository under this name; to deploy this one too, list it there under a name of its own",
		"front /Example/api/  blue",
		"shop-of-blue " + strings.ToUpper(g.url) + "/example/SHOP.git/  blue",
		"www /Example/web.git  blue",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// Catches: "the first wins" between two of one name, a name that doesn't fit taken as it is, and a clash that stays after
// an admin gave one of them a name of its own.
func TestNamesOfTheRepositories(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["one"] = []map[string]any{public("one", "shop"), public("one", "My.App"), public("one", "my-app"), public("one", "A_b"), public("one", "-x")}
	g.repos["two"] = []map[string]any{public("two", "shop"), public("two", strings.Repeat("a", 41))}
	o, _ := start()
	data := g.values("one,two")
	step(o, data, 2)
	const same = " have the same name here; a cluster admin gives one of them another name in ploceus-catalog, or an admin of the team chooses only one"
	const unfit = " ! its name can't be one here; list it in ploceus-catalog under a name of your own"
	want := []string{
		"-x /one/-x main all" + unfit,
		"a-b /one/A_b main all",
		strings.Repeat("a", 41) + " /two/" + strings.Repeat("a", 41) + " main all" + unfit,
		"my-app /one/My.App main all ! /one/My.App and /one/my-app" + same,
		"my-app /one/my-app main all ! /one/My.App and /one/my-app" + same,
		"shop /one/shop main all ! /one/shop and /two/shop" + same,
		"shop /two/shop main all ! /one/shop and /two/shop" + same,
	}
	if got := given(with(t, o, nil, data), g.url); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	got := given(with(t, o, []Entry{entry("shop-two", g.url+"/two/shop", "all")}, data), g.url)
	if !slices.Contains(got, "shop /one/shop main all") {
		t.Errorf("%q", got)
	}
}

// Catches: a name taken as sure before every organisation has answered, an organisation that is added emptying the
// catalog, and one that left the values still given from memory or waited for.
func TestTheCatalogWaitsOnlyAtTheStart(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"], g.repos["b"], g.repos["c"] = many("a", 1), []map[string]any{public("b", "other")}, []map[string]any{public("c", "third")}
	g.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/orgs/b/repos" {
			return false
		}
		w.WriteHeader(500)
		return true
	}
	o, c := start()
	data, own := g.values("a,b"), []Entry{entry("mine", "http://git.example/mine", "all")}
	names := func(data map[string]string) string {
		entries, unread := o.With(own, data, nil)
		err := unread.Of("")
		got := ""
		for _, e := range entries {
			got += e.Name + " "
		}
		if err != nil {
			got += "! " + err.Error()
		}
		return got
	}
	if got := names(data); got != "mine ! the repositories of a, b aren't read yet (a: not asked yet, asked again in a moment; b: not asked yet, asked again in a moment)" {
		t.Error(got)
	}
	step(o, data, 2)
	if got := names(data); got != "mine ! the repositories of b aren't read yet (b: GitHub answers with status 500, asked again at 12:05 UTC)" {
		t.Error(got)
	}
	if got := names(g.values("a")); got != "mine r0000 " {
		t.Error("the one that was waited for left the values:", got)
	}
	g.answer = nil
	c.t = c.t.Add(time.Hour)
	added := g.values("a,c")
	if got := names(added); got != "mine r0000 " {
		t.Error("one that is added:", got)
	}
	step(o, added, 1)
	if got := names(added); got != "mine r0000 third " {
		t.Error(got)
	}
	if got := names(g.values("c")); got != "mine third " {
		t.Error("a left the values:", got)
	}
	// Only the loop forgets: a request can know the choices of a moment ago.
	if got := names(g.values("a,c")); got != "mine r0000 third " {
		t.Error("a request forgot a list:", got)
	}
	step(o, g.values("c"), 1)
	if got := names(g.values("a,c")); got != "mine third " {
		t.Error("a is back and not read yet:", got)
	}
}

// Catches: an answer that arrives after its organisation left the values and brings it back, or a request that waits for
// GitHub.
func TestNothingWaitsForGitHub(t *testing.T) {
	g := fakeGitHub(t)
	g.repos["a"] = many("a", 1)
	asked, answer := make(chan struct{}), make(chan struct{})
	g.answer = func(http.ResponseWriter, *http.Request) bool {
		asked <- struct{}{}
		<-answer
		return false
	}
	o, _ := start()
	data, done := g.values("a"), make(chan struct{})
	go func() {
		defer close(done)
		step(o, data, 1)
	}()
	<-asked
	o.State(data, nil)
	if _, unread := o.With(nil, data, nil); unread.Of("") == nil {
		t.Error("given before it was read")
	}
	step(o, g.values(""), 1)
	close(answer)
	<-done
	if got := o.State(data, nil); len(with(t, o, nil, data)) != 0 || got[0].Repositories != 0 {
		t.Errorf("%+v", got)
	}
}

// Catches: a list of one address shown as that of another.
func TestAnotherSourceIsReadAnew(t *testing.T) {
	g, other := fakeGitHub(t), fakeGitHub(t)
	g.repos["a"] = many("a", 1)
	o, _ := start()
	step(o, g.values("a"), 1)
	if got := with(t, o, nil, other.values("a")); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}
