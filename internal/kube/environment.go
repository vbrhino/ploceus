package kube

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	OwnerLabel       = "ploceus.dev/owner"  // a name to show
	PersonLabel      = "ploceus.dev/person" // the key of who it belongs to, of one that the server made
	TeamLabel        = "ploceus.dev/team"   // and the team
	EnvLabel         = "ploceus.dev/env"
	SleepAnnotation  = "ploceus.dev/sleep-after"
	DeleteAnnotation = "ploceus.dev/delete-after"
	SharedAnnotation = "ploceus.dev/shared-with" // keys with commas; only the server writes it
	KeepLabel        = "ploceus.dev/persistent"
	ClosedLabel      = "ploceus.dev/closed" // whatever its value; the API server refuses to make or change anything there
	Activity         = "ploceus-activity"
	BackupLabel      = "ploceus.dev/keep" // what came of a person and nothing makes again by itself: a backup program of your own takes just those, and no code here reads it
)

// What ClosedLabel says of an environment that its owner or a team admin cleans up. Any other value is a cluster admin's.
const (
	Cleaning = "cleaning" // what runs in it is being taken away
	Settling = "settling" // nothing is left; the tokens of before are still good for a moment
	Clean    = "clean"    // it can be opened
)

// The notes of a clean-up, on the Namespace.
const (
	CleanSinceNote = "ploceus.dev/clean-since"
	CleanByNote    = "ploceus.dev/clean-by"
	LastNote       = "ploceus.dev/clean-last" // the activity record is the new one
	SettlingNote   = "ploceus.dev/settling-since"
	DefaultNote    = "ploceus.dev/clean-default" // the UID of the account default of before, "-" for none
	ReposNote      = "ploceus.dev/clean-repos"   // the repositories that ran, with commas
	InfraNote      = "ploceus.dev/clean-infra"   // the chart and version of the infra, as ploceus-infra has them
	LeftNote       = "ploceus.dev/clean-left"    // what is still there after a while
)

// RedeployNote is what of the repositories of a clean-up is still to deploy again, a line each. It isn't one of CleanNotes:
// it outlives opening.
const RedeployNote = "ploceus.dev/redeploy"

// Redeploy is one line of RedeployNote.
type Redeploy struct{ Repo, Ref, Repository string } // Repository is empty where the catalog showed no address

func (r Redeploy) line() string { return strings.TrimSpace(r.Repo + " " + r.Ref + " " + r.Repository) }

// RedeployLines is the note that holds these; empty for none.
func RedeployLines(list []Redeploy) string {
	lines := make([]string, len(list))
	for i, r := range list {
		lines[i] = r.line()
	}
	return strings.Join(lines, "\n")
}

// Redeploys reads the note. A line that can't be read is passed over.
func Redeploys(n Namespace) []Redeploy {
	var list []Redeploy
	for line := range strings.SplitSeq(n.Metadata.Annotations[RedeployNote], "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || len(f) > 3 || !NamePattern.MatchString(f[0]) {
			continue
		}
		list = append(list, Redeploy{f[0], f[1], strings.Join(f[2:], "")})
	}
	return list
}

// ByItself stands in CleanByNote of a clean-up that no person asked for: its owner left. No login starts with a hyphen.
const ByItself = "-"

// CleanNotes are all of them, to take them away.
var CleanNotes = []string{CleanSinceNote, CleanByNote, LastNote, SettlingNote, DefaultNote, ReposNote, InfraNote, LeftNote}

type Namespace struct {
	Metadata struct {
		Name              string
		UID               string
		ResourceVersion   string
		CreationTimestamp string
		Labels            map[string]string
		Annotations       map[string]string
		DeletionTimestamp *string
	}
}

func (n Namespace) Managed() bool { return n.Metadata.Labels[EnvLabel] == "true" }

func (n Namespace) Closed() bool { _, closed := n.Metadata.Labels[ClosedLabel]; return closed }

