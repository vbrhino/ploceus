// Package ingresscontroller is the setting of where the ingress controller is: the pods that the NetworkPolicy of an
// environment lets in from outside it.
package ingresscontroller

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	// Setting is where the server has ingress of the chart, as JSON.
	Setting = "PLOCEUS_INGRESS"
	// SettingsMap is the ConfigMap of ploceus-system with the settings of the server that come from the chart.
	SettingsMap = "server-deploys"
)

// Controller is the pods with all of these labels in this namespace.
type Controller struct {
	Namespace string            `json:"namespace"`
	Labels    map[string]string `json:"labels"`
}

// Default is Traefik as k3s brings it.
func Default() Controller {
	return Controller{Namespace: "kube-system", Labels: map[string]string{"app.kubernetes.io/name": "traefik"}}
}

// Here is the setting of the server.
func Here() (Controller, error) { return Parse(os.Getenv(Setting)) }

// Read is the setting as the cluster has it, for who isn't the server.
func Read(k kube.Cluster) (Controller, error) {
	var settings struct{ Data map[string]string }
	if err := k.In("ploceus-system").Get(&settings, "configmap", SettingsMap); err != nil {
		return Controller{}, fmt.Errorf("can't read the setting ingress of the chart, in ConfigMap ploceus-system/%s: %w", SettingsMap, err)
	}
	return Parse(settings.Data[Setting])
}

// What Kubernetes takes as a name of a namespace, and as the key and the value of a label.
var (
	namespaceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	labelName     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)
	labelPrefix   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
)

// Parse reads the setting. An empty one is the default; one that is given has to be whole.
func Parse(given string) (Controller, error) {
	if given == "" {
		return Default(), nil
	}
	wrong := func(why string, args ...any) (Controller, error) {
		return Controller{}, fmt.Errorf(Setting+", the setting ingress of the chart: "+why, args...)
	}
	var c Controller
	if err := json.Unmarshal([]byte(given), &c); err != nil {
		return wrong("%q is no JSON with a namespace and labels", given)
	}
	switch {
	case !namespaceName.MatchString(c.Namespace):
		return wrong("ingress.namespace is %q and no name of a namespace", c.Namespace)
	case strings.HasPrefix(c.Namespace, "ploceus-"):
		return wrong("ingress.namespace is %q, a namespace of Ploceus", c.Namespace)
	case len(c.Labels) == 0:
		return wrong("ingress.labels is empty, which would let in every pod of the namespace")
	}
	for _, key := range slices.Sorted(maps.Keys(c.Labels)) {
		prefix, name, prefixed := strings.Cut(key, "/")
		if !prefixed {
			prefix, name = "", key
		}
		if !labelName.MatchString(name) || prefixed && (len(prefix) > 253 || !labelPrefix.MatchString(prefix)) {
			return wrong("ingress.labels has %q, which is no key of a label", key)
		}
		if value := c.Labels[key]; value != "" && !labelName.MatchString(value) {
			return wrong("ingress.labels.%s is %q and no value of a label", key, value)
		}
	}
	return c, nil
}

// Entry is the one entry of "from" that lets the controller in, as an answer of the cluster has it.
func (c Controller) Entry() map[string]any {
	labels := map[string]any{}
	for key, value := range c.Labels {
		labels[key] = value
	}
	return map[string]any{
		"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": c.Namespace}},
		"podSelector":       map[string]any{"matchLabels": labels},
	}
}

// Selector is the labels as "kubectl get -l" takes them.
func (c Controller) Selector() string {
	var all []string
	for _, key := range slices.Sorted(maps.Keys(c.Labels)) {
		all = append(all, key+"="+c.Labels[key])
	}
	return strings.Join(all, ",")
}
