package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
	"github.com/vbrhino/ploceus/internal/view"
	"github.com/vbrhino/ploceus/internal/wake"
)

// Service does what the routes ask.
type Service struct {
	Laptop Laptop // nil where there is no machine of a person: the server in the cluster
	Audit  Log    // of the server; without one it changes nothing. A laptop writes none
	// Of the server, which answers nobody without both: who may sign in, and how that is proved.
	People *people.Cache
	Login  func() (login.Settings, error)
	// Cluster gives the address of the API server for laptops and the certificate of its authority, for a command line
	// that signs in.
	Cluster func() (address, authority string, err error)
	// Copies says whether the pod of the copies runs here, as the values of the chart say. Without it nothing is read of
	// the note they write, and the page is told nothing.
	Copies bool
	// Limit is the longest that one call of a change may take; zero, as on a laptop, is no limit.
	Limit time.Duration
	// Organisations is what the server knows of the organisations of the values and of the teams; nil on a laptop.
	Organisations *catalog.Organisations
	signIns       signIns
	picks         atomic.Int32
	picking       sync.Map // the keys of who picks a team right now
	recent        recent
	kept          jobs.Logs     // the logs of ended containers of the Jobs
	making        recent        // only its slots: a new environment may wait minutes for its variables
	used          recent        // what uses the cluster
	volumes       recent        // of each environment, for that
	keeping       sync.Once     // sets how long those two keep
	useWithin     time.Duration // of that answer; useWithin unless a test says otherwise
	closing       sync.Once
	closer        *clean.Closer
	writing       sync.Once
	writer        *rights.Writer
	repeats       audit.Repeats // of what strangers can cause in the output
	// Who has an entry of the audit log for a change that got no turn.
	turnedAway lately
	running    running
}

