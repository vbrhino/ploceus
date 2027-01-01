package offload

// The volume of a repository in an environment: its runs keep the chunks of the working copy and
// their caches there. It belongs to the ConfigMap ploceus-repos, which a clean-up makes anew, so that a clean-up takes it
// along.

import (
	"cmp"
	"context"
	"crypto/rand"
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
		Annotations       map[string]string
		DeletionTimestamp *string
		OwnerReferences   []struct{ UID string }
	}
	Spec struct {
		Resources struct{ Requests struct{ Storage string } }
	}
}

// claimed is the volume that claimOf chose.
type claimed struct {
	name     string
	others   []claim // the usable ones that go
	going    []claim // the usable ones that are going away already
	size     string  // asked by a claim that was there, empty of one that was made
	replaced string  // of a fresh one: the claim that was used until now
	start    string  // of a fresh one: marks it as that of this start
}

// claimOf gives the volume claim of the repository and the other usable ones of it. One is made when there is none, or
// when fresh asks for an empty one: of size, 10Gi when empty.
//
// Usable is a claim with the label and the UID of ploceus-repos as owner, and not going away. Who had rights in the
// environment before can leave a claim with the label and any owner, but can't know the UID of a ConfigMap that is yet
// to be made. A claim that isn't usable is never mounted, nor deleted: it can be somebody's.
//
// With an error, a claim that replaces one can have been made all the same: dropFresh takes it away.
func claimOf(k kube.Cluster, short string, fresh bool, size string) (claimed, error) {
	var failed error
	for range 5 {
		var owner struct{ Metadata struct{ UID string } }
		if err := k.Get(&owner, "configmap", kube.ReposState); err != nil {
			return claimed{}, noClaim(k.NS, "read", err)
		}
		// All of them: a claim without the label takes a name too.
		var all struct{ Items []claim }
		if err := k.Get(&all, "persistentvolumeclaims"); err != nil {
			return claimed{}, noClaim(k.NS, "read", err)
		}
		use, others, next := chooseClaim(all.Items, short, owner.Metadata.UID)
		going := goingClaims(all.Items, short, owner.Metadata.UID)
		name, had := use.Metadata.Name, use.Spec.Resources.Requests.Storage
		if name != "" {
			if !fresh {
				return claimed{name: name, others: others, going: going, size: had}, nil
			}
			others = append(others, use)
		}
		made := "exec-" + short + "-" + strconv.Itoa(next)
		start := rand.Text()
		// Not ended with ctx: a claim can have been made while its answer never came.
		create := k
		if k.Context != nil {
			create.Context = context.WithoutCancel(k.Context)
		}
		err := makeClaim(create, made, short, owner.Metadata.UID, cmp.Or(size, claimSize), start)
		if err == nil {
			return claimed{name: made, others: others, going: going, replaced: name, start: start}, nil
		}
		failed = noClaim(k.NS, "made", err)
		if !strings.Contains(err.Error(), "(AlreadyExists)") {
			return claimed{name: made, replaced: name, start: start}, failed
		}
	}
	return claimed{}, failed
}

// chooseClaim gives the usable claim of the repository with the highest number, without a name when there is none, the
// other usable ones, and the number that a claim to be made gets.
func chooseClaim(all []claim, short, owner string) (use claim, others []claim, next int) {
	highest, best := 0, 0
	for _, c := range all {
		n, ofRepo := claimNumber(c, short)
		if !ofRepo {
			continue
		}
		// A name that somebody left with the largest number there is would make the next one negative.
		if n < math.MaxInt32 {
			highest = max(highest, n)
		}
		if c.Metadata.Labels[kube.RunLabel] != short || c.Metadata.DeletionTimestamp != nil || !ownedBy(c, owner) {
			continue
		}
		others = append(others, c)
		if n > best {
			best, use = n, c
		}
	}
	return use, slices.DeleteFunc(others, func(c claim) bool { return c.Metadata.Name == use.Metadata.Name }), highest + 1
}

