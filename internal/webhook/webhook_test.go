package webhook

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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
		ops := mutate(request{Namespace: "my-env2", Object: ingress}, "ploceus")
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
	if ops := mutate(request{Namespace: "alpha", Object: ingress}, "ploceus"); len(ops) != 1 || ops[0].Value != "shop-alpha."+config.Domain {
		t.Errorf("ingress: %+v", ops)
	}
	claim := map[string]any{"kind": "PersistentVolumeClaim", "spec": map[string]any{"storageClassName": "other"}}
	if ops := mutate(request{Namespace: "alpha", Object: claim}, "ploceus"); len(ops) != 1 || ops[0].Value != "ploceus" {
		t.Errorf("claim: %+v", ops)
	}
}

// patched applies what the webhook answers to the object, as the API server does: add, at a path that is there.
func patched(t *testing.T, operation, object, old string) (string, int) {
	t.Helper()
	body := `{"apiVersion":"admission.k8s.io/v1","kind":"AdmissionReview","request":{"uid":"u","namespace":"alpha","operation":"` +
		operation + `","object":` + object + `,"oldObject":` + old + `}}`
	var in review
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Fatal(err)
	}
	ops := mutate(*in.Request, "ploceus")
	var doc any = in.Request.Object
	for _, op := range ops {
		if op.Op != "add" {
			t.Fatalf("%+v", op)
		}
		doc = add(t, doc, strings.Split(op.Path, "/")[1:], op.Value)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), len(ops)
}

func add(t *testing.T, at any, path []string, value any) any {
	t.Helper()
	switch v := at.(type) {
	case map[string]any:
		if len(path) == 1 {
			v[path[0]] = value
		} else {
			v[path[0]] = add(t, v[path[0]], path[1:], value)
		}
		return v
	case []any:
		if path[0] == "-" {
			return append(v, value)
		}
		i, err := strconv.Atoi(path[0])
		if err != nil || len(path) < 2 {
			t.Fatal(path)
		}
		v[i] = add(t, v[i], path[1:], value)
		return v
	}
	t.Fatalf("nothing at %v", path)
	return nil
}

// Catches: a container that keeps NET_RAW, a patch that the API server can't apply, something else of a container that
// is lost or changed, an older debug container that is changed, which blocks every new one, or a patch that grows when
// the webhook is asked again.
func TestEveryNewContainerDropsNetRaw(t *testing.T) {
	const dropped = `"securityContext":{"capabilities":{"drop":["NET_RAW"]}}`
	pod := func(spec string) string { return `{"kind":"Pod","spec":{` + spec + `}}` }
	one := func(rest string) string { return pod(`"containers":[{"name":"c"` + rest + `}]`) }
	older := `{"name":"old","securityContext":{"runAsUser":1}}`
	for name, c := range map[string]struct{ operation, asked, old, want string }{
		"no securityContext": {"CREATE", one(""), "null", one("," + dropped)},
		"a null one":         {"CREATE", one(`,"securityContext":null`), "null", one("," + dropped)},
		"no capabilities": {"CREATE", one(`,"securityContext":{"runAsUser":1}`), "null",
			one(`,"securityContext":{"capabilities":{"drop":["NET_RAW"]},"runAsUser":1}`)},
		"null capabilities": {"CREATE", one(`,"securityContext":{"capabilities":null}`), "null", one("," + dropped)},
		"a null drop":       {"CREATE", one(`,"securityContext":{"capabilities":{"drop":null}}`), "null", one("," + dropped)},
		"an empty drop":     {"CREATE", one(`,"securityContext":{"capabilities":{"drop":[]}}`), "null", one("," + dropped)},
		"other drops": {"CREATE", one(`,"securityContext":{"capabilities":{"drop":["CHOWN"]}}`), "null",
			one(`,"securityContext":{"capabilities":{"drop":["CHOWN","NET_RAW"]}}`)},
		"all":     {"CREATE", one(`,"securityContext":{"capabilities":{"drop":["ALL"]}}`), "null", ""},
		"net raw": {"CREATE", one("," + dropped), "null", ""},
		"lower case drops nothing": {"CREATE", one(`,"securityContext":{"capabilities":{"drop":["net_raw"]}}`), "null",
			one(`,"securityContext":{"capabilities":{"drop":["net_raw","NET_RAW"]}}`)},
		"an add stays, to be refused": {"CREATE", one(`,"securityContext":{"capabilities":{"add":["NET_RAW"]}}`), "null",
			one(`,"securityContext":{"capabilities":{"add":["NET_RAW"],"drop":["NET_RAW"]}}`)},
		"init containers": {"CREATE", pod(`"containers":[{"name":"c"},{"name":"d"}],"initContainers":[{"name":"i"}]`), "null",
			pod(`"containers":[{"name":"c",` + dropped + `},{"name":"d",` + dropped + `}],"initContainers":[{"name":"i",` + dropped + `}]`)},
		"a debug container beside an older one": {"UPDATE",
			pod(`"containers":[{"name":"c"}],"ephemeralContainers":[` + older + `,{"name":"new"}]`),
			pod(`"containers":[{"name":"c"}],"ephemeralContainers":[` + older + `]`),
			pod(`"containers":[{"name":"c"}],"ephemeralContainers":[` + older + `,{"name":"new",` + dropped + `}]`)},
	} {
		want := c.want
		if want == "" {
			want = c.asked
		}
		got, n := patched(t, c.operation, c.asked, c.old)
		if !same(t, got, want) || (n == 0) != (c.want == "") {
			t.Errorf("%s: %d operations give %s", name, n, got)
			continue
		}
		if again, n := patched(t, c.operation, got, c.old); n != 0 {
			t.Errorf("%s, again: %s", name, again)
		}
	}
}

