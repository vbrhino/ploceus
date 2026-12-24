// Package platform tests the chart, and the scripts that install it. It renders with "helm template", which needs no
// cluster and no network.
package platform

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"sigs.k8s.io/yaml"
)

const (
	digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	image  = "registry.local:5000/ploceus/ploceus@" + digest
	ca     = "-----BEGIN CERTIFICATE-----\nbm90IGEgcmVhbCBvbmU=\n-----END CERTIFICATE-----\n"
)

func read(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func write(t *testing.T, file, text string) string {
	t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	return file
}

const local = "../local/values.yaml"

// helm renders the chart with the settings of the local cluster and then these flags.
func helm(t *testing.T, flags ...string) (string, error) {
	t.Helper()
	return helmFrom(t, local, flags...)
}

// helmFrom renders it with the settings of a file: what one file has, another can't take away.
func helmFrom(t *testing.T, settings string, flags ...string) (string, error) {
	t.Helper()
	// Read here too: the files that only helm opens don't make "go test" run again when they change.
	err := filepath.WalkDir("chart", func(file string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			read(t, file)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	read(t, settings)
	dir := t.TempDir()
	args := append([]string{"template", "ploceus", "chart", "-n", "ploceus-system", "-f", settings,
		"--set", "image=" + image, "--set-file", "certificates.webhook.ca=" + write(t, filepath.Join(dir, "ca.pem"), ca)}, flags...)
	cmd := exec.Command("helm", args...)
	cmd.Env = append(os.Environ(), "HOME="+dir, "HELM_CACHE_HOME="+dir, "HELM_CONFIG_HOME="+dir, "HELM_DATA_HOME="+dir, "KUBECONFIG="+dir+"/none")
	var out, said strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &said
	if err := cmd.Run(); err != nil {
		return said.String(), err
	}
	return out.String(), nil
}

type object = map[string]any

// render gives the objects of the chart by "kind namespace/name".
func render(t *testing.T, flags ...string) map[string]object {
	t.Helper()
	out, err := helm(t, flags...)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	all := map[string]object{}
	for _, doc := range strings.Split(out, "\n---\n") {
		var o object
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("%v: %s", err, doc)
		}
		if o == nil {
			continue
		}
		namespace, _ := at(o, "metadata", "namespace").(string)
		key := o["kind"].(string) + " " + namespace + "/" + at(o, "metadata", "name").(string)
		if _, twice := all[key]; twice {
			t.Fatalf("%s twice", key)
		}
		all[key] = o
	}
	return all
}

// at follows names and positions into an object; nil when there is nothing there.
func at(v any, path ...any) any {
	for _, step := range path {
		switch s := step.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[s]
		case int:
			l, _ := v.([]any)
			if s >= len(l) {
				return nil
			}
			v = l[s]
		}
	}
	return v
}

func text(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// values writes a file of settings that goes over those of the local cluster.
func values(t *testing.T, text string) string {
	return write(t, filepath.Join(t.TempDir(), "values.yaml"), text)
}

// Catches: an installation with a default of somebody else's cluster, or a secret in the release or in the message.
func TestWrongSettingsAreRefused(t *testing.T) {
	render(t) // else every case below could fail for another reason
	const private = "-----BEGIN PRIVATE KEY-----\nc2VjcmV0\n-----END PRIVATE KEY-----\n"
	key, withCA := values(t, private), values(t, ca+private)
	empty := values(t, "")
	for name, c := range map[string]struct {
		flags []string
		named string
	}{
		"no image":                           {[]string{"--set", "image="}, `\bimage\b`},
		"image by tag":                       {[]string{"--set", "image=registry.local:5000/ploceus/ploceus:dev"}, `\bimage\b`},
		"no domain":                          {[]string{"--set", "domain="}, `\bdomain\b`},
		"domain with scheme":                 {[]string{"--set", "domain=https://ploceus.localhost"}, `\bdomain\b`},
		"port without colon":                 {[]string{"--set-string", "port=80"}, `\bport\b`},
		"no storage class":                   {[]string{"--set", "storage.class="}, `storage[./]class`},
		"no registry":                        {[]string{"--set", "registry.address="}, `registry[./]address`},
		"registry with scheme":               {[]string{"--set", "registry.address=http://registry.local:5000"}, `registry[./]address`},
		"no pod network":                     {[]string{"--set", "network.pods="}, `network[./]pods`},
		"no authority":                       {[]string{"--set-file", "certificates.webhook.ca=" + empty}, `certificates[./]webhook[./]ca`},
		"a key as authority":                 {[]string{"--set-file", "certificates.webhook.ca=" + key}, `certificates[./]webhook[./]ca`},
		"a key beside the authority":         {[]string{"--set-file", "certificates.webhook.ca=" + withCA}, `certificates[./]webhook[./]ca`},
		"a node port out of range":           {[]string{"--set", "builder.nodePort=80"}, `builder[./]nodePort`},
		"a typing error":                     {[]string{"--set", "domian=x"}, `domian`},
		"a password":                         {[]string{"--set", "registry.password=x"}, `password`},
		"a password in a Secret":             {[]string{"--set", "certificates.webhook.key=x"}, `\bkey\b`},
		"an unknown setting of environments": {[]string{"--set", "environments.repos=/x"}, `repos`},
		"a key of the builder":               {[]string{"--set", "certificates.builder.key=x"}, `certificates[./]builder\b.*\bkey\b`},
		"an unknown kind of certificate":     {[]string{"--set", "certificates.relay=x"}, `certificates\b.*\brelay\b`},
		"an unknown setting of storage":      {[]string{"--set", "storage.size=x"}, `storage\b.*\bsize\b`},
		"an unknown setting of a host alias": {[]string{"--set", "registry.hostAliases[0].port=x"}, `hostAliases[./]0\b.*\bport\b`},
		"an unknown setting of the builder":  {[]string{"--set", "builder.memory=x"}, `builder\b.*\bmemory\b`},
		"an unknown setting of the network":  {[]string{"--set", "network.services=x"}, `network\b.*\bservices\b`},
		"an infra chart that isn't oci":      {[]string{"--set", "environments.infraChart=registry.local:5000/demo/demo-infra"}, `environments[./]infraChart`},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := helm(t, c.flags...)
			if err == nil || !regexp.MustCompile(c.named).MatchString(out) {
				t.Errorf("%v: %.600s", err, out)
			}
			if strings.Contains(out, "c2VjcmV0") {
				t.Errorf("shows the key: %.600s", out)
			}
		})
	}

	// Such a server ends at its start: it can't read its own settings.
	without := values(t, strings.Replace(read(t, local), "  secretStore: demo-vault\n", "", 1))
	if out, err := helmFrom(t, without); err == nil || !strings.Contains(out, "secretStore") {
		t.Errorf("variables without a store: %v: %.600s", err, out)
	}
}

