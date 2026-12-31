package api

// What holds only for the server in the cluster, where there is no laptop.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/fetch"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
	"sigs.k8s.io/yaml"
)

// Place says where this runs, so that the page offers only what works there.
type Place struct {
	Cluster bool `json:"cluster" doc:"the server in the cluster"`
	Deploys bool `json:"deploys" doc:"deploys can be started here"`
	// Only github.com: the stand-in and others that speak like it have no name of their own here.
	SignIn string `json:"signIn,omitempty" enum:"github" doc:"where signing in goes, when that is github.com"`
}

func (s *Service) place(context.Context, None) (Place, error) {
	here := Place{Cluster: s.Laptop == nil, Deploys: s.Laptop != nil || jobs.Configured()}
	if s.Laptop == nil {
		// Never settings.Provider(): anybody may ask this, and that asks an OpenID provider.
		if settings, err := s.settings(); err == nil && settings.Issuer == people.GitHub {
			here.SignIn = "github"
		}
	}
	return here, nil
}

// listed is the catalog of the server, which an admin writes. What an entry needs takes the repository, which the server
// can't read.
func (s *Service) listed(ctx context.Context) ([]Item, error) {
	return shared(ctx, s, "catalog", func(ctx context.Context) ([]Item, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return nil, err
		}
		entries, err := catalog.Read(k)
		if err != nil {
			return nil, err
		}
		// What keeps the organisations away only empties their part.
		entries, _ = s.withOrganisations(k, entries)
		items := []Item{}
		for _, e := range entries {
			item := Item{Name: e.Name, Description: e.Description, Repository: e.Link(), Branch: e.Branch, Needs: []string{}, Teams: e.Teams}
			if slices.Contains(e.Teams, people.All) {
				item.Teams = []string{people.All}
			}
			if problem := e.Problem(); problem != nil {
				item.Blocker, item.Branch = problem.Error(), ""
			}
			items = append(items, item)
		}
		return items, nil
	})
}

// withOrganisations adds the repositories of the organisations of the values and of the teams. The second answer says
// which teams get none for now, and why.
func (s *Service) withOrganisations(k kube.Cluster, entries []catalog.Entry) ([]catalog.Entry, catalog.Unreads) {
	if s.Organisations == nil {
		return entries, nil
	}
	data, err := lifetime.Defaults(k)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ploceus-defaults can't be read:", err)
		return entries, catalog.Unreads{"": catalog.ValuesUnread}
	}
	d, err := s.directory()
	if err != nil {
		return entries, catalog.Unreads{"": catalog.ChoicesUnread}
	}
	return s.Organisations.With(entries, data, d.Choices())
}

// hasTeam says whether who asks hears of the organisations: somebody with a role in a team, or a global admin.
func hasTeam(ctx context.Context) bool {
	a, _ := ctx.Value(askedKey{}).(asked)
	return len(a.who.Actor.Roles) > 0 || can(ctx, people.RightGlobal, where{}) == nil
}

// organisations says what the server knows of the organisations: to who has a team those of the values and of their
// teams, and to global admins all of them, with who chose them.
func (s *Service) organisations(ctx context.Context, _ None) ([]Organisation, error) {
	if s.Laptop != nil || !hasTeam(ctx) {
		return []Organisation{}, nil
	}
	all, err := shared(ctx, s, "organisations", s.knownOrganisations)
	if err != nil {
		return nil, err
	}
	global := can(ctx, people.RightGlobal, where{}) == nil
	theirs := func(team string) bool {
		return can(ctx, people.RightCreate, where{Spot: people.Spot{Team: team}}) == nil
	}
	moment := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	list := []Organisation{}
	for _, o := range all {
		if !global && !o.Default && !slices.ContainsFunc(o.Teams, theirs) {
			continue
		}
		one := Organisation{Name: o.Name, Repositories: o.Repositories, ReadAt: moment(o.ReadAt), Problem: o.Problem, NextAt: moment(o.NextAt)}
		if global {
			one.Teams = o.Teams
		}
		var said []string
		if one.Problem != "" {
			said = []string{one.Problem}
		}
		for _, team := range o.Teams {
			if missing := o.Missing[team]; missing != nil && theirs(team) {
				said = append(said, notHere(team, missing))
			}
		}
		one.Problem = strings.Join(said, ". ")
		list = append(list, one)
	}
	return list, nil
}

