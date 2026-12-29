package people

// Putting back what a backup holds: what holds here now wins, the file only adds. A plan without side effects, written
// by Change.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// restored is who decided, for all that a restore writes.
const restored = "restore"

// Putting is one person of a file. Doubt is why they get nothing by it: something that this version doesn't know.
type Putting struct {
	KeptPerson
	Doubt string
}

// PuttingTeam is one team of a file. Doubt: it has a field that can say who may what.
type PuttingTeam struct {
	KeptTeam
	Doubt bool
}

// Restoring is a file that is put back. Same says that it is of this list of people, so that who isn't here was removed.
// Give are names or numbers of the file. Take is what --take names, such as limits/blue.
type Restoring struct {
	Same   bool
	People []Putting
	Teams  map[string]PuttingTeam
	Give   []string
	Take   map[string]bool
}

// Fate is what happens to one person of the file. Here is what holds for them now.
type Fate struct {
	Person          KeptPerson
	Here            string
	Gets, Withheld  []string // Withheld needs --give
	Blocks          bool
	Stays, NotGiven string // why what holds here stays; what of the file isn't written
}

// Difference is the limits or the repositories of a team that is here, where the file has another or none.
type Difference struct {
	Thing, Here, File string // Thing is what --take names
	Why               string // why it stays also with --take
	Taken             bool
}

// Plan is what a restore would do. With Refusals nothing is written.
type Plan struct {
	Fates             []Fate
	Made              []string // teams that are made anew
	Differs           []Difference
	Cleaned, Refusals []string // environments that a block of the file cleans up; why nothing is written
	writes            []Write
	gifts             map[string]bool    // who gets something, as the first look had it
	had               map[entryAt]string // the entries of who is approved and gets more, as the first look had them
}

// entryAt is the entry of one person in a team, or without a team among the global admins.
type entryAt struct{ team, key string }

// Writes says whether there is anything to write.
func (p Plan) Writes() bool { return len(p.writes) > 0 }

// givesRole says whether --give can give this person a role in the team.
func (r Restoring) givesRole(key, team string) bool {
	return slices.ContainsFunc(r.People, func(p Putting) bool {
		return Key(p.Provider, p.Number) == key && p.State == Approved && p.Doubt == "" && p.Teams[team] != ""
	})
}

// blocksThem says whether the file blocks who has this key.
func (r Restoring) blocksThem(key string) bool {
	return slices.ContainsFunc(r.People, func(p Putting) bool { return Key(p.Provider, p.Number) == key && p.State == Blocked })
}

// without is what a role of the team needs beside it: a file has every team that somebody is in.
func (r Restoring) without(team string) string {
	if _, is := r.Teams[team]; is {
		return ""
	}
	return ", with team " + team + " under teams,"
}

// CheckRepositories says why this can't be the choice of a team.
func CheckRepositories(text string) error {
	_, err := readChoice(text)
	return err
}

// CheckAccount says why a file can't name this account: a provider in another spelling would be another person.
func CheckAccount(provider, number string) error {
	if err := check(provider, number); err != nil {
		return err
	}
	issuer, err := Issuer(provider)
	if err != nil {
		return err
	}
	if issuer != provider {
		return fmt.Errorf("the provider %q is written %q", provider, issuer)
	}
	return nil
}

// Look reads everything and says what a restore would do.
func Look(k kube.Cluster, r Restoring, now time.Time) (Plan, error) {
	d, err := Read(k)
	if err != nil {
		return Plan{}, err
	}
	return planRestore(k, d, r, nil, now)
}