// Catches: a value that stayed fixed in one of the places that use it.
func TestEverySettingArrives(t *testing.T) {
	other := values(t, `
image: host.example:443/p/ploceus@`+digest+`
domain: apps.example
port: ""
storage: {class: fast, provisioner: disks.example/csi}
registry:
  address: images.example:443
  insecure: false
  hostAliases: [{ip: 192.0.2.7, hostnames: [images.example]}]
certificates:
  webhook: {secret: hook-cert}
  builder: {secret: builder-cert, fingerprint: "AB:CD"}
builder: {nodePort: 32000}
network: {pods: 198.51.100.0/24}
environments:
  secretStore: vault
  variables: {TOKEN: a-token, DEMO_TOKEN: a-token}
  infraChart: oci://images.example:443/infra/chart
`)
	all := render(t, "-f", other, "--set", "image=host.example:443/p/ploceus@"+digest)
	whole := text(t, all)
	for _, old := range []string{"ploceus.localhost", "registry.local", "rancher.io", "172.30.", "10.42.", "18088", "demo-", "31234"} {
		if strings.Contains(whole, old) {
			t.Errorf("%s is left", old)
		}
	}
	const (
		newImage = `"host.example:443/p/ploceus@` + digest + `"`
		aliases  = `[{"hostnames":["images.example"],"ip":"192.0.2.7"}]`
	)
	server, builder, webhook := all["StatefulSet ploceus-system/server"], all["StatefulSet ploceus-system/buildkit"], all["Deployment ploceus-system/webhook"]
	for _, c := range []struct {
		name string
		got  any
		want []string
	}{
		{"server", server, []string{`"image":` + newImage, `{"name":"PLOCEUS_JOB_IMAGE","value":` + newImage + `}`,
			`{"name":"PLOCEUS_DOMAIN","value":"apps.example"}`, `{"name":"PLOCEUS_HTTP_PORT","value":""}`,
			`{"name":"PLOCEUS_REGISTRY","value":"images.example:443"}`, `{"name":"PLOCEUS_PLAIN_HTTP","value":"false"}`}},
		{"webhook", webhook, []string{`"image":` + newImage, `{"name":"PLOCEUS_DOMAIN","value":"apps.example"}`,
			`{"name":"PLOCEUS_STORAGE_CLASS","value":"fast"}`, `"secretName":"hook-cert"`}},
		{"waker", all["Deployment ploceus-system/waker"], []string{`"image":` + newImage}},
		{"janitor", all["CronJob ploceus-system/janitor"], []string{`"image":` + newImage}},
		{"relay", all["ConfigMap ploceus-shared/ploceus-relay"], []string{`"image":` + newImage}},
		{"network check", all["Pod ploceus-system/network-check"], []string{`"image":` + newImage}},
		{"authority", all["MutatingWebhookConfiguration /ploceus"], []string{`"caBundle":"LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCmJtOTBJR0VnY21WaGJDQnZibVU9Ci0tLS0tRU5EIENFUlRJRklDQVRFLS0tLS0K"`}},
		{"builder", builder, []string{`"hostAliases":` + aliases, `"secretName":"builder-cert"`, `"ploceus.dev/certificate":"AB:CD"`, `"storageClassName":"fast"`}},
		{"builder's settings", all["ConfigMap ploceus-system/buildkit"], []string{`[registry.\"images.example:443\"]`}},
		{"builder's port", all["Service ploceus-system/buildkit"], []string{`"nodePort":32000`, `"type":"NodePort"`}},
		{"storage", all["StorageClass /fast"], []string{`"provisioner":"disks.example/csi"`}},
		{"what deploys need", all["ConfigMap ploceus-system/server-deploys"], []string{`"PLOCEUS_HOST_ALIASES":` + text(t, aliases)}},
		{"pods of deploys", all["NetworkPolicy ploceus-builds/builds"], []string{`"except":["198.51.100.0/24","169.254.0.0/16"]`}},
	} {
		got := text(t, c.got)
		for _, want := range c.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %s in %s", c.name, want, got)
			}
		}
	}
	if strings.Contains(text(t, all["ConfigMap ploceus-system/buildkit"]), "http = true") {
		t.Error("the builder uses plain http")
	}

	// A class that exists, a builder that is reached from inside, and no aliases.
	bare := render(t, "--set", "storage.provisioner=", "--set", "builder.nodePort=0", "--set", "registry.hostAliases=null")
	for key := range bare {
		if strings.HasPrefix(key, "StorageClass ") {
			t.Errorf("makes %s", key)
		}
	}
	if s := text(t, bare["Service ploceus-system/buildkit"]); strings.Contains(s, "NodePort") || strings.Contains(s, "nodePort") {
		t.Errorf("builder outside the cluster: %s", s)
	}
}