// ClosedWhy is what Ploceus says of a closed environment that was asked to change.
func ClosedWhy(ns string) string {
	return "environment " + ns + " is closed; its owner or an admin of the team has to open it"
}

// Closed says whether the environment of the cluster is closed. Who only shows it, or goes on to make something, may
// take an error for no: the API server still refuses what is made there. Not who deletes: that it lets through.
func (k Cluster) Closed() (bool, error) {
	var n Namespace
	err := k.Get(&n, "namespace", k.NS)
	return err == nil && n.Closed(), err
}

// MayNotLook tells what to do about an environment in which the server has no RoleBinding.
func MayNotLook(ns string) string {
	return "the server may not look into this environment yet; an admin runs: " + bindServer(ns)
}

// Rebind tells a cluster admin how to replace a binding of the server that is missing or isn't the one of Ploceus.
func Rebind(ns string) string {
	return "a cluster admin runs: kubectl -n " + ns + " delete rolebinding ploceus-server --ignore-not-found && " + bindServer(ns)
}

func bindServer(ns string) string {
	return "kubectl -n " + ns + " create rolebinding ploceus-server --clusterrole=ploceus-server-environment --serviceaccount=ploceus-system:server"
}

// Held says what a finalizer means for something in a closed environment: nobody of it can change it.
func Held(finalizer string) string {
	return "has finalizer " + finalizer + ", which a cluster admin takes off"
}

// RefusedAsClosed says whether the policy on closed environments refused a call.
func RefusedAsClosed(err error) bool {
	return err != nil && strings.Contains(err.Error(), "ValidatingAdmissionPolicy 'ploceus-closed'")
}

func (k Cluster) Environments() ([]Namespace, error) {
	var l struct{ Items []Namespace }
	err := k.Get(&l, "namespaces", "-l", EnvLabel+"=true")
	return l.Items, err
}

// Touch records activity: idle time counts from here and an announced deletion is off. An environment that the janitor
// claimed for deletion takes none, nor does one that is going and has no record any more: the error is a Deleting. The
// claim is looked for in the answer to the write itself, as only the API server knows which of the two came first.
func (k Cluster) Touch() error {
	var cm struct {
		Metadata struct{ ResourceVersion string }
		Data     map[string]string
	}
	for try := 0; ; try++ {
		out, err := k.Run(nil, "patch", "configmap", Activity, "--type=merge", "-o", "json", "-p", `{"data":{"last":"`+Now()+`","`+DeleteAtKey+`":null}}`)
		if err != nil {
			// A record that can't be changed refuses the write, so only a look can tell why.
			var gone Deleting
			switch unread := k.Get(&cm, "configmap", Activity); {
			case unread == nil:
				if claimed := k.claimed(cm.Data); errors.As(claimed, &gone) {
					return claimed
				}
			// The record goes long before the namespace that waits for its pods.
			case (strings.Contains(unread.Error(), "(NotFound)") || Forbidden(unread)) && k.going():
				return Deleting{k.NS}
			}
			return err
		}
		if err := json.Unmarshal([]byte(out), &cm); err != nil {
			return fmt.Errorf("the answer to the record of use of %s can't be read: %w", k.NS, err)
		}
		if _, ok := cm.Data[DeletingKey]; !ok {
			return nil
		}
		if err := k.claimed(cm.Data); err != nil {
			return err
		}
		// A claim that counts no more goes, but not one that was written since.
		_, err = k.Run(nil, "patch", "configmap", Activity, "--type=merge", "-p", `{"metadata":{"resourceVersion":"`+cm.Metadata.ResourceVersion+`"},"data":{"`+DeletingKey+`":null}}`)
		if err == nil || try == 2 || !strings.Contains(err.Error(), "(Conflict)") {
			return err
		}
		cm.Data = nil // the next answer is read into it
	}
}