// PutBack writes what the first look had, and on a conflict less of it, never more. again says that it read and decided
// more than once. What a try takes back is written also when the rest is refused.
func PutBack(ctx context.Context, k kube.Cluster, r Restoring, first Plan, now time.Time) (again bool, err error) {
	tries := 0
	var refused error
	err = Change(ctx, k, Itself, func(d Directory) ([]Write, error) {
		tries++
		p, err := planRestore(k, d, r, &first, now)
		for _, cleaned := range p.Cleaned {
			if !slices.Contains(first.Cleaned, cleaned) {
				p.Refusals = append(p.Refusals, "a block would now clean up "+cleaned+", which wasn't shown")
			}
		}
		if err == nil && len(p.Refusals) > 0 {
			err = Denial("nothing more is written: " + strings.Join(p.Refusals, "; "))
		}
		refused = nil
		if err != nil {
			if back, failed := takenBack(d, r, &first, now); failed == nil && len(back) > 0 {
				refused = err
				return back, nil
			}
		}
		return p.writes, err
	})
	return tries > 1, errors.Join(refused, err)
}

// restoring collects one write for each object.
type restoring struct {
	d       Directory
	r       Restoring
	first   *Plan           // nil: the first look
	given   map[string]bool // keys
	now     time.Time
	plan    Plan
	admins  Write
	teams   map[string]*Write // of teams that are here
	made    map[string]*Write
	blocked []Write // the accounts and objects of who is blocked
	let     []Write // of who comes in
	blocks  map[string]bool
}

// newRestoring is a plan in which nothing is decided yet.
func newRestoring(d Directory, r Restoring, first *Plan, now time.Time) (*restoring, error) {
	given, err := r.given()
	if err != nil {
		return nil, err
	}
	return &restoring{d: d, r: r, first: first, given: given, now: now, teams: map[string]*Write{}, made: map[string]*Write{}, blocks: map[string]bool{},
		admins: Write{Name: kindAdmins, Kind: kindAdmins, version: d.adminsVersion, Fields: map[string]string{}},
		plan:   Plan{gifts: map[string]bool{}, had: map[entryAt]string{}}}, nil
}

// takenBack are only the writes that take back: nothing of them gives.
func takenBack(d Directory, r Restoring, first *Plan, now time.Time) ([]Write, error) {
	c, err := newRestoring(d, r, first, now)
	if err != nil {
		return nil, err
	}
	c.takeBack()
	return c.ordered(), nil
}

// planRestore decides what to write; first is what was shown, on a try after it. It lists the environments, and changes
// nothing.
func planRestore(k kube.Cluster, d Directory, r Restoring, first *Plan, now time.Time) (Plan, error) {
	c, err := newRestoring(d, r, first, now)
	if err != nil {
		return Plan{}, err
	}
	if first != nil {
		c.takeBack()
	}
	// A team that isn't here is made on another list, with or without people.
	if !r.Same {
		for _, name := range slices.Sorted(maps.Keys(r.Teams)) {
			if _, is := d.Teams[name]; !is {
				if err := c.make(name); err != nil {
					return Plan{}, err
				}
			}
		}
	}
	for _, p := range r.People {
		if err := c.person(p); err != nil {
			return Plan{}, err
		}
	}
	if err := c.differs(); err != nil {
		return Plan{}, err
	}
	c.plan.writes = c.ordered()
	for _, w := range c.plan.writes {
		if d.skipped[w.Name] {
			c.refuse("configmap %s in %s is in the way, and isn't a valid one; look at it with kubectl and remove it", w.Name, Namespace)
		}
	}
	if len(c.plan.writes) > 0 {
		if err := c.cleanUps(k); err != nil {
			return Plan{}, err
		}
	}
	return c.plan, nil
}

// given are the keys that --give names.
func (r Restoring) given() (map[string]bool, error) {
	keys := map[string]bool{}
	for _, text := range r.Give {
		var byName, byNumber []string
		for _, p := range r.People {
			if text != "" && p.Name == text {
				byName = append(byName, Key(p.Provider, p.Number))
			}
			if text != "" && p.Number == text {
				byNumber = append(byNumber, Key(p.Provider, p.Number))
			}
		}
		found := byNumber
		if len(found) == 0 {
			found = byName
		}
		switch {
		case len(found) == 0:
			return nil, Denial(fmt.Sprintf("--give %q: the file has nobody with that name or number", text))
		case len(found) > 1 && len(byNumber) == 0:
			return nil, Denial(fmt.Sprintf("--give %q: two have that name; give the number", text))
		case len(found) > 1:
			return nil, Denial(fmt.Sprintf("--give %q: two have that number; take the other one out of the file", text))
		}
		keys[found[0]] = true
	}
	return keys, nil
}

