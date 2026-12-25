package kube

import "strings"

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

type Namespace struct {
	Metadata struct {
		Name              string
		UID               string
		ResourceVersion   string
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