// Catches: a local cluster whose server misses its settings or asks the builder with a buildctl of another version,
// whose deploy commands reach the pods, or whose builder the laptop can't reach.
func TestTheServerHasTheSettingsOfTheInstallation(t *testing.T) {
	all := render(t)
	want := config.Config{SecretStore: "demo-vault", Variables: map[string]string{"DEMO_TOKEN": "demo-token"}}
	for _, namespace := range []string{"ploceus-system", "ploceus-builds"} {
		var got config.Config
		raw, _ := at(all["ConfigMap "+namespace+"/ploceus-config"], "data", "config.yaml").(string)
		if err := yaml.UnmarshalStrict([]byte(raw), &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v %q", namespace, err, raw)
		}
	}
	// In the order of installation: the server reads them when it starts, and starts without server-deploys too.
	out, err := helm(t)
	if err != nil {
		t.Fatal(out)
	}
	server := strings.Index(out, "kind: StatefulSet\nmetadata: {name: server,")
	for _, settings := range []string{"{name: ploceus-config, namespace: ploceus-system}", "{name: ploceus-config, namespace: ploceus-builds}", "{name: server-deploys,"} {
		if i := strings.Index(out, "metadata: "+settings); i < 0 || server < 0 || i > server {
			t.Errorf("%s at %d, server at %d", settings, i, server)
		}
	}
	builder := at(all["StatefulSet ploceus-system/buildkit"], "spec", "template", "spec", "containers", 0, "image")
	if ctl := at(all["ConfigMap ploceus-system/server-deploys"], "data", "PLOCEUS_BUILDCTL_IMAGE"); builder == nil || ctl != builder {
		t.Errorf("builder %v, buildctl %v", builder, ctl)
	}
	// The pods of k3s, and the port that local/up.sh publishes.
	for key, want := range map[string]string{
		"NetworkPolicy ploceus-builds/builds": `"except":["10.42.0.0/16","169.254.0.0/16"]`,
		"Service ploceus-system/buildkit":     `"nodePort":31234`,
		// The registry of k3s speaks plain http.
		"ConfigMap ploceus-system/buildkit": `http = true`,
		"StatefulSet ploceus-system/server": `{"name":"PLOCEUS_PLAIN_HTTP","value":"true"}`,
	} {
		if got := text(t, all[key]); !strings.Contains(got, want) {
			t.Errorf("%s: no %s in %s", key, want, got)
		}
	}
}