func (c *restoring) refuse(sentence string, args ...any) {
	if text := fmt.Sprintf(sentence, args...); !slices.Contains(c.plan.Refusals, text) {
		c.plan.Refusals = append(c.plan.Refusals, text)
	}
}

// may says whether the first look had this.
func (c *restoring) may(gift string) bool {
	if c.first != nil && !c.first.gifts[gift] {
		return false
	}
	c.plan.gifts[gift] = true
	return true
}

// person decides about one of the file.
func (c *restoring) person(p Putting) error {
	key := Key(p.Provider, p.Number)
	object := "person-" + key
	who := cmp.Or(kube.OneLine(p.Name, 60), "number "+p.Number)
	if c.d.skipped[object] {
		c.refuse("%s: configmap %s in %s is passed over; ploceus people says why, correct or remove it", who, object, Namespace)
		return nil
	}
	old := c.here(key)
	switch old.State {
	case "", Waiting, Refused, Approved, Blocked:
	default:
		c.refuse("%s has the state %q in configmap %s of %s, which means nothing; correct it first", who, kube.OneLine(old.State, 40), object, Namespace)
		return nil
	}
	fate := Fate{Person: p.KeptPerson, Here: c.d.describe(key, old.State)}
	given := c.given[key]
	// --give of what can't give anything is a mistake, and only the first look says so.
	nothing := func(why string) {
		if given && c.first == nil {
			c.refuse("--give %s: %s", who, why)
		}
	}
	defer func() { c.plan.Fates = append(c.plan.Fates, fate) }()
	switch {
	case p.State == Blocked:
		nothing("the file blocks them, so --give gives nothing")
		switch old.State {
		case Approved:
			fate.Stays = "approved here, the file blocks them: a global admin blocks them on the page if that is meant"
		case Blocked:
		default:
			return c.block(p, key, &fate)
		}
	case p.Doubt != "":
		nothing("they get nothing: " + p.Doubt)
		fate.NotGiven = "everything: " + p.Doubt
	case p.State != Approved:
		nothing("the file has no state that gives anything")
		fate.NotGiven = "everything: the state in the file means nothing"
	case old.State == Blocked:
		if given && c.first == nil {
			c.refuse("--give %s: unblock them on the page first", who)
		}
		fate.Stays = "blocked here"
	case old.State == Approved:
		return c.more(p, key, &fate)
	case old.State != Refused && !c.r.Same, given:
		return c.letIn(p, key, &fate)
	default:
		fate.Withheld = append([]string{"let in"}, rights(p.KeptPerson)...)
	}
	return nil
}

// here is the person as they are now; a request or refusal that is over has no state.
func (c *restoring) here(key string) Person {
	old, known := c.d.People[key]
	if !known || old.Gone(c.now) {
		old.State = ""
	}
	return old
}

// rights are what a file gives beside being let in.
func rights(p KeptPerson) (all []string) {
	for _, team := range slices.Sorted(maps.Keys(p.Teams)) {
		all = append(all, roleText(p.Teams[team], team))
	}
	if p.Admin {
		all = append(all, "global admin")
	}
	return all
}

func roleText(role, team string) string {
	if role == TeamAdmin {
		return "admin of " + team
	}
	return "member of " + team
}

// describe is what holds for a key here.
func (d Directory) describe(key, state string) string {
	if state == "" {
		return "not on the list"
	}
	all := []string{state}
	for _, team := range d.TeamNames() {
		if role := cmp.Or(d.Teams[team].Roles[key], d.Teams[team].Blocked[key]); role != "" {
			all = append(all, roleText(role, team))
		}
	}
	if d.Admins[key] {
		all = append(all, "global admin")
	}
	return strings.Join(all, ", ")
}

