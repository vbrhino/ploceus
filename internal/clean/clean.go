// Package clean takes away what runs in an environment and what gives rights there, so that it can be opened again.
//
// The label that closes it says how far it is, and a loop in the server goes on from there, also after it stopped halfway.
// Every step can be repeated, and a pass never waits.
package clean

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	tokensDie = 15 * time.Second // the API server keeps a good answer about a token for 10
	patience  = 5 * time.Minute  // then what is left is named
	grace     = 30               // seconds for a pod to end; a pod may ask for years
	most      = 200              // deletions of one environment in a pass, so that it doesn't hold up the others
)

// binding is the one that the server looks in with.
const binding = "ploceus-server"

// reference is what a binding names: its role, or one of who gets it.
type reference struct{ APIGroup, Kind, Name, Namespace string }

// The role and the only subject of the binding of the server, as the template of an environment makes it.
var (
	serverRole    = reference{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "ploceus-server-environment"}
	serverAccount = reference{Kind: "ServiceAccount", Name: "server", Namespace: "ploceus-system"}
)

// serversOwn says whether this is the binding of the server by what it gives and to whom. Where no policy keeps the
// bindings, whoever is admin can have made another under its name.
func serversOwn(o Object) bool {
	return o.Kind == "RoleBinding" && o.Metadata.Name == binding && o.RoleRef == serverRole && slices.Equal(o.Subjects, []reference{serverAccount})
}

// foreign is another binding under that name. The server leaves it: deleting it can take its own rights away.
func foreign(o Object) bool {
	return o.Kind == "RoleBinding" && o.Metadata.Name == binding && !serversOwn(o)
}

// Object is one thing in an environment, as far as a clean-up reads it.
type Object struct {
	APIVersion string
	Kind       string
	Metadata   struct {
		Name, UID         string
		CreationTimestamp string
		DeletionTimestamp *string
		Finalizers        []string
	}
	RoleRef  reference   // of a RoleBinding
	Subjects []reference // of a RoleBinding
}

// resources are the plurals of the kinds that go, in the order in which they go: what makes pods before the pods, and
// who has rights last.
var resources = []struct{ kind, plural string }{
	{"Deployment", "deployments"}, {"StatefulSet", "statefulsets"}, {"DaemonSet", "daemonsets"}, {"ReplicaSet", "replicasets"},
	{"ReplicationController", "replicationcontrollers"}, {"CronJob", "cronjobs"}, {"Job", "jobs"}, {"Pod", "pods"},
	{"ExternalSecret", "externalsecrets"}, {"PushSecret", "pushsecrets"}, {"RoleBinding", "rolebindings"}, {"ServiceAccount", "serviceaccounts"},
}

func order(o Object) int {
	return slices.IndexFunc(resources, func(r struct{ kind, plural string }) bool { return r.kind == o.Kind })
}

// look reads what is there. A list that can't be read is an error, never an empty one. Two kinds need not exist: they are
// asked apart, and pass when the settings name no store that they would be for.
func look(k kube.Cluster, store bool) ([]Object, error) {
	var all []Object
	for _, kinds := range []string{"deployments,statefulsets,daemonsets,replicasets,replicationcontrollers,cronjobs,jobs,pods,rolebindings,serviceaccounts",
		"externalsecrets", "pushsecrets"} {
		var l struct{ Items []Object }
		err := k.Get(&l, kinds)
		if err != nil && !(!store && !strings.Contains(kinds, ",") && strings.Contains(err.Error(), "the server doesn't have a resource type")) {
			return nil, err
		}
		all = append(all, l.Items...)
	}
	return all, nil
}

// left are the objects that keep it from being clean: all but the binding of the server, and the account default when it is not that of
// before, whose tokens ended with it.
func left(all []Object, before string) []Object {
	found := slices.DeleteFunc(slices.Clone(all), func(o Object) bool {
		return serversOwn(o) ||
			o.Kind == "ServiceAccount" && o.Metadata.Name == "default" && o.Metadata.UID != before
	})
	slices.SortStableFunc(found, func(a, b Object) int { return cmp.Compare(order(a), order(b)) })
	return found
}

