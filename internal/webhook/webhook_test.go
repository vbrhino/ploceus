package webhook

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"sigs.k8s.io/yaml"
)

// Catches: a host that is filled in and that the policy on Ingresses then refuses.
func TestTheHostThatIsFilledInIsAHostOfTheEnvironment(t *testing.T) {
	raw, err := os.ReadFile("../../platform/chart/templates/environments.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var ending, rules string
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var o struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Variables, Validations []struct{ Name, Expression string }
			}
		}
		if yaml.Unmarshal([]byte(doc), &o) != nil || o.Kind != "ValidatingAdmissionPolicy" || o.Metadata.Name != "ploceus-ingresses" {
			continue
		}
		for _, v := range o.Spec.Variables {
			if v.Name == "ending" {
				ending = v.Expression
			}
		}
		for _, v := range o.Spec.Validations {
			if strings.Contains(v.Expression, "spec.?rules") && strings.Contains(v.Expression, "?host") {
				rules = v.Expression
			}
		}
	}
	label := regexp.MustCompile(`\.matches\("([^"]+)"\)`).FindStringSubmatch(rules)
	if label == nil || !strings.Contains(rules, "endsWith(variables.ending)") {
		t.Fatal("no rule on hosts: " + rules)
	}
	// The ending as CEL would write it: texts in quotes, the namespace and the domain of the chart.
	end := ""
	for _, part := range strings.Split(ending, " + ") {
		switch part {
		case "request.namespace":
			end += "my-env2"
		case "{{ .Values.domain | toJson }}":
			end += config.Domain
		default:
			end += strings.Trim(part, `"`)
		}
	}
	for _, c := range []struct{ name, asked string }{{"shop", "true"}, {"demo-web-2", "true"}, {"x", "front"}} {
		ingress := map[string]any{"kind": "Ingress", "metadata": map[string]any{"name": c.name, "annotations": map[string]any{generateHost: c.asked}},
			"spec": map[string]any{"rules": []any{map[string]any{}}}}
		ops := mutate("my-env2", ingress, "ploceus")
		if len(ops) != 1 {
			t.Fatal(ops)
		}
		host := fmt.Sprint(ops[0].Value)
		before, own := strings.CutSuffix(host, end)
		if !own || !regexp.MustCompile(label[1]).MatchString(before) {
			t.Errorf("%s isn't a host ending on %s", host, end)
		}
	}
}

func TestWebhookFillsHostAndStorageClass(t *testing.T) {
	ingress := map[string]any{"kind": "Ingress", "metadata": map[string]any{"name": "shop", "annotations": map[string]any{generateHost: "true"}},
		"spec": map[string]any{"rules": []any{map[string]any{}}}}
	if ops := mutate("alpha", ingress, "ploceus"); len(ops) != 1 || ops[0].Value != "shop-alpha."+config.Domain {
		t.Errorf("ingress: %+v", ops)
	}
	claim := map[string]any{"kind": "PersistentVolumeClaim", "spec": map[string]any{"storageClassName": "other"}}
	if ops := mutate("alpha", claim, "ploceus"); len(ops) != 1 || ops[0].Value != "ploceus" {
		t.Errorf("claim: %+v", ops)
	}
}