// notHere is what a team chose that this list has no public repository of, with what to do about it.
func notHere(team string, names []string) string {
	are := "which isn't a public repository of this list"
	if len(names) > 1 {
		are = "which aren't public repositories of this list"
	}
	return fmt.Sprintf("team %s chose %s, %s; an admin of the team corrects it with %q on the page of the teams", team, and(names), are, "Repositories")
}

// and names them as words say them: "a", "a and b", "a, b and c".
func and(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// knownOrganisations is all of them, the same for everybody who hears of some.
func (s *Service) knownOrganisations(ctx context.Context) ([]catalog.Organisation, error) {
	k, err := s.admin(ctx)
	if err != nil {
		return nil, err
	}
	data, err := lifetime.Defaults(k)
	if err != nil {
		return nil, err
	}
	d, err := s.directory()
	if err != nil {
		return nil, err
	}
	entries, err := catalog.Read(k)
	if err != nil {
		return nil, err
	}
	list := s.Organisations.State(data, d.Choices())
	if held := catalog.Held(entries, data, d.Choices()); held != "" {
		for i := range list { // it isn't GitHub that is waited for
			list[i].Problem, list[i].NextAt, list[i].Missing = held, time.Time{}, nil
		}
	}
	return list, nil
}

// teamsOfTheirs are those of the teams of an entry that who asks hears of: their own, and all when they have a team.
func teamsOfTheirs(ctx context.Context, teams []string) []string {
	a, _ := ctx.Value(askedKey{}).(asked)
	var theirs []string
	for _, team := range teams {
		if team == people.All && len(a.who.Actor.Roles) > 0 || team != people.All && can(ctx, people.RightCreate, where{Spot: people.Spot{Team: team}}) == nil {
			theirs = append(theirs, team)
		}
	}
	return theirs
}

// found is the catalog as who asks gets it: a global admin all of it, others what a team of theirs may deploy. The list
// that it is made from is kept for everybody, and stays as it is.
func found(ctx context.Context, all []Item) []Item {
	if can(ctx, people.RightGlobal, where{}) == nil {
		return all
	}
	items := []Item{}
	for _, item := range all {
		if item.Teams = teamsOfTheirs(ctx, item.Teams); item.Teams != nil {
			items = append(items, item)
		}
	}
	return items
}

// inCatalog says whether who asks finds the entry in their catalog.
func inCatalog(ctx context.Context, e catalog.Entry) bool {
	return can(ctx, people.RightGlobal, where{}) == nil || teamsOfTheirs(ctx, e.Teams) != nil
}

// notForTeam says why the server doesn't deploy a repository into an environment of this team. listed says whether it is
// an entry of ploceus-catalog, and not one that another team chose.
func notForTeam(e catalog.Entry, listed bool, ns, team string) error {
	switch {
	case team == "":
		return Problem{http.StatusConflict, "the server deploys only into environments of a team, which " + ns + " isn't; on your own machine: ploceus deploy <folder> -n " + ns}
	case !e.Allows(team) && !listed:
		return Problem{http.StatusConflict, fmt.Sprintf("environment %s is of team %s, which doesn't get %s; an admin of the team chooses its repositories", ns, team, e.Name)}
	case !e.Allows(team):
		return Problem{http.StatusConflict, fmt.Sprintf("environment %s is of team %s, which may not deploy %s; a cluster admin adds %s to its teams in the catalog", ns, team, e.Name, team)}
	}
	return nil
}

// teamOf reads the team of an environment anew, with the cluster of a change: a kept answer can be of before it changed.
func teamOf(k kube.Cluster, ns string) (string, error) {
	n, err := namespaceIn(k, ns)
	if err != nil {
		return "", err
	}
	at, err := environmentIn(n, ns)
	return at.Team, err
}

// ofANewOne tells whether who asks can make an environment in the team that they name. Its environment need not exist.
func (s *Service) ofANewOne(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		team, owner := c.team, c.what
		c.there = func(context.Context) (where, string, error) {
			at := where{Spot: people.Spot{Team: team}}
			if owner != "" { // without one there is a team: the check of the input asks for either
				return at, "", Problem{http.StatusBadRequest, "leave out the owner: an environment that is made here belongs to who signed in"}
			}
			d, err := s.directory()
			if err != nil {
				return at, "", err
			}
			if _, exists := d.Teams[team]; !exists {
				return at, "", Problem{http.StatusBadRequest, "there is no team " + team + "; pick another one"}
			}
			return at, "", nil
		}
		return c, nil
	}
	return r
}