func same(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

// Catches: a host that is written again on an Ingress that is being deleted, which after a change of the domain keeps
// its finalizer for ever; or one that is no longer filled in on any other.
func TestAnIngressThatIsBeingDeletedKeepsItsHost(t *testing.T) {
	for deleted, want := range map[string]int{`,"deletionTimestamp":"2026-01-02T03:04:05Z"`: 0, "": 1} {
		ingress := `{"kind":"Ingress","metadata":{"name":"shop","annotations":{"` + generateHost + `":"true"}` + deleted + `},"spec":{"rules":[{"host":"shop-alpha.old.invalid"}]}}`
		if got, n := patched(t, "UPDATE", ingress, ingress); n != want {
			t.Errorf("%q: %s", deleted, got)
		}
	}
}

// Catches: a webhook and a policy that don't ask for the same: another capability or a list of containers that one of
// them passes over, so that every pod of an environment is refused or one goes through with NET_RAW.
func TestTheWebhookAndThePolicyOnPodsAgree(t *testing.T) {
	raw, err := os.ReadFile("../../platform/chart/templates/environments.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var rules []string
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var o struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Validations []struct{ Expression string }
			}
		}
		if yaml.Unmarshal([]byte(doc), &o) == nil && o.Kind == "ValidatingAdmissionPolicy" && o.Metadata.Name == "ploceus-pods" {
			for _, v := range o.Spec.Validations {
				rules = append(rules, v.Expression)
			}
		}
	}
	all := strings.Join(rules, " ")
	// What the webhook does with an empty container, and which lists of a pod it looks at.
	ops := drop("", map[string]any{})
	if len(ops) != 1 {
		t.Fatal(ops)
	}
	value, err := json.Marshal(ops[0].Value)
	if err != nil {
		t.Fatal(err)
	}
	given := regexp.MustCompile(`"drop":\["([A-Z_]+)"\]`).FindStringSubmatch(string(value))
	if given == nil {
		t.Fatalf("%s", value)
	}
	spec := map[string]any{}
	var asked []string
	for _, m := range regexp.MustCompile(`object\.spec\.\??([a-zA-Z]*[cC]ontainers)\b`).FindAllStringSubmatch(all, -1) {
		if spec[m[1]] == nil {
			spec[m[1]] = []any{map[string]any{"name": m[1]}}
			asked = append(asked, m[1])
		}
	}
	var changed []string
	for _, op := range dropNetRaw("CREATE", spec, nil) {
		changed = append(changed, strings.Split(op.Path, "/")[2])
	}
	slices.Sort(asked)
	slices.Sort(changed)
	if want := []string{"containers", "ephemeralContainers", "initContainers"}; !slices.Equal(asked, want) || !slices.Equal(changed, want) {
		t.Errorf("the policy looks at %v, the webhook changes %v", asked, changed)
	}
	// Every list that drops is one that the policy asks for what the webhook gives.
	if n := strings.Count(all, `"`+given[1]+`" in c.?securityContext.?capabilities.?drop.orValue([])`); n != len(asked) {
		t.Errorf("%d rules ask for %s: %s", n, given[1], all)
	}
}

