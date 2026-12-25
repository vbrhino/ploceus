package clean

// What somebody asks of a clean-up: to start one, and to open the environment after it.

import (
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// madeByOpening is what opening an environment makes before it takes the label off; one that stopped halfway leaves it.
var madeByOpening = []struct{ kind, name string }{{"ServiceAccount", "developer"}, {"RoleBinding", "developer"}, {"ExternalSecret", "ploceus-variables"}}

// Started says whether an environment is being cleaned, or is clean.
func Started(n kube.Namespace) bool {
	return slices.Contains([]string{kube.Cleaning, kube.Settling, kube.Clean}, n.Metadata.Labels[kube.ClosedLabel])
}

// Start closes the Namespace as it was read, for the loop to clean up; kube.ErrChanged when it changed meanwhile.
func Start(k kube.Cluster, n kube.Namespace, by string) error {
	notes := map[string]any{}
	for _, name := range kube.CleanNotes { // those of an earlier one say nothing about this one
		if _, there := n.Metadata.Annotations[name]; there {
			notes[name] = nil
		}
	}
	notes[kube.CleanSinceNote], notes[kube.CleanByNote] = time.Now().UTC().Format(time.RFC3339), by
	return write(k, n, map[string]any{kube.ClosedLabel: kube.Cleaning}, notes)
}

// Unfinished says what keeps a clean environment from being opened, as it is now; empty when nothing does.
func Unfinished(k kube.Cluster, n kube.Namespace) (string, error) {
	all, err := look(k.In(n.Metadata.Name), config.Current.SecretStore != "")
	if err != nil {
		return "", err
	}
	found := slices.DeleteFunc(left(all, n.Metadata.Annotations[kube.DefaultNote]), func(o Object) bool {
		return slices.Contains(madeByOpening, struct{ kind, name string }{o.Kind, o.Metadata.Name})
	})
	if len(found) == 0 {
		return "", nil
	}
	return describe(n, found), nil
}

// Again takes an environment that wasn't clean after all back into the loop.
func Again(k kube.Cluster, n kube.Namespace) error {
	return patch(k, n, map[string]any{kube.ClosedLabel: kube.Cleaning}, map[string]any{kube.SettlingNote: nil})
}

// Holder is who takes over an environment: the key and the name to show.
type Holder struct{ Person, Owner string }

// Open takes the label and the notes off the Namespace as it was read, in one write, with its new owner when there is
// one, whom nobody shares it with; kube.ErrChanged when it changed meanwhile.
func Open(k kube.Cluster, n kube.Namespace, takes *Holder) error {
	labels, notes := map[string]any{kube.ClosedLabel: nil}, map[string]any{}
	for _, name := range kube.CleanNotes {
		notes[name] = nil
	}
	if takes != nil {
		labels[kube.PersonLabel], labels[kube.OwnerLabel], notes[kube.SharedAnnotation] = takes.Person, takes.Owner, nil
	}
	return write(k, n, labels, notes)
}

// Give writes on a closed Namespace, as it was read, whose it is from here: that person in that team, shared with nobody;
// kube.ErrChanged when it changed meanwhile.
func Give(k kube.Cluster, n kube.Namespace, to Holder, team string) error {
	return write(k, n, map[string]any{kube.PersonLabel: to.Person, kube.TeamLabel: team, kube.OwnerLabel: to.Owner},
		map[string]any{kube.SharedAnnotation: nil})
}

// Reachable says whether the server has its binding in the environment. Without it nothing there can be cleaned up.
func Reachable(k kube.Cluster, ns string) (bool, error) {
	var o Object
	err := k.In(ns).Get(&o, "rolebinding", binding)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return false, nil
	}
	return err == nil && serversOwn(o), err
}