// mayMake is people.Directory.MayMake as an answer.
func mayMake(d people.Directory, key, team, issuer string) error {
	var denied people.Denial
	var barred people.NoRight
	switch err := d.MayMake(key, team, issuer); {
	case errors.As(err, &barred):
		return Problem{http.StatusForbidden, err.Error()}
	case errors.As(err, &denied):
		return Problem{http.StatusBadRequest, err.Error()}
	case err != nil:
		return Problem{http.StatusForbidden, notApproved}
	}
	return nil
}

// createHere makes an environment for who asks. The Namespace, which says whose it is, is made under the lock of the
// people and on what was just read: not in a team that was removed meanwhile, and not by who lost their place in it. The
// rest, which can wait minutes for variables, comes after.
func (s *Service) createHere(ctx context.Context, in inCreate) (Output, error) {
	settings, err := s.settings()
	if err != nil {
		return Output{}, err
	}
	k, err := s.keeper()
	if err != nil {
		return Output{}, err
	}
	// Before the Namespace is made: with a policy that can't be read it would stay without the rest.
	policy, err := lifetime.ReadPolicy(k)
	if err != nil {
		return Output{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	var n kube.Namespace
	err = s.held(ctx, people.For(a.who.Key), func(d people.Directory) error {
		if err := mayMake(d, a.who.Key, in.Team, settings.Issuer); err != nil {
			return err
		}
		n, err = lifetime.Claim(k, in.NS, lifetime.Holder{Person: a.who.Key, Team: in.Team, Owner: ownerName(d.People[a.who.Key].Login, a.who.Key),
			Own: policy.Capped(d.Teams[in.Team].Limits.Times())},
			func() error { return room(k, d, in.Team) })
		// Whose the other one is, who asks may not see.
		if clash := (lifetime.Clash{}); errors.As(err, &clash) {
			return Problem{http.StatusConflict, "the name " + in.NS + " can't be told apart from another one in addresses; pick another one"}
		}
		if taken := (lifetime.OfTheIngress{}); errors.As(err, &taken) {
			return Problem{http.StatusConflict, taken.Error()}
		}
		// Of a name that is taken, only who may see what has it is told why.
		if err != nil && n.Metadata.Name != "" {
			who, row := a.who, a.route
			who.Actor, row.Right = d.Actor(a.who.Key, settings.Issuer), people.RightSee
			if allowed(who, row, whereIs(n)) != nil {
				return Problem{http.StatusConflict, "the name " + in.NS + " is taken; pick another one"}
			}
		}
		return err
	})
	if err != nil {
		return Output{}, err
	}
	made, err := output(func(out io.Writer) error { return lifetime.CreateIn(out, k, n, policy) })
	s.capMemory(k, n)
	// The Namespace says whose it is from here, also when the rest didn't come.
	_, _ = s.bind(after(ctx), rights.Touched{Namespaces: []string{in.NS}})
	return made, err
}

// after is who asks, for what follows a write of theirs.
func after(ctx context.Context) people.Waiter {
	a, _ := ctx.Value(askedKey{}).(asked)
	return people.Begun(a.who.Key)
}

// held runs do under the lock of the people, on who was just read.
func (s *Service) held(ctx context.Context, by people.Waiter, do func(people.Directory) error) error {
	read := false
	err := s.People.Hold(ctx, by, func(d people.Directory) error {
		read = true
		return do(d)
	})
	switch {
	case errors.Is(err, people.ErrBusy):
		return tooMany
	case err != nil && !read:
		fmt.Fprintln(os.Stderr, "the people can't be read:", err)
		return Problem{http.StatusServiceUnavailable, "who may sign in can't be read; try again"}
	}
	return err
}

// ownerName makes a name at the provider fit a label and a command line. It is only shown: rights go by the key.
func ownerName(login, key string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(login))
	name = strings.Trim(name[:min(len(name), 40)], "-")
	return cmp.Or(name, key)
}

// deployHere starts the deploy of a repository of the catalog in a Job.
func (s *Service) deployHere(ctx context.Context, in inDeploy) (Started, error) {
	k, err := s.keeper()
	if err != nil {
		return Started{}, err
	}
	read, err := s.catalogNow(k)
	if err != nil {
		return Started{}, err
	}
	// Like the rest of the change, it goes on when the page is closed.
	team, err := teamOf(k, in.NS)
	if err != nil {
		return Started{}, err
	}
	entry, ref, err := pick(ctx, read, in.NS, team, in.Repo, in.Repository, in.Ref)
	if err != nil {
		return Started{}, err
	}
	return s.job(ctx, k, jobs.Request{NS: in.NS, Repo: in.Repo, Kind: jobs.Deploy, Ref: ref, Entry: entry})
}

// catalogAsRead is the catalog at one moment: what a deploy is looked up in.
type catalogAsRead struct {
	inFile, all []catalog.Entry // those of ploceus-catalog, and those with the organisations
	unread      catalog.Unreads
}

func (s *Service) catalogNow(k kube.Cluster) (catalogAsRead, error) {
	entries, err := catalog.Read(k)
	if err != nil {
		return catalogAsRead{}, err
	}
	inFile := slices.Clone(entries)
	entries, unread := s.withOrganisations(k, entries)
	return catalogAsRead{inFile, entries, unread}, nil
}

// pick is the entry and the ref that a deploy of repo into an environment of this team takes, or why there is none.
// repository is the address that the page showed, or nothing.
func pick(ctx context.Context, read catalogAsRead, ns, team, repo, repository, ref string) (catalog.Entry, string, error) {
	inFile, entries, unread := read.inFile, read.all, read.unread
	refused := func(err error) (catalog.Entry, string, error) { return catalog.Entry{}, "", err }
	// First the team of the environment, then the entry of that name that it gets: the same name can be another
	// repository for another team.
	named := func(more func(catalog.Entry) bool) int {
		return slices.IndexFunc(entries, func(e catalog.Entry) bool { return e.Name == repo && more(e) })
	}
	same := func(e catalog.Entry) bool { return repository == "" || catalog.Same(repository, e.Repository) }
	i := named(func(e catalog.Entry) bool { return e.Allows(team) && same(e) })
	if i < 0 {
		i = named(func(e catalog.Entry) bool { return e.Allows(team) })
	}
	if i < 0 {
		// Who doesn't find it in their catalog hears nothing else about it, so that names can't be guessed. Who has no
		// team never gets here but as a global admin: without a role in the team of the environment there is no right to
		// it.
		// While the team gets nothing from its organisations, what another team gets from one says nothing about it.
		held := unread.Of(team)
		if i = named(func(e catalog.Entry) bool {
			return inCatalog(ctx, e) && (held == nil || slices.ContainsFunc(inFile, func(f catalog.Entry) bool { return f.Name == e.Name && f.Repository == e.Repository }))
		}); i < 0 {
			if err := held; err != nil {
				return refused(Problem{http.StatusServiceUnavailable, err.Error()})
			}
			return refused(Problem{http.StatusNotFound, fmt.Sprintf("%q is not in the catalog", repo)})
		}
	} else if address := entries[i].Link(); address != "" && !same(entries[i]) {
		return refused(Problem{http.StatusConflict, fmt.Sprintf("%s is another repository now: %s; look at it again", repo, address)})
	}
	if problem := entries[i].Problem(); problem != nil {
		return refused(Problem{http.StatusConflict, problem.Error()})
	}
	listed := slices.ContainsFunc(inFile, func(e catalog.Entry) bool { return e.Name == entries[i].Name && e.Repository == entries[i].Repository })
	if err := notForTeam(entries[i], listed, ns, team); err != nil {
		return refused(err)
	}
	ref = cmp.Or(ref, entries[i].Branch)
	if ref == "" {
		return refused(Problem{http.StatusBadRequest, "give a branch or commit: the catalog names no branch for " + repo})
	}
	if err := fetch.CheckRef(ref); err != nil {
		return refused(Problem{http.StatusBadRequest, err.Error()})
	}
	return entries[i], ref, nil
}

// job starts a Job for who asks, and answers with its name.
func (s *Service) job(ctx context.Context, k kube.Cluster, r jobs.Request) (Started, error) {
	settings, err := jobs.FromEnv()
	if err != nil {
		return Started{}, Problem{http.StatusConflict, err.Error()}
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	r.By = a.who.Login
	name, err := jobs.Start(k, settings, r)
	return Started{name}, conflict(err)
}

// inItsOwnTime runs a route that may take minutes in places of its own, so that it holds up nobody who only asks.
func (s *Service) inItsOwnTime(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		c.hold = func(ctx context.Context) (func(), error) { return s.turn(ctx, &s.making) }
		return c, nil
	}
	return r
}

// turn waits for a place of places; giving it back ends what was kept of earlier answers.
func (s *Service) turn(ctx context.Context, places *recent) (func(), error) {
	release, err := places.slot(ctx)
	if err != nil {
		return nil, err
	}
	return func() {
		s.recent.drop()
		release()
	}, nil
}

// keeper opens the cluster as the server itself, to make, keep or remove an environment. Like changer, without the
// context of the request.
func (s *Service) keeper() (kube.Cluster, error) {
	k, err := kube.Admin()
	k.Steady, k.OwnClock = true, true
	if s.Laptop == nil {
		k.Limit = s.Limit
	}
	return k, err
}

// inEnvironmentOnly keeps a route of one environment to environments: a name without their label answers 404, so the API
// can't be used to look into other namespaces. A change also ends what was kept of earlier answers.
func (s *Service) inEnvironmentOnly(r Route) Route {
	read, changes := r.read, r.Changes
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		ns, run := req.PathValue("ns"), c.run
		c.there = func(ctx context.Context) (where, string, error) {
			at, err := s.isEnvironment(ctx, ns)
			return at, at.Team, mayNotLook(ns, err)
		}
		if changes {
			// Directly: a kept answer takes a place of its own, and this request holds one.
			c.fresh = func(ctx context.Context) (where, error) {
				n, err := s.namespace(ctx, ns)
				if err != nil {
					return where{ns: ns}, mayNotLook(ns, err)
				}
				return environmentIn(n, ns)
			}
			// Each change starts kubectl processes too. The wait ends with the request; a change that began goes on.
			c.hold = func(ctx context.Context) (func(), error) { return s.turn(ctx, &s.recent) }
		}
		c.run = func(ctx context.Context) (any, error) {
			v, err := run(ctx)
			return v, mayNotLook(ns, err)
		}
		return c, nil
	}
	return r
}