// ask sends a review to the webhook that runs with this network.dns, and gives its answer.
func ask(t *testing.T, dns, request string) (int, *response) {
	t.Helper()
	t.Setenv("PLOCEUS_DNS", dns)
	c, _ := onDisk(t, newPair(t, "webhook"))
	server, err := newServer(c)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	server.Handler.ServeHTTP(w, httptest.NewRequest("POST", "/validate",
		strings.NewReader(`{"apiVersion":"admission.k8s.io/v1","kind":"AdmissionReview","request":`+request+`}`)))
	var out review
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Response == nil || out.Response.UID != "u" || out.APIVersion != "admission.k8s.io/v1" {
			t.Fatalf("%v %s", err, w.Body)
		}
	}
	return w.Code, out.Response
}

// Catches: a webhook that lets a policy through, or one that it can't read, that doesn't know network.dns, or that
// refuses to change an older policy although the spec stays, so that its finalizer can't come off.
func TestTheWebhookRefusesWhatLetsOut(t *testing.T) {
	const (
		open = `{"kind":"NetworkPolicy","spec":{"egress":[{}]}}`
		dns  = `{"kind":"NetworkPolicy","spec":{"egress":[{"to":[{"ipBlock":{"cidr":"169.254.10.11/32"}}],"ports":[{"port":53}]}]}}`
	)
	of := func(operation, object, old string) string {
		return `{"uid":"u","namespace":"alpha","operation":"` + operation + `","object":` + object + `,"oldObject":` + old + `}`
	}
	for name, c := range map[string]struct {
		setting, request string
		allowed          bool
	}{
		"a new one that lets out":          {"", of("CREATE", open, "null"), false},
		"a change that lets out":           {"", of("UPDATE", open, `{"spec":{}}`), false},
		"an older one with the same spec":  {"", of("UPDATE", open, open), true},
		"a new one with the same old spec": {"", of("CREATE", open, open), false},
		"DNS of the settings":              {"169.254.10.11", of("CREATE", dns, "null"), true},
		"without that setting":             {"", of("CREATE", dns, "null"), false},
		"no object":                        {"", of("CREATE", "null", "null"), false},
		"no object at an update":           {"", of("UPDATE", "null", "null"), false},
	} {
		_, got := ask(t, c.setting, c.request)
		if got == nil || got.Allowed != c.allowed || !c.allowed && (got.Status == nil || got.Status.Message == "" || got.Status.Code != 403) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if code, _ := ask(t, "", `"x"`); code != 400 {
		t.Errorf("an unreadable request: %d", code)
	}
}

// Catches: a review without a request, which took a nil as one, and one over the size the webhook reads, which the
// server had to read in full.
func TestAReviewWithoutARequestOrTooBigIsRefused(t *testing.T) {
	t.Setenv("PLOCEUS_DNS", "")
	c, _ := onDisk(t, newPair(t, "webhook"))
	server, err := newServer(c)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"no request": `{"apiVersion":"admission.k8s.io/v1","kind":"AdmissionReview"}`,
		"a null one": `{"apiVersion":"admission.k8s.io/v1","kind":"AdmissionReview","request":null}`,
		"a big one":  `{"apiVersion":"admission.k8s.io/v1","kind":"AdmissionReview","request":{"uid":"u","namespace":"alpha","operation":"CREATE","object":{"kind":"NetworkPolicy","spec":{},"pad":"` + strings.Repeat("a", 5<<20) + `"}}}`,
	} {
		w := httptest.NewRecorder()
		server.Handler.ServeHTTP(w, httptest.NewRequest("POST", "/validate", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

// Catches: a webhook that goes on with a network.dns that it can't read, and refuses what the server writes.
func TestAWrongDNSStopsTheWebhook(t *testing.T) {
	t.Setenv("PLOCEUS_DNS", "nonsense")
	c, _ := onDisk(t, newPair(t, "webhook"))
	if _, err := newServer(c); err == nil || !strings.Contains(err.Error(), "network.dns") {
		t.Error(err)
	}
}