// describe says what is still there, pods first: they are what runs. A binding that isn't the server's comes before all.
func describe(n kube.Namespace, found []Object) string {
	if slices.ContainsFunc(found, foreign) {
		return "rolebinding " + binding + " isn't the one of Ploceus; " + kube.Rebind(n.Metadata.Name)
	}
	since, _ := time.Parse(time.RFC3339, n.Metadata.Annotations[kube.CleanSinceNote])
	sorted := slices.Clone(found)
	slices.SortStableFunc(sorted, func(a, b Object) int { return cmp.Compare(rank(a), rank(b)) })
	var said []string
	for _, o := range sorted[:min(len(sorted), 3)] {
		said = append(said, strings.ToLower(o.Kind)+" "+o.Metadata.Name+" "+why(o, since))
	}
	if more := len(sorted) - len(said); more > 0 {
		said = append(said, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(said, ", ")
}

// why says why an object is still there: held, made again since the clean-up began, ending, or not gone yet.
func why(o Object, since time.Time) string {
	ending := o.Metadata.DeletionTimestamp != nil
	// Those two are of Kubernetes itself, while it removes something.
	held := slices.DeleteFunc(slices.Clone(o.Metadata.Finalizers), func(f string) bool { return f == "orphan" || f == "foregroundDeletion" })
	created, err := time.Parse(time.RFC3339, o.Metadata.CreationTimestamp)
	switch {
	case ending && len(held) > 0:
		return kube.Held(held[0])
	case err == nil && created.After(since):
		return "comes back"
	case ending:
		return "is still ending"
	}
	return "is still there"
}

func rank(o Object) int {
	if o.Kind == "Pod" {
		return 0
	}
	return 1
}

// todo is what a pass does with an environment.
type todo struct {
	delete  []Object
	records bool   // nothing is left: make the records anew
	next    string // the next value of the label, empty to keep it
	left    string // to write on the Namespace
}

// plan decides what a pass does, from the Namespace and what is in it.
func plan(n kube.Namespace, all []Object, now time.Time) todo {
	notes := n.Metadata.Annotations
	found := left(all, notes[kube.DefaultNote])
	if n.Metadata.Labels[kube.ClosedLabel] == kube.Settling {
		since, err := time.Parse(time.RFC3339, notes[kube.SettlingNote])
		switch {
		case err != nil || len(found) > 0:
			return todo{next: kube.Cleaning}
		case now.Sub(since) < tokensDie:
			return todo{}
		}
		return todo{next: kube.Clean}
	}
	if len(found) == 0 {
		return todo{records: true, next: kube.Settling}
	}
	t := todo{delete: slices.DeleteFunc(slices.Clone(found), foreign)}
	// What is ending already comes last, or what a finalizer holds would keep the rest from ever having a turn.
	slices.SortStableFunc(t.delete, func(a, b Object) int { return cmp.Compare(ending(a), ending(b)) })
	t.delete = t.delete[:min(len(t.delete), most)]
	since, err := time.Parse(time.RFC3339, notes[kube.CleanSinceNote])
	// A foreign binding stays until somebody else acts, so it is named at once.
	if err == nil && now.Sub(since) > patience || slices.ContainsFunc(found, foreign) {
		t.left = describe(n, found)
	}
	return t
}

func ending(o Object) int {
	if o.Metadata.DeletionTimestamp != nil {
		return 1
	}
	return 0
}

// options of a deletion: only the object that was read, not one made anew under its name; what it made stays for its own
// turn, so that a StatefulSet takes no volume along.
func options(o Object) ([]byte, error) {
	all := map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Orphan", "preconditions": map[string]string{"uid": o.Metadata.UID}}
	if o.Kind == "Pod" {
		all["gracePeriodSeconds"] = grace
	}
	return json.Marshal(all)
}

// address is where the API server has an object.
func address(ns string, o Object) string {
	group := "/apis/" + o.APIVersion
	if !strings.Contains(o.APIVersion, "/") {
		group = "/api/" + o.APIVersion
	}
	return group + "/namespaces/" + ns + "/" + resources[order(o)].plural + "/" + o.Metadata.Name
}

func remove(k kube.Cluster, o Object) error {
	raw, err := options(o)
	if err != nil {
		return err
	}
	_, err = k.Run(raw, "delete", "--raw", address(k.NS, o), "-f", "-")
	// Gone already, or another object of that name: the next pass reads which.
	if err != nil && (strings.Contains(err.Error(), "(NotFound)") || strings.Contains(err.Error(), "(Conflict)")) {
		return nil
	}
	return err
}
