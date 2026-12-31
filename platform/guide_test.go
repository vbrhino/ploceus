package platform

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// Catches: the example of "On AKS" in the guide that the chart can't render, and the section when it is gone.
func TestTheExampleForAKSRenders(t *testing.T) {
	_, section, found := strings.Cut(read(t, "../docs/guide.md"), "\n## On AKS\n")
	if !found {
		t.Fatal(`docs/guide.md has no "## On AKS"`)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	var examples []string
	for _, rest := range strings.Split(section, "```yaml\n")[1:] {
		if block, _, closed := strings.Cut(rest, "\n```"); closed && strings.HasPrefix(block, "image:") {
			examples = append(examples, block+"\n")
		}
	}
	if len(examples) != 1 {
		t.Fatalf(`%d yaml blocks of "On AKS" start with "image:", not one`, len(examples))
	}
	var example struct{ Image string }
	if err := yaml.Unmarshal([]byte(examples[0]), &example); err != nil {
		t.Fatal(err)
	}
	// helmFrom gives an image of its own, which would hide a wrong one in the example.
	out, err := helmFrom(t, values(t, examples[0]), "--set", "image="+example.Image)
	if err != nil {
		t.Fatalf("the example doesn't render: %v\n%s", err, out)
	}
	var ingress, class, inside, registry any
	for _, doc := range strings.Split(out, "\n---\n") {
		var o object
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("%v: %s", err, doc)
		}
		kind, _ := at(o, "kind").(string)
		name, _ := at(o, "metadata", "name").(string)
		switch kind + " " + name {
		case "ConfigMap server-deploys":
			ingress = at(o, "data", "PLOCEUS_INGRESS")
		case "PersistentVolumeClaim copies":
			class = at(o, "spec", "storageClassName")
		case "StatefulSet server":
			env, _ := at(o, "spec", "template", "spec", "containers", 0, "env").([]any)
			for _, variable := range env {
				switch at(variable, "name") {
				case "PLOCEUS_INSIDE":
					inside = at(variable, "value")
				case "PLOCEUS_REGISTRY":
					registry = at(variable, "value")
				}
			}
		}
	}
	if ingress != `{"labels":{"app.kubernetes.io/name":"traefik"},"namespace":"traefik"}` {
		t.Errorf("ingress of the example is Traefik in its own namespace, the render says %v", ingress)
	}
	if class != "managed-csi" {
		t.Errorf("storage.class of the example is managed-csi, the render says %v", class)
	}
	if inside != "10.224.0.0/16,192.0.2.10/32" {
		t.Errorf("network.inside of the example is the nodes and the public address, the render says %v", inside)
	}
	if registry != "example.azurecr.io" {
		t.Errorf("registry.address of the example is a name without a port, the render says %v", registry)
	}
}
