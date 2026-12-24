package kubetest

import (
	"encoding/json"
	"strings"
	"testing"
)

// Split parts a list of objects the way kubectl answers a view: the ConfigMaps of Ploceus, asked by name, apart from
// everything else.
func Split(t *testing.T, list string) (objects, records string) {
	t.Helper()
	var all struct{ Items []json.RawMessage }
	if err := json.Unmarshal([]byte(list), &all); err != nil {
		t.Fatal(err)
	}
	parts := [2][]string{}
	for _, raw := range all.Items {
		var o struct{ Kind string }
		_ = json.Unmarshal(raw, &o)
		i := 0
		if o.Kind == "ConfigMap" {
			i = 1
		}
		parts[i] = append(parts[i], string(raw))
	}
	wrap := func(items []string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }
	return wrap(parts[0]), wrap(parts[1])
}
