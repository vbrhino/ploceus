package rights

// An environment with a person is opened by keys of people only. The account developer and its binding, which an older
// version made there too, are removed by the repair. It goes by the Namespace alone, so doubt about the people doesn't
// stop it.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// developer is the name of that account and of its binding.
const developer = "developer"

// outgrown are the bindings developer of environments that have a person and may be written in.
func outgrown(envs []kube.Namespace, bindings []binding) []binding {
	with := map[string]bool{}
	for _, n := range envs {
		_, person := n.Metadata.Labels[kube.PersonLabel]
		with[n.Metadata.Name] = person && n.Metadata.DeletionTimestamp == nil && !clean.Started(n)
	}
	return slices.DeleteFunc(bindings, func(b binding) bool { return !with[b.Metadata.Namespace] })
}

// retire removes them, about atOnce writes in one lock of the people. It gives what it removed, and what failed.
func (w *Writer) retire(k kube.Cluster, envs []kube.Namespace) (done []string, err error) {
	bindings, err := named(k, developer)
	if err != nil || len(outgrown(envs, bindings)) == 0 {
		return nil, err
	}
	under := false
	remove := func(people.Directory) error {
		under = true
		done, err = w.removeDevelopers(k)
		return err
	}
	// People that can't be read hold nothing up: then nothing on the server can start a clean-up either.
	if held := w.People.Within(k.Limit).Hold(context.Background(), people.Itself, remove); held != nil && !under {
		err = remove(people.Directory{})
	}
	return done, err
}

func (w *Writer) removeDevelopers(k kube.Cluster) (done []string, err error) {
	envs, err := k.Environments()
	if err != nil {
		return nil, err
	}
	bindings, err := named(k, developer)
	if err != nil {
		return nil, err
	}
	all := outgrown(envs, bindings)
	// Those that failed before come last, the one that failed longest ago first, or they would take every write.
	slices.SortStableFunc(all, func(a, b binding) int {
		return cmp.Compare(w.stuck.of[a.Metadata.Namespace].at, w.stuck.of[b.Metadata.Namespace].at)
	})
	var there, failed []string
	for _, b := range all {
		there = append(there, b.Metadata.Namespace)
	}
	w.stuck.keep(there)
	writes := 0
	for _, b := range all {
		if writes >= atOnce {
			break
		}
		ns := b.Metadata.Namespace
		made, err := removeDeveloper(k, b)
		writes += made
		if err == nil {
			delete(w.stuck.of, ns)
			done = append(done, "account and rolebinding "+developer+" of "+ns+" removed")
			continue
		}
		w.stuck.add(ns, err)
		failed = append(failed, fmt.Sprintf("%s: %v", ns, err))
		if timedOut(err) {
			break
		}
	}
	if len(failed) > 0 {
		return done, errors.New(strings.Join(failed, "; "))
	}
	return done, nil
}

// removeDeveloper deletes the account first: stopped in between, the binding still says what is left to do. writes are
// the deletions that it asked for.
func removeDeveloper(k kube.Cluster, b binding) (writes int, err error) {
	ns := b.Metadata.Namespace
	var account struct {
		Metadata struct {
			UID        string
			Finalizers []string
		}
	}
	switch err := k.In(ns).Get(&account, "serviceaccount", developer); {
	case err == nil:
		writes++
		if err := deleteRead(k, "/api/v1/namespaces/"+ns+"/serviceaccounts/"+developer, account.Metadata.UID); err != nil {
			return writes, err
		}
		if err := heldErr("serviceaccount "+developer, account.Metadata.Finalizers); err != nil {
			return writes, err
		}
	case !strings.Contains(err.Error(), "NotFound"):
		return 0, err
	}
	if b.Metadata.DeletionTimestamp == nil {
		writes++
		if err := deleteRead(k, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+ns+"/rolebindings/"+developer, b.Metadata.UID); err != nil {
			return writes, err
		}
	}
	return writes, heldErr("rolebinding "+developer, b.Metadata.Finalizers)
}
