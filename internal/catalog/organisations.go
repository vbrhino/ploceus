package catalog

// The public repositories of the organisations that the values name. A loop asks GitHub for them and keeps the lists in
// memory, so that no request ever waits for GitHub.
//
// No key is ever involved: neither the question nor the fetch of such a repository has one. So GitHub itself refuses what
// turned private, also between the list and the fetch. That is what keeps private source in.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/fetch"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
)

// The keys of ploceus-defaults. The second is for tests: an address that takes the place of api.github.com and
// github.com, also over http. No value of the chart gives it, and who can write it can write ploceus-catalog too, so it
// opens nothing.
const (
	organisationsKey = "catalog-organisations"
	githubKey        = "catalog-github"
)

const (
	mostOrganisations = 10
	perPage           = 100
	mostPages         = 10
	mostPageBytes     = 8 << 20
	perHour           = 40 // of the 60 that GitHub answers without a key; the rest is for the lookup of accounts
	leftForOthers     = 20
	perQuestion       = time.Hour / perHour
	soonest           = 10 * time.Minute // until a list is read again
	afterFailure      = 5 * time.Minute
	look              = 15 * time.Second
)

var (
	organisationPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)
	repositoryPattern   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// Organisations is what is known of them. The zero value works; nil gives nothing.
type Organisations struct {
	now func() time.Time // time.Now, unless a test says otherwise

	mu      sync.Mutex
	github  string // what the lists were read from
	known   map[string]*organisation
	awaited map[string]bool // named when the values were first read, and not heard from yet; nil before that
	pace    pace
}

// organisation is one of them. Its name is that of the values.
type organisation struct {
	name         string
	repositories []repository
	readAt       time.Time // of the list; zero before the first
	retry        time.Time // after a failure; zero without one
	tried        time.Time // the last try, also one that failed
	problem      string
	questions    int // that the last complete read took
	need         int // that the next one may take
}

type repository struct{ name, branch string }

// pace is when GitHub was asked, the oldest first, and until when it asked for quiet.
type pace struct {
	asked []time.Time
	quiet time.Time
}

// Organisation is what an admin reads of one.
type Organisation struct {
	Name         string
	Repositories int
	ReadAt       time.Time // zero before the first list
	Problem      string
	NextAt       time.Time // zero for a name that is never asked
}

// from is the first moment from now on at which this many questions may be asked.
func (p pace) from(now time.Time, need int) time.Time {
	at := now
	if p.quiet.After(at) {
		at = p.quiet
	}
	recent := p.within(at)
	if over := len(recent) + need - perHour; over > 0 {
		at = recent[over-1].Add(time.Hour)
	}
	return at
}

// within are the questions of the hour before at.
func (p pace) within(at time.Time) []time.Time {
	i, _ := slices.BinarySearchFunc(p.asked, at.Add(-time.Hour), func(a, b time.Time) int {
		if a.After(b) {
			return 1
		}
		return -1
	})
	return p.asked[i:]
}

// every is how long a list stands: 90 seconds for each question of the last full round, so that all of them together stay
// under the limit.
func every(all []*organisation) time.Duration {
	questions := 0
	for _, o := range all {
		questions += o.questions
	}
	return max(soonest, time.Duration(questions)*perQuestion)
}

// dueAt is from when an organisation is to be read again; zero means at once.
func (o *organisation) dueAt(stands time.Duration) time.Time {
	switch {
	case !o.retry.IsZero():
		return o.retry
	case o.readAt.IsZero():
		return time.Time{}
	}
	return o.readAt.Add(stands)
}

// turn is when it was last read or tried, zero for one that never was. A try that didn't end in a list counts too, or one
// that is always refused would keep the others from their turn.
func (o *organisation) turn() time.Time {
	if o.tried.After(o.readAt) {
		return o.tried
	}
	return o.readAt
}

// next is the organisation to ask now, nil for none. One that the limit holds back keeps its turn, or a big one would
// never get it.
func next(now time.Time, p pace, all []*organisation) *organisation {
	stands := every(all)
	var first *organisation
	for _, o := range all {
		if !o.dueAt(stands).After(now) && (first == nil || o.turn().Before(first.turn())) {
			first = o
		}
	}
	if first == nil || p.from(now, first.need).After(now) {
		return nil
	}
	return first
}

// named are the organisations of the values, each once, and the names among them that are passed over, with why.
func named(data map[string]string) (names []string, passed []Organisation) {
	seen := map[string]bool{}
	for _, name := range strings.Split(data[organisationsKey], ",") {
		name = strings.TrimSpace(name)
		switch {
		case name == "" || seen[strings.ToLower(name)]:
			continue
		case !organisationPattern.MatchString(name):
			passed = append(passed, Organisation{Name: name, Problem: "this can't be the name of an organisation; correct catalog.organisations in the values"})
		case len(names) == mostOrganisations:
			passed = append(passed, Organisation{Name: name, Problem: fmt.Sprintf("the values name more than %d organisations; take some out", mostOrganisations)})
		default:
			names = append(names, name)
		}
		seen[strings.ToLower(name)] = true
	}
	return names, passed
}

