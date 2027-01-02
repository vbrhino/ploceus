package mcp

import (
	"fmt"

	"github.com/vbrhino/ploceus/internal/compare"
)

type inCompare struct {
	Namespace string `json:"namespace" doc:"name of the first environment"`
	Other     string `json:"other" doc:"name of the second one"`
}

type compareAnswer struct {
	Repositories       []comparedRepo     `json:"repositories" doc:"only those that differ or can't be told"`
	SameRepositories   int                `json:"same_repositories"`
	RepositoriesUnread []string           `json:"repositories_unread" doc:"environments of which they can't be read"`
	Infra              comparedInfra      `json:"infra" doc:"empty when it is the same"`
	Alone              []comparedAlone    `json:"only_in_one" doc:"workloads and containers that one of the two lacks; their variables aren't compared"`
	Variables          []comparedVariable `json:"variables" doc:"only those that aren't known to be the same; never a value"`
	SameVariables      int                `json:"same_variables"`
	More               int                `json:"more" doc:"entries of the lists left out"`
}

type comparedRepo struct {
	Name      string       `json:"name"`
	Namespace comparedSide `json:"in_namespace"`
	Other     comparedSide `json:"in_other"`
}

type comparedSide struct {
	Deployed   bool    `json:"deployed"`
	Commit     string  `json:"commit"`
	Ref        outside `json:"ref,omitempty" doc:"missing for a working copy: then the commit doesn't say what runs"`
	LastDeploy string  `json:"last_deploy" doc:"of the last deploy: not ready (applied, then failed after that, so the commit says what runs), half removed (destroy didn't finish), failed, running or unfinished (so the commit doesn't say what runs), or unreadable (its record can't be read); empty when it ended well and all of it is still on record"`
	Unread     bool    `json:"unread" doc:"its record can't be read"`
}

type comparedInfra struct {
	Version      string   `json:"version" doc:"of the first, only when the versions differ"`
	OtherVersion string   `json:"other_version"`
	Only         []string `json:"only" doc:"components of the first only"`
	OtherOnly    []string `json:"other_only"`
	Shared       []string `json:"shared" doc:"run once for every environment, for the first only"`
	OtherShared  []string `json:"other_shared"`
	Unread       []string `json:"unread" doc:"environments of which it can't be read"`
}

type comparedAlone struct {
	Workload  string `json:"workload"`
	Container string `json:"container" doc:"empty for a whole workload"`
	In        string `json:"in" doc:"the environment that has it"`
}

type comparedVariable struct {
	Workload  string  `json:"workload"`
	Container string  `json:"container"`
	Name      outside `json:"name"`
	Says      string  `json:"says" doc:"differs, only in an environment, or can't be read in one"`
	Why       outside `json:"why,omitempty"`
}

func compareEnvironments(in inCompare) (compareAnswer, error) {
	if in.Namespace == in.Other {
		return compareAnswer{}, refusal("namespace and other name the same environment; give two")
	}
	var read [2]compare.Environment
	for i, ns := range []string{in.Namespace, in.Other} {
		k, err := open(ns)
		if err != nil {
			return compareAnswer{}, err
		}
		if read[i], err = compare.Read(k); err != nil {
			return compareAnswer{}, fmt.Errorf("%s: %w", ns, err)
		}
	}
	return answerOf(compare.Of(read[0], read[1])), nil
}

func answerOf(r compare.Result) compareAnswer {
	i := r.Infra
	a := compareAnswer{Repositories: []comparedRepo{}, SameRepositories: r.SameRepos, RepositoriesUnread: orEmpty(r.ReposUnread),
		Infra: comparedInfra{i.VersionA, i.VersionB, orEmpty(i.OnlyA), orEmpty(i.OnlyB), orEmpty(i.SharedA), orEmpty(i.SharedB), orEmpty(i.Unread)},
		Alone: []comparedAlone{}, Variables: []comparedVariable{}, SameVariables: r.SameVariables}
	side := func(s compare.Side) comparedSide {
		return comparedSide{s.Deployed, s.Commit, short(s.Ref), s.Last, s.Unread}
	}
	repos, moreRepos := first(r.Repos)
	for _, c := range repos {
		a.Repositories = append(a.Repositories, comparedRepo{c.Name, side(c.A), side(c.B)})
	}
	alone, moreAlone := first(r.Alone)
	for _, o := range alone {
		a.Alone = append(a.Alone, comparedAlone{o.Workload, o.Container, o.In})
	}
	variables, moreVariables := first(r.Variables)
	for _, v := range variables {
		a.Variables = append(a.Variables, comparedVariable{v.Workload, v.Container, short(v.Name), v.Says, short(v.Why)})
	}
	a.More = moreRepos + moreAlone + moreVariables
	return a
}
