package lifetime

// Whom an environment of the server is shared with, on its Namespace.

import (
	"encoding/json"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Share writes the keys that choose gives for the Namespace as just read, an empty one when there is none. Somebody else
// can write between the two: then it reads and chooses again. What is as it was isn't written.
func Share(k kube.Cluster, ns string, choose func(kube.Namespace) ([]string, error)) error {
	_, err := kube.UntilSettled(func() (int, error) { return 0, shareOnce(k, ns, choose) })
	return err
}

func shareOnce(k kube.Cluster, ns string, choose func(kube.Namespace) ([]string, error)) error {
	var n kube.Namespace
	if err := k.Get(&n, "namespace", ns); err != nil && !strings.Contains(err.Error(), "NotFound") {
		return err
	}
	keys, err := choose(n)
	if err != nil {
		return err
	}
	list := strings.Join(keys, ",")
	if list == n.Metadata.Annotations[kube.SharedAnnotation] {
		return nil
	}
	var value any // nil takes the annotation away
	if list != "" {
		value = list
	}
	raw, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"resourceVersion": n.Metadata.ResourceVersion, "annotations": map[string]any{kube.SharedAnnotation: value}}})
	if err != nil {
		return err
	}
	_, err = k.Run(nil, "patch", "namespace", ns, "--type=merge", "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "(Conflict)") {
		return kube.ErrChanged
	}
	return err
}
