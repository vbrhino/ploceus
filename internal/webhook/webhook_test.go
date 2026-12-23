package webhook

import (
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
)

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
