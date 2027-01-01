package readiness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"regexp"

	"sigs.k8s.io/yaml"

	"github.com/vbrhino/ploceus/internal/ingresscontroller"
)

const valuesLimit = 1 << 20

// settings are those of the values that this command looks at. The rest the chart judges.
type settings struct {
	class, provisioner string
	domain, scheme     string
	pods               netip.Prefix // not valid when network.pods is empty
	secretStore        string
	ingress            ingresscontroller.Controller
}

var yamlLine = regexp.MustCompile(`yaml: line \d+`)

func readValues(path string) (settings, error) {
	f, err := os.Open(path)
	if err != nil {
		return settings{}, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, valuesLimit+1))
	if err != nil {
		return settings{}, err
	}
	if len(raw) > valuesLimit {
		return settings{}, fmt.Errorf("%s is more than 1 MiB", path)
	}
	s, err := parseValues(raw)
	if err != nil {
		return settings{}, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// parseValues never quotes the file, or an error that does: it can hold a certificate or a key.
func parseValues(raw []byte) (settings, error) {
	var given any
	if err := yaml.Unmarshal(raw, &given); err != nil {
		if at := yamlLine.FindString(err.Error()); at != "" {
			return settings{}, errors.New("isn't valid " + at)
		}
		return settings{}, errors.New("isn't valid YAML")
	}
	top, ok := given.(map[string]any)
	if !ok && given != nil {
		return settings{}, errors.New("isn't a map of settings")
	}
	v := values{}
	storage := v.section(top, "storage", "storage")
	s := settings{class: v.text(storage, "class", "storage.class"), provisioner: v.text(storage, "provisioner", "storage.provisioner")}
	s.domain = v.text(top, "domain", "domain")
	// Left out or null, the scheme is the default of the chart.
	s.scheme = v.text(top, "scheme", "scheme")
	if s.scheme == "" {
		s.scheme = "http"
	}
	pods := v.text(v.section(top, "network", "network"), "pods", "network.pods")
	s.secretStore = v.text(v.section(top, "environments", "environments"), "secretStore", "environments.secretStore")
	s.ingress = v.ingress(top)
	if v.err != nil {
		return settings{}, v.err
	}
	if pods != "" {
		var err error
		if s.pods, err = netip.ParsePrefix(pods); err != nil {
			return settings{}, errors.New("network.pods is no address range such as 10.244.0.0/16")
		}
	}
	return s, nil
}

// values takes settings out of the file and keeps the first that is of the wrong kind. What is left out, or null, is
// empty.
type values struct{ err error }

func (v *values) wrong(name, kind string) {
	if v.err == nil {
		v.err = fmt.Errorf("the setting %s has to be %s", name, kind)
	}
}

func (v *values) section(in map[string]any, key, name string) map[string]any {
	got, ok := in[key].(map[string]any)
	if !ok && in[key] != nil {
		v.wrong(name, "a map")
	}
	return got
}

func (v *values) text(in map[string]any, key, name string) string {
	got, ok := in[key].(string)
	if !ok && in[key] != nil {
		v.wrong(name, "a text")
	}
	return got
}

// ingress merges the setting with the default of the chart as Helm does: labels are added to it, and null takes one, or
// the namespace, out.
func (v *values) ingress(top map[string]any) ingresscontroller.Controller {
	c := ingresscontroller.Default()
	given := v.section(top, "ingress", "ingress")
	if _, has := given["namespace"]; has {
		c.Namespace = v.text(given, "namespace", "ingress.namespace")
	}
	if labels, has := given["labels"]; has {
		added := v.section(given, "labels", "ingress.labels")
		if labels == nil {
			clear(c.Labels)
		}
		for key := range maps.Keys(added) {
			if added[key] == nil {
				delete(c.Labels, key)
			} else {
				c.Labels[key] = v.text(added, key, "ingress.labels."+key)
			}
		}
	}
	if v.err != nil {
		return c
	}
	raw, err := json.Marshal(c)
	if err == nil {
		c, err = ingresscontroller.Parse(string(raw))
	}
	if err != nil {
		v.err = err
	}
	return c
}