// Catches: an upgrade that empties the audit log or the catalog or puts the policy back, and an uninstall that deletes
// namespaces with keys and shared infra.
func TestAnUpgradeKeepsWhatPeopleMade(t *testing.T) {
	var kept []string
	for key, o := range render(t) {
		kind, rest, _ := strings.Cut(key, " ")
		_, name, _ := strings.Cut(rest, "/")
		filled := name == "ploceus-catalog" || strings.HasPrefix(name, "ploceus-audit-")
		if kind == "Secret" || kind == "ConfigMap" && (name == "ploceus-policy" || name == "ploceus-shared") {
			t.Errorf("the chart holds %s", key)
		}
		if filled && (o["data"] != nil || o["binaryData"] != nil) {
			t.Errorf("%s has data", key)
		}
		if kind == "Namespace" || kind == "StorageClass" || kind == "ConfigMap" && filled {
			kept = append(kept, key)
			if at(o, "metadata", "annotations", "helm.sh/resource-policy") != "keep" {
				t.Errorf("%s is deleted with the release", key)
			}
		}
	}
	if len(kept) != 3+1+1+16 { // namespaces, class, catalog, audit
		t.Errorf("%v", slices.Sorted(slices.Values(kept)))
	}
}

// Catches: a builder that restarts, and ends running builds, at every upgrade, or a label that changes in a field that
// can't.
func TestANewImageLeavesTheBuilderAlone(t *testing.T) {
	before := render(t)
	after := render(t, "--set", "image=registry.local:5000/ploceus/ploceus@sha256:"+strings.Repeat("1", 64))
	for _, key := range []string{"StatefulSet ploceus-system/buildkit", "ConfigMap ploceus-system/buildkit"} {
		if before[key] == nil || !reflect.DeepEqual(before[key], after[key]) {
			t.Errorf("%s differs", key)
		}
	}
	if reflect.DeepEqual(before["StatefulSet ploceus-system/server"], after["StatefulSet ploceus-system/server"]) {
		t.Error("the image didn't change")
	}
	for key, o := range before {
		made := text(t, []any{at(o, "spec", "selector"), at(o, "spec", "template", "metadata"), at(o, "spec", "volumeClaimTemplates")})
		if strings.Contains(made, "helm.sh/chart") || strings.Contains(made, "managed-by") {
			t.Errorf("%s: %s", key, made)
		}
	}
}

