package api

// The policy of the installation, which only a global admin reads and writes here. A cluster admin does the same with
// "ploceus policy".

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
)

// PolicyValues is the policy as it stands, or why it can't be read.
type PolicyValues struct {
	SleepAfter  string   `json:"sleepAfter,omitempty" doc:"without use before an environment sleeps"`
	DeleteAfter string   `json:"deleteAfter,omitempty" doc:"asleep before one is deleted"`
	Warning     string   `json:"warning,omitempty" doc:"how long before the end the deletion is announced, at most deleteAfter"`
	Unreadable  string   `json:"unreadable,omitempty" doc:"why it can't be read; only the values of managed times that can be read are given then"`
	Managed     []string `json:"managed,omitempty" doc:"the times that the values of the chart give; only an upgrade changes those"`
}

type inPolicy struct {
	SleepAfter  string       `json:"sleepAfter" doc:"such as 8h, 3d or never"`
	DeleteAfter string       `json:"deleteAfter" doc:"such as 7d or never"`
	Warning     string       `json:"warning" doc:"such as 3d"`
	Shown       PolicyValues `json:"shown" doc:"what GET gave; 409 when the policy says something else now"`
}

func (in inPolicy) check() error { return wrongPolicy(in.SleepAfter, in.DeleteAfter, in.Warning) }

type inProposed struct {
	SleepAfter  string `query:"sleepAfter" json:"-"`
	DeleteAfter string `query:"deleteAfter" json:"-"`
	Warning     string `query:"warning" json:"-"`
}

func (in inProposed) check() error { return wrongPolicy(in.SleepAfter, in.DeleteAfter, in.Warning) }

// wrongPolicy checks as "ploceus policy set" does.
func wrongPolicy(sleepAfter, deleteAfter, warning string) error {
	if _, err := lifetime.PolicyOf(sleepAfter, deleteAfter, warning); err != nil {
		return Problem{http.StatusBadRequest, err.Error()}
	}
	return nil
}

// Deletion is an environment that would be deleted soon.
type Deletion struct {
	Name   string `json:"name"`
	At     string `json:"at"`
	Anyway bool   `json:"anyway" doc:"by then the present policy deletes it too"`
}

// PolicyDeletions is what another policy would delete.
type PolicyDeletions struct {
	Deletions []Deletion `json:"deletions" doc:"soonest first"`
	Unknown   int        `json:"unknown,omitempty" doc:"of how many environments it can't be told"`
}

var policyChanged = Problem{http.StatusConflict, "the policy changed meanwhile; look at the present values"}

func policyInTheLog(r Route) Route {
	read := r.read
	r.read = func(req *http.Request, body json.RawMessage) (call, error) {
		c, err := read(req, body)
		var to inPolicy
		if err == nil && json.Unmarshal(body, &to) == nil {
			c.what = "sleep after: " + to.SleepAfter + ", delete after: " + to.DeleteAfter + ", warning: " + to.Warning
		}
		return c, err
	}
	return r
}

// storedPolicy reads the ConfigMap of the policy, on the server only.
func (s *Service) storedPolicy() (kube.Cluster, lifetime.StoredPolicy, error) {
	if s.Laptop != nil {
		return kube.Cluster{}, lifetime.StoredPolicy{}, onlyOnTheServer
	}
	k, err := s.keeper()
	if err != nil {
		return k, lifetime.StoredPolicy{}, err
	}
	stored, err := lifetime.FetchPolicy(k)
	return k, stored, err
}

func valuesOf(stored lifetime.StoredPolicy) PolicyValues {
	v := PolicyValues{Managed: stored.Managed()}
	p, err := stored.Policy()
	if err != nil {
		v.Unreadable = err.Error()
		v.SleepAfter, v.DeleteAfter, v.Warning = stored.Given()
		return v
	}
	v.SleepAfter, v.DeleteAfter, v.Warning = p.Texts()
	return v
}

// shows tells whether these are the values that who saves was shown: the same times, however they are written, and the
// same ones given by the values of the chart.
func shows(stored lifetime.StoredPolicy, seen PolicyValues) bool {
	if !slices.Equal(stored.Managed(), seen.Managed) {
		return false
	}
	now, err := stored.Policy()
	if err != nil {
		return seen.Unreadable != ""
	}
	was, err := lifetime.PolicyOf(seen.SleepAfter, seen.DeleteAfter, seen.Warning)
	return err == nil && was == now
}

func (s *Service) policy(context.Context, None) (PolicyValues, error) {
	_, stored, err := s.storedPolicy()
	if err != nil {
		return PolicyValues{}, err
	}
	return valuesOf(stored), nil
}

func (s *Service) setPolicy(_ context.Context, in inPolicy) (Empty, error) {
	k, stored, err := s.storedPolicy()
	switch {
	case err != nil:
		return Empty{}, err
	case stored.Missing:
		return Empty{}, Problem{http.StatusConflict, "there is no ConfigMap ploceus-policy to write; a cluster admin makes it with helm upgrade or ploceus policy set"}
	case !shows(stored, in.Shown):
		return Empty{}, policyChanged
	}
	values := lifetime.Values(in.SleepAfter, in.DeleteAfter, in.Warning)
	if err := stored.Refuse(values); err != nil {
		return Empty{}, Problem{http.StatusConflict, err.Error()}
	}
	err = stored.Set(k, values)
	if errors.Is(err, kube.ErrChanged) {
		return Empty{}, policyChanged
	}
	s.recent.drop() // the list of environments says when each sleeps
	return Empty{}, err
}

func (s *Service) policyDeletions(_ context.Context, in inProposed) (PolicyDeletions, error) {
	var found PolicyDeletions
	k, stored, err := s.storedPolicy()
	if err != nil {
		return found, err
	}
	proposed, err := lifetime.PolicyOf(in.SleepAfter, in.DeleteAfter, in.Warning)
	if err != nil {
		return found, err
	}
	envs, err := k.Environments()
	if err != nil {
		return found, err
	}
	// One that can't be read deletes nothing, and is what somebody is about to repair.
	var present *lifetime.Policy
	if p, err := stored.Policy(); err == nil {
		present = &p
	}
	going, unknown, err := lifetime.WouldDelete(k, present, proposed, envs)
	if err != nil {
		return found, err
	}
	found = PolicyDeletions{Deletions: []Deletion{}, Unknown: unknown}
	for _, g := range going {
		found.Deletions = append(found.Deletions, Deletion{g.Name, g.At.UTC().Format(time.RFC3339), g.Anyway})
	}
	return found, nil
}
