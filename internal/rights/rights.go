// Package rights keeps one binding in every environment that holds exactly who may change it, so that Kubernetes says
// the same as the table of rights.
package rights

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

	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Binding is the name of the RoleBinding of an environment that holds who may change it.
const Binding = "ploceus-people"

const atOnce = 10 // about as many writes in one lock of the people: sign-ins and blocks wait for it

// The part of those writes for losses that failed before. They may be refused in every round, and what ranks after them
// needs a turn too.
const failedAtOnce = atOnce / 2

// reference is what a binding names: its role, or one of who gets it.
type reference struct {
	APIGroup  string `json:"apiGroup,omitempty"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

var admin = reference{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "admin"}

type binding struct {
	Metadata struct {
		Namespace, UID, ResourceVersion string
		DeletionTimestamp               *string
		Finalizers                      []string
	}
	RoleRef  reference
	Subjects []reference
}

// Writer is the one writer of the bindings. The handlers of the server and its loop share one.
type Writer struct {
	People *people.Cache
	Issuer func() (string, error)

	// Only the loop.
	accountsAt time.Time
	// The environments whose account developer couldn't be removed. Only the loop.
	stuck failures
	// The environments whose last write of the binding failed. Under the lock.
	failed failures
}

// failure is the last one of an environment: when, counted in failures, and whether it ran out of time.
type failure struct {
	at   int
	late bool
}

// failures are kept until nothing is wrong with the environment any more, so that one which fails doesn't get ahead of the others
// again just because it wasn't tried for a while. One that never failed has the zero failure, which sorts first.
type failures struct {
	count int
	of    map[string]failure
}

func (f *failures) add(ns string, err error) {
	if f.of == nil {
		f.of = map[string]failure{}
	}
	f.count++
	f.of[ns] = failure{f.count, timedOut(err)}
}

// keep drops those of environments that aren't among these.
func (f *failures) keep(there []string) {
	maps.DeleteFunc(f.of, func(ns string, _ failure) bool { return !slices.Contains(there, ns) })
}

// Touched is what a change of a handler reaches: these environments, and every one whose binding gains or loses the
// person with this key.
type Touched struct {
	Key        string
	Namespaces []string
}

// Left is an environment whose binding isn't right yet. Stale are the keys that it still has and should not.
type Left struct {
	Namespace kube.Namespace
	Stale     []string
	Finalizer string // what keeps the binding from being removed, which only a cluster admin takes off
	Err       error
}

// heldBy says that a finalizer keeps something that is being deleted.
type heldBy struct{ what, finalizer string }

func (h heldBy) Error() string { return h.what + " " + kube.Held(h.finalizer) }

type action int

const (
	nothing action = iota
	create
	patch
	replace // another role, which can't be changed
	remove
	held // being deleted, and a finalizer keeps it
)

// change is what one environment needs.
type change struct {
	n        kube.Namespace
	do       action
	old      binding
	subjects []reference
}

// subjects of who has these keys.
func subjects(keys []string) []reference {
	all := []reference{}
	for _, key := range keys {
		all = append(all, reference{Kind: "ServiceAccount", Name: people.AccountOf(key), Namespace: people.Namespace})
	}
	return all
}

func byName(a, b reference) int {
	return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Kind, b.Kind))
}

// decide says what an environment needs, from its Namespace, its binding (nil: none) and who may change it.
func decide(n kube.Namespace, old *binding, changers func(people.Spot) []string) change {
	c := change{n: n}
	if old != nil {
		c.old = *old
	}
	switch {
	case !n.Managed() || n.Metadata.DeletionTimestamp != nil: // it goes with its namespace
		return c
	// Written in a clean-up, it would never end; left there, who was dropped keeps admin until the clean-up gets to it.
	case clean.Started(n):
		switch {
		case old == nil:
		case old.Metadata.DeletionTimestamp != nil:
			c.do = held
		default:
			c.do = remove
		}
		return c
	}
	labels := n.Metadata.Labels
	c.subjects = subjects(changers(people.SpotOf(labels[kube.PersonLabel], labels[kube.TeamLabel], n.Metadata.Annotations[kube.SharedAnnotation])))
	switch {
	case old == nil:
		c.do = create
	case old.Metadata.DeletionTimestamp != nil:
		c.do = held
	case old.RoleRef != admin:
		c.do = replace
	default:
		have := slices.Clone(old.Subjects)
		slices.SortFunc(have, byName)
		if !slices.Equal(have, c.subjects) {
			c.do = patch
		}
	}
	return c
}

// stale are the keys that the binding has and should not.
func (c change) stale() []string {
	var keys []string
	for _, s := range c.old.Subjects {
		if key, ok := people.KeyOf(s.Name); ok && !slices.Contains(c.subjects, s) {
			keys = append(keys, key)
		}
	}
	return keys
}

// loses says whether somebody has a right by the binding that they should not.
func (c change) loses() bool {
	return c.do == remove || c.do == replace || c.do == held ||
		slices.ContainsFunc(c.old.Subjects, func(s reference) bool { return !slices.Contains(c.subjects, s) })
}

// involves says whether the person with this key gains or loses something by the change.
func (c change) involves(key string) bool {
	s := subjects([]string{key})[0]
	had, gets := slices.Contains(c.old.Subjects, s), slices.Contains(c.subjects, s)
	if c.do == replace {
		return had || gets
	}
	return had != gets
}

// plan is what the environments need, without those that are right.
func plan(envs []kube.Namespace, bindings []binding, changers func(people.Spot) []string) []change {
	by := map[string]*binding{}
	for i := range bindings {
		by[bindings[i].Metadata.Namespace] = &bindings[i]
	}
	var all []change
	for _, n := range envs {
		if c := decide(n, by[n.Metadata.Name], changers); c.do != nothing {
			all = append(all, c)
		}
	}
	return all
}

// named lists the bindings of one name over all namespaces. What can't be read is an error, never an empty list.
func named(k kube.Cluster, name string) ([]binding, error) {
	var list struct{ Items []binding }
	err := k.Get(&list, "rolebindings", "--all-namespaces", "--field-selector", "metadata.name="+name)
	return list.Items, err
}

// read lists the environments and their bindings.
func read(k kube.Cluster) ([]kube.Namespace, []binding, error) {
	envs, err := k.Environments()
	if err != nil {
		return nil, nil, err
	}
	bindings, err := named(k, Binding)
	return envs, bindings, err
}

// timedOut says whether a call ran out of time: the next one would likely do the same.
func timedOut(err error) bool {
	return kube.TimedOut(err) || err != nil && slices.ContainsFunc([]string{"context deadline exceeded", "Client.Timeout", "i/o timeout", "TLS handshake timeout", "(Timeout)", "(ServerTimeout)"},
		func(says string) bool { return strings.Contains(err.Error(), says) })
}

// reread is one environment and its binding as they are now.
func reread(k kube.Cluster, ns string, changers func(people.Spot) []string) (change, error) {
	var n kube.Namespace
	if err := k.Get(&n, "namespace", ns); err != nil && !strings.Contains(err.Error(), "NotFound") {
		return change{}, err
	}
	var b binding
	switch err := k.In(ns).Get(&b, "rolebinding", Binding); {
	case err == nil:
		return decide(n, &b, changers), nil
	case !strings.Contains(err.Error(), "NotFound"):
		return change{}, err
	}
	return decide(n, nil, changers), nil
}

// write makes one change; kube.ErrChanged when what it was decided on is no longer there.
func write(k kube.Cluster, c change) error {
	ns := c.n.Metadata.Name
	switch c.do {
	case held:
		if err := heldErr("rolebinding "+Binding, c.old.Metadata.Finalizers); err != nil {
			return err
		}
		return errors.New("rolebinding " + Binding + " is being deleted")
	case create:
		return makeBinding(k, ns, c.subjects)
	case patch:
		raw, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": c.old.Metadata.ResourceVersion}, "subjects": c.subjects})
		if err != nil {
			return err
		}
		_, err = k.In(ns).Run(nil, "patch", "rolebinding", Binding, "--type=merge", "-p", string(raw))
		return changed(err, "(Conflict)", "(NotFound)")
	case replace:
		if err := deleteBinding(k, ns, c.old.Metadata.UID); err != nil {
			return err
		}
		return makeBinding(k, ns, c.subjects)
	case remove:
		if err := deleteBinding(k, ns, c.old.Metadata.UID); err != nil {
			return err
		}
		// The deletion of one with a finalizer is taken too, and the binding stays.
		return heldErr("rolebinding "+Binding, c.old.Metadata.Finalizers)
	}
	return nil
}

// changed turns an error that says that somebody else wrote into kube.ErrChanged.
func changed(err error, says ...string) error {
	if err != nil && slices.ContainsFunc(says, func(s string) bool { return strings.Contains(err.Error(), s) }) {
		return kube.ErrChanged
	}
	return err
}

func makeBinding(k kube.Cluster, ns string, who []reference) error {
	raw, err := json.Marshal(map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": Binding, "namespace": ns}, "roleRef": admin, "subjects": who})
	if err != nil {
		return err
	}
	_, err = k.In(ns).Run(raw, "create", "-f", "-")
	return changed(err, "(AlreadyExists)")
}

func heldErr(what string, finalizers []string) error {
	if len(finalizers) == 0 {
		return nil
	}
	return heldBy{what, finalizers[0]}
}

func deleteBinding(k kube.Cluster, ns, uid string) error {
	return deleteRead(k, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+ns+"/rolebindings/"+Binding, uid)
}

// deleteRead removes the object that was read, and not one that was made since. One that is gone is done.
func deleteRead(k kube.Cluster, path, uid string) error {
	options, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"uid": uid}})
	if err != nil {
		return err
	}
	_, err = k.Run(options, "delete", "--raw", path, "-f", "-")
	if err != nil && strings.Contains(err.Error(), "(NotFound)") {
		return nil
	}
	return changed(err, "(Conflict)")
}

// apply writes a change, and decides again when somebody else wrote meanwhile.
func apply(k kube.Cluster, c change, changers func(people.Spot) []string) (change, error) {
	again := false
	_, err := kube.UntilSettled(func() (int, error) {
		if again {
			now, err := reread(k, c.n.Metadata.Name, changers)
			if err != nil {
				return 0, err
			}
			c = now
		}
		again = true
		return 0, write(k, c)
	})
	return c, err
}

// doubt is why nothing is written or deleted: without a global admin of the provider the people may be gone, and with
// them everybody's rights.
func doubt(d people.Directory, issuer string) error {
	if issuer == "" || !d.HasAdmin(issuer) {
		return errors.New("there is no global admin of the provider that signs in, so the rights in Kubernetes stay as they are; " +
			"a cluster admin names one with: ploceus people add <name> --admin")
	}
	return nil
}

var errNotTried = errors.New("not written, as a write before it got no answer")

// Write gives what a change touched its binding, all of it, decided on what is read under the lock of the people: never
// call it while holding that lock. by is who it is for. left is what isn't right yet; an error is that nothing was looked at.
func (w *Writer) Write(k kube.Cluster, by people.Waiter, t Touched) (left []Left, err error) {
	left, _, err = w.pass(k, by, func(all []change) []change {
		return slices.DeleteFunc(all, func(c change) bool {
			return !slices.Contains(t.Namespaces, c.n.Metadata.Name) && (t.Key == "" || !c.involves(t.Key))
		})
	}, 0, false)
	return left, err
}

// repair writes about atOnce of all that is wrong: what takes a right away before what gives one.
func (w *Writer) repair(k kube.Cluster) (left []Left, done []string, err error) {
	return w.pass(k, people.Itself, func(all []change) []change {
		// New losses, those that failed before, gains, failed gains. What ran out of time goes with the failed gains, as the
		// pass stops there and new gains must not wait for it. Of the same rank, the one that failed longest ago comes first.
		rank := func(c change) int {
			last := w.failed.of[c.n.Metadata.Name]
			switch {
			case last.late:
				return 3
			case c.loses() && last.at == 0:
				return 0
			case c.loses():
				return 1
			case last.at == 0:
				return 2
			}
			return 3
		}
		slices.SortStableFunc(all, func(a, b change) int {
			return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(w.failed.of[a.n.Metadata.Name].at, w.failed.of[b.n.Metadata.Name].at))
		})
		// Failed losses over their part get only the writes that are left.
		var first, over []change
		failed := 0
		for _, c := range all {
			if rank(c) == 1 && c.do != held { // a held one costs no write
				failed++
				if failed > failedAtOnce {
					over = append(over, c)
					continue
				}
			}
			first = append(first, c)
		}
		return append(first, over...)
	}, atOnce, true)
}

// pass is the one that writes. choose picks and orders what it writes, at most limit changes when limit is more than 0.
// One environment that fails doesn't stop the others. After a call that times out nothing more is written, so that the
// lock is free: with hurry the pass ends there, without it left also names what wasn't tried.
func (w *Writer) pass(k kube.Cluster, by people.Waiter, choose func([]change) []change, limit int, hurry bool) (left []Left, done []string, err error) {
	issuer, err := w.Issuer()
	if err != nil {
		return nil, nil, err
	}
	err = w.People.Hold(context.Background(), by, func(d people.Directory) error {
		if err := doubt(d, issuer); err != nil {
			return err
		}
		envs, bindings, err := read(k)
		if err != nil {
			return err
		}
		changers := d.Changers(issuer)
		all := plan(envs, bindings, changers)
		var wrong []string
		for _, c := range all {
			wrong = append(wrong, c.n.Metadata.Name)
		}
		w.failed.keep(wrong) // one that was put right otherwise starts afresh
		written, late := 0, false
		for _, c := range choose(all) {
			if limit > 0 && written >= limit {
				break
			}
			if late && c.do != held { // a held one costs no write
				left = append(left, Left{Namespace: c.n, Stale: c.stale(), Err: fmt.Errorf("%s: %w", c.n.Metadata.Name, errNotTried)})
				continue
			}
			if c.do != held {
				written++
			}
			ns := c.n.Metadata.Name
			now, err := apply(k, c, changers)
			if err != nil {
				w.failed.add(ns, err)
				l := Left{Namespace: c.n, Stale: now.stale(), Err: fmt.Errorf("%s: %w", ns, err)}
				if h := (heldBy{}); errors.As(err, &h) {
					l.Finalizer = h.finalizer
				}
				left = append(left, l)
				if timedOut(err) {
					if hurry {
						break
					}
					late = true
				}
				continue
			}
			delete(w.failed.of, ns)
			done = append(done, ns)
		}
		return nil
	})
	return left, done, err
}
