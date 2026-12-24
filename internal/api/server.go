package api

// What holds only for the server in the cluster, where there is no laptop.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
	"sigs.k8s.io/yaml"
)

// Place says where this runs, so that the page offers only what works there.
type Place struct {
	Cluster bool `json:"cluster" doc:"the server in the cluster"`
	Deploys bool `json:"deploys" doc:"deploys can be started here"`
}

func (s *Service) place(context.Context, None) (Place, error) {
	return Place{Cluster: s.Laptop == nil, Deploys: s.Laptop != nil}, nil
}

// elsewhere refuses what needs a laptop, before its input is read, and says what to do there.
func elsewhere(action string) func(*http.Request, json.RawMessage) (call, error) {
	return func(r *http.Request, _ json.RawMessage) (call, error) {
		ns, command := r.PathValue("ns"), "ploceus ui"
		switch action {
		case "connect":
			command = "ploceus connect -n " + ns
		case "create":
			command = "ploceus env create " + ns + " --owner <who>"
		case "persist":
			command = "ploceus env persist " + ns
		case "unpersist":
			command = "ploceus env persist " + ns + " --off"
		case "delete":
			command = "ploceus env delete " + ns + " --yes"
		}
		who := "this works only on your own machine"
		if strings.HasPrefix(command, "ploceus env ") { // it takes the credentials of the admin
			who = "only a cluster admin can do this, on their own machine"
		}
		return nil, Problem{http.StatusConflict, who + ": " + command}
	}
}

// inEnvironmentOnly keeps a route of one environment to environments: a name without their label answers 404, so the API
// can't be used to look into other namespaces. A change also ends what was kept of earlier answers.
func (s *Service) inEnvironmentOnly(r Route) Route {
	read, changes := r.read, r.Changes
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		run, err := read(req, body)
		if err != nil {
			return nil, err
		}
		ns := req.PathValue("ns")
		return func(ctx context.Context) (any, error) {
			if err := s.isEnvironment(ctx, ns); err != nil {
				return nil, mayNotLook(ns, err)
			}
			if changes {
				// Each change starts kubectl processes too. The wait ends with the request; a change that began goes on.
				release, err := s.recent.slot(ctx)
				if err != nil {
					return nil, err
				}
				defer release()
				defer s.recent.drop()
			}
			v, err := run(ctx)
			return v, mayNotLook(ns, err)
		}, nil
	}
	return r
}

func (s *Service) isEnvironment(ctx context.Context, ns string) error {
	missing := Problem{http.StatusNotFound, fmt.Sprintf("there is no environment %q", ns)}
	if !kube.EnvironmentName(ns) {
		return missing
	}
	managed, err := s.recent.get(ctx, "is/"+ns, func(ctx context.Context) (any, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return false, err
		}
		var n kube.Namespace
		if err := k.Get(&n, "namespace", ns); err != nil && !strings.Contains(err.Error(), "NotFound") {
			return false, err
		}
		return n.Managed(), nil
	})
	if err == nil && managed != true {
		return missing
	}
	return err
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
