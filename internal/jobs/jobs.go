// Package jobs is the deploys that the server starts: one Job in ploceus-builds for each, with the rights of one
// environment. The Jobs are the queue and, with the entry in ploceus-deploys, the lock.
//
// An environment is its namespace with its UID, not its name: one that is deleted and made again has nothing to do with
// the old one.
package jobs

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
)

// Namespace is where the Jobs and their accounts are.
const Namespace = "ploceus-builds"

const (
	Deploy  = "deploy"
	Destroy = "destroy"
	// Shared installs the shared infra: a Job of no environment, without the labels of one.
	Shared = "shared"

	keyLabel = "ploceus.dev/deploy" // the same for every Job of one repository in one environment
	envLabel = "ploceus.dev/environment"
	uidLabel = "ploceus.dev/environment-uid"

	repoNote    = "ploceus.dev/repo"
	refNote     = "ploceus.dev/ref"
	kindNote    = "ploceus.dev/kind"
	byNote      = "ploceus.dev/by"
	startedNote = "ploceus.dev/started"
	entryNote   = "ploceus.dev/entry"  // the ID of the entry that was claimed for it
	closedNote  = "ploceus.dev/closed" // the entry of an ended Job has its end

	binding = "ploceus-job" // in the environment, for the account of its Jobs
	// sharedAccount is made by the chart, and is admin in ploceus-shared only. No accountName starts like it.
	sharedAccount = "shared-infra"
)

// Refused is why a Job was not started; the caller can do something about it.
type Refused struct{ Err error }

func (r Refused) Error() string { return r.Err.Error() }
func (r Refused) Unwrap() error { return r.Err }

func refused(format string, args ...any) error { return Refused{fmt.Errorf(format, args...)} }

// Request is one deploy or destroy that somebody asks for.
type Request struct {
	NS, Repo, Kind, By string
	Ref                string        // of a deploy: a branch or commit
	Entry              catalog.Entry // of a deploy: where the repository is
	claimed            string        // of a deploy: the ID of its entry
	seen               string        // of a destroy: the ID of the deploy on record when it was asked for
}

// Job is a Job as far as we read it.
type Job struct {
	Metadata struct {
		Name              string
		UID               string // another one for every Job, also for one that gets the name of a deleted one
		ResourceVersion   string
		CreationTimestamp string
		Labels            map[string]string
		Annotations       map[string]string
	}
	Spec   struct{ Suspend bool }
	Status struct {
		Conditions []struct{ Type, Status, Reason string }
	}
}

func (j Job) repo() string { return j.Metadata.Annotations[repoNote] }
func (j Job) kind() string { return j.Metadata.Annotations[kindNote] }

// Shared says whether this Job installs the shared infra. Every environment uses that, and it is of none of them.
func (j Job) Shared() bool { return j.kind() == Shared }

// Version is the one of the shared infra that was asked for; empty for the newest.
func (j Job) Version() string { return j.Metadata.Annotations[refNote] }

// sharedKey names the Jobs of the shared infra: no environment has an empty UID.
var sharedKey = key("", Shared)

// ended gives the condition that ended a Job, empty while it goes on or waits.
func (j Job) ended() (kind, reason string) {
	for _, c := range j.Status.Conditions {
		if c.Status == "True" && (c.Type == "Complete" || c.Type == "Failed") {
			return c.Type, c.Reason
		}
	}
	return "", ""
}

func (j Job) goesOn() bool { kind, _ := j.ended(); return kind == "" }

// number is that of the Job among those of its key, as it stands at the end of its name.
func (j Job) number() int {
	n, _ := strconv.Atoi(j.Metadata.Name[strings.LastIndex(j.Metadata.Name, "-")+1:])
	return n
}