// Routes is every path of the API.
func (s *Service) Routes() []Route {
	const environment = "/api/environments/{ns}"
	get := func(right people.Right, path, about string) Route {
		return Route{Method: http.MethodGet, Path: path, About: about, Right: right}
	}
	post := func(right people.Right, action, about string) Route {
		return Route{Method: http.MethodPost, Path: environment, Action: action, About: about, Changes: true, Right: right}
	}
	onLaptop := func(r Route) Route { r.Laptop = true; return r }
	needsOpen := func(r Route) Route { r.NeedsOpen = true; return r }
	open := func(who Access, r Route) Route { r.Who = who; return r }
	decision := func(right people.Right, action, about string) Route {
		return Route{Method: http.MethodPost, Path: "/api/people/{key}", Action: action, About: about, Changes: true, Right: right}
	}
	signing := func(path, about string) Route {
		return Route{Method: http.MethodPost, Path: path, About: about, Right: people.RightOpen}
	}
	// Of who asks alone, and no change that is written down.
	each := func(path, about string) Route {
		return Route{Method: http.MethodPost, Path: path, About: about, Right: people.RightEach}
	}
	teamed := func(right people.Right, action, about string) Route {
		return Route{Method: http.MethodPost, Path: "/api/teams/{team}", Action: action, About: about, Changes: true, Right: right}
	}
	rows := []Route{
		route(open(Anybody, get(people.RightOpen, "/api/place", "Where this runs, and what works there")), s.place),
		route(open(Anybody, signing("/api/login", "Start a sign-in: the address of the provider, and a key that the browser keeps")), s.signIn),
		route(open(Anybody, signing("/api/session", "End a sign-in with what the provider gave: the token of a session")), s.newSession),
		route(open(SignedIn, signing("/api/signout", "End the session")), s.signOut),
		route(each("/api/terminal", "Say yes to a command line, on the page: a code that is good for a minute"), s.grant),
		route(open(Anybody, signing("/api/terminal/session", "Trade a code and the secret of its command for a session of 12 hours")), s.redeem),
		route(each("/api/key", "A key for Kubernetes that lasts an hour, for the session of a command line"), s.issueKey),
		route(open(SignedIn, get(people.RightOpen, "/api/me", "Who is signed in")), s.me),
		route(open(SignedIn, signing("/api/me", "Pick the team that you ask for, while you wait")), s.pickTeam),
		route(get(people.RightPeopleList, "/api/people", "Who waits to be let in, the longest first; a team admin gets who waits for their teams"), s.waiting),
		route(get(people.RightPeopleList, "/api/people/decided", "Who doesn't wait: approved, refused and blocked, by name; a team admin gets who has a role in their teams"), s.others),
		route(get(people.RightGlobal, "/api/people/account", "Which account a name is at the provider, before it is let in; nothing is looked up at an OpenID provider"), s.account),
		route(Route{Method: http.MethodPost, Path: "/api/people", Action: "add", Changes: true, Right: people.RightGlobal,
			About: "Let in by its number an account that need not have signed in, with a role in a team when one is named"}, s.letIn),
		route(decision(people.RightPeople, "approve", "Let in who waits or was refused; a team admin only who waits for their team"), s.approve),
		route(decision(people.RightPeople, "refuse", "Refuse who waits; they can ask again after 14 days; a team admin only who waits for their team"), s.refuse),
		route(decision(people.RightGlobal, "block", "End the sessions of a person and let them in no more; confirm repeats their name"), s.block),
		route(decision(people.RightGlobal, "unblock", "Let in who was blocked"), s.unblock),
		route(decision(people.RightGlobal, "appoint", "Make somebody who is approved a global admin; confirm repeats their name"), s.appoint),
		route(decision(people.RightGlobal, "dismiss", "Take the right of a global admin away, one always remains; confirm repeats their name"), s.dismiss),
		route(get(people.RightPeopleList, "/api/audit", "The audit log of the server, newest first: who asked for which change; a team admin gets what is of their teams. A filter that is empty lets everything through"), s.auditLog),
		route(get(people.RightEach, "/api/teams", "The teams that you are in, with who is in them; a global admin gets every team"), s.teams),
		route(teamed(people.RightGlobal, people.Make, "Make a team, with its first admin"), s.changeTeam(people.Make)),
		route(teamed(people.RightPeople, people.MakeAdmin, "Make somebody an admin of a team; a team admin only who is in it"), s.changeTeam(people.MakeAdmin)),
		route(teamed(people.RightPeople, people.MakeMember, "Make somebody a member of a team; a team admin only who is in it"), s.changeTeam(people.MakeMember)),
		route(teamed(people.RightPeople, people.Drop, "Take somebody out of a team; a team admin only who is in it"), s.changeTeam(people.Drop)),
		route(teamed(people.RightGlobal, people.Remove, "Remove a team that has no environments"), s.removeTeam),
		choiceInput(route(teamed(people.RightCatalog, people.Catalog, "Choose the organisations and repositories of a team, in place of those of the values of the chart; an empty list takes the choice away. 409 when the own choice isn't what the list showed"), s.chooseRepositories)),
		limitsInput(route(teamed(people.RightGlobal, people.Limit, "Set the limits of a team, all of them at once: what is left out follows the standard of the values of the chart, and has no limit where there is none; noLimit takes one off whatever the standard. 409 when what holds isn't what the list showed"), s.limitTeam)),
		route(get(people.RightGlobal, "/api/policy", "The policy: when an environment without times of its own sleeps and is deleted"), s.policy),
		route(get(people.RightGlobal, "/api/policy/deletions", "The environments that would be deleted within 72 hours if these three values were the policy from now on"), s.policyDeletions),
		policyInTheLog(route(Route{Method: http.MethodPost, Path: "/api/policy", Action: "set", Changes: true, Right: people.RightGlobal,
			About: "Set the policy, all three values. 409 when it isn't the one that was shown, and on another value for a managed time"}, s.setPolicy)),
		route(get(people.RightGlobal, "/api/copies", "How the copies of the backup stand: one sentence, or empty when all is well"), s.copies),
		route(get(people.RightGlobal, "/api/shared", "The shared infra: the version that is installed, and its components"), s.sharedInfra),
		sharedInTheLog(route(Route{Method: http.MethodPost, Path: "/api/shared", Action: "install", Changes: true, Right: people.RightGlobal,
			About: "Install or upgrade the shared infra in a Job, one at a time; the chart and its values are those of the settings. Answers with the job"}, s.installShared)),
		route(Route{Method: http.MethodPost, Path: "/api/shared", Action: "cancel", Changes: true, Right: people.RightGlobal,
			About: "Stop the install of the shared infra: before Helm nothing changes, while Helm works it finishes"}, s.cancelShared),
		route(get(people.RightGlobal, "/api/cluster", "What uses the cluster: its nodes, and the CPU, memory and volumes of environments, builds and the rest"), s.clusterUse),
		route(get(people.RightEach, "/api/catalog", "Repositories that can be deployed"), s.catalog),
		route(get(people.RightEach, "/api/catalog/organisations", "The organisations whose public repositories are in the catalog, and when they were read"), s.organisations),
		route(get(people.RightEach, "/api/environments", "The environments that you may see"), s.environments),
		route(get(people.RightSee, environment, "What runs in an environment, and whether it is on localhost"), s.environment),
		route(get(people.RightSee, environment+"/logs/{name}", "Last log lines of a workload"), s.logs),
		route(get(people.RightSee, environment+"/yaml/{kind}/{name}", "YAML of a workload or a volume, never of a secret"), s.yaml),
		route(get(people.RightSee, environment+"/deploylog/{repo}", "Output of the last deploy of a repository: that of this machine, on the server that of the Job of its last deploy, empty when that ran elsewhere"), s.deployLog),
		route(post(people.RightCreate, "create", "Create the environment; on the server in a team, on your own machine for an owner"), s.create),
		route(post(people.RightTimes, "persist", "Never sleep or delete it"), s.persist(true)),
		route(post(people.RightTimes, "unpersist", "Let it sleep and be deleted again"), s.persist(false)),
		timesInTheLog(route(post(people.RightTimes, "times", "Say when it sleeps and is deleted, both at once: what is left out goes as the policy says. 409 above the limit of its team, for who isn't a global admin, and when its own times aren't those in shown"), s.times)),
		route(post(people.RightChange, "extend", "Call off an announced deletion"), s.extend),
		route(needsOpen(post(people.RightChange, "sleep", "Stop everything; volumes stay")), s.sleep),
		route(needsOpen(post(people.RightChange, "wake", "Queue what sleeps to start")), s.wake),
		route(needsOpen(post(people.RightChange, "restart", "Restart a workload")), s.restart),
		route(onLaptop(post(people.RightChange, "connect", "Put every service on localhost")), s.link(true)),
		route(onLaptop(post(people.RightChange, "disconnect", "Take its services off localhost again")), s.link(false)),
		route(needsOpen(post(people.RightChange, "deploy", "Deploy a repository; without ref the working copy, on the server the branch of the catalog. Answers with the job")), s.deploy),
		route(needsOpen(post(people.RightChange, "destroy", "Remove a repository and the infra only it needed; confirm repeats its name. Answers with the job")), s.destroy),
		route(post(people.RightChange, "cancel", "Stop a deploy or a removal that runs, after the step it is in, or one that waits"), s.cancel),
		route(post(people.RightOwn, "delete", "Delete the environment; confirm repeats its name"), s.remove),
		route(post(people.RightOwn, "clean", "Stop everything in it and end all its keys, so that it can be opened anew; volumes stay. confirm repeats its name"), s.cleanUp),
		toTeam(s.namedAsKnown(route(post(people.RightGlobal, "give", "Clean up an environment and give it to a person and a team of theirs; volumes stay. confirm repeats its name"), s.give))),
		route(post(people.RightOwn, "open", "Open an environment that is clean; a team admin takes over one whose owner left"), s.open),
		route(post(people.RightOwn, "share", "Let somebody of its team change the environment"), s.share),
		s.namedAsKnown(route(post(people.RightOwn, "unshare", "Take that back; the answer says what goes on"), s.unshare)),
		route(get(people.RightEach, "/api/jobs", "Deploys and removals that go on, and the last ones that ended: those started here, on the server those of the environments that you may see, and for a global admin the installs of the shared infra"), s.listJobs),
		route(get(people.RightEach, "/api/jobs/{id}", "Output of one job from a position on"), s.jobLog),
	}
	s.keepUse()
	for i := range rows {
		rows[i].door = s.door
	}
	if s.Laptop != nil {
		for i := range rows {
			if rows[i].NeedsOpen {
				rows[i] = onItsCluster(rows[i])
			}
		}
	}
	if s.Laptop == nil {
		var log Log = noLog{}
		if s.Audit != nil {
			log = s.Audit
		}
		for i := range rows {
			if rows[i].Changes {
				rows[i].log, rows[i].turnedAway, rows[i].running = log, &s.turnedAway, &s.running
			}
			switch {
			case rows[i].Laptop:
				rows[i].read = elsewhere(rows[i].Action)
			case rows[i].Action == "add":
				rows[i] = s.keyInTheLog(rows[i])
			case rows[i].Action == "create": // its environment need not exist yet
				rows[i] = s.inItsOwnTime(s.ofANewOne(rows[i]))
			case rows[i].Action == "open": // it makes the environment again, which takes as long
				rows[i] = s.inItsOwnTime(s.inEnvironmentOnly(rows[i]))
			case rows[i].Path == "/api/shared" && rows[i].Changes:
				rows[i] = s.inATurn(rows[i])
			case strings.Contains(rows[i].Path, "{ns}"):
				rows[i] = s.inEnvironmentOnly(rows[i])
			case strings.Contains(rows[i].Path, "{key}"):
				rows[i] = s.ofAPerson(rows[i])
			case strings.Contains(rows[i].Path, "{team}"):
				rows[i] = s.ofATeam(rows[i])
			}
		}
	}
	return rows
}