// goingClaims are the usable claims of the repository that are going away. chooseClaim passes over them, so a start
// finds them here to take the pods of the runs that ended on them along with the volume.
func goingClaims(all []claim, short, owner string) (going []claim) {
	for _, c := range all {
		if _, ofRepo := claimNumber(c, short); !ofRepo || c.Metadata.Labels[kube.RunLabel] != short ||
			c.Metadata.DeletionTimestamp == nil || !ownedBy(c, owner) {
			continue
		}
		going = append(going, c)
	}
	return going
}

// claimNumber is the number of a claim of the repository, false for anything else.
func claimNumber(c claim, short string) (int, bool) {
	number, ok := strings.CutPrefix(c.Metadata.Name, "exec-"+short+"-")
	n, err := strconv.Atoi(number)
	return n, ok && err == nil && n >= 1
}

func ownedBy(c claim, owner string) bool {
	return slices.ContainsFunc(c.Metadata.OwnerReferences, func(o struct{ UID string }) bool { return o.UID == owner })
}

func makeClaim(k kube.Cluster, name, short, owner, size, start string) error {
	// No storage class: the webhook of Ploceus fills it in.
	raw, err := json.Marshal(object{"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"metadata": object{"name": name, "labels": map[string]string{kube.RunLabel: short},
			"annotations":     map[string]string{kube.RunStartKey: start},
			"ownerReferences": []object{{"apiVersion": "v1", "kind": "ConfigMap", "name": kube.ReposState, "uid": owner}}},
		"spec": object{"accessModes": []string{"ReadWriteOnce"}, "resources": object{"requests": object{"storage": size}}}})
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
		what += ": " + ns + " has all the volumes it may have. Remove one that nothing needs (kubectl -n " + ns + " get pvc) and start again; --fresh needs room for one more until the run has its place"
	case kube.Forbidden(err):
		what += ": you may not do that in " + ns + ". Ask who runs the cluster"
	default:
		what += "; start again, and ask who runs the cluster if it stays so"
	}
	return fmt.Errorf("%s: %w", what, clean{err})
}

// dropClaims deletes claims of the repository that no run uses any more, and the pods of runs that ended on them, each
// while it has its UID. The pod goes first: a claim waits for it, and its log with it. What can't be deleted is said and
// stops nothing. It says whether such pods went.
func dropClaims(k kube.Cluster, short string, old, going []claim, say func(string)) bool {
	names := map[string]bool{}
	for _, c := range slices.Concat(old, going) {
		names[c.Metadata.Name] = true
	}
	gone := dropEndedPods(k, short, names, say)
	for _, c := range old {
		if err := dropClaim(k, c); err != nil {
			say("the volume " + c.Metadata.Name + ", which no run uses any more, couldn't be deleted: " + clean{err}.Error())
		}
	}
	return gone
}

// spentPod is a pod of a run that is over, with what names the volume it held.
type spentPod struct {
	Metadata struct {
		Name, UID       string
		Labels          map[string]string
		OwnerReferences []struct{ Kind, Name, UID string }
	}
	Spec struct {
		Volumes []struct{ PersistentVolumeClaim *struct{ ClaimName string } }
	}
	Status struct{ Phase string }
}