func noEnvironment(ns string) error {
	return Problem{http.StatusNotFound, fmt.Sprintf("there is no environment %q", ns)}
}

// isEnvironment says that ns is one, and where it is: of one from before without a person and a team.
func (s *Service) isEnvironment(ctx context.Context, ns string) (where, error) {
	if !kube.EnvironmentName(ns) {
		return where{ns: ns}, noEnvironment(ns)
	}
	kept, err := s.recent.get(ctx, "is/"+ns, func(ctx context.Context) (any, error) { return s.namespace(ctx, ns) })
	if err != nil {
		return where{ns: ns}, err
	}
	n, _ := kept.(kube.Namespace)
	return environmentIn(n, ns)
}

// namespace reads one; a name that there is none with gives an empty one.
func (s *Service) namespace(ctx context.Context, ns string) (kube.Namespace, error) {
	k, err := s.admin(ctx)
	if err != nil {
		return kube.Namespace{}, err
	}
	return namespaceIn(k, ns)
}

func namespaceIn(k kube.Cluster, ns string) (kube.Namespace, error) {
	var n kube.Namespace
	if err := k.Get(&n, "namespace", ns); err != nil && !strings.Contains(err.Error(), "NotFound") {
		return kube.Namespace{}, err
	}
	return n, nil
}

