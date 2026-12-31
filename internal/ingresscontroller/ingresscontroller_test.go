package ingresscontroller

import (
	"reflect"
	"strings"
	"testing"
)

// Catches: a setting that an older installation hasn't got taken for a wrong one.
func TestNoSettingIsTraefikOfK3s(t *testing.T) {
	want := Controller{Namespace: "kube-system", Labels: map[string]string{"app.kubernetes.io/name": "traefik"}}
	for _, given := range []string{"", `{"namespace":"kube-system","labels":{"app.kubernetes.io/name":"traefik"},"unknown":1}`} {
		if got, err := Parse(given); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v %v", given, got, err)
		}
	}
}

// Catches: a setting that lets in an environment, the shared infra or a whole namespace; one that is completed instead
// of refused; and a message that doesn't say which setting.
func TestAWrongSettingIsRefused(t *testing.T) {
	with := func(namespace, labels string) string {
		return `{"namespace":"` + namespace + `","labels":` + labels + `}`
	}
	const good = `{"app":"door"}`
	for given, named := range map[string]string{
		with("ploceus-shared", good):                                "ingress.namespace",
		with("ploceus-system", good):                                "ingress.namespace",
		with("", good):                                              "ingress.namespace",
		with("Gate_way", good):                                      "ingress.namespace",
		with("gateway", `{}`):                                       "ingress.labels",
		`{"namespace":"gateway"}`:                                   "ingress.labels",
		`{"labels":{"app":"door"}}`:                                 "ingress.namespace",
		`null`:                                                      "ingress.namespace",
		`nonsense`:                                                  "no JSON",
		with("gateway", `{"app":"a\"\n}"}`):                         "ingress.labels.app",
		with("gateway", `{"app":"-a"}`):                             "ingress.labels.app",
		with("gateway", `{"a b":"c"}`):                              `"a b"`,
		with("gateway", `{"A.b/c":"d"}`):                            `"A.b/c"`,
		with("gateway", `{"a/b/c":"d"}`):                            `"a/b/c"`,
		with("gateway", `{"`+strings.Repeat("a", 64)+`":"d"}`):      "key of a label",
		with("gateway", `{"app":"`+strings.Repeat("a", 64)+`"}`):    "value of a label",
		with(strings.Repeat("a", 64), good):                         "ingress.namespace",
		with("gateway", `{"`+strings.Repeat("a.", 127)+`a/b":"d"}`): "key of a label",
	} {
		if _, err := Parse(given); err == nil || !strings.Contains(err.Error(), named) || !strings.Contains(err.Error(), "PLOCEUS_INGRESS") {
			t.Errorf("%s: %v", given, err)
		}
	}
	for _, given := range []string{with("ploceus", `{"example.com/a_b.c":""}`), with("x-ploceus-y", `{"A":"B_c.d-1"}`)} {
		if _, err := Parse(given); err != nil {
			t.Errorf("%s: %v", given, err)
		}
	}
}