func rank(role string) int {
	return slices.Index([]string{"", Member, TeamAdmin}, role)
}

// more gives who is approved what the file has beside what holds here: with --give, but for the first admin of a new list.
func (c *restoring) more(p Putting, key string, fate *Fate) error {
	given := c.given[key]
	first := !c.r.Same && c.d.People[key].By == installation
	more := 0
	for _, team := range slices.Sorted(maps.Keys(p.Teams)) {
		role := p.Teams[team]
		here := c.d.Teams[team].Roles[key]
		if rank(here) >= rank(role) {
			continue
		}
		more++
		_, there := c.d.Teams[team]
		if !given && !(first && !there) {
			fate.Withheld = append(fate.Withheld, roleText(role, team))
			continue
		}
		c.note(entryAt{team, key}, c.d.Teams[team].entries)
		if err := c.role(team, key, role, fate); err != nil {
			return err
		}
	}
	if p.Admin && !c.d.Admins[key] {
		more++
		switch {
		case !given:
			fate.Withheld = append(fate.Withheld, "global admin")
		case c.may("admin:" + key):
			fate.Gets = append(fate.Gets, "global admin")
			c.note(entryAt{"", key}, c.d.grants)
			if err := c.grant(key); err != nil {
				return err
			}
		}
	}
	// A block meanwhile must end the write: who gets more has their own object written, after the teams, as it was read.
	// Nothing in it changes.
	if len(fate.Gets) > 0 {
		c.let = append(c.let, Write{Name: "person-" + key, Kind: kindPerson, version: c.d.People[key].version, Fields: map[string]string{}})
	}
	// Run again after a stop, who was given has it already: that is no mistake.
	if given && more == 0 && c.first == nil && !c.d.wasRestored(key) {
		c.refuse("--give %s: the file gives them nothing that they don't have", cmp.Or(kube.OneLine(p.Name, 60), p.Number))
	}
	if less := c.d.less(p.KeptPerson, key); less != "" {
		fate.Stays = "approved here, with more than the file has: " + less
	}
	return nil
}

// less is what holds here and the file doesn't give: none of it is taken.
func (d Directory) less(p KeptPerson, key string) string {
	var all []string
	for _, team := range d.TeamNames() {
		if role := d.Teams[team].Roles[key]; rank(role) > rank(p.Teams[team]) {
			all = append(all, roleText(role, team))
		}
	}
	if d.Admins[key] && !p.Admin {
		all = append(all, "global admin")
	}
	return strings.Join(all, ", ")
}

// wasRestored says whether a restore wrote something of this person.
func (d Directory) wasRestored(key string) bool {
	by := func(raw string) bool {
		var entry struct{ By string }
		return json.Unmarshal([]byte(raw), &entry) == nil && entry.By == restored
	}
	if d.People[key].By == restored || by(d.grants[key]) {
		return true
	}
	for _, t := range d.Teams {
		if by(t.entries[key]) {
			return true
		}
	}
	return false
}

func (c *restoring) entry() (string, error) {
	raw, err := json.Marshal(map[string]string{"by": restored, "at": c.now.UTC().Format(time.RFC3339)})
	return string(raw), err
}

func (c *restoring) grant(key string) (err error) {
	c.admins.Fields[key], err = c.entry()
	return err
}