func environmentIn(n kube.Namespace, ns string) (where, error) {
	if !n.Managed() {
		return where{ns: ns}, noEnvironment(ns)
	}
	return whereIs(n), nil
}

// mayNotLook tells what to do about an environment that was made without the RoleBinding of the server.
func mayNotLook(ns string, err error) error {
	if !kube.Forbidden(err) {
		return err
	}
	return Problem{http.StatusForbidden, kube.MayNotLook(ns)}
}

// shared asks once for everybody on the server. On a laptop there is nobody to share with.
func shared[T any](ctx context.Context, s *Service, key string, ask func(context.Context) (T, error)) (T, error) {
	if s.Laptop != nil {
		return ask(ctx)
	}
	v, err := s.recent.get(ctx, key, func(ctx context.Context) (any, error) { return ask(ctx) })
	answer, _ := v.(T)
	return answer, err
}

// admin and developer open the cluster to read. On the server their calls end in time, and with whoever waits for them.
func (s *Service) admin(ctx context.Context) (kube.Cluster, error) {
	k, err := kube.Admin()
	return s.ending(ctx, k), err
}

func (s *Service) developer(ctx context.Context, ns string) (kube.Cluster, error) {
	k, err := kube.Developer(ns)
	return s.ending(ctx, k), err
}