// follow makes what is known match the values, with the lock held, and gives the organisations in their order.
func (o *Organisations) follow(data map[string]string) []*organisation {
	names, _ := named(data)
	if o.github != data[githubKey] {
		o.github, o.known = data[githubKey], nil
	}
	if o.awaited == nil {
		o.awaited = map[string]bool{}
		for _, name := range names {
			o.awaited[strings.ToLower(name)] = true
		}
	}
	known := map[string]*organisation{}
	all := []*organisation{}
	for _, name := range names {
		key := strings.ToLower(name)
		one := o.known[key]
		if one == nil {
			one = &organisation{name: name, need: mostPages}
		}
		one.name, known[key] = name, one
		all = append(all, one)
	}
	o.known = known
	// What leaves the values isn't waited for.
	maps.DeleteFunc(o.awaited, func(key string, _ bool) bool { return known[key] == nil })
	return all
}

func (o *Organisations) clock() time.Time {
	if o.now != nil {
		return o.now()
	}
	return time.Now()
}

// Tend reads the lists until ctx ends. What goes wrong is said once, not at every look.
func Tend(ctx context.Context, log io.Writer, o *Organisations) {
	said := map[string]string{}
	for o != nil {
		k, err := kube.Admin()
		k.Steady, k.OwnClock = true, true
		k.Limit = kube.RunLimit
		var data map[string]string
		if err == nil {
			data, err = lifetime.Defaults(k)
		}
		var all []Organisation
		if err != nil {
			all = []Organisation{{Name: "the values", Problem: err.Error()}}
		} else {
			o.Step(ctx, data)
			all = o.State(data)
		}
		for _, one := range all {
			if one.Problem != "" && said[one.Name] != one.Problem {
				fmt.Fprintf(log, "catalog: %s: %s\n", one.Name, one.Problem)
			}
			said[one.Name] = one.Problem
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(look):
		}
	}
}

// Step reads the list of at most one organisation that is due.
func (o *Organisations) Step(ctx context.Context, data map[string]string) {
	o.mu.Lock()
	one := next(o.clock(), o.pace, o.follow(data))
	if one == nil {
		o.mu.Unlock()
		return
	}
	// Every request writes the name anew.
	github, name := o.github, one.name
	o.mu.Unlock()
	got := o.read(ctx, github, name)
	o.mu.Lock()
	defer o.mu.Unlock()
	// What the values dropped meanwhile is in no list of the known ones any more: what is written on it is never read.
	o.keep(one, strings.ToLower(name), got)
}

// answer is what came of asking for one list.
type answer struct {
	repositories []repository
	questions    int
	failed       string // empty: the list is complete, and takes the place of the one before
	note         string // about a list that is complete
	halted       bool   // the limit stopped it, or GitHub asked for quiet
}

// keep writes down what was read, with the lock held. A failure keeps the list of before.
func (o *Organisations) keep(one *organisation, key string, got answer) {
	now := o.clock()
	one.tried = now
	switch {
	case got.halted:
		one.problem, one.need, one.retry = got.failed, mostPages, time.Time{}
	case got.failed != "":
		one.problem, one.retry = got.failed, now.Add(afterFailure)
	default:
		one.repositories, one.problem, one.readAt, one.retry = got.repositories, got.note, now, time.Time{}
		one.questions, one.need = got.questions, got.questions
		delete(o.awaited, key)
	}
}

const noMore = "no more questions to GitHub for now"

// take notes a question that is about to be asked, when the limit has room for it.
func (o *Organisations) take() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock()
	if o.pace.from(now, 1).After(now) {
		return false
	}
	o.pace.asked = append(slices.Clone(o.pace.within(now)), now)
	return true
}

// quiet holds every question back until what GitHub said, at least a minute and at most an hour.
func (o *Organisations) quiet(h http.Header) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock()
	var wait time.Duration
	if after, err := strconv.Atoi(h.Get("retry-after")); err == nil {
		wait = time.Duration(min(after, 3600)) * time.Second
	} else if reset, err := strconv.ParseInt(h.Get("x-ratelimit-reset"), 10, 64); err == nil {
		wait = time.Unix(reset, 0).Sub(now)
	}
	o.pace.quiet = now.Add(min(max(wait, time.Minute), time.Hour))
}

