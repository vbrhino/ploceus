package offload

// The volume of a repository in an environment: its runs keep the chunks of the working copy and
// their caches there. It belongs to the ConfigMap ploceus-repos, which a clean-up makes anew, so that a clean-up takes it
// along.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
)

const claimSize = "10Gi"

type claim struct {
	Metadata struct {
		Name, UID         string
		Labels            map[string]string
		DeletionTimestamp *string
		OwnerReferences   []struct{ UID string }
	}
}

// claimOf gives the volume claim of the repository, made when there is none, and the other usable ones of it.
//
// Usable is a claim with the label and the UID of ploceus-repos as owner, and not going away. Who had rights in the
// environment before can leave a claim with the label and any owner, but can't know the UID of a ConfigMap that is yet
// to be made. A claim that isn't usable is never mounted, nor deleted: it can be somebody's.
func claimOf(k kube.Cluster, short string) (name string, others []claim, err error) {
	var failed error
	for range 5 {
		var owner struct{ Metadata struct{ UID string } }
		if err := k.Get(&owner, "configmap", kube.ReposState); err != nil {
			return "", nil, noClaim(k.NS, "read", err)
		}
		// All of them: a claim without the label takes a name too.
		var all struct{ Items []claim }
		if err := k.Get(&all, "persistentvolumeclaims"); err != nil {
			return "", nil, noClaim(k.NS, "read", err)
		}
		name, others, next := chooseClaim(all.Items, short, owner.Metadata.UID)
		if name != "" {
			return name, others, nil
		}
		made := "exec-" + short + "-" + strconv.Itoa(next)
		err := makeClaim(k, made, short, owner.Metadata.UID)
		if err == nil {
			return made, nil, nil
		}
		failed = noClaim(k.NS, "made", err)
		if !strings.Contains(err.Error(), "(AlreadyExists)") {
			return "", nil, failed
		}
	}
	return "", nil, failed
}

// chooseClaim gives the usable claim of the repository with the highest number, empty when there is none, the other
// usable ones, and the number that a claim to be made gets.
func chooseClaim(all []claim, short, owner string) (name string, others []claim, next int) {
	highest, best := 0, 0
	for _, c := range all {
		number, ok := strings.CutPrefix(c.Metadata.Name, "exec-"+short+"-")
		n, err := strconv.Atoi(number)
		if !ok || err != nil || n < 1 {
			continue
		}
		// A name that somebody left with the largest number there is would make the next one negative.
		if n < math.MaxInt32 {
			highest = max(highest, n)
		}
		if c.Metadata.Labels[kube.RunLabel] != short || c.Metadata.DeletionTimestamp != nil ||
			!slices.ContainsFunc(c.Metadata.OwnerReferences, func(o struct{ UID string }) bool { return o.UID == owner }) {
			continue
		}
		others = append(others, c)
		if n > best {
			best, name = n, c.Metadata.Name
		}
	}
	return name, slices.DeleteFunc(others, func(c claim) bool { return c.Metadata.Name == name }), highest + 1
}

func makeClaim(k kube.Cluster, name, short, owner string) error {
	// No storage class: the webhook of Ploceus fills it in.
	raw, err := json.Marshal(object{"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"metadata": object{"name": name, "labels": map[string]string{kube.RunLabel: short},
			"ownerReferences": []object{{"apiVersion": "v1", "kind": "ConfigMap", "name": kube.ReposState, "uid": owner}}},
		"spec": object{"accessModes": []string{"ReadWriteOnce"}, "resources": object{"requests": object{"storage": claimSize}}}})
	if err != nil {
		return err
	}
	_, err = k.Run(raw, "create", "-f", "-")
	return err
}

// noClaim says in one line what to do about a claim that can't be read or made.
func noClaim(ns, did string, err error) error {
	what := "the volume of the run couldn't be " + did
	switch {
	case kube.RefusedAsClosed(err):
		return errors.New(kube.ClosedWhy(ns))
	case strings.Contains(err.Error(), "exceeded quota"): // also "(Forbidden)"
		what += ": " + ns + " has all the volumes it may have. Remove one that nothing needs (kubectl -n " + ns + " get pvc) and start again"
	case kube.Forbidden(err):
		what += ": you may not do that in " + ns + ". Ask who runs the cluster"
	default:
		what += "; start again, and ask who runs the cluster if it stays so"
	}
	return fmt.Errorf("%s: %w", what, clean{err})
}

// dropClaims deletes claims of the repository that no run uses any more, each while it has its UID. What can't be
// deleted is said and stops nothing.
func dropClaims(k kube.Cluster, old []claim, say func(string)) {
	for _, c := range old {
		options, err := kube.DeleteOptions(map[string]string{"uid": c.Metadata.UID})
		if err == nil {
			_, err = k.Run(options, "delete", "--raw", "/api/v1/namespaces/"+k.NS+"/persistentvolumeclaims/"+c.Metadata.Name, "-f", "-")
		}
		if err != nil && !strings.Contains(err.Error(), "(NotFound)") {
			say("the volume " + c.Metadata.Name + ", which no run uses any more, couldn't be deleted: " + clean{err}.Error())
		}
	}
}