// Catches: settings that an admin changes and the server, which reads them when it starts, never sees.
func TestNewSettingsRestartTheServerOnly(t *testing.T) {
	before := render(t)
	template := func(all map[string]object, name string) any {
		return at(all["StatefulSet ploceus-system/"+name], "spec", "template")
	}
	for name, flags := range map[string][]string{
		"of environments": {"--set", "environments.variables.OTHER=key"},
		"of deploys":      {"--set", "registry.hostAliases[0].ip=192.0.2.7"},
	} {
		after := render(t, flags...)
		if reflect.DeepEqual(template(before, "server"), template(after, "server")) {
			t.Errorf("settings %s: the server goes on with the old ones", name)
		}
		if name == "of environments" && !reflect.DeepEqual(template(before, "buildkit"), template(after, "buildkit")) {
			t.Errorf("settings %s restart the builder", name)
		}
	}
}

// Catches: a check of network policies that is installed as an ordinary pod, or one with rights in the cluster.
func TestTheNetworkCheckIsATest(t *testing.T) {
	pod := render(t)["Pod ploceus-system/network-check"]
	if at(pod, "metadata", "annotations", "helm.sh/hook") != "test" || at(pod, "spec", "automountServiceAccountToken") != false ||
		at(pod, "spec", "securityContext", "runAsUser") != float64(65534) {
		t.Errorf("%s", text(t, pod))
	}
}

// Catches: a check that says "closed" when it reached the server, or when it could reach nothing at all.
func TestTheNetworkCheckTellsOpenFromClosed(t *testing.T) {
	script, _ := at(render(t)["Pod ploceus-system/network-check"], "spec", "containers", 0, "args", 0).(string)
	for name, c := range map[string]struct {
		webhook, server string
		said            string
		ok              bool
	}{
		"closed":          {"0", "28", "closed", true},
		"refused":         {"0", "7", "closed", true},
		"open":            {"0", "0", "this cluster ignores network policies", false},
		"reaches nothing": {"28", "28", "this pod can't reach anything", false},
		"another failure": {"0", "6", "curl: 6", false},
	} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "curl"), "#!/bin/sh\ncase \"$*\" in *https://webhook/*) exit "+c.webhook+";; *http://server:8080/*) exit "+c.server+";; esac\nexit 99\n")
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.ok || !strings.Contains(string(out), c.said) {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}
}

// Catches: the flag that everybody adds, or an uninstall before an upgrade: both delete what the chart took over.
func TestNothingDeletesTheRelease(t *testing.T) {
	files, err := filepath.Glob("../local/*.sh")
	if err != nil || len(files) == 0 {
		t.Fatal(err, files)
	}
	deletes := regexp.MustCompile(`--atomic|--rollback-on-failure|\buninstall\b.*\bploceus\b|\bhelm\b.*\buninstall\b`)
	for _, file := range append(files, "../docs/guide.md") {
		command := !strings.HasSuffix(file, ".md") // in the guide only what stands between fences
		for i, line := range strings.Split(read(t, file), "\n") {
			switch {
			case strings.HasSuffix(file, ".md") && strings.HasPrefix(line, "```"):
				command = !command
			case command && !strings.HasPrefix(strings.TrimSpace(line), "#") && deletes.MatchString(line):
				t.Errorf("%s:%d: %s", file, i+1, line)
			}
		}
	}
}

