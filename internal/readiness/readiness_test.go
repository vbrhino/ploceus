package readiness

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

const (
	readVersion = "version -o json"
	readClasses = "get -o json storageclasses.storage.k8s.io"
	readPods    = "get -o json pods --all-namespaces"
	readEnvs    = "get -o json namespaces -l ploceus.dev/env"
	readProxy   = "-n kube-system get -o json deployments,daemonsets -l app.kubernetes.io/name=traefik"
	readSvc     = "-n kube-system get -o json services"
	readCRD     = "get -o json customresourcedefinitions.apiextensions.k8s.io --field-selector metadata.name=clustersecretstores.external-secrets.io"
	readStores  = "get -o json clustersecretstores.external-secrets.io"
	readMetrics = "get -o json apiservices.apiregistration.k8s.io --field-selector metadata.name=v1beta1.metrics.k8s.io"
)

const inOrder = `domain: dev.example
storage: {class: fast}
network: {pods: 10.42.0.0/16}
environments: {secretStore: vault}
`

func items(objects ...string) string { return `{"items":[` + strings.Join(objects, ",") + `]}` }

func versionOf(major, minor string) string {
	return `{"clientVersion":{"major":"1","minor":"20"},"serverVersion":{"major":"` + major + `","minor":"` + minor + `"}}`
}

func class(mode, reclaim, labels string) string {
	return items(`{"metadata":{"name":"fast","labels":{` + labels + `}},"provisioner":"x","volumeBindingMode":"` + mode + `","reclaimPolicy":"` + reclaim + `"}`)
}

func running(name, spec, status string) string {
	return `{"metadata":{"namespace":"tools","name":"` + name + `"},"spec":{` + spec + `},"status":{` + status + `}}`
}

func pods(more ...string) string {
	return items(append([]string{running("in", "", `"phase":"Running","podIP":"10.42.0.7","podIPs":[{"ip":"10.42.0.7"}]`)}, more...)...)
}

const traefikLabels = `{"app.kubernetes.io/name":"traefik"}`

func proxy(labels, args string) string {
	return items(`{"kind":"Deployment","metadata":{"namespace":"kube-system","name":"traefik"},"spec":{"template":{"metadata":{"labels":` + labels +
		`},"spec":{"containers":[{"name":"traefik","args":[` + args + `]}]}}}}`)
}

func balancer(policy string) string {
	return items(`{"metadata":{"namespace":"kube-system","name":"traefik"},"spec":{"type":"LoadBalancer","externalTrafficPolicy":"` + policy + `","selector":` + traefikLabels + `}}`)
}

const metricsUp = `{"items":[{"metadata":{"name":"v1beta1.metrics.k8s.io"},"status":{"conditions":[{"type":"Available","status":"True"}]}}]}`

// clean is a cluster in order for the values inOrder: what each read answers, by its arguments.
func clean() map[string]string {
	return map[string]string{
		readVersion: versionOf("1", "34"),
		readClasses: class("WaitForFirstConsumer", "Delete", ""),
		readPods:    pods(),
		readEnvs:    items(),
		readProxy:   proxy(traefikLabels, ""),
		readSvc:     balancer("Local"),
		readCRD:     items(`{"metadata":{"name":"clustersecretstores.external-secrets.io"}}`),
		readStores:  items(`{"metadata":{"name":"vault"}}`),
		readMetrics: metricsUp,
	}
}

const refused = "Error from server (Forbidden): you may not"

func file(args string) string { return regexp.MustCompile(`[^A-Za-z0-9.]`).ReplaceAllString(args, "_") }