// changer opens the cluster to change something: a change that began goes on, also when the page is closed.
func (s *Service) changer(ns string) (kube.Cluster, error) {
	k, err := kube.Developer(ns)
	k.Steady, k.OwnClock = s.Laptop == nil, s.Laptop == nil
	if s.Laptop == nil {
		k.Limit = s.Limit
	}
	return k, err
}

func (s *Service) ending(ctx context.Context, k kube.Cluster) kube.Cluster {
	if s.Laptop == nil {
		k.Steady, k.OwnClock, k.Context = true, true, ctx
	}
	return k
}

// withoutValues is a resource as YAML without what a repository may have filled a secret into: the values of variables,
// and the copy of the whole object that "kubectl apply" keeps in an annotation.
func withoutValues(text string) (string, error) {
	var object map[string]any
	if err := json.Unmarshal([]byte(text), &object); err != nil {
		return "", err
	}
	hide(object, "")
	out, err := yaml.Marshal(object)
	return string(out), err
}

// hide goes through a value that stands under the field of the given name.
func hide(v any, under string) {
	switch v := v.(type) {
	case map[string]any:
		if under == "annotations" {
			delete(v, "kubectl.kubernetes.io/last-applied-configuration")
		}
		if _, set := v["value"]; set && under == "env" {
			v["value"] = "***"
		}
		for name, field := range v {
			hide(field, name)
		}
	case []any:
		for _, item := range v {
			hide(item, under)
		}
	}
}