// None is the input of a route that asks for nothing.
type None struct{}

// onItsCluster lets a row of a laptop see that the environment it works on is closed, once the right is there.
func onItsCluster(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		ns := req.PathValue("ns")
		c.fresh = func(context.Context) (where, error) {
			k, err := kube.Developer(ns)
			closed := false
			if err == nil { // without credentials the action says so itself
				closed, _ = k.Closed() // unread: the action goes on, and the API server decides
			}
			return where{ns: ns, closed: closed}, nil
		}
		return c, nil
	}
	return r
}

type inEnvironment struct {
	NS string `path:"ns" json:"-"`
}

type inLogs struct {
	inEnvironment
	Name string `path:"name" json:"-"`
}

type inYAML struct {
	inEnvironment
	Kind string `path:"kind" json:"-"`
	Name string `path:"name" json:"-"`
}

type inDeployLog struct {
	inEnvironment
	Repo string `path:"repo" json:"-"`
}

// inCreate is of both: a laptop names an owner, the server a team.
type inCreate struct {
	inEnvironment
	Owner string `json:"owner,omitempty" doc:"on your own machine; the server takes who signed in" audit:"what"`
	Team  string `json:"team,omitempty" doc:"on the server: a team that you are in" audit:"team"`
}

func (in inCreate) check() error {
	switch {
	case in.Owner == "" && in.Team == "":
		return Problem{http.StatusBadRequest, "give a team, or on your own machine an owner"}
	case in.Owner != "" && !kube.NamePattern.MatchString(in.Owner):
		return Problem{http.StatusBadRequest, "invalid owner"}
	}
	return nil
}