// EnvironmentOf finds the environment of a Job among those there are. Not found, also when one of its name has another
// UID: that is another environment. Whoever shows or ends a Job goes through here.
func EnvironmentOf(envs []kube.Namespace, j Job) (kube.Namespace, bool) {
	i := slices.IndexFunc(envs, func(n kube.Namespace) bool {
		return n.Metadata.Name == j.Metadata.Labels[envLabel] && n.Metadata.UID == j.Metadata.Labels[uidLabel]
	})
	if i < 0 {
		return kube.Namespace{}, false
	}
	return envs[i], true
}

// accountName is the account that the Jobs of one environment run as, and no other: the policy on the bindings of the
// server computes the same.
func accountName(ns, uid string) string { return "env-" + ns + "-" + uid[:min(8, len(uid))] }

// key names the Jobs of one repository in one environment. The UID is in it, so numbers don't go on after an old one.
func key(uid, repo string) string {
	sum := sha256.Sum256([]byte(uid + "/" + repo))
	return fmt.Sprintf("d%x", sum[:5])
}

func list(k kube.Cluster, selector string) ([]Job, error) {
	var l struct{ Items []Job }
	err := k.In(Namespace).Get(&l, "jobs", "-l", selector)
	return l.Items, err
}

// Start makes the Job of a request and answers with its name. It never waits for it: tend releases it.
func Start(k kube.Cluster, s Settings, r Request) (string, error) {
	n, err := environment(k, r.NS)
	if err != nil {
		return "", err
	}
	before, err := list(k, keyLabel+"="+key(n.Metadata.UID, r.Repo))
	if err != nil {
		return "", err
	}
	number := 1
	for _, j := range before {
		if j.goesOn() {
			doing := "deployed in"
			if j.kind() == Destroy {
				doing = "removed from"
			}
			return "", refused("%s is being %s %s by %s since %s", r.Repo, doing, r.NS, j.Metadata.Annotations[byNote], j.Metadata.Annotations[startedNote])
		}
		number = max(number, j.number()+1)
	}
	env := k.In(r.NS)
	if err := r.possible(env); err != nil {
		return "", err
	}
	if err := makeAccount(k, n); err != nil {
		return "", err
	}
	name := key(n.Metadata.UID, r.Repo) + "-" + strconv.Itoa(number)
	if r.Kind == Deploy {
		if r.claimed, err = deploy.Claim(env, r.Repo, r.Ref, name); err != nil {
			if errors.Is(err, deploy.ErrRunning) {
				return "", Refused{err}
			}
			return "", err
		}
	}
	spec, err := json.Marshal(Spec(name, r, n.Metadata.UID, kube.Now(), s))
	if err != nil {
		return "", err
	}
	// Create, never apply: that the name is taken is the second lock.
	if err := create(k.In(Namespace), spec, "job", name); err != nil {
		if r.Kind == Deploy {
			if failed := deploy.Close(env, r.Repo, name, "the job of this deploy could not be made"); failed != nil {
				err = errors.Join(err, failed)
			}
		}
		if strings.Contains(err.Error(), "already exists") {
			return "", refused("%s is being deployed or removed in %s already", r.Repo, r.NS)
		}
		return "", err
	}
	return name, nil
}

// StartShared makes the Job that installs the shared infra in a version, empty for the newest, and answers with its
// name. One at a time; tend releases it. Its account is made by the chart, so that the server gives no rights here.
func StartShared(k kube.Cluster, s Settings, by, version string) (string, error) {
	before, err := list(k, keyLabel+"="+sharedKey)
	if err != nil {
		return "", err
	}
	number := 1
	for _, j := range before {
		if j.goesOn() {
			return "", refused("shared infra is being installed by %s since %s", j.Metadata.Annotations[byNote], j.Metadata.Annotations[startedNote])
		}
		number = max(number, j.number()+1)
	}
	name := sharedKey + "-" + strconv.Itoa(number)
	spec, err := json.Marshal(Spec(name, Request{Kind: Shared, By: by, Ref: version}, "", kube.Now(), s))
	if err != nil {
		return "", err
	}
	if err := create(k.In(Namespace), spec, "job", name); err != nil {
		if strings.Contains(err.Error(), "already exists") {
			return "", refused("shared infra is being installed already")
		}
		return "", err
	}
	return name, nil
}

