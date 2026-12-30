package api

// Cleaning up an environment that somebody else could change, and opening it again.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/fetch"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
)

// mostAgain is how many repositories a clean-up takes to deploy again.
const mostAgain = 50

// inRepo is one repository to deploy again, as the form of the page showed it.
type inRepo struct {
	Repo       string `json:"repo"`
	Ref        string `json:"ref" doc:"a branch or commit"`
	Repository string `json:"repository,omitempty" doc:"the address that the catalog showed; 409 when the name is another repository now"`
}

type inClean struct {
	inEnvironment
	Confirm string   `json:"confirm"`
	Deploy  []inRepo `json:"deploy,omitempty" doc:"what to deploy again once it is opened, at most 50"`
}

func (in inClean) check() error {
	if err := (inDelete{in.inEnvironment, in.Confirm}).check(); err != nil {
		return err
	}
	if len(in.Deploy) > mostAgain {
		return Problem{http.StatusBadRequest, fmt.Sprintf("at most %d repositories are deployed again", mostAgain)}
	}
	seen := map[string]bool{}
	for _, r := range in.Deploy {
		switch {
		case !kube.NamePattern.MatchString(r.Repo):
			return Problem{http.StatusBadRequest, "invalid repository name"}
		case seen[r.Repo]:
			return Problem{http.StatusBadRequest, r.Repo + " is named twice"}
		}
		if err := fetch.CheckRef(r.Ref); err != nil {
			return Problem{http.StatusBadRequest, r.Repo + ": " + err.Error()}
		}
		seen[r.Repo] = true
	}
	return nil
}

// cleanInput writes down what is to be deployed again: the log takes only text from a tagged field.
func cleanInput(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		if err != nil {
			return c, err
		}
		var to inClean
		if json.Unmarshal(body, &to) == nil && len(to.Deploy) <= mostAgain {
			var names []string
			for _, d := range to.Deploy {
				if kube.NamePattern.MatchString(d.Repo) {
					names = append(names, d.Repo)
				}
			}
			c.what = strings.Join(names, ", ")
		}
		return c, nil
	}
	return r
}

// Cleaned is the answer to a clean-up.
type Cleaned struct {
	Output string `json:"output"`
	Noted  bool   `json:"noted,omitempty" doc:"the list of this request is what is deployed again"`
}

// wanted is what a clean-up notes of the list: each repository looked up as a deploy is, with the address of the catalog.
// An empty list reads nothing, so that a catalog that can't be read keeps nobody from stopping an environment.
func (s *Service) wanted(ctx context.Context, ns string, list []inRepo) (again []kube.Redeploy, team string, err error) {
	if len(list) == 0 {
		return nil, "", nil
	}
	if !jobs.Configured() {
		return nil, "", Problem{http.StatusConflict, "this server has no settings for deploys, so nothing can be deployed again; leave the list out"}
	}
	k, err := s.keeper()
	if err != nil {
		return nil, "", err
	}
	read, err := s.catalogNow(k)
	if err != nil {
		return nil, "", err
	}
	if team, err = teamOf(k, ns); err != nil {
		return nil, "", err
	}
	for _, r := range list {
		entry, ref, err := pick(ctx, read, ns, team, r.Repo, r.Repository, r.Ref)
		var p Problem
		if errors.As(err, &p) && p.Status < http.StatusInternalServerError {
			// Not 404 or 400: those are about the path and the input.
			return nil, "", Problem{http.StatusConflict, p.Text}
		}
		if err != nil {
			return nil, "", err
		}
		again = append(again, kube.Redeploy{Repo: r.Repo, Ref: ref, Repository: entry.Link()})
	}
	return again, team, nil
}