type inWake struct {
	inEnvironment
	Repo string `json:"repo,omitempty" audit:"what"`
}

type inRestart struct {
	inEnvironment
	Workload string `json:"workload" audit:"what"`
}

func (in inRestart) check() error {
	if !kube.NamePattern.MatchString(in.Workload) {
		return Problem{http.StatusBadRequest, "invalid workload"}
	}
	return nil
}

type inDeploy struct {
	inEnvironment
	Repo string `json:"repo" audit:"what"`
	Ref  string `json:"ref,omitempty" audit:"detail"`
	// Repository is the address that the page showed; without it the name alone says which one.
	Repository string `json:"repository,omitempty" doc:"on the server: the address that the catalog showed; 409 when the name is another repository now"`
}

type inDestroy struct {
	inEnvironment
	Repo    string `json:"repo" audit:"what"`
	Confirm string `json:"confirm"`
}

func (in inDestroy) check() error {
	// It becomes an argument: one that starts with "-" would be an option.
	if in.Confirm != in.Repo || in.Repo == "" || strings.HasPrefix(in.Repo, "-") {
		return Problem{http.StatusBadRequest, "confirm the repo to destroy"}
	}
	return nil
}

type inDelete struct {
	inEnvironment
	Confirm string `json:"confirm"`
}

