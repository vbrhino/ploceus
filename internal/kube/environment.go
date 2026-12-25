package kube

const (
	OwnerLabel       = "ploceus.dev/owner"  // a name to show
	PersonLabel      = "ploceus.dev/person" // the key of who it belongs to, of one that the server made
	TeamLabel        = "ploceus.dev/team"   // and the team
	EnvLabel         = "ploceus.dev/env"
	SleepAnnotation  = "ploceus.dev/sleep-after"
	DeleteAnnotation = "ploceus.dev/delete-after"
	SharedAnnotation = "ploceus.dev/shared-with" // keys with commas; only the server writes it
	KeepLabel        = "ploceus.dev/persistent"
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