// cleanUp writes the label that closes the environment and says how far it is; the loop of the server does the rest.
func (s *Service) cleanUp(ctx context.Context, in inClean) (Cleaned, error) {
	if s.Laptop != nil {
		return Cleaned{}, onlyOnTheServer
	}
	again, team, err := s.wanted(ctx, in.NS, in.Deploy)
	if err != nil {
		return Cleaned{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	said, noted := "", false
	err = s.onEnvironment(ctx, asks(ctx), in.NS, func(k kube.Cluster, n kube.Namespace, _ people.Directory) error {
		said, noted = in.NS+" is being cleaned up: everything in it stops\n", false
		if !clean.Started(n) {
			if len(again) > 0 && n.Metadata.Labels[kube.TeamLabel] != team {
				return Problem{http.StatusConflict, "environment " + in.NS + " is of another team now; look at it again"}
			}
			noted = len(again) > 0
			return clean.Start(k, n, a.who.Login, again)
		}
		switch n.Metadata.Labels[kube.ClosedLabel] {
		case kube.Settling:
			said = in.NS + " is cleaned up all but: it can be opened in a moment\n"
		case kube.Clean:
			said = in.NS + " is clean already: open it\n"
		}
		if len(again) > 0 {
			said += "what is deployed again stays as the first clean-up said it\n"
			return nil
		}
		// A request without a list deploys nothing, whatever was asked before.
		if len(kube.Redeploys(n)) > 0 {
			said += "nothing is deployed again: this request has no list\n"
		}
		return clean.Keep(k, n, nil)
	})
	if err != nil {
		return Cleaned{}, err
	}
	return Cleaned{said + s.lingering(ctx, in.NS), noted}, nil
}

// lingering takes the binding of a closed environment away at once, as it has admin and the clean-up takes a while to get
// to it, and says when Kubernetes still lets people change it.
func (s *Service) lingering(ctx context.Context, ns string) string {
	left, err := s.bind(after(ctx).First(), rights.Touched{Namespaces: []string{ns}})
	stale := slices.IndexFunc(left, func(l rights.Left) bool { return len(l.Stale) > 0 })
	switch {
	case stale >= 0 && left[stale].Finalizer != "":
		return "Kubernetes still lets people change it" + heldThere(left[stale].Finalizer) + "\n"
	case stale >= 0 || err != nil:
		return "Kubernetes still lets people change it" + keepsTrying + "\n"
	}
	return ""
}

var onlyOnTheServer = Problem{http.StatusConflict, "this works on the page of the server"}

type inOpen struct {
	inEnvironment
	Deploy bool `json:"deploy,omitempty" doc:"then deploy again what its clean-up noted; also of one that is open already. Left out, that note goes"`
}

// Opened is the answer to an opening.
type Opened struct {
	Output      string   `json:"output"`
	NotDeployed []string `json:"notDeployed,omitempty" doc:"what was noted and isn't deployed, each with why"`
}

// open makes a clean environment whole again and takes the label off last. It is closed until then, so asking again
// finishes what stopped halfway. With deploy it then starts what is noted to deploy again.
func (s *Service) open(ctx context.Context, in inOpen) (Opened, error) {
	if s.Laptop != nil {
		return Opened{}, onlyOnTheServer
	}
	var n kube.Namespace
	var k kube.Cluster
	err := s.onEnvironment(ctx, asks(ctx), in.NS, func(cluster kube.Cluster, read kube.Namespace, d people.Directory) error {
		k, n = cluster, read
		if !n.Closed() {
			if in.Deploy {
				return nil
			}
			return clean.Keep(cluster, read, nil)
		}
		_, err := s.takesOver(ctx, d, whereIs(n))
		return err
	})
	if err != nil {
		return Opened{}, err
	}
	if !n.Closed() {
		return s.openedAlready(ctx, in)
	}
	if err := openable(k, n); err != nil {
		return Opened{}, err
	}
	policy, err := lifetime.ReadPolicy(k)
	if err != nil {
		return Opened{}, err
	}
	// Outside the lock of the people: it can wait minutes for variables. Nothing is written on the Namespace until it did.
	o, err := output(func(out io.Writer) error { return lifetime.CreateIn(out, k, n, policy) })
	if err != nil {
		return Opened{}, err
	}
	made := o.Output
	// Before the label goes: nothing is made in it until then.
	s.capMemory(k, n)
	// The environment is made by now, so this finishes.
	taken := false
	err = s.onEnvironment(ctx, after(ctx), in.NS, func(k kube.Cluster, n kube.Namespace, d people.Directory) error {
		taken = false
		if !n.Closed() {
			if in.Deploy {
				return nil
			}
			return clean.Keep(k, n, nil)
		}
		if n.Metadata.Labels[kube.ClosedLabel] != kube.Clean {
			return notClean(in.NS, "it is being cleaned up")
		}
		takes, err := s.takesOver(ctx, d, whereIs(n))
		if err != nil {
			return err
		}
		taken = takes != nil && len(kube.Redeploys(n)) > 0
		return clean.Open(k, n, takes, in.Deploy)
	})
	if err != nil {
		return Opened{Output: made}, err
	}
	_, _ = s.bind(after(ctx), rights.Touched{Namespaces: []string{in.NS}}) // nobody lost anything
	switch {
	case !in.Deploy:
		return Opened{Output: made}, nil
	case taken:
		const why = "nothing is deployed again: it has a new owner"
		return Opened{made + why + "\n", []string{why}}, nil
	}
	more, err := s.redeploy(ctx, after(ctx), in.NS)
	more.Output = made + more.Output
	return more, err
}

// openedAlready is open of an environment that is open.
func (s *Service) openedAlready(ctx context.Context, in inOpen) (Opened, error) {
	said := in.NS + " is open\n"
	if !in.Deploy {
		return Opened{Output: said}, nil
	}
	more, err := s.redeploy(ctx, asks(ctx), in.NS)
	more.Output = said + more.Output
	return more, err
}

// redeploy starts a Job for each repository that is noted on the Namespace, one after the other without waiting for any,
// and takes its line off. One that is refused goes too, and the answer says why; after any other failure it stays. The
// note is read again for each, so that two who go on at once, a closed environment and lost rights count.
func (s *Service) redeploy(ctx context.Context, by people.Waiter, ns string) (Opened, error) {
	var said strings.Builder
	var not []string
	answer := func(err error) (Opened, error) { return Opened{said.String(), not}, err }
	// tell is for one that isn't deployed: in the output, and on its own.
	tell := func(format string, a ...any) {
		why := fmt.Sprintf(format, a...)
		not = append(not, why)
		said.WriteString(why + "\n")
	}
	tried := map[string]bool{}
	for {
		var next kube.Redeploy
		var k kube.Cluster
		var team string
		err := s.onEnvironment(ctx, by, ns, func(cluster kube.Cluster, n kube.Namespace, _ people.Directory) error {
			next, k, team = kube.Redeploy{}, cluster, n.Metadata.Labels[kube.TeamLabel]
			if n.Closed() {
				return nil
			}
			list := kube.Redeploys(n)
			if len(list) == 0 { // lines that can't be read deploy nothing, and don't keep the note
				return clean.Keep(cluster, n, nil)
			}
			if i := slices.IndexFunc(list, func(r kube.Redeploy) bool { return !tried[r.Repo] }); i >= 0 {
				next = list[i]
			}
			return nil
		})
		if err != nil || next.Repo == "" {
			return answer(err)
		}
		by, tried[next.Repo] = after(ctx), true
		// Before any line goes: a server that can't deploy refuses none of them.
		if !jobs.Configured() {
			return answer(Problem{http.StatusConflict, "this server has no settings for deploys now; leave it empty, or go on once it has"})
		}
		err = s.deployAgain(ctx, k, ns, team, next)
		var p Problem
		switch {
		case err == nil:
			fmt.Fprintf(&said, "deploying %s again\n", next.Repo)
		case errors.As(err, &p) && p.Status < http.StatusInternalServerError:
			tell("%s isn't deployed again: %s", next.Repo, p.Text)
		default:
			tell("%s isn't deployed yet, go on later: %v", next.Repo, err)
			continue
		}
		err = s.onEnvironment(ctx, by, ns, func(k kube.Cluster, n kube.Namespace, _ people.Directory) error {
			if n.Closed() { // the note is of a new clean-up
				return nil
			}
			return clean.Keep(k, n, slices.DeleteFunc(kube.Redeploys(n), func(r kube.Redeploy) bool { return r == next }))
		})
		if err != nil {
			return answer(err)
		}
	}
}

// deployAgain starts the Job of one noted repository, after its own entry in the audit log.
func (s *Service) deployAgain(ctx context.Context, k kube.Cluster, ns, team string, r kube.Redeploy) error {
	read, err := s.catalogNow(k)
	if err != nil {
		return err
	}
	entry, ref, err := pick(ctx, read, ns, team, r.Repo, r.Repository, r.Ref)
	if err != nil {
		return err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	e := audit.Entry{Who: a.who.Login, ID: a.who.Key, Checked: a.who.Key != "", Action: "deploy", Env: ns, Team: team, What: r.Repo, Detail: ref}
	_, err = logged(ctx, a.route, e, func(ctx context.Context) (any, error) {
		repos, err := k.In(ns).Repos()
		if err != nil {
			return nil, err
		}
		if _, deployed := repos[r.Repo]; deployed {
			return nil, Problem{http.StatusConflict, "it was deployed here meanwhile"}
		}
		v, err := s.job(ctx, k, jobs.Request{NS: ns, Repo: r.Repo, Kind: jobs.Deploy, Ref: ref, Entry: entry})
		if kube.TimedOut(err) {
			err = notAnswered(err)
		}
		return v, err
	})
	return err
}

// openable says why an environment can't be opened now. One that isn't clean after all goes back into the loop.
func openable(k kube.Cluster, n kube.Namespace) error {
	ns := n.Metadata.Name
	if !clean.Started(n) {
		return Problem{http.StatusConflict, "environment " + ns + " was closed by a cluster admin; clean it up first, or ask a cluster admin to open it"}
	}
	left, err := clean.Unfinished(k, n)
	switch {
	case err != nil:
		return mayNotLook(ns, err)
	case n.Metadata.Labels[kube.ClosedLabel] == kube.Clean && left == "":
		return nil
	case n.Metadata.Labels[kube.ClosedLabel] == kube.Clean:
		if err := clean.Again(k, n); err != nil && !errors.Is(err, kube.ErrChanged) {
			return err
		}
	}
	if left == "" {
		left = "it is being cleaned up"
	}
	return notClean(ns, left)
}

func notClean(ns, why string) error {
	return Problem{http.StatusConflict, fmt.Sprintf("environment %s isn't clean yet: %s; try again in a moment", ns, why)}
}

// takesOver says who owns the environment once it is open: nil when its owner stays, as who may still delete it. Of one
// whose owner left, that is who asks, and only an admin of the team.
func (s *Service) takesOver(ctx context.Context, d people.Directory, at where) (*clean.Holder, error) {
	settings, err := s.settings()
	if err != nil {
		return nil, err
	}
	if at.Person == "" || at.Team == "" {
		return nil, nil
	}
	switch d.Standing(at.Person, settings.Issuer, at.Spot) {
	case people.Stays:
		return nil, nil
	case people.Unknown:
		return nil, Problem{http.StatusConflict, "it can't be told whether environment " + at.ns + " still has its owner, as what is kept of them or of team " +
			at.Team + " can't be read; a global admin looks into it"}
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	if d.Actor(a.who.Key, settings.Issuer).Roles[at.Team] != people.TeamAdmin {
		return nil, Problem{http.StatusConflict, "the owner of environment " + at.ns + " is out of team " + at.Team + "; an admin of team " + at.Team + " opens it"}
	}
	return &clean.Holder{Person: a.who.Key, Owner: ownerName(d.People[a.who.Key].Login, a.who.Key)}, nil
}

// asks is who asks, before anything is written for them.
func asks(ctx context.Context) people.Waiter {
	a, _ := ctx.Value(askedKey{}).(asked)
	return people.For(a.who.Key)
}

// onEnvironment runs do under the lock of the people, on the Namespace as just read and when who asks may still do what
// they ask by what was just read, of them and of the environment. kube.ErrChanged makes it read and decide again.
func (s *Service) onEnvironment(ctx context.Context, by people.Waiter, ns string, do func(k kube.Cluster, n kube.Namespace, d people.Directory) error) error {
	if err := s.onlyHere(); err != nil {
		return err
	}
	settings, err := s.settings()
	if err != nil {
		return err
	}
	k, err := s.keeper()
	if err != nil {
		return err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	err = s.held(ctx, by, func(d people.Directory) error {
		_, err := kube.UntilSettled(func() (int, error) {
			// Not with the context of the request: a change that began goes on, also when the page is closed.
			var n kube.Namespace
			if err := k.Get(&n, "namespace", ns); err != nil && !strings.Contains(err.Error(), "NotFound") {
				return 0, err
			}
			at, err := environmentIn(n, ns)
			if err != nil {
				return 0, err
			}
			who := a.who
			who.Actor = d.Actor(who.Key, settings.Issuer)
			if err := allowed(who, a.route, at); err != nil {
				return 0, err
			}
			if n.Metadata.DeletionTimestamp != nil {
				return 0, Problem{http.StatusConflict, "environment " + ns + " is being deleted"}
			}
			return 0, do(k, n, d)
		})
		return err
	})
	if errors.Is(err, kube.ErrChanged) {
		return Problem{http.StatusConflict, "environment " + ns + " kept changing while it was written; try again"}
	}
	return err
}