// check runs the check against a kubectl that answers what it is given, and refuses every other call.
func check(t *testing.T, values string, answers map[string]string) (said, calls string, err error) {
	t.Helper()
	logged := kubetest.Kubectl(t, "false")
	dir := os.Getenv("PLOCEUS_HOME")
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in *jsonpath=*server*) printf https://127.0.0.1:1; exit;; esac
f=$(printf %s "$*" | tr -c 'A-Za-z0-9.' _)
if [ -f "$f" ]; then cat "$f"; exit; fi
echo "` + refused + `: $*" >&2; exit 1
`
	write := func(name, text string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("kubectl", script, 0o700)
	for args, answer := range answers {
		write(file(args), answer, 0o600)
	}
	write("values.yaml", values, 0o600)
	var out strings.Builder
	err = Check(&out, filepath.Join(dir, "values.yaml"))
	return out.String(), logged(), err
}

// body are the lines between the one of the API server and those of what can't be seen.
func body(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) < 4 || lines[0] != "API server: https://127.0.0.1:1" {
		t.Fatalf("%q", out)
	}
	for _, l := range lines[len(lines)-3:] {
		if !strings.HasPrefix(l, "not seen here: ") {
			t.Errorf("%q", out)
		}
	}
	return lines[1 : len(lines)-3]
}

// Catches: a filter that never matches or always does; then every other check passes or fails for nothing.
func TestAClusterInOrder(t *testing.T) {
	said, _, err := check(t, inOrder, clean())
	if got := body(t, said); err != nil || !slices.Equal(got, []string{"nothing is in the way of an installation"}) {
		t.Error(err, said)
	}
	for _, say := range []string{"helm test", "kubectl -n ploceus-system get pods", "ploceus server secrets"} {
		if !strings.Contains(said, say) {
			t.Errorf("%q isn't said", say)
		}
	}
}

// Catches: a row of what is looked at that isn't seen, or a remark that ends the command.
func TestEachThingThatIsLookedAt(t *testing.T) {
	// madeBy is the class as a release of Helm leaves it.
	madeBy := func(release, ns string) string {
		return strings.Replace(class("WaitForFirstConsumer", "Delete", `"app.kubernetes.io/managed-by":"Helm"`), `"name":"fast",`,
			`"name":"fast","annotations":{"meta.helm.sh/release-name":"`+release+`","meta.helm.sh/release-namespace":"`+ns+`"},`, 1)
	}
	const notOurs = "StorageClass fast: is there, not made by the release ploceus"
	provisioned := strings.Replace(inOrder, "class: fast", "class: fast, provisioner: x", 1)
	dev := strings.Replace(inOrder, "domain: dev.example", "domain: x.example.dev", 1)
	for name, row := range map[string]struct {
		values       string
		read, answer string
		want         []string // the start of each line
		remark       bool
	}{
		"old":            {read: readVersion, answer: versionOf("1", "29"), want: []string{"Kubernetes 1.29: below 1.30; upgrade the cluster"}},
		"new":            {read: readVersion, answer: versionOf("1", "38"), want: []string{"remark: Kubernetes 1.38: above 1.37, not tested"}, remark: true},
		"oldest":         {read: readVersion, answer: versionOf("1", "30")},
		"newest plus":    {read: readVersion, answer: versionOf("1", "37+")},
		"old plus":       {read: readVersion, answer: versionOf("1", "29+"), want: []string{"Kubernetes 1.29: below"}},
		"no class":       {values: strings.Replace(inOrder, "class: fast", "class: ''", 1), want: []string{"storage.class is empty"}},
		"class gone":     {read: readClasses, answer: items(), want: []string{"StorageClass fast: isn't there and storage.provisioner is empty; name one that exists"}},
		"to be made":     {values: provisioned, read: readClasses, answer: items()},
		"made by us":     {values: provisioned, read: readClasses, answer: madeBy("ploceus", "ploceus-system")},
		"not by Helm":    {values: provisioned, want: []string{notOurs}},
		"no label":       {values: provisioned, read: readClasses, answer: strings.Replace(madeBy("ploceus", "ploceus-system"), `"app.kubernetes.io/managed-by":"Helm"`, "", 1), want: []string{notOurs}},
		"other release":  {values: provisioned, read: readClasses, answer: madeBy("other", "ploceus-system"), want: []string{notOurs}},
		"other place":    {values: provisioned, read: readClasses, answer: madeBy("ploceus", "other"), want: []string{notOurs}},
		"immediate":      {read: readClasses, answer: class("Immediate", "Delete", ""), want: []string{"remark: StorageClass fast: volumeBindingMode"}, remark: true},
		"retain":         {read: readClasses, answer: class("WaitForFirstConsumer", "Retain", ""), want: []string{"remark: StorageClass fast: reclaimPolicy"}, remark: true},
		"no range":       {values: strings.Replace(inOrder, "pods: 10.42.0.0/16", "pods: ''", 1), want: []string{"network.pods is empty"}},
		"pod outside":    {read: readPods, answer: pods(running("out", "", `"phase":"Running","podIP":"10.9.0.1"`), running("out2", "", `"phase":"Running","podIPs":[{"ip":"10.9.0.2"}]`)), want: []string{"network.pods 10.42.0.0/16: 2 of the pods that run have an address outside it, such as tools/out;"}},
		"one of two":     {read: readPods, answer: pods(running("out", "", `"phase":"Running","podIPs":[{"ip":"10.42.0.9"},{"ip":"10.9.0.1"}]`)), want: []string{"network.pods 10.42.0.0/16: 1 of the pods"}},
		"host network":   {read: readPods, answer: pods(running("node", `"hostNetwork":true`, `"phase":"Running","podIP":"192.168.0.2"`))},
		"not running":    {read: readPods, answer: pods(running("done", "", `"phase":"Succeeded","podIP":"10.9.0.1"`), running("new", "", `"phase":"Pending"`))},
		"two families":   {read: readPods, answer: pods(running("dual", "", `"phase":"Running","podIPs":[{"ip":"10.42.0.9"},{"ip":"fd00::9"}]`))},
		"no address":     {read: readPods, answer: pods(running("none", "", `"phase":"Running"`))},
		"other family":   {read: readPods, answer: pods(running("six", "", `"phase":"Running","podIPs":[{"ip":"fd00::9"}]`)), want: []string{"network.pods 10.42.0.0/16: 1 of the pods"}},
		"no traefik":     {read: readProxy, answer: items(), want: []string{"ingress: there is no Traefik in namespace kube-system"}},
		"external names": {read: readProxy, answer: proxy(traefikLabels, `"--providers.kubernetesingress.allowExternalNameServices"`), want: []string{"Deployment kube-system/traefik: has --providers"}},
		"cluster policy": {read: readSvc, answer: balancer("Cluster"), want: []string{"Service kube-system/traefik: doesn't have externalTrafficPolicy Local"}},
		"an environment": {read: readEnvs, answer: items(`{"metadata":{"name":"kube-system"}}`), want: []string{"Namespace kube-system: is an environment"}},
		"pods unlabeled": {read: readProxy, answer: proxy(`{"other":"x"}`, ""), want: []string{"Deployment kube-system/traefik: has ingress.labels but its pods don't"}},
		"no secrets":     {read: readCRD, answer: items(), want: []string{"environments.secretStore vault: External Secrets isn't there"}},
		"no store":       {read: readStores, answer: items(`{"metadata":{"name":"other"}}`), want: []string{"environments.secretStore vault: there is no ClusterSecretStore"}},
		"store unused":   {values: strings.Replace(inOrder, "secretStore: vault", "secretStore: ''", 1), read: readCRD, answer: items()},
		"no metrics":     {read: readMetrics, answer: items(), want: []string{"remark: metrics.k8s.io isn't served"}, remark: true},
		"metrics down": {read: readMetrics, answer: strings.Replace(metricsUp, `"True"`, `"False"`, 1),
			want: []string{"remark: metrics.k8s.io isn't served"}, remark: true},
		"browser tld":      {values: dev, want: []string{"remark: domain x.example.dev: browsers open names under .dev over https alone, so nobody can open an environment: set scheme to https"}, remark: true},
		"browser tld caps": {values: strings.Replace(inOrder, "domain: dev.example", "domain: X.Example.APP.", 1) + "scheme: http\n", want: []string{"remark: domain X.Example.APP.: browsers open names under .app over https alone, so nobody can open an environment: set scheme to https"}, remark: true},
		"only a tld":       {values: strings.Replace(inOrder, "domain: dev.example", "domain: dev", 1), want: []string{"remark: domain dev: browsers open names under .dev over https alone, so nobody can open an environment: set scheme to https"}, remark: true},
		"https under tld":  {values: dev + "scheme: https\n"},
		"dev in the name":  {values: strings.Replace(inOrder, "domain: dev.example", "domain: dev.example.test", 1) + "scheme: http\n"},
		"devs":             {values: strings.Replace(inOrder, "domain: dev.example", "domain: example.devs", 1) + "scheme: http\n"},
		"no domain":        {values: strings.Replace(inOrder, "domain: dev.example\n", "", 1) + "scheme: http\n"},
	} {
		t.Run(name, func(t *testing.T) {
			c := clean()
			if row.read != "" {
				c[row.read] = row.answer
			}
			values := row.values
			if values == "" {
				values = inOrder
			}
			said, _, err := check(t, values, c)
			got := body(t, said)
			want := row.want
			if len(want) == 0 || row.remark {
				want = append(slices.Clone(want), "nothing is in the way of an installation")
			}
			if len(got) != len(want) {
				t.Fatalf("want %q\n%s", want, said)
			}
			for i := range want {
				if !strings.HasPrefix(got[i], want[i]) {
					t.Errorf("want %q\n%s", want[i], said)
				}
			}
			if ends := len(row.want) > 0 && !row.remark; (err != nil) != ends {
				t.Errorf("err %v\n%s", err, said)
			}
		})
	}
}

// Catches: a read that is refused, or cut, taken for what it asked about not being there.
func TestWhatCantBeReadIsNotGone(t *testing.T) {
	for read := range clean() {
		for how, answer := range map[string]string{"refused": "", "cut": `{"items":[`, "empty": `{}`} {
			t.Run(how+" "+read, func(t *testing.T) {
				c := clean()
				if how == "refused" {
					delete(c, read)
				} else {
					c[read] = answer
				}
				said, _, err := check(t, inOrder, c)
				got := body(t, said)
				if err == nil || err.Error() != "not all of the cluster could be read" || len(got) != 1 || !strings.HasPrefix(got[0], "couldn't read ") {
					t.Error(err, said)
				}
			})
		}
	}
}

// Catches: a version that can't be compared taken for one that is tested.
func TestAVersionThatIsNoNumberIsNotRead(t *testing.T) {
	for _, v := range [][2]string{{"", ""}, {"1", ""}, {"1", "x"}, {"v1", "34"}} {
		if got := version(v[0], v[1]); len(got.unread) != 1 || len(got.found)+len(got.remarks) != 0 {
			t.Errorf("%q: %+v", v, got)
		}
	}
}

// Catches: a Traefik whose container isn't recognised said not to be there, with the advice to install another.
func TestATraefikThatCantBeToldApartIsNotGone(t *testing.T) {
	c := clean()
	c[readProxy] = strings.Replace(proxy(traefikLabels, ""), `{"name":"traefik","args":[]}`,
		`{"name":"logs"},{"name":"edge-traefik","args":["--providers.kubernetesingress.allowExternalNameServices"]}`, 1)
	said, _, err := check(t, inOrder, c)
	got := body(t, said)
	if err == nil || err.Error() != "not all of the cluster could be read" || len(got) != 1 ||
		!strings.HasPrefix(got[0], "couldn't read the settings of Traefik") {
		t.Error(err, said)
	}
}

// Catches: a write, a Secret asked, or a question that is neither get nor version.
func TestOnlyGetsAndNoSecret(t *testing.T) {
	_, calls, err := check(t, inOrder, clean())
	if err != nil {
		t.Fatal(err)
	}
	secret := regexp.MustCompile(`(^|[ ,])secrets?($|[ ,./])`)
	asked := 0
	for _, call := range strings.Split(strings.TrimSpace(calls), "\n") {
		words := strings.Fields(call)
		if words[0] == "-n" {
			words = words[2:]
		}
		// The first reads the file of the key, and asks the cluster nothing.
		if strings.HasPrefix(call, "config view ") {
			continue
		}
		asked++
		if words[0] != "get" && words[0] != "version" || secret.MatchString(call) {
			t.Errorf("asked %q", call)
		}
	}
	if asked != len(clean()) {
		t.Errorf("%d of %d asked:\n%s", asked, len(clean()), calls)
	}
}

// Catches: a certificate or a key of the file in the output, by a value or by the error of a parser.
func TestNothingElseOfTheFileIsShown(t *testing.T) {
	const mark = "M4RK"
	values := inOrder + "registry:\n  ca: |\n    -----BEGIN CERTIFICATE-----\n    " + mark + "\nunknown: " + mark + "\n"
	for name, text := range map[string]string{
		"whole":        values,
		"broken":       values + "other: [" + mark + "\n",
		"broken tag":   values + "other: !!int " + mark + "\n",
		"twice":        values + mark + ": 1\n" + mark + ": [\n",
		"anchor":       values + "other: *" + mark + "\n",
		"wrong kind":   values + "network: {pods: [" + mark + "]}\n",
		"wrong domain": values + "domain: [" + mark + "]\n",
		"wrong scheme": values + "scheme: [" + mark + "]\n",
		"no range":     values + "network: {pods: " + mark + "}\n",
		"not a map":    "- " + mark + "\n",
		"only a text":  mark,
		"wrong labels": values + "ingress: {labels: [" + mark + "]}\n",
	} {
		said, _, err := check(t, text, clean())
		if err != nil {
			said += err.Error()
		}
		if strings.Contains(said, mark) || (err == nil) != (name == "whole") {
			t.Errorf("%s: %v %s", name, err, said)
		}
	}
}

// Catches: a setting of the wrong kind read as empty, or named by no name.
func TestASettingOfTheWrongKindIsNamed(t *testing.T) {
	for values, name := range map[string]string{
		"storage: []":                     "storage",
		"storage: {class: [a]}":           "storage.class",
		"storage: {provisioner: 1}":       "storage.provisioner",
		"network: {pods: true}":           "network.pods",
		"environments: {secretStore: {}}": "environments.secretStore",
		"domain: 5":                       "domain",
		"scheme: [http]":                  "scheme",
		"ingress: text":                   "ingress",
		"ingress: {namespace: [a]}":       "ingress.namespace",
		"ingress: {labels: {app: [a]}}":   "ingress.labels.app",
	} {
		_, calls, err := check(t, values, clean())
		if err == nil || !strings.Contains(err.Error(), "the setting "+name+" has to be") || calls != "" {
			t.Errorf("%s: %v %q", values, err, calls)
		}
	}
}

// Catches: a file without an end read whole, or one that isn't there passed over.
func TestTheFileIsBounded(t *testing.T) {
	_, calls, err := check(t, inOrder+strings.Repeat("#", valuesLimit), clean())
	if err == nil || !strings.Contains(err.Error(), "more than 1 MiB") || calls != "" {
		t.Error(err, calls)
	}
	if err := Check(nil, filepath.Join(t.TempDir(), "none.yaml")); err == nil {
		t.Error("no error without a file")
	}
}

// Catches: labels of the values that replace the one of the chart, or a null that doesn't take it out, so that another
// ingress controller is looked for than the chart lets in.
func TestTheIngressSettingIsMergedAsHelmDoes(t *testing.T) {
	for given, want := range map[string]string{
		"":                                "kube-system app.kubernetes.io/name=traefik",
		"ingress: {labels: {tier: edge}}": "kube-system app.kubernetes.io/name=traefik,tier=edge",
		"ingress: {namespace: gate, labels: {app: door, app.kubernetes.io/name: null}}": "gate app=door",
	} {
		s, err := parseValues([]byte(given))
		if got := s.ingress.Namespace + " " + s.ingress.Selector(); err != nil || got != want {
			t.Errorf("%q: %v %q", given, err, got)
		}
	}
	for _, given := range []string{"ingress: {labels: null}", "ingress: {namespace: null}"} {
		if _, err := parseValues([]byte(given)); err == nil {
			t.Errorf("%q is taken", given)
		}
	}
}

// Catches: a version that is tested or dropped by CI and not here.
func TestTheVersionsAreThoseOfTheTests(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/test.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Strategy struct{ Matrix map[string]any }
		}
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	var minors []int
	versions, _ := workflow.Jobs["e2e"].Strategy.Matrix["kubernetes"].([]any)
	for _, v := range versions {
		text, _ := v.(string)
		n, err := strconv.Atoi(strings.TrimPrefix(text, "1."))
		if err != nil {
			t.Fatal(v)
		}
		minors = append(minors, n)
	}
	if len(minors) == 0 || slices.Min(minors) != oldest || slices.Max(minors) != newest {
		t.Errorf("the tests take 1.%v, the code 1.%d to 1.%d", minors, oldest, newest)
	}
}