// make makes the team of the file, with what was decided about it.
func (c *restoring) make(name string) error {
	if c.made[name] != nil || !c.may("team:"+name) {
		return nil
	}
	t := c.r.Teams[name]
	w := Write{Name: teamPrefix + name, Kind: kindTeam, Fields: map[string]string{}}
	if t.Limits != nil {
		l := *t.Limits
		if l.has(environments) || l.has(memoryGi) || l.has(sleepAfter) {
			entry, err := entryOf(l, restored, c.now)
			if err != nil {
				return err
			}
			w.Fields[limitsEntry] = entry
		}
		if names := noneOf(strings.Join(l.NoLimit, ","), l); len(names) > 0 {
			w.Fields[noLimitEntry] = strings.Join(names, ",")
		}
	}
	// No entry is the default of the values, which can be wider than what was chosen. A choice that isn't taken, or
	// something unknown that can say who may deploy what, is an empty one: it reads as unreadable, so the team gets
	// nothing from any organisation until somebody chooses.
	_, err := readChoice(t.Repositories)
	switch {
	case t.Doubt, t.Repositories != "" && (err != nil || name == All):
		w.Fields[catalogEntry] = ""
	case t.Repositories != "":
		w.Fields[catalogEntry] = t.Repositories
	}
	c.made[name] = &w
	c.plan.Made = append(c.plan.Made, name)
	return nil
}

// role writes the role of the file into a team, one that is here or is made.
func (c *restoring) role(team, key, role string, fate *Fate) error {
	t, there := c.d.Teams[team]
	if !there {
		if err := c.make(team); err != nil {
			return err
		}
		if c.made[team] == nil {
			return nil
		}
	}
	if !c.may("role:" + team + ":" + key + ":" + role) {
		return nil
	}
	fate.Gets = append(fate.Gets, roleText(role, team))
	var old struct{ Role string }
	if raw, is := t.entries[key]; is && json.Unmarshal([]byte(raw), &old) == nil && old.Role == role {
		return nil
	}
	w, err := give(team, t, key, role, restored, c.now)
	if err != nil {
		return err
	}
	into := c.made[team]
	if there {
		into = c.patch(team)
	}
	maps.Copy(into.Fields, w.Fields)
	return nil
}

// patch is the write of a team that is here.
func (c *restoring) patch(team string) *Write {
	if c.teams[team] == nil {
		w := teamWrite(team, c.d.Teams[team])
		w.Fields = map[string]string{}
		c.teams[team] = &w
	}
	return c.teams[team]
}

// leave takes away what was left behind for who doesn't count now, but for what the file gives: it would count again.
func (c *restoring) leave(key string, keeps map[string]string) {
	for _, team := range c.d.TeamNames() {
		if _, is := c.d.Teams[team].entries[key]; is && keeps[team] == "" {
			w := c.patch(team)
			w.Null = append(w.Null, key)
		}
	}
}

// note keeps what the first look saw of an entry that is replaced.
func (c *restoring) note(h entryAt, entries map[string]string) {
	if raw, is := entries[h.key]; is && c.first == nil {
		c.plan.had[h] = raw
	}
}

// takeBack is for who was let in by the first try and is blocked or refused by now, and for who is blocked by now and
// was to get more: what this run wrote would count after an unblock.
func (c *restoring) takeBack() {
	for _, p := range c.r.People {
		// Who the file blocks gets their roles with the block, and keeps them: nobody else is let in or given more.
		if p.State != Approved {
			continue
		}
		key := Key(p.Provider, p.Number)
		state := c.here(key).State
		if state == Blocked || state == Refused && !c.given[key] && c.first.gifts["in:"+key] {
			c.undo(key)
		}
	}
}

// undo puts back what the first look saw where this run wrote for this person: an entry, or none.
func (c *restoring) undo(key string) {
	at := c.now.UTC().Format(time.RFC3339)
	mine := func(raw string) bool {
		var entry struct{ By, At string }
		return json.Unmarshal([]byte(raw), &entry) == nil && entry.By == restored && entry.At == at
	}
	back := func(w *Write, team string) {
		if raw, is := c.first.had[entryAt{team, key}]; is {
			w.Fields[key] = raw
		} else {
			w.Null = append(w.Null, key)
		}
	}
	for _, team := range c.d.TeamNames() {
		if mine(c.d.Teams[team].entries[key]) {
			back(c.patch(team), team)
		}
	}
	if mine(c.d.grants[key]) {
		back(&c.admins, "")
	}
}