func (in inDelete) check() error {
	if in.Confirm != in.NS {
		return Problem{http.StatusBadRequest, "type the name of the environment to confirm"}
	}
	return nil
}

type inCancel struct {
	inEnvironment
	Job string `json:"job" audit:"what"`
	// UID is the UID of the Job that the caller was shown; without it the name alone says which one.
	UID string `json:"uid,omitempty"`
}

type inJob struct {
	ID   string `path:"id" json:"-"`
	From int    `query:"from" json:"-"`
}

// Environment is an environment as the page shows it.
type Environment struct {
	view.Environment
	Local *Local `json:"local,omitempty"` // left out without a laptop: it can't be connected there
}

// Output is what the command line would print.
type Output struct {
	Output string `json:"output"`
}

// Started names the job that does the work.
type Started struct {
	ID string `json:"id"`
}

// Empty is the answer that has nothing to tell.
type Empty struct{}

func (s *Service) catalog(ctx context.Context, _ None) ([]Item, error) {
	if s.Laptop == nil {
		all, err := s.listed(ctx)
		if err != nil {
			return nil, err
		}
		return found(ctx, all), nil
	}
	return s.Laptop.Catalog()
}

func (s *Service) findItem(name string) (Item, error) {
	items, err := s.Laptop.Catalog()
	if err != nil {
		return Item{}, err
	}
	for _, i := range items {
		if i.Name == name {
			return i, nil
		}
	}
	return Item{}, fmt.Errorf("%q is not in the catalog", name)
}

// Listed is an environment in the list, with what who asks may do with it. On a laptop that is everything, and left out.
type Listed struct {
	view.Summary
	Team       string   `json:"team,omitempty" doc:"on the server"`
	May        []string `json:"may,omitzero" doc:"on the server: of change, own and times what who asks may; empty: they may only look"`
	AboveLimit string   `json:"aboveLimit,omitempty" doc:"on the server: why it has more time or memory than the limit of its team allows"`
	NoKeep     bool     `json:"noKeep,omitempty" doc:"on the server: who asks may decide whether it is kept, and the limit of its team doesn't let them keep it"`
	Times      *Times   `json:"times,omitempty" doc:"on the server, for who may set them: its own times and those of the policy"`
	Shared     []Sharer `json:"shared,omitempty" doc:"with whom it is shared, for who may delete it"`
	Person     string   `json:"person,omitempty" doc:"the key of its owner, for who may delete it"`
	MemoryGi   *float64 `json:"memoryGi,omitempty" doc:"on the server, where its team has a limit on memory: the memory limits of its containers together, rounded up; left out when that isn't known"`
	// Of a clean one, for who may delete it: whether its owner left, what opening it does to them, or why who asks can't.
	OwnerLeft bool   `json:"ownerLeft,omitempty" doc:"of a clean one: its owner left, also when who asks can't open it"`
	TakesOver string `json:"takesOver,omitempty" doc:"of a clean one: whose it becomes when it is opened, as its owner left"`
	NotOpen   string `json:"notOpen,omitempty" doc:"of a clean one: why who asks can't open it"`
}

// Times are what an environment was given for itself, and what it follows where that is left out.
type Times struct {
	Own    OwnTimes `json:"own"`
	Policy OwnTimes `json:"policy"`
}