// checkout is a copy of the local folder and the chart, with fake programs that write what they are asked into "calls".
func checkout(t *testing.T, programs map[string]string) (dir string, calls func() string) {
	t.Helper()
	dir = t.TempDir()
	for _, sub := range []string{"local", "bin", ".state", "platform"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"up.sh", "chart.sh", "values.yaml", "vault.yaml"} {
		write(t, filepath.Join(dir, "local", file), read(t, "../local/"+file))
	}
	write(t, filepath.Join(dir, "local/publish-infra.sh"), "#!/bin/sh\n")
	for name, script := range programs {
		write(t, filepath.Join(dir, "bin", name), "#!/bin/sh\necho \""+name+" $*\" >> '"+dir+"/calls'\n"+script+"\n")
	}
	return dir, func() string { raw, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(raw) }
}

func run(dir, script string, args ...string) (string, error) {
	cmd := exec.Command(filepath.Join(dir, script), args...)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// openssl, faked: it writes the files it is asked for, and prints a fingerprint.
const openssl = `for a in "$@"; do case $last in -out|-keyout) echo x > "$a";; esac; last=$a; done
case "$*" in *-fingerprint*) echo "sha256 Fingerprint=AA:BB";; esac`

// Catches: the certificate of the builder under another mark, so that each run restarts it; an installation that
// doesn't take over what exists, or one of a checkout that has built nothing.
func TestChartScript(t *testing.T) {
	dir, calls := checkout(t, map[string]string{"docker": "", "kubectl": "", "openssl": openssl})
	says := func(want string, args ...string) {
		t.Helper()
		if out, err := run(dir, "local/chart.sh", args...); err == nil || !strings.Contains(out, want) {
			t.Errorf("%v: %v %s", args, err, out)
		}
	}
	says("usage: chart.sh", "install")
	says("no .state/tls.crt: run local/up.sh", "template")
	if err := os.Mkdir(filepath.Join(dir, ".state/builder"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"tls.crt", "builder/daemon.pem", "admin.toolbox.yaml"} {
		write(t, filepath.Join(dir, ".state", file), "x")
	}
	says("nothing is built yet", "upgrade")
	if strings.Contains(calls(), "docker") {
		t.Errorf("ran helm:\n%s", calls())
	}

	const settings = " -f /values.yaml --set-file certificates.webhook.ca=/webhook.pem --set-string certificates.builder.fingerprint=AA:BB --set-string image=registry.local:5000/ploceus/ploceus@"
	ask := func(want string, args ...string) {
		t.Helper()
		if out, err := run(dir, "local/chart.sh", args...); err != nil || !strings.Contains(calls(), want) {
			t.Errorf("%v: %v %s\nno %q in\n%s", args, err, out, want, calls())
		}
	}
	// Before the first image the builder is rendered all the same.
	ask("helm -n ploceus-system template ploceus /chart --no-hooks"+settings+"sha256:"+strings.Repeat("0", 64)+" --show-only x\n", "template", "--show-only", "x")
	write(t, filepath.Join(dir, ".state/image.json"), `{"containerimage.digest":"`+digest+`"}`)
	ask("helm -n ploceus-system upgrade --install ploceus /chart --take-ownership --history-max 3"+settings+digest+"\n", "upgrade")
	ask("kubectl -n ploceus-system rollout status statefulset/server --timeout=120s\ndocker ", "test")
	ask("helm -n ploceus-system test ploceus --logs\n", "test")
}

// Catches: a second way to install beside the chart, or an order that doesn't work: the builder or the chart before
// what they need, a release left by a killed run that stops every next one, or a server pod that stays stuck.
func TestUpInstallsWithTheChart(t *testing.T) {
	for _, c := range []struct {
		name, ready, running, wanted string
		deletes                      bool
	}{
		{"stuck on an old revision", "False", "old", "new", true},
		{"ready", "True", "old", "new", false},
		{"not ready yet on the new revision", "False", "new", "new", false},
		{"no pod", "", "", "new", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, calls := checkout(t, map[string]string{
				"openssl": openssl,
				"go":      "",
				"helm":    "",
				"sleep":   "",
				"docker": `case "$*" in
*'cat /etc/rancher/k3s/k3s.yaml'*) echo 'server: https://127.0.0.1:6443';;
*--metadata-file*) for a in "$@"; do [ "$last" = --metadata-file ] && echo '{"containerimage.digest":"` + digest + `"}' > "$a"; last=$a; done;;
*' template ploceus '*) echo builder-part;;
esac`,
				"kubectl": `case "$*" in
*'get secret'*' -o json') echo '{}';;
*'apply -f -') cat >/dev/null;;
*'get sts/server'*observedGeneration*) echo "$*" >> "$0.asked"; if [ "$(grep -c . "$0.asked")" -ge 2 ]; then echo 2; else echo 1; fi;;
*'get sts/server'*'.metadata.generation'*) echo 2;;
*'get sts/server'*updateRevision*) if [ "$(grep -c . "$0.asked" 2>/dev/null)" -ge 2 ]; then echo ` + c.wanted + `; else echo ` + c.running + `; fi;;
*'get pod/server-0'*Ready*) echo ` + c.ready + `;;
*'get pod/server-0'*revision-hash*) echo ` + c.running + `;;
esac`,
			})
			if out, err := run(dir, "local/up.sh"); err != nil {
				t.Fatalf("%v: %s\n%s", err, out, calls())
			}
			all := calls()
			rest := all
			for _, want := range []string{
				"get namespace ploceus-system",
				"create secret generic buildkit-tls",
				" template ploceus /chart --no-hooks ",
				"rollout status statefulset/buildkit",
				"--metadata-file",
				"delete secret -l owner=helm,name=ploceus,status in (pending-install,pending-upgrade,pending-rollback)",
				"create secret tls webhook-tls", // with its caBundle, so that a failed build leaves the old one
				" upgrade --install ploceus /chart --take-ownership",
				"create secret generic builder-client", // its namespace comes with the chart
				"rollout status statefulset/server",
			} {
				i := strings.Index(rest, want)
				if i < 0 {
					t.Fatalf("no %q, or out of order, in\n%s", want, all)
				}
				rest = rest[i+len(want):]
			}
			if !strings.Contains(all, "--show-only templates/storage.yaml --show-only templates/builder.yaml\n") {
				t.Errorf("another builder part:\n%s", all)
			}
			if regexp.MustCompile(`apply -f (platform/|[^-].*chart)|create configmap`).MatchString(all) {
				t.Errorf("beside the chart:\n%s", all)
			}
			if got := strings.Contains(all, "delete pod server-0"); got != c.deletes {
				t.Errorf("deletes the pod: %v\n%s", got, all)
			}
		})
	}
	if up := read(t, "../local/up.sh"); regexp.MustCompile(`\bsed\b.*platform/|platform/[a-z]+\.yaml`).MatchString(up) {
		t.Error("local/up.sh fills in a file of platform/ itself")
	}
}

// Catches: a guide or a chart that promises a version of Kubernetes that CI doesn't run.
func TestTheVersionsAreThoseThatCIRuns(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Env      map[string]any
			Strategy struct {
				Matrix struct {
					Include []struct{ Kubernetes, K3s string }
				}
			}
		}
	}
	if err := yaml.Unmarshal([]byte(read(t, "../.github/workflows/test.yaml")), &workflow); err != nil {
		t.Fatal(err)
	}
	e2e := workflow.Jobs["e2e"]
	if e2e.Env["PLOCEUS_K3S"] != "${{ matrix.k3s }}" {
		t.Errorf("local/up.sh gets %v, not the version of the matrix", e2e.Env["PLOCEUS_K3S"])
	}
	var minors []int
	for _, row := range e2e.Strategy.Matrix.Include {
		minor, err := strconv.Atoi(strings.TrimPrefix(row.Kubernetes, "1."))
		if err != nil || !strings.HasPrefix(row.K3s, "rancher/k3s:v"+row.Kubernetes+".") {
			t.Fatalf("Kubernetes %q runs %s", row.Kubernetes, row.K3s)
		}
		minors = append(minors, minor)
	}
	if len(minors) == 0 {
		t.Fatal("no versions in the matrix")
	}
	oldest, newest := slices.Min(minors), slices.Max(minors)
	if want := fmt.Sprintf(`kubeVersion: ">=1.%d.0-0"`, oldest); !strings.Contains(read(t, "chart/Chart.yaml"), want) {
		t.Errorf("Chart.yaml has no %s", want)
	}
	if want := fmt.Sprintf("Kubernetes 1.%d to 1.%d", oldest, newest); !strings.Contains(read(t, "../docs/guide.md"), want) {
		t.Errorf("docs/guide.md has no %q", want)
	}
}