// write is that of a person, new or as read.
func (c *restoring) write(p Putting, key, state string) Write {
	old, known := c.d.People[key]
	w := Write{Name: "person-" + key, Kind: kindPerson, version: old.version,
		Fields: map[string]string{"state": state, "decided": c.now.UTC().Format(time.RFC3339), "by": restored}}
	gone := !known || old.Gone(c.now)
	if p.Name != "" && (gone || old.Login == "") {
		w.Fields["login"] = p.Name
	}
	if !known {
		w.Fields["issuer"], w.Fields["subject"] = p.Provider, p.Number
	} else if state == Blocked || old.State != Waiting || gone {
		w.Null = []string{"sessions"}
	}
	return w
}

// letIn lets in who isn't approved, with all that the file gives.
func (c *restoring) letIn(p Putting, key string, fate *Fate) error {
	if !c.may("in:" + key) {
		return nil
	}
	fate.Gets = []string{"let in"}
	c.leave(key, p.Teams)
	for _, team := range slices.Sorted(maps.Keys(p.Teams)) {
		if err := c.role(team, key, p.Teams[team], fate); err != nil {
			return err
		}
	}
	_, named := c.d.grants[key]
	switch {
	case p.Admin && c.may("admin:"+key):
		fate.Gets = append(fate.Gets, "global admin")
		if !named {
			if err := c.grant(key); err != nil {
				return err
			}
		}
	case named:
		c.admins.Null = append(c.admins.Null, key)
	}
	c.let = append(c.let, c.write(p, key, Approved))
	return nil
}

// block blocks as the page does. Only on another list the roles of the file come along: they count after an unblock.
func (c *restoring) block(p Putting, key string, fate *Fate) error {
	// Somebody unblocked meanwhile stays so.
	if !c.may("block:" + key) {
		return nil
	}
	fate.Blocks = true
	c.blocks[key] = true
	keeps := map[string]string{}
	if !c.r.Same && p.Doubt == "" {
		keeps = p.Teams
	}
	c.leave(key, keeps)
	for _, team := range slices.Sorted(maps.Keys(keeps)) {
		if err := c.role(team, key, keeps[team], fate); err != nil {
			return err
		}
	}
	if len(keeps) < len(p.Teams) || p.Admin {
		fate.NotGiven = "the roles of the file: " + strings.Join(rights(p.KeptPerson), ", ")
		if len(keeps) == len(p.Teams) {
			fate.NotGiven = "the right of a global admin"
		}
	}
	if _, named := c.d.grants[key]; named {
		c.admins.Null = append(c.admins.Null, key)
	}
	c.blocked = append(c.blocked, accountGone(key), c.write(p, key, Blocked))
	return nil
}

// differs compares the limits and repositories of the file with those that are here, and writes those that --take names.
func (c *restoring) differs() error {
	for _, name := range slices.Sorted(maps.Keys(c.r.Teams)) {
		if err := c.limits(name); err != nil {
			return err
		}
		if err := c.repositories(name); err != nil {
			return err
		}
	}
	return nil
}

// cantTake says why --take can't give anything of this team; the first look refuses it then.
func (c *restoring) cantTake(thing, name, own string) string {
	why := own
	_, there := c.d.Teams[name]
	switch {
	case c.r.Teams[name].Doubt:
		why = "something of team " + name + " isn't known to this version"
	case !there && c.made[name] == nil:
		why = "team " + name + " isn't here and isn't made"
	}
	// A team that changes or goes meanwhile ends no second try.
	if why != "" && c.r.Take[thing] && c.first == nil {
		c.refuse("--take %s: %s", thing, why)
	}
	return why
}

