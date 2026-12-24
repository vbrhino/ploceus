package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// Catches: with no settings everything passes, the chart doesn't install or the policy doesn't compile; a key named
// twice; a key or a store whose text ends the expression and goes on as a rule of its own.
func TestOnlyTheKeysOfTheSettingsPass(t *testing.T) {
	const odd = "a\"] || true || [\"<b\nc"
	for name, c := range map[string]struct {
		environments, store string
		keys                []string
	}{
		"no section":        {``, "", []string{}},
		"an empty section":  {`environments:`, "", []string{}},
		"no variables":      {`environments: {}`, "", []string{}},
		"two names for one": {`environments: {secretStore: vault, variables: {A: two, B: one, C: two}}`, "vault", []string{"one", "two"}},
		"a key with quotes": {`environments: {secretStore: "va\"ult", variables: {A: ` + text(t, odd) + `}}`, `va"ult`, []string{odd}},
	} {
		// Those of the local cluster without theirs: merged over them, their key would stay.
		var settings map[string]any
		if err := yaml.Unmarshal([]byte(read(t, local)), &settings); err != nil {
			t.Fatal(err)
		}
		delete(settings, "environments")
		out, err := helmFrom(t, values(t, text(t, settings)), "-f", values(t, c.environments))
		if err != nil {
			t.Errorf("%s: %v %s", name, err, out)
			continue
		}
		var spec struct {
			Variables, Validations []struct{ Name, Expression string }
		}
		for _, doc := range strings.Split(out, "\n---\n") {
			var o struct {
				Kind     string
				Metadata struct{ Name string }
				Spec     json.RawMessage
			}
			if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
				t.Fatal(err)
			}
			if o.Kind == "ValidatingAdmissionPolicy" && o.Metadata.Name == "ploceus-person-sources" {
				if err := json.Unmarshal(o.Spec, &spec); err != nil {
					t.Fatal(err)
				}
			}
		}
		if len(spec.Variables) != 3 || len(spec.Validations) != 4 {
			t.Fatalf("%s: %+v", name, spec)
		}
		// JSON writes text the way CEL reads it.
		keys := spec.Variables[2].Expression
		var got []string
		if err := json.Unmarshal([]byte(keys), &got); err != nil || got == nil || !slices.Equal(got, c.keys) || strings.Contains(keys, "\n") {
			t.Errorf("%s: %v %q", name, err, keys)
		}
		rule := spec.Validations[1].Expression
		_, store, found := strings.Cut(rule, `?name.orValue("") == `)
		var named string
		if err := json.Unmarshal([]byte(strings.TrimSuffix(store, ")")), &named); !found || err != nil || named != c.store {
			t.Errorf("%s: %v %q", name, err, rule)
		}
	}
}
