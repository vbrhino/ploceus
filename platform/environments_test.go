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

// Catches: a domain that isn't quoted in the policy on Ingresses, which then doesn't compile, or another domain than
// that of the settings, so that every host of an environment is refused.
func TestTheHostsOfAnIngressEndOnTheDomain(t *testing.T) {
	policy := render(t, "--set", "domain=dev.example")["ValidatingAdmissionPolicy /ploceus-ingresses"]
	ending := text(t, at(policy, "spec", "variables", 1, "expression"))
	var expression, domain string
	if err := json.Unmarshal([]byte(ending), &expression); err != nil {
		t.Fatal(err)
	}
	named, found := strings.CutPrefix(expression, `"-" + request.namespace + "." + `)
	if err := json.Unmarshal([]byte(named), &domain); !found || err != nil || domain != "dev.example" {
		t.Errorf("%v %q", err, expression)
	}
}

// Catches: a page of the server at an address that an environment could take, or above all of them; and one that is
// refused although no environment can have it.
func TestTheAddressOfThePageIsNoHostOfAnEnvironment(t *testing.T) {
	for _, c := range []struct {
		domain, address string
		passes          bool
	}{
		{"ploceus.localhost", "http://ui.ploceus.localhost:18088", true},
		{"ploceus.localhost", "http://127.0.0.1:18091", true},
		{"dev.example", "https://ploceus.example", true},
		{"dev.example", "https://xdev.example", true}, // ends like the domain, and isn't above or below it
		{"dev.example", "https://my-ui.tools.example", true},
		{"dev.example", "https://dev.example", false},
		{"dev.example", "https://DEV.Example.:8443/", false},
		{"team.dev.example", "https://dev.example", false},
		{"team.dev.example", "https://example/", false},
		{"dev.example", "https://ui-demo.dev.example", false},
		{"dev.example", "https://UI-Demo.Dev.Example.:443", false},
		{"dev.example", "https://ui.a-b.dev.example", false},
	} {
		out, err := helm(t, "--set", "domain="+c.domain, "--set", "login.address="+c.address)
		said := err != nil && strings.Contains(out, "login.address") && strings.Contains(out, "such as ui."+c.domain)
		if c.passes != (err == nil) || !c.passes && !said {
			t.Errorf("%s with %s: %v %.400s", c.address, c.domain, err, out)
		}
	}
	// A named address is told apart from pods by their range.
	for address, named := range map[string]bool{
		"https://ploceus.example": true, "http://ui.ploceus.localhost:18088": true,
		"http://127.0.0.1:18091": false, "http://LocalHost.:18091": false, "http://[::1]:18091": false,
	} {
		// A domain that localhost isn't above.
		out, err := helm(t, "--set", "network.pods=null", "--set", "domain=dev.example", "--set", "login.address="+address)
		said := err != nil && strings.Contains(out, "needs network.pods") && strings.Contains(out, "such as 10.244.0.0/16")
		if named != (err != nil) || named && !said {
			t.Errorf("%s without the range of the pods: %v %.400s", address, err, out)
		}
	}
	// Without sign-in there is nothing to check.
	if out, err := helm(t, "--set", "login=null"); err != nil {
		t.Errorf("%v %.400s", err, out)
	}
}