// OwnTimes are two times as they are written.
type OwnTimes struct {
	SleepAfter  string `json:"sleepAfter,omitempty" doc:"without use; left out: none of its own"`
	DeleteAfter string `json:"deleteAfter,omitempty" doc:"asleep; left out: none of its own"`
}

// Sharer is somebody whom an environment is shared with.
type Sharer struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

var (
	errSomeUnread = errors.New("some environments couldn't be read; the output of the server says which")
	// Who isn't a global admin can't read that output.
	errAskAdmin = errors.New("some environments couldn't be read; ask an admin")
)

func (s *Service) environments(ctx context.Context, _ None) ([]Listed, error) {
	all, err := shared(ctx, s, "environments", func(ctx context.Context) ([]view.Summary, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return nil, err
		}
		read := view.Environments
		if s.Laptop == nil {
			read = view.ServerEnvironments
		}
		list, err := read(k)
		// What went wrong with single ones names environments of others: on the server it goes to the output.
		if err != nil && list != nil && s.Laptop == nil {
			fmt.Fprintln(os.Stderr, "not every environment can be read:", err)
			err = errSomeUnread
		}
		return list, err
	})
	list, unread := []Listed{}, false
	// Only asked when one of them has a team.
	heldTo := sync.OnceValues(func() (held, error) { return s.heldTo(ctx) })
	for _, e := range all {
		at := where{ns: e.Name, owner: e.Owner, Spot: people.SpotOf(e.PersonLabel, e.TeamLabel, e.SharedWith)}
		if can(ctx, people.RightSee, at) != nil {
			continue
		}
		listed := Listed{Summary: e}
		if s.Laptop == nil {
			if wrong := s.mayWith(ctx, &listed, at, heldTo); wrong != nil {
				return nil, wrong
			}
		}
		list, unread = append(list, listed), unread || e.Unread
	}
	return list, told(ctx, err, unread)
}

// told is the error of a list that could not read every environment, as who asks hears it. Who sees none of those isn't
// told, but global admins: they look after all of it.
func told(ctx context.Context, err error, unread bool) error {
	if !errors.Is(err, errSomeUnread) || can(ctx, people.RightGlobal, where{}) == nil {
		return err
	}
	if !unread {
		return nil
	}
	return errAskAdmin
}

// mayWith says on the server what who asks may do with an environment that they see.
func (s *Service) mayWith(ctx context.Context, e *Listed, at where, heldTo func() (held, error)) error {
	e.Team, e.May = at.Team, []string{}
	for _, r := range []struct {
		right people.Right
		name  string
	}{{people.RightChange, "change"}, {people.RightOwn, "own"}, {people.RightTimes, "times"}} {
		if can(ctx, r.right, at) == nil {
			e.May = append(e.May, r.name)
		}
	}
	if slices.Contains(e.May, "times") {
		e.Times = &Times{Own: OwnTimes{e.OwnSleepAfter, e.OwnDeleteAfter}, Policy: OwnTimes{e.PolicySleepAfter, e.PolicyDeleteAfter}}
	}
	if at.Team != "" {
		h, err := heldTo()
		if err != nil {
			return err
		}
		h.limitedBy(ctx, e, at)
	}
	owns := can(ctx, people.RightOwn, at) == nil
	if owns {
		e.Person = at.Person
	}
	if !owns || len(at.Shared) == 0 && e.Cleanup != kube.Clean {
		return nil
	}
	d, err := s.directory()
	if err != nil {
		return err
	}
	for _, key := range at.Shared {
		e.Shared = append(e.Shared, Sharer{key, d.People[key].Login})
	}
	if e.Cleanup == kube.Clean {
		return s.opens(ctx, d, e, at)
	}
	return nil
}

