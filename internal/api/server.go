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

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/fetch"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/people"
	"sigs.k8s.io/yaml"
)

// Place says where this runs, so that the page offers only what works there.
type Place struct {
	Cluster bool `json:"cluster" doc:"the server in the cluster"`
	Deploys bool `json:"deploys" doc:"deploys can be started here"`
}

func (s *Service) place(context.Context, None) (Place, error) {
	return Place{Cluster: s.Laptop == nil, Deploys: s.Laptop != nil || jobs.Configured()}, nil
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
		items := []Item{}
		for _, e := range entries {
			item := Item{Name: e.Name, Description: e.Description, Repository: e.Link(), Branch: e.Branch, Needs: []string{}}
			if problem := e.Problem(); problem != nil {
				item.Blocker, item.Branch = problem.Error(), ""
			}
			items = append(items, item)
		}
		return items, nil
	})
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
		c.there = func(ctx context.Context) (string, error) {
			if owner != "" { // without one there is a team: the check of the input asks for either
				return "", Problem{http.StatusBadRequest, "leave out the owner: an environment that is made here belongs to who signed in"}
			}
			settings, err := s.settings()
			if err != nil {
				return "", err
			}
			d, err := s.directory()
			if err != nil {
				return "", err
			}
			if _, exists := d.Teams[team]; !exists {
				return "", Problem{http.StatusBadRequest, "there is no team " + team + "; pick another one"}
			}
			// Who isn't approved is refused already; that is written down with the team that they named.
			a, _ := ctx.Value(askedKey{}).(asked)
			if a.who.State != "" {
				return "", nil
			}
			return "", mayMake(d, a.who.Key, team, settings.Issuer)
		}
		return c, nil
	}
	return r
}

// mayMake is people.Directory.MayMake as an answer.
func mayMake(d people.Directory, key, team, issuer string) error {
	var denied people.Denial
	switch err := d.MayMake(key, team, issuer); {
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
	read := false
	err = s.People.Hold(func(d people.Directory) error {
		read = true
		if err := mayMake(d, a.who.Key, in.Team, settings.Issuer); err != nil {
			return err
		}
		n, err = lifetime.Claim(k, in.NS, lifetime.Holder{Person: a.who.Key, Team: in.Team, Owner: ownerName(d.People[a.who.Key].Login, a.who.Key)})
		return err
	})
	if err != nil {
		if !read {
			fmt.Fprintln(os.Stderr, "the people can't be read:", err)
			return Output{}, Problem{http.StatusServiceUnavailable, "who may sign in can't be read; try again"}
		}
		return Output{}, err
	}
	return output(func(out io.Writer) error { return lifetime.CreateIn(out, k, n, policy) })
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
	entries, err := catalog.Read(k)
	if err != nil {
		return Started{}, err
	}
	i := slices.IndexFunc(entries, func(e catalog.Entry) bool { return e.Name == in.Repo })
	if i < 0 {
		return Started{}, Problem{http.StatusNotFound, fmt.Sprintf("%q is not in the catalog", in.Repo)}
	}
	if problem := entries[i].Problem(); problem != nil {
		return Started{}, Problem{http.StatusConflict, problem.Error()}
	}
	ref := cmp.Or(in.Ref, entries[i].Branch)
	if ref == "" {
		return Started{}, Problem{http.StatusBadRequest, "give a branch or commit: the catalog names no branch for " + in.Repo}
	}
	if err := fetch.CheckRef(ref); err != nil {
		return Started{}, Problem{http.StatusBadRequest, err.Error()}
	}
	return s.job(ctx, k, jobs.Request{NS: in.NS, Repo: in.Repo, Kind: jobs.Deploy, Ref: ref, Entry: entries[i]})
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
	var refused jobs.Refused
	if errors.As(err, &refused) {
		return Started{}, Problem{http.StatusConflict, err.Error()}
	}
	return Started{name}, err
}

// elsewhere refuses what needs a laptop, before its input is read, and says what to do there.
func elsewhere(action string) func(*http.Request, json.RawMessage) (call, error) {
	return func(r *http.Request, _ json.RawMessage) (call, error) {
		ns, command := r.PathValue("ns"), "ploceus ui"
		if action == "connect" {
			command = "ploceus connect -n " + ns
		}
		return call{}, Problem{http.StatusConflict, "this works only on your own machine: " + command}
	}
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
		c.there = func(ctx context.Context) (string, error) {
			team, err := s.isEnvironment(ctx, ns)
			return team, mayNotLook(ns, err)
		}
		if changes {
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

// isEnvironment says that ns is one, and which team its label names: none for one from before.
func (s *Service) isEnvironment(ctx context.Context, ns string) (team string, err error) {
	missing := Problem{http.StatusNotFound, fmt.Sprintf("there is no environment %q", ns)}
	if !kube.EnvironmentName(ns) {
		return "", missing
	}
	kept, err := s.recent.get(ctx, "is/"+ns, func(ctx context.Context) (any, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return kube.Namespace{}, err
		}
		var n kube.Namespace
		if err := k.Get(&n, "namespace", ns); err != nil && !strings.Contains(err.Error(), "NotFound") {
			return kube.Namespace{}, err
		}
		return n, nil
	})
	n, _ := kept.(kube.Namespace)
	if err == nil && !n.Managed() {
		return "", missing
	}
	return n.Metadata.Labels[kube.TeamLabel], err
}

// mayNotLook tells what to do about an environment that was made without the RoleBinding of the server.
func mayNotLook(ns string, err error) error {
	if !kube.Forbidden(err) {
		return err
	}
	return Problem{http.StatusForbidden, "the server may not look into this environment yet; an admin runs: kubectl -n " + ns +
		" create rolebinding ploceus-server --clusterrole=ploceus-server-environment --serviceaccount=ploceus-system:server"}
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