// dropEndedPods deletes the pods that ended and name one of these claims, each while it has its UID. Only a pod of this
// repository, owned by a Job of its runs, is one: a pod that somebody else left there is not touched. What can't be read
// or deleted is said and stops nothing. It says whether such a pod went.
func dropEndedPods(k kube.Cluster, short string, claims map[string]bool, say func(string)) (found bool) {
	if len(claims) == 0 {
		return false
	}
	var jobs struct {
		Items []struct {
			Metadata struct {
				UID    string
				Labels map[string]string
			}
		}
	}
	if err := k.Get(&jobs, "jobs", "-l", kube.RunLabel); err != nil {
		say("the pods of the earlier runs couldn't be read: " + clean{err}.Error())
		return false
	}
	runs := map[string]bool{}
	for _, j := range jobs.Items {
		if j.Metadata.Labels[kube.RunLabel] == short {
			runs[j.Metadata.UID] = true
		}
	}
	var pods struct{ Items []spentPod }
	if err := k.Get(&pods, "pods"); err != nil {
		say("the pods of the earlier runs couldn't be read: " + clean{err}.Error())
		return false
	}
	for _, p := range pods.Items {
		if p.Status.Phase != "Succeeded" && p.Status.Phase != "Failed" || p.Metadata.Labels[kube.RunLabel] != short {
			continue
		}
		if !slices.ContainsFunc(p.Metadata.OwnerReferences, func(o struct{ Kind, Name, UID string }) bool {
			return o.Kind == "Job" && runs[o.UID]
		}) {
			continue
		}
		var claimName string
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && claims[v.PersistentVolumeClaim.ClaimName] {
				claimName = v.PersistentVolumeClaim.ClaimName
				break
			}
		}
		if claimName == "" {
			continue
		}
		if err := dropPod(k, p); err != nil {
			say("the pod " + p.Metadata.Name + ", which held the log of an earlier run on " + claimName + ", couldn't be deleted: " + clean{err}.Error())
			continue
		}
		found = true
	}
	return found
}

// dropPod deletes the pod while it has its UID. One that is gone is no error.
func dropPod(k kube.Cluster, p spentPod) error {
	options, err := kube.DeleteOptions(map[string]string{"uid": p.Metadata.UID})
	if err == nil {
		_, err = k.Run(options, "delete", "--raw", "/api/v1/namespaces/"+k.NS+"/pods/"+p.Metadata.Name, "-f", "-")
	}
	if err != nil && strings.Contains(err.Error(), "(NotFound)") {
		return nil
	}
	return err
}

// dropClaim deletes the claim while it has its UID. One that is gone is no error.
func dropClaim(k kube.Cluster, c claim) error {
	options, err := kube.DeleteOptions(map[string]string{"uid": c.Metadata.UID})
	if err == nil {
		_, err = k.Run(options, "delete", "--raw", "/api/v1/namespaces/"+k.NS+"/persistentvolumeclaims/"+c.Metadata.Name, "-f", "-")
	}
	if err != nil && strings.Contains(err.Error(), "(NotFound)") {
		return nil
	}
	return err
}

// dropFresh takes away the empty claim of a start that ends with why before its run has its place: the next start would
// take it, and delete the one before with its caches. A claim that a Job names stays: its run needs it.
func dropFresh(k kube.Cluster, v claimed, why error) error {
	if v.replaced == "" {
		return why
	}
	// The time of the start may be over.
	k.Context, k.Limit = context.Background(), discardLimit
	var made claim
	err := k.Get(&made, "persistentvolumeclaim", v.name)
	if err != nil && strings.Contains(err.Error(), "(NotFound)") || err == nil && made.Metadata.Annotations[kube.RunStartKey] != v.start {
		return why
	}
	var jobs struct {
		Items []struct {
			Spec struct {
				Template struct {
					Spec struct {
						Volumes []struct {
							PersistentVolumeClaim struct{ ClaimName string }
						}
					}
				}
			}
		}
	}
	if err == nil {
		err = k.Get(&jobs, "jobs", "-l", kube.RunLabel)
	}
	if err == nil {
		for _, j := range jobs.Items {
			for _, volume := range j.Spec.Template.Spec.Volumes {
				if volume.PersistentVolumeClaim.ClaimName == v.name {
					return why
				}
			}
		}
		err = dropClaim(k, made)
	}
	if err != nil {
		return fmt.Errorf("%w; the new, empty volume %s couldn't be taken away (%s), so the next run may start with it and remove the one before, %s, with its caches; to keep those: kubectl -n %s delete pvc %s", why, v.name, clean{err}.Error(), v.replaced, k.NS, v.name)
	}
	return why
}