func (c *restoring) limits(name string) error {
	thing := "limits/" + name
	why := c.cantTake(thing, name, "")
	t, there := c.d.Teams[name]
	if !there {
		return nil
	}
	here, file := t.ownLimits(), *cmp.Or(c.r.Teams[name].Limits, &Limits{})
	if here.same(file) {
		return nil
	}
	if file.None() {
		why = "the file has none"
	}
	return c.differ(t, Difference{Thing: thing, Here: here.InWords(), File: file.InWords(), Why: why}, []string{limitsEntry, noLimitEntry},
		func() ([]Write, error) {
			return limitTeam(TeamChange{Team: name, By: restored, Limits: file, Shown: t.Limits}, t, c.now)
		})
}

func (c *restoring) repositories(name string) error {
	thing, text := "repositories/"+name, c.r.Teams[name].Repositories
	file, err := readChoice(text)
	own := ""
	switch {
	case text != "" && err != nil:
		own = "the choice of the file can't be read"
	case text != "" && name == All:
		own = `a team that is called "` + All + `" can't choose`
	}
	why := c.cantTake(thing, name, own)
	t, there := c.d.Teams[name]
	if !there {
		return nil
	}
	raw, is := t.entries[catalogEntry]
	here, _ := readChoice(raw)
	words := func(choice Choice, has bool) string {
		switch {
		case !has:
			return "none of its own"
		case choice.Unreadable:
			return "can't be read"
		}
		return strings.Join(choice.Repositories, ", ")
	}
	switch {
	case !is && text == "":
		return nil
	case is && text != "" && here.Unreadable == file.Unreadable && slices.Equal(here.Repositories, file.Repositories):
		return nil
	case text == "":
		why = "the file has none"
	}
	d := Difference{Thing: thing, Here: words(here, is), File: words(file, text != ""), Why: why}
	return c.differ(t, d, []string{catalogEntry}, func() ([]Write, error) {
		return chooseTeam(TeamChange{Team: name, Repositories: file.Repositories, ShownRepositories: t.Choice.Repositories}, t)
	})
}

// differ notes a difference and, when --take names it, merges its write into that of the team. entries are those that it
// replaces: what somebody sets there meanwhile stays.
func (c *restoring) differ(t Team, d Difference, entries []string, write func() ([]Write, error)) error {
	name := d.Thing[strings.Index(d.Thing, "/")+1:]
	seen := map[string]string{}
	for _, entry := range entries {
		if raw, is := t.entries[entry]; is {
			seen[entry] = raw
		}
	}
	raw, err := json.Marshal(seen)
	if err != nil {
		return err
	}
	if d.Why == "" && c.r.Take[d.Thing] {
		if !c.may(d.Thing + ":" + string(raw)) {
			return nil
		}
		writes, err := write()
		if err != nil {
			return err
		}
		for _, w := range writes {
			into := c.patch(name)
			maps.Copy(into.Fields, w.Fields)
			into.Null = append(into.Null, w.Null...)
		}
		d.Taken = true
	}
	c.plan.Differs = append(c.plan.Differs, d)
	return nil
}

// ordered is the order of the writes: the global admins, the teams, then the people, who is blocked first. The object of
// a person turns on everything at once, so stopped anywhere each one is wholly in or not at all.
func (c *restoring) ordered() []Write {
	var writes []Write
	if len(c.admins.Fields) > 0 || len(c.admins.Null) > 0 {
		writes = append(writes, c.admins)
	}
	for _, name := range slices.Sorted(maps.Keys(c.made)) {
		writes = append(writes, *c.made[name])
	}
	for _, name := range slices.Sorted(maps.Keys(c.teams)) {
		if w := c.teams[name]; len(w.Fields) > 0 || len(w.Null) > 0 {
			writes = append(writes, *w)
		}
	}
	return slices.Concat(writes, c.blocked, c.let)
}