// opens says of a clean environment what opening it would do, by the same rule as opening it.
func (s *Service) opens(ctx context.Context, d people.Directory, e *Listed, at where) error {
	settings, err := s.settings()
	if err != nil {
		return err
	}
	e.OwnerLeft = d.Standing(at.Person, settings.Issuer, at.Spot) == people.Left
	takes, err := s.takesOver(ctx, d, at)
	var refused Problem
	switch {
	case errors.As(err, &refused):
		e.NotOpen = refused.Error()
	case err != nil:
		return err
	case takes != nil:
		e.TakesOver = takes.Owner
	}
	return nil
}

func (s *Service) environment(ctx context.Context, in inEnvironment) (Environment, error) {
	e, err := shared(ctx, s, "environment/"+in.NS, func(ctx context.Context) (view.Environment, error) {
		k, err := s.developer(ctx, in.NS)
		if err != nil {
			return view.Environment{}, err
		}
		return view.Read(k)
	})
	answer := Environment{Environment: e}
	if s.Laptop != nil && kube.EnvironmentName(in.NS) {
		local := s.Laptop.Local(in.NS)
		answer.Local = &local
	}
	return answer, err
}

func (s *Service) logs(ctx context.Context, in inLogs) (Output, error) {
	return shared(ctx, s, "logs/"+in.NS+"/"+in.Name, func(ctx context.Context) (Output, error) {
		return output(func(out io.Writer) error {
			k, err := s.developer(ctx, in.NS)
			if err != nil {
				return err
			}
			return k.PrintLogs(out, in.Name)
		})
	})
}

// yaml shows one resource; the allowlist keeps secrets out of the browser.
func (s *Service) yaml(ctx context.Context, in inYAML) (Output, error) {
	k, err := s.developer(ctx, in.NS)
	if err != nil || !kube.NamePattern.MatchString(in.Name) && len(in.Name) < 40 ||
		!slices.Contains([]string{"Deployment", "StatefulSet", "Job", "PersistentVolumeClaim"}, in.Kind) || strings.HasPrefix(in.Name, "-") {
		return Output{}, Problem{http.StatusBadRequest, "unknown resource"}
	}
	name := kube.ResourceName(in.Kind, in.Name)
	if s.Laptop != nil { // who has the laptop can read the values there anyway
		text, err := k.Run(nil, "get", name, "-o", "yaml")
		return Output{text}, err
	}
	release, err := s.recent.slot(ctx)
	if err != nil {
		return Output{}, err
	}
	defer release()
	text, err := k.Run(nil, "get", name, "-o", "json")
	if err != nil {
		return Output{}, err
	}
	text, err = withoutValues(text)
	return Output{text}, err
}

// deployLog returns the last deploy of a repo, also when it was started from the command line.
func (s *Service) deployLog(ctx context.Context, in inDeployLog) (Output, error) {
	if !kube.EnvironmentName(in.NS) {
		return Output{}, Problem{http.StatusBadRequest, "unknown namespace"}
	}
	text, err := s.runner().DeployLog(ctx, in.NS, in.Repo)
	return Output{text}, err
}

func (s *Service) cancel(ctx context.Context, in inCancel) (Empty, error) {
	a, _ := ctx.Value(askedKey{}).(asked)
	return Empty{}, s.runner().Cancel(ctx, in.NS, in.Job, in.UID, a.who)
}

// output runs what a command does and keeps what it prints, also in front of its error.
func output(do func(io.Writer) error) (Output, error) {
	var out bytes.Buffer
	if err := do(&out); err != nil {
		return Output{}, fmt.Errorf("%s%w", out.String(), err)
	}
	return Output{out.String()}, nil
}

func (s *Service) create(ctx context.Context, in inCreate) (Output, error) {
	if s.Laptop == nil {
		return s.createHere(ctx, in)
	}
	if in.Owner == "" { // the check of the input saw a team
		return Output{}, Problem{http.StatusBadRequest, "give an owner: a team is for the server"}
	}
	return output(func(out io.Writer) error { return lifetime.Create(out, in.NS, in.Owner, nil) })
}

func (s *Service) persist(on bool) func(context.Context, inEnvironment) (Output, error) {
	return func(ctx context.Context, in inEnvironment) (Output, error) {
		if s.Laptop == nil {
			return s.keep(ctx, in.NS, on)
		}
		return output(func(out io.Writer) error { return lifetime.Persist(out, in.NS, on) })
	}
}