// claimed is a Deleting when data holds a claim that counts by the clock of the cluster.
func (k Cluster) claimed(data map[string]string) error {
	if _, ok := data[DeletingKey]; !ok {
		return nil
	}
	now, err := k.Time()
	switch {
	case err == nil && Claim(data, now):
		return Deleting{k.NS}
	// Asking takes a create, which a namespace that is going refuses.
	case err != nil && k.going():
		return Deleting{k.NS}
	}
	return err
}

// going says whether the namespace is being deleted; no when that can't be told.
func (k Cluster) going() bool {
	var n Namespace
	return k.Get(&n, "namespace", k.NS) == nil && n.Metadata.DeletionTimestamp != nil
}

// The keys of the activity record beside "last": the announced deletion, and the claim of the janitor that deletes now,
// with the time of it.
const (
	DeleteAtKey = "delete-at"
	DeletingKey = "deleting"
)

// claimLasts is how long a claim counts, on either side of the clock. The janitor's deletion ends long before; an older
// claim, or one that can't be read, would only keep people out.
const claimLasts = time.Hour

// claimRuns is how long after its claim a run of the janitor can still be deleting: well above what its calls take.
const claimRuns = 2 * time.Minute

// Claim says whether the data of an activity record hold a claim that counts at now.
func Claim(data map[string]string, now time.Time) bool { return claimedWithin(data, now, claimLasts) }

// Running says whether the run of the janitor that wrote the claim can still be deleting at now.
func Running(data map[string]string, now time.Time) bool { return claimedWithin(data, now, claimRuns) }

func claimedWithin(data map[string]string, now time.Time, d time.Duration) bool {
	at, err := time.Parse(time.RFC3339, data[DeletingKey])
	return err == nil && !at.Before(now.Add(-d)) && !at.After(now.Add(d))
}

// Deleting is what who comes too late is told.
type Deleting struct{ NS string }

func (d Deleting) Error() string {
	return "environment " + d.NS + " is being deleted; make a new one once it is gone"
}

const (
	SharedNS   = "ploceus-shared"
	AliasLabel = "ploceus.dev/shared-alias"
	// RelayState is the ConfigMap in SharedNS that names the image of Ploceus, for the pods it has in environments.
	RelayState = "ploceus-relay"
)

// HeldRecord is a ConfigMap that stays although it was deleted.
type HeldRecord struct{ Name, Finalizer string }

func (h HeldRecord) Error() string { return "configmap " + h.Name + " " + Held(h.Finalizer) }

// Drop deletes a record and doesn't wait for it: whoever was admin there can have held it, and the server may not read
// all of them. The answer to the deletion is the object while something holds it.
func (k Cluster) Drop(name string) error { return k.DropRead(name, "", "") }

// DropRead is Drop of the object only while it has this UID and resourceVersion, and of any with the name when they are
// empty.
func (k Cluster) DropRead(name, uid, version string) error {
	args := []string{"delete", "--raw", "/api/v1/namespaces/" + k.NS + "/configmaps/" + name}
	var options []byte
	if uid != "" {
		var err error
		if options, err = DeleteOptions(map[string]string{"uid": uid, "resourceVersion": version}); err != nil {
			return err
		}
		args = append(args, "-f", "-")
	}
	out, err := k.Run(options, args...)
	if err != nil {
		if strings.Contains(err.Error(), "(NotFound)") {
			return nil
		}
		return err
	}
	var o struct {
		Kind     string
		Metadata struct{ Finalizers []string }
	}
	if json.Unmarshal([]byte(out), &o) == nil && o.Kind == "ConfigMap" && len(o.Metadata.Finalizers) > 0 {
		return HeldRecord{name, o.Metadata.Finalizers[0]}
	}
	return nil
}

// DeleteOptions lets a raw delete through only while the object is as the preconditions say.
func DeleteOptions(preconditions map[string]string) ([]byte, error) {
	return json.Marshal(map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": preconditions})
}