// Catches: a cluster of the version that was asked for that is made with another one.
func TestUpMakesTheClusterOfTheAskedVersion(t *testing.T) {
	for asked, image := range map[string]string{"": "rancher/k3s:v1.34.1-k3s1", "example/k3s:other": "example/k3s:other"} {
		t.Setenv("PLOCEUS_K3S", asked)
		// No cluster yet; the script ends at the next step that needs one.
		dir, calls := checkout(t, map[string]string{
			"docker":  `case "$*" in 'inspect ploceus-k3s') exit 1;; 'exec ploceus-k3s cat '*) exit 1;; esac`,
			"kubectl": "", "sleep": "",
		})
		out, _ := run(dir, "local/up.sh")
		if !strings.Contains(calls(), " "+image+" server --tls-san") {
			t.Errorf("asked %q: %s\n%s", asked, out, calls())
		}
	}
}

// Catches: a run on somebody's own machine that takes over their cluster or checks out over their changes, and an
// upgrade that is blamed for a service that never answered.
func TestTheUpgradeTestRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		cluster, changed, curl, said string
		checkouts                    int
	}{
		"a local cluster":        {"0", "", "exit 0", "there is a local cluster already", 0},
		"changed files":          {"1", " M go.mod", "exit 0", "there are changed files here", 0},
		"a service that is mute": {"1", "", "exit 22", "doesn't answer before the upgrade", 1}, // the old version only
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := checkout(t, map[string]string{
				"docker":  `case "$*" in 'inspect ploceus-k3s') exit ` + c.cluster + `;; esac`,
				"git":     `case "$*" in status*) printf '%s' '` + c.changed + `';; esac`,
				"kubectl": "", "sleep": "", "curl": c.curl,
			})
			if err := os.Mkdir(filepath.Join(dir, "test"), 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "test/upgrade.sh"), read(t, "../test/upgrade.sh"))
			write(t, filepath.Join(dir, "test/snapshot.sh"), "#!/bin/sh\n")
			write(t, filepath.Join(dir, "local/up.sh"), "#!/bin/sh\n")
			write(t, filepath.Join(dir, "ploceus"), "#!/bin/sh\n")
			out, err := run(dir, "test/upgrade.sh", "before")
			if err == nil || !strings.Contains(out, c.said) {
				t.Errorf("%v: %s", err, out)
			}
			if strings.Count(calls(), "git checkout") != c.checkouts {
				t.Errorf("checks out:\n%s", calls())
			}
		})
	}
}