var client = &http.Client{Timeout: 20 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// listedRepository is what GitHub says of one.
type listedRepository struct {
	Name          string
	Private       bool
	Visibility    string
	Archived      bool
	Disabled      bool
	Owner         struct{ Login string }
	DefaultBranch string `json:"default_branch"`
}

// offered says whether a repository that GitHub names under this organisation may be in the catalog. The name goes into
// an address, which is made here and never taken from the answer.
func (r listedRepository) offered(organisation string) bool {
	return !r.Private && r.Visibility == "public" && !r.Archived && !r.Disabled && strings.EqualFold(r.Owner.Login, organisation) &&
		repositoryPattern.MatchString(r.Name) && r.Name != "." && r.Name != ".."
}

// read asks for the public repositories of an organisation, a page after the other. What GitHub says in words is never
// repeated.
func (o *Organisations) read(ctx context.Context, github, name string) (got answer) {
	api := github
	if api == "" {
		api = "https://api.github.com"
	}
	// What is made or removed between two pages moves the others, so one can come twice.
	seen := map[string]bool{}
	for page := 1; page <= mostPages; page++ {
		if !o.take() {
			return answer{failed: noMore, halted: true}
		}
		got.questions = page
		items, header, status, err := ask(ctx, fmt.Sprintf("%s/orgs/%s/repos?type=public&sort=full_name&per_page=%d&page=%d", strings.TrimSuffix(api, "/"), name, perPage, page))
		left, unknown := strconv.Atoi(header.Get("x-ratelimit-remaining"))
		low := unknown == nil && left <= leftForOthers
		if low || status == http.StatusForbidden || status == http.StatusTooManyRequests {
			o.quiet(header)
		}
		switch {
		case status == http.StatusForbidden || status == http.StatusTooManyRequests:
			return answer{failed: noMore, halted: true}
		case status == http.StatusNotFound && page == 1:
			return answer{questions: page, note: "GitHub shows no organisation of this name; a personal account isn't one"}
		case err != nil:
			return answer{failed: err.Error()}
		}
		for _, r := range items {
			if !r.offered(name) || seen[strings.ToLower(r.Name)] {
				continue
			}
			if fetch.CheckRef(r.DefaultBranch) != nil {
				r.DefaultBranch = "" // whoever deploys it then names one
			}
			seen[strings.ToLower(r.Name)] = true
			got.repositories = append(got.repositories, repository{r.Name, r.DefaultBranch})
		}
		if len(items) < perPage {
			return got
		}
		if page == mostPages {
			if strings.Contains(header.Get("link"), `rel="next"`) {
				got.note = fmt.Sprintf("it has more than %d public repositories; only the first %d are offered", mostPages*perPage, mostPages*perPage)
			}
		}
	}
	return got
}

// ask gets one page. Its error says in our own words what went wrong.
func ask(ctx context.Context, address string) ([]listedRepository, http.Header, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, nil, 0, errors.New("the address to ask can't be used")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, 0, errors.New("GitHub can't be reached; see whether the server may connect to it")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, res.Header, res.StatusCode, fmt.Errorf("GitHub answers with status %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, mostPageBytes+1))
	var items []listedRepository
	switch {
	case err != nil:
		err = errors.New("the answer of GitHub broke off")
	case len(raw) > mostPageBytes:
		err = errors.New("the answer of GitHub is too long")
	case json.Unmarshal(raw, &items) != nil:
		err = errors.New("the answer of GitHub can't be read")
	}
	return items, res.Header, res.StatusCode, err
}

// standing is what goes wrong with an organisation and from when it is asked again, with the lock held. One whose turn
// the limit holds back says so.
func (o *Organisations) standing(one *organisation, stands time.Duration, now time.Time) (problem string, at time.Time) {
	due := one.dueAt(stands)
	if due.Before(now) {
		due = now
	}
	at, problem = o.pace.from(due, one.need), one.problem
	if problem == "" && at.After(due) {
		problem = noMore
	}
	return problem, at
}

// State is what is known of every organisation that the values name.
func (o *Organisations) State(data map[string]string) []Organisation {
	_, passed := named(data)
	if o == nil {
		return passed
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	known := o.follow(data)
	all, stands, now := []Organisation{}, every(known), o.clock()
	for _, one := range known {
		problem, at := o.standing(one, stands, now)
		all = append(all, Organisation{Name: one.name, Repositories: len(one.repositories), ReadAt: one.readAt, Problem: problem, NextAt: at})
	}
	return append(all, passed...)
}

// Unread is why the repositories of the organisations aren't offered: nobody knows yet which names they have.
type Unread struct{ why string }

func (u Unread) Error() string { return u.why }

// ValuesUnread is Unread when ploceus-defaults can't be read.
var ValuesUnread = Unread{"the values of the chart can't be read, so the repositories of the organisations aren't known; try again"}

// unread is why, with the lock held; nil when every organisation that was named at the start has answered.
func (o *Organisations) unread(all []*organisation) error {
	var names, whys []string
	stands, now := every(all), o.clock()
	for _, one := range all {
		if !o.awaited[strings.ToLower(one.name)] {
			continue
		}
		why, at := o.standing(one, stands, now)
		when := "in a moment"
		if why == "" {
			why = "not asked yet"
		}
		if at.After(now) {
			when = "at " + at.UTC().Format("15:04 UTC")
		}
		names, whys = append(names, one.name), append(whys, fmt.Sprintf("%s: %s, asked again %s", one.name, why, when))
	}
	if names == nil {
		return nil
	}
	return Unread{fmt.Sprintf("the repositories of %s aren't read yet (%s)", strings.Join(names, ", "), strings.Join(whys, "; "))}
}

// held is why the organisations give nothing while an entry of ploceus-catalog has no address that can be read: it can't
// be told which of their repositories it gives to its teams. Its name is for global admins alone, who see the entry.
const held = "an entry of ploceus-catalog has no address that can be read, so the repositories of organisations are held back; a global admin sees which one in the Catalog panel"

// scp is the other way to write an address for git: user@host:path.
var scp = regexp.MustCompile(`^[^/:@]+@([^/:]+):(.*)$`)

// same is an address as it counts for the question whether two name one repository, however it is written; not ok when
// no host and path can be read from it.
func same(address string) (key string, ok bool) {
	if m := scp.FindStringSubmatch(address); m != nil {
		address = "https://" + m[1] + "/" + m[2]
	}
	u, err := url.Parse(address)
	if err != nil {
		return "", false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if port := u.Port(); port != "" && port != "443" && port != "80" {
		host += ":" + port
	}
	at := strings.TrimSuffix(strings.ToLower(path.Clean("/"+u.Path)), ".git")
	if at = strings.Trim(at, "/"); host == "" || at == "" {
		return "", false
	}
	return host + "/" + at, true
}

// address is that of an entry, also of one that can't be read.
func (e Entry) addressKey() (string, bool) { return same(cmp.Or(e.Repository, e.address)) }

// Held says why the organisations of the values give nothing whatever GitHub answered; empty when nothing does.
func Held(entries []Entry, data map[string]string) string {
	names, _ := named(data)
	if len(names) > 0 && slices.ContainsFunc(entries, func(e Entry) bool { _, ok := e.addressKey(); return !ok }) {
		return held
	}
	return ""
}

// With gives the entries of ploceus-catalog and those of the organisations, by name; of one name the entry of
// ploceus-catalog comes first. The error says why the organisations give nothing.
func (o *Organisations) With(entries []Entry, data map[string]string) ([]Entry, error) {
	if o == nil {
		return entries, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	all := o.follow(data)
	if why := Held(entries, data); why != "" {
		return entries, Unread{why}
	}
	if err := o.unread(all); err != nil {
		return entries, err
	}
	listed, names := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		key, _ := e.addressKey()
		listed[key], names[e.Name] = true, true
	}
	web := "https://github.com"
	if o.github != "" {
		web = strings.TrimSuffix(o.github, "/")
	}
	var theirs []Entry
	for _, one := range all {
		for _, r := range one.repositories {
			address := web + "/" + one.name + "/" + r.name
			// An entry of ploceus-catalog for it says alone who may deploy it.
			if key, _ := same(address); listed[key] {
				continue
			}
			theirs = append(theirs, Entry{Name: strings.NewReplacer(".", "-", "_", "-").Replace(strings.ToLower(r.name)),
				Repository: address, Branch: r.branch, Insecure: strings.HasPrefix(web, "http:"), Teams: []string{people.All}})
		}
	}
	block(theirs, names)
	entries = append(slices.Clone(entries), theirs...)
	slices.SortStableFunc(entries, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// block says why a repository of an organisation can't be deployed. names are those of ploceus-catalog.
func block(theirs []Entry, names map[string]bool) {
	at := map[string][]string{}
	for _, e := range theirs {
		at[e.Name] = append(at[e.Name], e.Repository)
	}
	for i := range theirs {
		e := &theirs[i]
		switch addresses := at[e.Name]; {
		case names[e.Name]:
			// Without teams only a global admin sees it: others must not learn of an entry that isn't theirs.
			e.Teams, e.blocker = nil, "ploceus-catalog has another repository under this name; to deploy this one too, list it there under a name of its own"
		case !kube.NamePattern.MatchString(e.Name):
			e.blocker = "its name can't be one here; list it in ploceus-catalog under a name of your own"
		case len(addresses) > 1:
			// Never the first one: what runs is known by its name alone, and would be replaced by other code.
			e.blocker = fmt.Sprintf("%s have the same name here; a cluster admin gives one of them another name in ploceus-catalog", strings.Join(addresses, " and "))
		}
	}
}