func (s *Service) extend(_ context.Context, in inEnvironment) (Output, error) {
	return output(func(out io.Writer) error {
		k, err := s.changer(in.NS)
		if err != nil {
			return err
		}
		return lifetime.ExtendIn(out, k)
	})
}

func (s *Service) sleep(_ context.Context, in inEnvironment) (Output, error) {
	return output(func(out io.Writer) error {
		k, err := s.changer(in.NS)
		if err != nil {
			return err
		}
		return lifetime.PutToSleep(out, k)
	})
}

func (s *Service) wake(_ context.Context, in inWake) (Output, error) {
	return output(func(out io.Writer) error {
		k, err := s.changer(in.NS)
		if err != nil {
			return err
		}
		return wake.Queue(out, k, in.Repo)
	})
}

func (s *Service) restart(_ context.Context, in inRestart) (Output, error) {
	return output(func(out io.Writer) error {
		k, err := s.changer(in.NS)
		if err != nil {
			return err
		}
		return lifetime.RestartIn(out, k, in.Workload)
	})
}

// link puts an environment on localhost for as long as the UI runs, or ends that. Services that sleep follow once awake.
func (s *Service) link(on bool) func(context.Context, inEnvironment) (Empty, error) {
	return func(_ context.Context, in inEnvironment) (Empty, error) { return Empty{}, s.Laptop.Connect(in.NS, on) }
}

func (s *Service) remove(_ context.Context, in inDelete) (Output, error) {
	if s.Laptop != nil {
		_ = s.Laptop.Connect(in.NS, false) // what this UI keeps on localhost; it refuses when it keeps nothing
	}
	return output(func(out io.Writer) error {
		if s.Laptop != nil {
			return lifetime.Delete(out, in.NS, true)
		}
		k, err := s.keeper()
		if err != nil {
			return err
		}
		// First: its Jobs and their account end with it, and not only once tend sees that it is gone.
		if jobs.Configured() {
			if err := jobs.Remove(k, in.NS); err != nil {
				return err
			}
		}
		return lifetime.DeleteIn(out, k, in.NS)
	})
}

func (s *Service) destroy(ctx context.Context, in inDestroy) (Started, error) {
	if s.Laptop == nil {
		k, err := s.keeper()
		if err != nil {
			return Started{}, err
		}
		// Not by the catalog: what was deployed can be removed also when it left it.
		return s.job(ctx, k, jobs.Request{NS: in.NS, Repo: in.Repo, Kind: jobs.Destroy})
	}
	return s.start(in.NS, in.Repo, "destroy")
}

func (s *Service) deploy(ctx context.Context, in inDeploy) (Started, error) {
	if s.Laptop == nil {
		return s.deployHere(ctx, in)
	}
	item, err := s.findItem(in.Repo)
	if err != nil {
		return Started{}, Problem{http.StatusNotFound, err.Error()}
	}
	if item.Blocker != "" {
		return Started{}, Problem{http.StatusConflict, item.Blocker}
	}
	var extra []string
	if in.Ref != "" {
		// git decides on this machine, before anything starts: what it doesn't know is said with the name that was typed.
		if err := s.Laptop.KnowsRef(in.Repo, in.Ref); err != nil {
			return Started{}, Problem{http.StatusBadRequest, err.Error()}
		}
		extra = []string{"--ref", in.Ref}
	}
	return s.start(in.NS, in.Repo, "deploy", extra...)
}

func (s *Service) start(ns, repo, kind string, extra ...string) (Started, error) {
	id, err := s.Laptop.Start(ns, repo, kind, extra...)
	return Started{id}, err
}

func (s *Service) listJobs(ctx context.Context, _ None) ([]Job, error) { return s.runner().Jobs(ctx) }

func (s *Service) jobLog(ctx context.Context, in inJob) (JobLog, error) {
	return s.runner().JobLog(ctx, in.ID, in.From)
}