// after is the directory once these are written.
func (d Directory) after(writes []Write) Directory {
	a := d
	a.People, a.Admins, a.unread, a.Problems = maps.Clone(d.People), map[string]bool{}, map[string]bool{}, nil
	a.grants = map[string]string{}
	maps.Copy(a.grants, d.grants)
	a.Teams = map[string]Team{}
	for name, t := range d.Teams {
		entries := map[string]string{}
		maps.Copy(entries, t.entries)
		t.entries = entries
		a.Teams[name] = t
	}
	apply := func(entries map[string]string, w Write) {
		maps.Copy(entries, w.Fields)
		for _, name := range w.Null {
			delete(entries, name)
		}
	}
	for _, w := range writes {
		switch {
		case w.account:
		case w.Kind == kindAdmins:
			a.admins = true
			apply(a.grants, w)
		case w.Kind == kindTeam:
			name := strings.TrimPrefix(w.Name, teamPrefix)
			t := a.Teams[name]
			if t.entries == nil {
				t.entries = map[string]string{}
			}
			apply(t.entries, w)
			a.Teams[name] = t
		case w.Kind == kindPerson:
			key := strings.TrimPrefix(w.Name, "person-")
			p := a.People[key]
			p.Key, p.State = key, cmp.Or(w.Fields["state"], p.State)
			p.Issuer, p.Subject = cmp.Or(w.Fields["issuer"], p.Issuer), cmp.Or(w.Fields["subject"], p.Subject)
			p.Login = cmp.Or(w.Fields["login"], p.Login)
			a.People[key] = p
		}
	}
	for name, t := range a.Teams {
		t.Roles, t.Blocked = map[string]string{}, map[string]string{}
		a.Teams[name] = t
	}
	a.countRoles()
	for key := range a.grants {
		if a.People[key].State == Approved {
			a.Admins[key] = true
		}
	}
	return a
}

// cleanUps refuses a restore that would clean up an environment whose owner the file doesn't block: after all writes, and
// after each one, as the server looks in between.
func (c *restoring) cleanUps(k kube.Cluster) error {
	var list struct{ Items []kube.Namespace }
	if err := k.In("").Get(&list, "namespaces", "-l", kube.EnvLabel+"=true"); err != nil {
		return fmt.Errorf("the environments can't be listed, so nothing is written: %w", err)
	}
	closes := func(d Directory, n kube.Namespace) string {
		return d.Closes(d.People[n.Metadata.Labels[kube.PersonLabel]].Issuer, n)
	}
	var open []kube.Namespace
	for _, n := range list.Items {
		if closes(c.d, n) == "" {
			open = append(open, n)
		}
	}
	found, end := map[string]bool{}, c.d.after(c.plan.writes)
	for i := range c.plan.writes {
		then := c.d.after(c.plan.writes[:i+1])
		for _, n := range open {
			why, name := closes(then, n), n.Metadata.Name
			if why == "" || found[name] {
				continue
			}
			found[name] = true
			key := n.Metadata.Labels[kube.PersonLabel]
			owner := cmp.Or(kube.OneLine(then.People[key].Login, 60), key)
			if then.People[key].State == Blocked && c.blocks[key] {
				c.plan.Cleaned = append(c.plan.Cleaned, fmt.Sprintf("%s of %s", name, owner))
				continue
			}
			if closes(end, n) == "" {
				c.refuse("environment %s of %s would be cleaned up halfway, as %s: restore first without \"admin: true\" in the file, then as it is, with --give", name, owner, why)
				continue
			}
			team := n.Metadata.Labels[kube.TeamLabel]
			if then.People[key].State == Approved && c.r.blocksThem(key) {
				c.refuse("environment %s of %s would be cleaned up, as %s, and the file blocks them, which gives no role: change their state in the file, with a role there, and give them with --give, or delete the environment", name, owner, why)
				continue
			}
			if c.r.givesRole(key, team) {
				c.refuse("environment %s of %s would be cleaned up, as %s: give %s with --give too, or delete the environment", name, owner, why, owner)
				continue
			}
			c.refuse("environment %s of %s would be cleaned up, as %s, and the file gives them no role there: write one for number %s at %s into the file%s and give them with --give, or delete the environment",
				name, owner, why, kube.OneLine(then.People[key].Subject, 255), kube.OneLine(then.People[key].Issuer, 200), c.r.without(team))
		}
	}
	return nil
}