// environment is the namespace that a Job may be started for.
func environment(k kube.Cluster, ns string) (n kube.Namespace, err error) {
	if err := k.Get(&n, "namespace", ns); err != nil {
		return n, err
	}
	switch {
	case !n.Managed() || n.Metadata.UID == "":
		return n, refused("%s is no environment", ns)
	case n.Metadata.DeletionTimestamp != nil:
		return n, refused("environment %s is being deleted; wait until it is gone, then make it again", ns)
	case n.Closed(): // it can have been closed after who asked was let through
		return n, refused("%s", kube.ClosedWhy(ns))
	}
	return n, nil
}

// create makes an object. When only the reply got lost, it is there.
func create(k kube.Cluster, spec []byte, kind, name string) error {
	_, err := k.Run(spec, "create", "-f", "-")
	if err == nil || strings.Contains(err.Error(), "already exists") {
		return err
	}
	if _, missing := k.Run(nil, "get", kind, name, "-o", "name"); missing == nil {
		return nil
	}
	return err
}

// possible is what can be told before anything is made; the Job checks it again. Of a destroy it notes which deploy is
// on record.
func (r *Request) possible(env kube.Cluster) error {
	repos, err := env.Repos()
	if err != nil {
		return err
	}
	if r.Kind == Deploy {
		// Not State: the server may not list the ConfigMaps of an environment.
		workloads, err := env.Workloads()
		if err != nil {
			return err
		}
		if err := lease.RefuseReplaced(kube.State{Repos: repos, Workloads: workloads}, r.Repo); err != nil {
			return Refused{err}
		}
		return nil
	}
	entry, err := env.AttemptEntry(r.Repo)
	if err != nil {
		return err
	}
	if _, runs := repos[r.Repo]; !runs && entry == "" {
		return refused("%q is not deployed in %s", r.Repo, r.NS)
	}
	now, err := env.Time()
	if err != nil {
		return err
	}
	a := kube.ParseAttempt(entry)
	if entry != "" && a.State(now) == "running" {
		return refused("%s is being deployed in %s since %s; wait until that ends", r.Repo, r.NS, a.Started)
	}
	r.seen = a.ID
	return nil
}

// makeAccount makes the account of the Jobs of an environment, which is admin there and nowhere else.
func makeAccount(k kube.Cluster, n kube.Namespace) error {
	ns, uid := n.Metadata.Name, n.Metadata.UID
	name := accountName(ns, uid)
	account := map[string]any{"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata": map[string]any{"name": name, "namespace": Namespace, "labels": map[string]string{envLabel: ns, uidLabel: uid}}}
	bound := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": binding, "namespace": ns},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "admin"},
		"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": name, "namespace": Namespace}}}
	for _, object := range []map[string]any{account, bound} {
		raw, err := json.Marshal(object)
		if err != nil {
			return err
		}
		in := k.In(object["metadata"].(map[string]any)["namespace"].(string))
		if _, err := in.Run(raw, "create", "-f", "-"); err != nil && !strings.Contains(err.Error(), "already exists") {
			return err
		}
	}
	return nil
}

// Remove ends the Jobs of an environment and removes their account, before the environment itself is deleted.
func Remove(k kube.Cluster, ns string) error {
	var n kube.Namespace
	if err := k.Get(&n, "namespace", ns); err != nil {
		return err
	}
	if !n.Managed() || n.Metadata.UID == "" {
		return nil // the deletion refuses it
	}
	for _, what := range []string{"jobs", "serviceaccounts"} {
		if _, err := k.In(Namespace).Run(nil, "delete", what, "-l", uidLabel+"="+n.Metadata.UID, "--ignore-not-found", "--wait=false"); err != nil {
			return err
		}
	}
	return nil
}

// since is how long ago a time of an entry or a Job was; false when it can't be read.
func since(stamp string, now time.Time) (time.Duration, bool) {
	at, err := time.Parse(time.RFC3339, stamp)
	return now.Sub(at), err == nil
}
