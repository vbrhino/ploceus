package kube

import (
	"encoding/json"
	"strings"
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

// Touch records activity: idle time counts from here and an announced deletion is off.
func (k Cluster) Touch() error {
	_, err := k.Run(nil, "patch", "configmap", Activity, "--type=merge", "-p", `{"data":{"last":"`+Now()+`","`+DeleteAtKey+`":null}}`)
	return err
}

const DeleteAtKey = "delete-at"

const (
	SharedNS   = "ploceus-shared"
	AliasLabel = "ploceus.dev/shared-alias"
)

// HeldRecord is a ConfigMap that stays although it was deleted.
type HeldRecord struct{ Name, Finalizer string }

func (h HeldRecord) Error() string { return "configmap " + h.Name + " " + Held(h.Finalizer) }

// Drop deletes a record and doesn't wait for it: whoever was admin there can have held it, and the server may not read
// all of them. The answer to the deletion is the object while something holds it.
func (k Cluster) Drop(name string) error {
	out, err := k.Run(nil, "delete", "--raw", "/api/v1/namespaces/"+k.NS+"/configmaps/"+name)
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
