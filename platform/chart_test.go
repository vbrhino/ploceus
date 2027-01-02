// Package platform tests the chart, and the scripts that install it. It renders with "helm template", which needs no
// cluster and no network.
package platform

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	"github.com/vbrhino/ploceus/internal/ingresscontroller"
	"github.com/vbrhino/ploceus/internal/visit"
	"sigs.k8s.io/yaml"
)

// The real helm, which only renders here: found before TestMain takes it off PATH.
var realHelm, _ = exec.LookPath("helm")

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
		"-f", write(t, filepath.Join(dir, "fingerprint.yaml"), "certificates: {builder: {fingerprint: \"00\"}}\n"),
		"--set", "image=" + image, "--set-file", "certificates.webhook.ca=" + write(t, filepath.Join(dir, "ca.pem"), ca)}, flags...)
	cmd := exec.Command(realHelm, args...)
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
	return renderFrom(t, local, flags...)
}

// renderFrom gives them with the settings of a file.
func renderFrom(t *testing.T, settings string, flags ...string) map[string]object {
	t.Helper()
	out, err := helmFrom(t, settings, flags...)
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
		"no image":                             {[]string{"--set", "image="}, `\bimage\b`},
		"image by tag":                         {[]string{"--set", "image=registry.local:5000/ploceus/ploceus:dev"}, `\bimage\b`},
		"no domain":                            {[]string{"--set", "domain="}, `\bdomain\b`},
		"a domain that is taken away":          {[]string{"--set", "domain=null"}, `\bdomain\b`},
		"a login that is no name":              {[]string{"--set", "registry.login=a/b"}, `registry[./]login`},
		"domain with scheme":                   {[]string{"--set", "domain=https://ploceus.localhost"}, `\bdomain\b`},
		"port without colon":                   {[]string{"--set-string", "port=80"}, `\bport\b`},
		"a port of nothing":                    {[]string{"--set-string", "port=:0"}, `\bport\b`},
		"a port above the last":                {[]string{"--set-string", "port=:65536"}, `\bport\b`},
		"a scheme that is no scheme":           {[]string{"--set", "scheme=ftp"}, `\bscheme\b`},
		"a scheme with big letters":            {[]string{"--set", "scheme=HTTPS"}, `\bscheme\b`},
		"an empty scheme":                      {[]string{"--set-string", "scheme="}, `\bscheme\b`},
		"no storage class":                     {[]string{"--set", "storage.class="}, `storage[./]class`},
		"a provisioner with an underscore":     {[]string{"--set", "storage.provisioner=local_path"}, `storage[./]provisioner`},
		"a provisioner with too many names":    {[]string{"--set", "storage.provisioner=a/b/c"}, `storage[./]provisioner`},
		"a Secret name that is no name":        {[]string{"--set", "certificates.webhook.secret=Webhook_TLS"}, `certificates[./]webhook[./]secret`},
		"a Secret name with a path":            {[]string{"--set", "certificates.builder.secret=a/b"}, `certificates[./]builder[./]secret`},
		"a Secret name that is too long":       {[]string{"--set-string", "certificates.webhook.secret=" + strings.Repeat("a", 254)}, `certificates[./]webhook[./]secret`},
		"a provisioner with an empty label":    {[]string{"--set", "storage.provisioner=a..b/c"}, `storage[./]provisioner`},
		"a label that begins with a dash":      {[]string{"--set", "storage.provisioner=a.-b/c"}, `storage[./]provisioner`},
		"a provisioner name too long":          {[]string{"--set-string", "storage.provisioner=" + strings.Repeat("a", 64)}, `storage[./]provisioner`},
		"a name too long after a domain":       {[]string{"--set", "storage.provisioner=rancher.io/" + strings.Repeat("a", 64)}, `storage[./]provisioner`},
		"a Secret label that ends with a dash": {[]string{"--set", "certificates.webhook.secret=webhook-.tls"}, `certificates[./]webhook[./]secret`},
		"a Secret name with an empty label":    {[]string{"--set", "certificates.webhook.secret=a..b"}, `certificates[./]webhook[./]secret`},
		"a builder label that begins with -":   {[]string{"--set", "certificates.builder.secret=a.-b"}, `certificates[./]builder[./]secret`},
		"a builder name with an empty label":   {[]string{"--set", "certificates.builder.secret=a..b"}, `certificates[./]builder[./]secret`},
		"a builder Secret name too long":       {[]string{"--set-string", "certificates.builder.secret=" + strings.Repeat("a", 254)}, `certificates[./]builder[./]secret`},
		"no registry":                          {[]string{"--set", "registry.address="}, `registry[./]address`},
		"registry with scheme":                 {[]string{"--set", "registry.address=http://registry.local:5000"}, `registry[./]address`},
		"a name without a dot or a port":       {[]string{"--set", "registry.address=registry"}, `registry[./]address`},
		"a name with a scheme":                 {[]string{"--set", "registry.address=https://registry.example"}, `registry[./]address`},
		"a name with a path":                   {[]string{"--set", "registry.address=registry.example/ploceus"}, `registry[./]address`},
		"a name that begins with a dot":        {[]string{"--set", "registry.address=.registry.example"}, `registry[./]address`},
		"a name that ends with a dot":          {[]string{"--set", "registry.address=registry.example."}, `registry[./]address`},
		"a name with two dots in a row":        {[]string{"--set", "registry.address=registry..example"}, `registry[./]address`},
		"plain http without a port":            {[]string{"--set", "registry.address=images.example", "--set", "registry.insecure=true", "--set", "registry.login="}, `registry[./]insecure needs the port in registry[./]address`},
		"no pod network":                       {[]string{"--set", "network.pods="}, `network[./]pods`},
		"a range inside without a list":        {[]string{"--set", "network.inside=10.0.0.0/8"}, `(?s)network[./]inside.*array`},
		"an address inside without a mask":     {[]string{"--set", "network.inside={10.0.0.1}"}, `network[./]inside`},
		"a name inside":                        {[]string{"--set", "network.inside={nodes/16}"}, `network[./]inside`},
		"everybody inside":                     {[]string{"--set", "network.inside={0.0.0.0/0}"}, `network[./]inside`},
		"all of IPv6 inside":                   {[]string{"--set", "network.inside={::/0}"}, `network[./]inside`},
		"an octet of 256 inside":               {[]string{"--set", "network.inside={256.0.0.0/8}"}, `network[./]inside`},
		"a mask of 33 inside":                  {[]string{"--set", "network.inside={10.0.0.0/33}"}, `network[./]inside`},
		"a mask of 129 inside":                 {[]string{"--set", "network.inside={fd00::/129}"}, `network[./]inside`},
		"an empty range inside":                {[]string{"--set-json", `network.inside=[""]`}, `network[./]inside`},
		"two ranges in one inside":             {[]string{"--set-json", `network.inside=["10.0.0.0/8,192.0.2.0/24"]`}, `network[./]inside`},
		"a DNS address range":                  {[]string{"--set", "network.dns={169.254.0.0/16}"}, `network[./]dns`},
		"a DNS address without a list":         {[]string{"--set", "network.dns=169.254.10.11"}, `(?s)network[./]dns.*array`},
		"a DNS name":                           {[]string{"--set", "network.dns={kube-dns}"}, `network[./]dns`},
		"a DNS IPv6 address":                   {[]string{"--set", "network.dns={fe80::1}"}, `network[./]dns`},
		"a DNS octet of 256":                   {[]string{"--set", "network.dns={256.0.0.1}"}, `network[./]dns`},
		"a DNS address twice":                  {[]string{"--set", "network.dns={169.254.10.11,169.254.10.11}"}, `network[./]dns`},
		"no authority":                         {[]string{"--set-file", "certificates.webhook.ca=" + empty}, `certificates[./]webhook[./]ca`},
		"a key as authority":                   {[]string{"--set-file", "certificates.webhook.ca=" + key}, `certificates[./]webhook[./]ca`},
		"a key beside the authority":           {[]string{"--set-file", "certificates.webhook.ca=" + withCA}, `certificates[./]webhook[./]ca`},
		"a key as authority of the registry":   {[]string{"--set", "registry.insecure=false", "--set-file", "registry.ca=" + key}, `registry[./]ca`},
		"a key beside that of the registry":    {[]string{"--set", "registry.insecure=false", "--set-file", "registry.ca=" + withCA}, `registry[./]ca`},
		"no certificate of the registry":       {[]string{"--set", "registry.insecure=false", "--set", "registry.ca=ca.pem"}, `registry[./]ca`},
		"a login over plain http":              {[]string{"--set", "registry.insecure=true"}, `registry\.insecure.*registry\.login`},
		"an authority beside plain http":       {[]string{"--set", "registry.insecure=true", "--set", "registry.login=", "--set-file", "registry.ca=" + write(t, filepath.Join(t.TempDir(), "r.pem"), ca)}, `registry\.insecure.*registry\.ca`},
		"a node port out of range":             {[]string{"--set", "builder.nodePort=80"}, `builder[./]nodePort`},
		"a negative maximum of nodes":          {[]string{"--set", "wake.maxNodes=-1"}, `wake[./]maxNodes`},
		"a maximum of nodes that is no number": {[]string{"--set", "wake.maxNodes=many"}, `wake[./]maxNodes`},
		"an unknown setting of the queue":      {[]string{"--set", "wake.slots=1"}, `wake\b.*\bslots\b`},
		"a typing error":                       {[]string{"--set", "domian=x"}, `domian`},
		"a password":                           {[]string{"--set", "registry.password=x"}, `password`},
		"a password in a Secret":               {[]string{"--set", "certificates.webhook.key=x"}, `\bkey\b`},
		"an unknown setting of environments":   {[]string{"--set", "environments.repos=/x"}, `repos`},
		"a key of the builder":                 {[]string{"--set", "certificates.builder.key=x"}, `certificates[./]builder\b.*\bkey\b`},
		"an unknown kind of certificate":       {[]string{"--set", "certificates.relay=x"}, `certificates\b.*\brelay\b`},
		"an unknown setting of storage":        {[]string{"--set", "storage.size=x"}, `storage\b.*\bsize\b`},
		"an unknown setting of a host alias":   {[]string{"--set", "registry.hostAliases[0].port=x"}, `hostAliases[./]0\b.*\bport\b`},
		"an unknown setting of the builder":    {[]string{"--set", "builder.memory=x"}, `builder\b.*\bmemory\b`},
		"an unknown setting of the network":    {[]string{"--set", "network.services=x"}, `network\b.*\bservices\b`},
		"an infra chart that isn't oci":        {[]string{"--set", "environments.infraChart=registry.local:5000/demo/demo-infra"}, `environments[./]infraChart`},
		"a client secret as a value":           {[]string{"--set", "login.clientSecret=x"}, `clientSecret`},
		"a cluster over plain http":            {[]string{"--set", "cluster.address=http://127.0.0.1:6443"}, `cluster[./]address`},
		"an address with a path":               {[]string{"--set", "login.address=https://a.example/page"}, `login[./]address`},
		"an admin with a number for an id":     {[]string{"--set", "login.admin.name=octocat,login.admin.id=583231"}, `login[./]admin[./]id`},
		"an admin without an id":               {[]string{"--set", "login.admin.name=octocat"}, `login[./]admin\b.*\bid\b`},
		"an admin without a name":              {[]string{"--set-string", "login.admin.id=1"}, `login[./]admin\b.*\bname\b`},
		"an admin with more":                   {[]string{"--set-string", "login.admin.name=octocat,login.admin.id=1,login.admin.issuer=x"}, `login[./]admin\b.*\bissuer\b`},
		"an organisation with a path":          {[]string{"--set", "login.organisations[0]=a/b"}, `login[./]organisations`},
		// What passed here and can't be read afterwards would stop the janitor.
		"a time that is no period":    {[]string{"--set", "policy.sleepAfter=soon"}, `policy[./]sleepAfter`},
		"a time of nothing":           {[]string{"--set", "policy.sleepAfter=0m"}, `policy[./]sleepAfter`},
		"a time without a unit":       {[]string{"--set-string", "policy.deleteAfter=7"}, `policy[./]deleteAfter`},
		"a number as a time":          {[]string{"--set", "policy.deleteAfter=7"}, `policy[./]deleteAfter`},
		"deletion after minutes":      {[]string{"--set", "policy.deleteAfter=90m"}, `policy[./]deleteAfter`},
		"a warning in minutes":        {[]string{"--set", "policy.warning=90m"}, `policy[./]warning`},
		"never a warning":             {[]string{"--set", "policy.warning=never"}, `policy[./]warning`},
		"more days than never has":    {[]string{"--set", "policy.deleteAfter=40000d"}, `policy[./]deleteAfter`},
		"more hours than never has":   {[]string{"--set", "policy.warning=900000h"}, `policy[./]warning`},
		"more minutes than never has": {[]string{"--set", "policy.sleepAfter=60000000m"}, `policy[./]sleepAfter`},
		"an unknown time":             {[]string{"--set", "policy.keepAfter=1d"}, `policy\b.*\bkeepAfter\b`},
		// What passes here and can't be read by the server would give every team of the standard nothing new.
		"fewer than no environments": {[]string{"--set", "teamLimits.environments=-1"}, `teamLimits[./]environments`},
		"too many environments":      {[]string{"--set", "teamLimits.environments=1001"}, `teamLimits[./]environments`},
		"half an environment":        {[]string{"--set-json", "teamLimits.environments=1.5"}, `teamLimits[./]environments`},
		"a number in a text":         {[]string{"--set-string", "teamLimits.environments=5"}, `teamLimits[./]environments`},
		"a limit set to nothing":     {[]string{"--set-json", `teamLimits={"environments":null}`}, `teamLimits[./]environments`},
		"too little memory":          {[]string{"--set", "teamLimits.memoryGi=3"}, `teamLimits[./]memoryGi`},
		"too much memory":            {[]string{"--set", "teamLimits.memoryGi=1001"}, `teamLimits[./]memoryGi`},
		"sleep never as a limit":     {[]string{"--set", "teamLimits.sleepAfter=never"}, `teamLimits[./]sleepAfter`},
		"a standard of no time":      {[]string{"--set", "teamLimits.sleepAfter=soon"}, `teamLimits[./]sleepAfter`},
		"deleted after minutes":      {[]string{"--set", "teamLimits.sleepAfter=8h,teamLimits.deleteAfter=90m"}, `teamLimits[./]deleteAfter`},
		"a delete without a sleep":   {[]string{"--set", "teamLimits.deleteAfter=14d"}, `sleepAfter`},
		"a delete and an empty one":  {[]string{"--set", "teamLimits.sleepAfter=,teamLimits.deleteAfter=14d"}, `teamLimits[./]sleepAfter`},
		"an unknown limit":           {[]string{"--set", "teamLimits.cpu=1"}, `teamLimits\b.*\bcpu\b`},
		// What the server would pass over, or would file twice.
		"a link that is a script":       {[]string{"--set-json", `clusterPage.dashboard="javascript:alert(1)"`}, `clusterPage[./]dashboard`},
		"a link with a user":            {[]string{"--set-json", `clusterPage.dashboard="https://user@example.com"`}, `clusterPage[./]dashboard`},
		"a link without a host":         {[]string{"--set-json", `clusterPage.dashboard="https:///d"`}, `clusterPage[./]dashboard`},
		"a link with only a port":       {[]string{"--set-json", `clusterPage.dashboard="https://:443/"`}, `clusterPage[./]dashboard`},
		"a link with a line break":      {[]string{"--set-json", `clusterPage.dashboard="https://example.com/a\nb"`}, `clusterPage[./]dashboard`},
		"a link with a space":           {[]string{"--set-json", `clusterPage.dashboard="https://example.com/a b"`}, `clusterPage[./]dashboard`},
		"a link with a backslash":       {[]string{"--set-json", `clusterPage.dashboard="https://example.com\\@other.example"`}, `clusterPage[./]dashboard`},
		"a link of 501 characters":      {[]string{"--set", "clusterPage.dashboard=https://example.com/" + strings.Repeat("a", 481)}, `clusterPage[./]dashboard`},
		"a group without a name":        {[]string{"--set-json", `clusterPage.groups=[{"namespaces":["a"]}]`}, `clusterPage[./]groups[./]0`},
		"a group with an empty name":    {[]string{"--set-json", `clusterPage.groups=[{"name":"","namespaces":["a"]}]`}, `groups[./]0[./]name`},
		"a group name of two lines":     {[]string{"--set-json", `clusterPage.groups=[{"name":"a\nb","namespaces":["a"]}]`}, `groups[./]0[./]name`},
		"a group name of 41":            {[]string{"--set-json", `clusterPage.groups=[{"name":"` + strings.Repeat("a", 41) + `","namespaces":["a"]}]`}, `groups[./]0[./]name`},
		"a group without namespaces":    {[]string{"--set-json", `clusterPage.groups=[{"name":"a","namespaces":[]}]`}, `groups[./]0[./]namespaces`},
		"a namespace that is none":      {[]string{"--set-json", `clusterPage.groups=[{"name":"a","namespaces":["A,b"]}]`}, `namespaces[./]0`},
		"21 namespaces in a group":      {[]string{"--set-json", `clusterPage.groups=[{"name":"a","namespaces":[` + numbered(21, `"n%d"`) + `]}]`}, `groups[./]0[./]namespaces`},
		"11 groups":                     {[]string{"--set-json", `clusterPage.groups=[` + numbered(11, `{"name":"g%[1]d","namespaces":["n%[1]d"]}`) + `]`}, `clusterPage[./]groups`},
		"a group name twice":            {[]string{"--set-json", `clusterPage.groups=[{"name":"a","namespaces":["b"]},{"name":"a","namespaces":["c"]}]`}, `name "a" twice`},
		"a namespace in two groups":     {[]string{"--set-json", `clusterPage.groups=[{"name":"a","namespaces":["b"]},{"name":"c","namespaces":["b"]}]`}, `namespace "b" twice`},
		"a namespace twice in a group":  {[]string{"--set-json", `clusterPage.groups=[{"name":"a","namespaces":["b","b"]}]`}, `namespace "b" twice`},
		"an unknown setting of a group": {[]string{"--set-json", `clusterPage.groups=[{"name":"a","namespaces":["b"],"labels":1}]`}, `\blabels\b`},
		"an unknown setting of it":      {[]string{"--set", "clusterPage.metrics=x"}, `clusterPage\b.*\bmetrics\b`},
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

// Catches: a rule of the schema that is too tight and refuses what a cluster takes: a port, a provisioner or a Secret
// name that work there.
func TestWhatWorksIsLetThrough(t *testing.T) {
	for name, flags := range map[string][]string{
		"no port":                           {"--set-string", "port="},
		"the first port":                    {"--set-string", "port=:1"},
		"the port of the ingress":           {"--set-string", "port=:80"},
		"the last port":                     {"--set-string", "port=:65535"},
		"the scheme of plain http":          {"--set", "scheme=http"},
		"the scheme of https":               {"--set", "scheme=https"},
		"a class that exists":               {"--set", "storage.provisioner="},
		"a provisioner of one word":         {"--set", "storage.provisioner=local-path"},
		"a provisioner with a domain":       {"--set", "storage.provisioner=rancher.io/local-path"},
		"a provisioner of two short names":  {"--set", "storage.provisioner=a/b"},
		"a provisioner with digits":         {"--set", "storage.provisioner=fast-2.example/csi-9"},
		"a provisioner name at its longest": {"--set-string", "storage.provisioner=" + strings.Repeat("a", 63)},
		"the longest name after a domain":   {"--set", "storage.provisioner=rancher.io/" + strings.Repeat("a", 63)},
		"the Secrets of the chart":          {"--set", "certificates.webhook.secret=webhook-tls,certificates.builder.secret=buildkit-tls"},
		"a registry name without a port":    {"--set", "registry.address=registry.example"},
		"localhost with a port":             {"--set", "registry.address=localhost:5000"},
		"registry with a port":              {"--set", "registry.address=registry:5000"},
		"a Secret name with dots":           {"--set", "certificates.webhook.secret=a.b9,certificates.builder.secret=9-c.d"},
		"a Secret name at its longest":      {"--set-string", "certificates.builder.secret=" + strings.Repeat("a", 253)},
	} {
		t.Run(name, func(t *testing.T) {
			render(t, flags...)
		})
	}
}

// Catches: the scheme of the values not reaching the server, and the default of the chart not being http.
func TestTheSchemeReachesTheServer(t *testing.T) {
	envs := func(flags ...string) string {
		return text(t, at(render(t, flags...)["StatefulSet ploceus-system/server"], "spec", "template", "spec", "containers", 0, "env"))
	}
	if got := envs(); !strings.Contains(got, `{"name":"PLOCEUS_SCHEME","value":"http"}`) {
		t.Errorf("the default: %s", got)
	}
	// Catches: values of before the setting, as an upgrade can reuse them, giving the server an empty scheme.
	if got := envs("--set", "scheme=null"); !strings.Contains(got, `{"name":"PLOCEUS_SCHEME","value":"http"}`) {
		t.Errorf("left out: %s", got)
	}
	if got := envs("--set", "scheme=https"); !strings.Contains(got, `{"name":"PLOCEUS_SCHEME","value":"https"}`) {
		t.Errorf("https: %s", got)
	}
}

// Catches: a fingerprint of the builder that has to be given.
func TestTheBuilderNeedsNoFingerprint(t *testing.T) {
	for name, value := range map[string]string{"empty": "", "left out": "null"} {
		all := render(t, "--set", "certificates.builder.fingerprint="+value)
		got := at(all["StatefulSet ploceus-system/buildkit"], "spec", "template", "metadata", "annotations", "ploceus.dev/certificate")
		if got != "" {
			t.Errorf("%s: %#v", name, got)
		}
	}
}

// Catches: a fingerprint that no longer makes a new builder.
func TestAnotherFingerprintMakesANewBuilder(t *testing.T) {
	pod := func(fingerprint string) string {
		all := render(t, "--set-string", "certificates.builder.fingerprint="+fingerprint)
		return text(t, at(all["StatefulSet ploceus-system/buildkit"], "spec", "template"))
	}
	if one, two := pod("AA:01"), pod("AA:02"); one == two {
		t.Error(one)
	}
}

// Catches: a second authority of the webhook, the old one beside the new, that is refused or cut off.
func TestBothAuthoritiesOfTheWebhookArrive(t *testing.T) {
	two := ca + "-----BEGIN CERTIFICATE-----\nbm9yIHRoaXMgb25l\n-----END CERTIFICATE-----\n"
	all := render(t, "--set-file", "certificates.webhook.ca="+write(t, filepath.Join(t.TempDir(), "two.pem"), two))
	webhooks := all["MutatingWebhookConfiguration /ploceus"]
	for i := range 2 {
		bundle, _ := at(webhooks, "webhooks", i, "clientConfig", "caBundle").(string)
		if got, err := base64.StdEncoding.DecodeString(bundle); err != nil || string(got) != two {
			t.Errorf("webhook %d: %v %q", i, err, got)
		}
	}
}

// numbered are that many of a text with a number in it, with commas.
func numbered(n int, text string) string {
	all := make([]string, n)
	for i := range all {
		all[i] = fmt.Sprintf(text, i)
	}
	return strings.Join(all, ",")
}

// Catches: a group or a link of the values that doesn't arrive, also when it is the only thing given.
func TestTheGroupsAndTheLinkOfTheClusterArrive(t *testing.T) {
	longest := "https://example.com/" + strings.Repeat("a", 480)
	for name, c := range map[string]struct {
		flags []string
		want  string
	}{
		"nothing":     {nil, "null"},
		"taken away":  {[]string{"--set", "clusterPage=null"}, "null"},
		"a link":      {[]string{"--set", "clusterPage.dashboard=https://example.com/d"}, `{"cluster-dashboard":"https://example.com/d"}`},
		"the longest": {[]string{"--set", "clusterPage.dashboard=" + longest}, `{"cluster-dashboard":"` + longest + `"}`},
		"an address":  {[]string{"--set-json", `clusterPage.dashboard="http://[::1]:3000/d?x=a@b#c"`}, `{"cluster-dashboard":"http://[::1]:3000/d?x=a@b#c"}`},
		"groups": {[]string{"--set-json", `clusterPage.groups=[{"name":"Runners","namespaces":["runners"]},{"name":"Shared services","namespaces":["a","b"]}]`},
			`{"cluster-group-0":"Runners","cluster-group-0-namespaces":"runners","cluster-group-1":"Shared services","cluster-group-1-namespaces":"a,b"}`},
		"beside another": {[]string{"--set", "policy.warning=1d,clusterPage.dashboard=https://example.com"},
			`{"cluster-dashboard":"https://example.com","warning":"1d"}`},
	} {
		o := render(t, c.flags...)["ConfigMap ploceus-system/ploceus-defaults"]
		if got := text(t, o["data"]); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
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
  login: images-login
  hostAliases: [{ip: 192.0.2.7, hostnames: [images.example]}]
certificates:
  webhook: {secret: hook-cert}
  builder: {secret: builder-cert, fingerprint: "AB:CD"}
builder: {nodePort: 32000}
network: {pods: 198.51.100.0/24, inside: [10.0.0.0/8, 203.0.113.0/24, "FD00:5::/64", "::ffff:10.0.0.0/112", 192.0.2.10/32]}
cluster: {address: "https://k8s.example:6443"}
wake: {maxNodes: 1000000}
environments:
  secretStore: vault
  variables: {TOKEN: a-token, DEMO_TOKEN: a-token}
  infraChart: oci://images.example:443/infra/chart
login:
  clientID: an-app
  address: https://ploceus.example
  organisations: [acme]
  authorize: https://git.example/authorize
  token: https://git.example/token
  api: https://git.example/api
  insecure: false
clusterPage:
  groups: [{name: Runners, namespaces: [runners]}]
  dashboard: https://boards.example
`)
	all := render(t, "-f", other, "--set", "image=host.example:443/p/ploceus@"+digest)
	whole := text(t, all)
	for _, old := range []string{"ploceus.localhost", "registry.local", "rancher.io", "172.30.", "10.42.", "18088", "demo-", "31234", "registry-login"} {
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
			`{"name":"PLOCEUS_SCHEME","value":"http"}`,
			`{"name":"PLOCEUS_REGISTRY","value":"images.example:443"}`, `{"name":"PLOCEUS_PLAIN_HTTP","value":"false"}`,
			`{"name":"PLOCEUS_PODS","value":"198.51.100.0/24"}`,
			`{"name":"PLOCEUS_INSIDE","value":"10.0.0.0/8,203.0.113.0/24,FD00:5::/64,::ffff:10.0.0.0/112,192.0.2.10/32"}`, `{"name":"PLOCEUS_CLUSTER_ADDRESS","value":"https://k8s.example:6443"}`, `"readinessProbe":{"httpGet":{"path":"/healthz","port":8081}`}},
		{"webhook", webhook, []string{`"image":` + newImage, `{"name":"PLOCEUS_DOMAIN","value":"apps.example"}`,
			`{"name":"PLOCEUS_STORAGE_CLASS","value":"fast"}`, `"secretName":"hook-cert"`}},
		{"waker", all["Deployment ploceus-system/waker"], []string{`"image":` + newImage, `{"name":"PLOCEUS_DOMAIN","value":"apps.example"}`, `{"name":"PLOCEUS_SCHEME","value":"http"}`, `{"name":"PLOCEUS_MAX_NODES","value":"1000000"}`, `{"name":"PLOCEUS_STORAGE_CLASS","value":"fast"}`}},
		{"janitor", all["CronJob ploceus-system/janitor"], []string{`"image":` + newImage}},
		{"relay", all["ConfigMap ploceus-shared/ploceus-relay"], []string{`"image":` + newImage, `"runs":"3"`}},
		{"network check", all["Pod ploceus-system/network-check"], []string{`"image":` + newImage}},
		{"authority", all["MutatingWebhookConfiguration /ploceus"], []string{`"caBundle":"LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCmJtOTBJR0VnY21WaGJDQnZibVU9Ci0tLS0tRU5EIENFUlRJRklDQVRFLS0tLS0K"`}},
		{"builder", builder, []string{`"hostAliases":` + aliases, `"secretName":"builder-cert"`, `"ploceus.dev/certificate":"AB:CD"`, `"storageClassName":"fast"`}},
		{"builder's settings", all["ConfigMap ploceus-system/buildkit"], []string{`[registry.\"images.example:443\"]`}},
		{"builder's port", all["Service ploceus-system/buildkit"], []string{`"nodePort":32000`, `"type":"NodePort"`}},
		{"storage", all["StorageClass /fast"], []string{`"provisioner":"disks.example/csi"`}},
		{"what deploys need", all["ConfigMap ploceus-system/server-deploys"], []string{`"PLOCEUS_HOST_ALIASES":` + text(t, aliases), `"PLOCEUS_REGISTRY_LOGIN_SECRET":"images-login"`}},
		{"sign-in", all["ConfigMap ploceus-system/ploceus-login"], []string{`address: https://ploceus.example`, `authorize: https://git.example/authorize`,
			`clientID: an-app`, `insecure: false`, `- acme`, `token: https://git.example/token`, `api: https://git.example/api`}},
		{"pods of deploys", all["NetworkPolicy ploceus-builds/builds"], []string{`"except":["198.51.100.0/24","169.254.0.0/16","168.63.129.16/32"]`}},
		{"the cluster's use", all["ConfigMap ploceus-system/ploceus-defaults"], []string{`"cluster-dashboard":"https://boards.example"`,
			`"cluster-group-0":"Runners"`, `"cluster-group-0-namespaces":"runners"`}},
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

// Catches: an id of the first admin that arrives as another one, and a setting that appears without the values.
func TestTheFirstAdminArrivesAsWritten(t *testing.T) {
	login := func(flags ...string) string {
		return text(t, render(t, flags...)["ConfigMap ploceus-system/ploceus-login"]["data"])
	}
	const id = "12345678901234567890"
	if got := login("--set-string", "login.admin.name=octocat,login.admin.id="+id); !strings.Contains(got, `id: \"`+id+`\"`) || !strings.Contains(got, "name: octocat") {
		t.Error(got)
	}
	if got := login(); strings.Contains(got, "admin") {
		t.Error(got)
	}
}

// Catches: a queue that asks for nodes although nobody set a maximum.
func TestNoNodeIsAskedForByDefault(t *testing.T) {
	for name, flags := range map[string][]string{"local": nil, "zero": {"--set", "wake.maxNodes=0"}} {
		if got := text(t, render(t, flags...)["Deployment ploceus-system/waker"]); strings.Contains(got, "PLOCEUS_MAX_NODES") {
			t.Errorf("%s: %s", name, got)
		}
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
		"NetworkPolicy ploceus-builds/builds": `"except":["10.42.0.0/16","169.254.0.0/16","168.63.129.16/32"]`,
		"Service ploceus-system/buildkit":     `"nodePort":31234`,
		// The registry of local/up.sh speaks TLS, with the authority that chart.sh adds.
		"StatefulSet ploceus-system/server": `{"name":"PLOCEUS_PLAIN_HTTP","value":"false"}`,
		// No other range counts as inside unless the values name one.
		"StatefulSet ploceus-system/server//inside": `{"name":"PLOCEUS_INSIDE","value":""}`,
		// Where local/up.sh publishes the API server.
		"StatefulSet ploceus-system/server//cluster": `{"name":"PLOCEUS_CLUSTER_ADDRESS","value":"https://127.0.0.1:16443"}`,
		// The Secret that local/up.sh makes.
		"ConfigMap ploceus-system/server-deploys": `"PLOCEUS_REGISTRY_LOGIN_SECRET":"registry-login"`,
	} {
		if got := text(t, all[strings.SplitN(key, "//", 2)[0]]); !strings.Contains(got, want) {
			t.Errorf("%s: no %s in %s", key, want, got)
		}
	}
}

// Catches: a time of the values that arrives under another name, or not at all; an object with data when they give none,
// which would take every time away from the page; and a schema that refuses a time which the server can read.
func TestTheTimesOfTheValuesArrive(t *testing.T) {
	const key = "ConfigMap ploceus-system/ploceus-defaults"
	for name, c := range map[string]struct {
		flags []string
		want  string
	}{
		"none":            {nil, "null"},
		"empty":           {[]string{"--set", "policy.sleepAfter=,policy.deleteAfter=,policy.warning="}, "null"},
		"taken away":      {[]string{"--set", "policy=null"}, "null"},
		"one":             {[]string{"--set", "policy.deleteAfter=30d"}, `{"delete-after":"30d"}`},
		"all":             {[]string{"--set", "policy.sleepAfter=90m,policy.deleteAfter=48h,policy.warning=1d"}, `{"delete-after":"48h","sleep-after":"90m","warning":"1d"}`},
		"never":           {[]string{"--set", "policy.sleepAfter=never,policy.deleteAfter=never"}, `{"delete-after":"never","sleep-after":"never"}`},
		"the longest":     {[]string{"--set", "policy.sleepAfter=9999999m,policy.deleteAfter=9999d,policy.warning=99999h"}, `{"delete-after":"9999d","sleep-after":"9999999m","warning":"99999h"}`},
		"the other units": {[]string{"--set", "policy.sleepAfter=99999h,policy.warning=9999d"}, `{"sleep-after":"99999h","warning":"9999d"}`},
	} {
		o := render(t, c.flags...)[key]
		if o == nil {
			t.Fatalf("%s: no %s", name, key)
		}
		// No key at all, not an empty one: what is applied then has nothing that could differ from the object in the cluster.
		data, has := o["data"]
		if got := text(t, data); got != c.want || has && c.want == "null" {
			t.Errorf("%s: %s", name, got)
		}
		// Only the chart writes it: kept after an uninstall, it would go on deciding.
		if kept := at(o, "metadata", "annotations", "helm.sh/resource-policy"); kept != nil {
			t.Errorf("%s: %v", name, kept)
		}
	}
}

// Catches: a standard that arrives under another name or not at all, 0 environments above all; a key for a limit that
// isn't given.
func TestTheStandardLimitsArrive(t *testing.T) {
	file := values(t, "teamLimits: {environments: 1000, memoryGi: 1000}\n")
	for name, c := range map[string]struct {
		flags []string
		want  string
	}{
		"none":                        {nil, "null"},
		"taken away":                  {[]string{"--set", "teamLimits=null"}, "null"},
		"empty times":                 {[]string{"--set", "teamLimits.sleepAfter=,teamLimits.deleteAfter="}, "null"},
		"0 environments":              {[]string{"--set", "teamLimits.environments=0"}, `{"team-environments":"0"}`},
		"memory":                      {[]string{"--set", "teamLimits.memoryGi=4"}, `{"team-memory-gi":"4"}`},
		"sleep":                       {[]string{"--set", "teamLimits.sleepAfter=90m"}, `{"team-sleep-after":"90m"}`},
		"both times":                  {[]string{"--set", "teamLimits.sleepAfter=8h,teamLimits.deleteAfter=14d"}, `{"team-delete-after":"14d","team-sleep-after":"8h"}`},
		"from a file":                 {[]string{"-f", file}, `{"team-environments":"1000","team-memory-gi":"1000"}`},
		"beside a time of the policy": {[]string{"--set", "policy.warning=1d,teamLimits.environments=5"}, `{"team-environments":"5","warning":"1d"}`},
	} {
		o := render(t, c.flags...)["ConfigMap ploceus-system/ploceus-defaults"]
		data, has := o["data"]
		if got := text(t, data); got != c.want || has && c.want == "null" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// Catches: organisations that don't arrive or arrive under another name, an object without data when they alone are
// given, a server that restarts for them, and a name or a list that the server would pass over.
func TestTheOrganisationsOfTheCatalogArrive(t *testing.T) {
	const key, server = "ConfigMap ploceus-system/ploceus-defaults", "StatefulSet ploceus-system/server"
	for name, c := range map[string]struct {
		flags []string
		want  string
	}{
		"none":       {[]string{"--set", "catalog.organisations=null"}, "null"},
		"taken away": {[]string{"--set", "catalog=null"}, "null"},
		"one":        {[]string{"--set", "catalog.organisations={example}"}, `{"catalog-organisations":"example"}`},
		"two":        {[]string{"--set", "catalog.organisations={example,Other-2}"}, `{"catalog-organisations":"example, Other-2"}`},
		"beside a time": {[]string{"--set", "catalog.organisations={example},policy.warning=1d"},
			`{"catalog-organisations":"example","warning":"1d"}`},
	} {
		data, has := render(t, c.flags...)[key]["data"]
		if got := text(t, data); got != c.want || has && c.want == "null" {
			t.Errorf("%s: %s", name, got)
		}
	}
	before, after := render(t), render(t, "--set", "catalog.organisations={example}")
	if before[server] == nil || !reflect.DeepEqual(before[server], after[server]) {
		t.Error("the server differs")
	}
	ten := "a,b,c,d,e,f,g,h,i,j"
	if _, err := helm(t, "--set", "catalog.organisations={"+ten+"}"); err != nil {
		t.Error("ten:", err)
	}
	for _, wrong := range []string{"catalog.organisations={" + ten + ",k}", "catalog.organisations={a/b}", "catalog.organisations={" + strings.Repeat("a", 40) + "}",
		"catalog.organisations=example", "catalog.organisation={example}"} {
		if said, err := helm(t, "--set", wrong); err == nil {
			t.Errorf("%s is taken: %s", wrong, said)
		}
	}
}

// Catches: an upgrade that empties the audit log or the catalog or writes over the policy of the page, also when the values
// give times, and an uninstall that deletes
// namespaces with keys and shared infra.
func TestAnUpgradeKeepsWhatPeopleMade(t *testing.T) {
	var kept []string
	for key, o := range render(t, "--set", "policy.sleepAfter=4h,policy.deleteAfter=30d,policy.warning=1d") {
		kind, rest, _ := strings.Cut(key, " ")
		_, name, _ := strings.Cut(rest, "/")
		filled := name == "ploceus-catalog" || name == "ploceus-policy" || strings.HasPrefix(name, "ploceus-audit-")
		if kind == "Secret" || kind == "ConfigMap" && name == "ploceus-shared" {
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
	if len(kept) != 6+1+2+16 { // namespaces, class, catalog and policy, audit
		t.Errorf("%v", slices.Sorted(slices.Values(kept)))
	}
}

// Catches: a program of your own that backs up the cluster and misses the policy, the catalog or the volume of the
// copies, or that takes the settings of the values, the audit log or the note of the pod of the copies with them.
func TestWhatIsWorthKeepingIsLabelled(t *testing.T) {
	labelled := func(all map[string]object) []string {
		var got []string
		for key, o := range all {
			if at(o, "metadata", "labels", "ploceus.dev/keep") == "true" {
				got = append(got, key)
			}
		}
		return slices.Sorted(slices.Values(got))
	}
	// What a person filled, and the volume that holds their copies. Not the settings that the values give, not the audit
	// log, not the note of the pod of the copies; and of an environment nothing is here at all.
	want := []string{"ConfigMap ploceus-system/ploceus-catalog", "ConfigMap ploceus-system/ploceus-policy", "PersistentVolumeClaim ploceus-system/copies"}
	for _, flags := range [][]string{nil, {"--set", "policy.sleepAfter=4h,storage.provisioner=hostpath"}, {"--set", "backup.copies=false"}} {
		if got := labelled(render(t, flags...)); !slices.Equal(got, want) {
			t.Errorf("%v: %v", flags, got)
		}
	}
}

// Catches: a pod of the copies that runs as root, writes to its image, listens, or takes another account; copies that
// stay on after they are turned off; a volume that goes with the pod or the release; a note that an upgrade empties.
func TestTheCopies(t *testing.T) {
	const pod, volume = "Deployment ploceus-system/copies", "PersistentVolumeClaim ploceus-system/copies"
	on := render(t)
	spec := at(on[pod], "spec", "template", "spec")
	one := at(spec, "containers", 0)
	if at(on[pod], "spec", "replicas") != 1.0 || at(on[pod], "spec", "strategy", "type") != "Recreate" ||
		at(spec, "serviceAccountName") != "copies" || at(spec, "securityContext", "runAsNonRoot") != true ||
		at(spec, "securityContext", "runAsUser") != 65534.0 || at(spec, "securityContext", "fsGroup") != 65534.0 ||
		at(one, "securityContext", "readOnlyRootFilesystem") != true || at(one, "securityContext", "allowPrivilegeEscalation") != false ||
		at(one, "ports") != nil || text(t, at(one, "args")) != `["copies"]` || at(one, "volumeMounts", 0, "mountPath") != "/copies" ||
		at(spec, "volumes", 0, "persistentVolumeClaim", "claimName") != "copies" {
		t.Error(text(t, on[pod]))
	}
	policy := at(on["NetworkPolicy ploceus-system/copies"], "spec")
	if text(t, policy) != `{"podSelector":{"matchLabels":{"app":"copies"}},"policyTypes":["Ingress"]}` ||
		at(on[pod], "spec", "template", "metadata", "labels", "app") != "copies" {
		t.Error("the pod is open:", text(t, policy))
	}
	claim := func(o object) string {
		return fmt.Sprint(at(o, "metadata", "annotations", "helm.sh/resource-policy"), " ", at(o, "spec", "storageClassName"), " ",
			at(o, "spec", "accessModes", 0), " ", at(o, "spec", "resources", "requests", "storage"))
	}
	if got := claim(on[volume]); got != "keep ploceus ReadWriteOnce 100Mi" {
		t.Error(got)
	}
	if note := on["ConfigMap ploceus-system/ploceus-copies"]; note == nil || note["data"] != nil {
		t.Error("the note:", note)
	}
	off := render(t, "--set", "backup.copies=false,backup.storage=2Gi")
	if off[pod] != nil {
		t.Error("the pod stays")
	}
	// The server reads the note of the pod only when it is here.
	said := func(o object) string { return text(t, at(o, "spec", "template", "spec", "containers", 0, "env")) }
	if !strings.Contains(said(on["StatefulSet ploceus-system/server"]), `{"name":"PLOCEUS_COPIES","value":"true"}`) {
		t.Error("the server isn't told that the pod is here")
	}
	if got := claim(off[volume]); got != "keep ploceus ReadWriteOnce 2Gi" {
		t.Error(got)
	}
	// Values of an older version that an upgrade reuses have none.
	if without := render(t, "--set", "backup=null"); without[pod] != nil || without[volume] == nil {
		t.Error("without the setting")
	} else if !strings.Contains(said(off["StatefulSet ploceus-system/server"]), `{"name":"PLOCEUS_COPIES","value":"false"}`) ||
		!strings.Contains(said(without["StatefulSet ploceus-system/server"]), `{"name":"PLOCEUS_COPIES","value":""}`) {
		t.Error("the server is told something else than that the pod is away")
	}
	for _, flag := range []string{"backup.copies=yes", "backup.storage=much", "backup.copy=true"} {
		if _, err := helm(t, "--set", flag); err == nil {
			t.Error(flag, "passes")
		}
	}
}

// Catches: a server that restarts for another time, which it reads by itself.
func TestATimeOfTheValuesRestartsNothing(t *testing.T) {
	const server = "StatefulSet ploceus-system/server"
	before, after := render(t), render(t, "--set", "policy.deleteAfter=30d")
	if before[server] == nil || !reflect.DeepEqual(before[server], after[server]) {
		t.Error("the server differs")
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
		"of sign-in":      {"--set", "login.clientID=another"},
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

// Catches: a webhook that goes on with the certificate of the authority before this one.
func TestAnotherAuthorityRestartsTheWebhook(t *testing.T) {
	template := func(all map[string]object) any {
		return at(all["Deployment ploceus-system/webhook"], "spec", "template")
	}
	other := write(t, filepath.Join(t.TempDir(), "other.pem"), "-----BEGIN CERTIFICATE-----\nb3RoZXI=\n-----END CERTIFICATE-----\n")
	if reflect.DeepEqual(template(render(t)), template(render(t, "--set-file", "certificates.webhook.ca="+other))) {
		t.Error("the same pods")
	}
}

// Catches: an authority of the registry that the builder, the server or its Jobs don't get, a builder that still skips TLS,
// and settings for one in an installation that names none.
func TestTheAuthorityOfTheRegistryArrives(t *testing.T) {
	all := render(t, "--set", "registry.insecure=false", "--set-file", "registry.ca="+write(t, filepath.Join(t.TempDir(), "r.pem"), ca))
	for _, key := range []string{"ConfigMap ploceus-system/buildkit", "ConfigMap ploceus-system/ploceus-config", "ConfigMap ploceus-builds/ploceus-config"} {
		if got := at(all[key], "data", "registry-ca.pem"); got != ca {
			t.Errorf("%s: %q", key, got)
		}
	}
	toml, _ := at(all["ConfigMap ploceus-system/buildkit"], "data", "buildkitd.toml").(string)
	if !strings.Contains(toml, "[registry.\"registry.local:5000\"]\n  ca = [\"/etc/buildkit/registry-ca.pem\"]\n") || strings.Contains(toml, "http = true") {
		t.Errorf("the builder:\n%s", toml)
	}
	if got := at(all["ConfigMap ploceus-system/server-deploys"], "data", "PLOCEUS_REGISTRY_CA"); got != "/etc/ploceus-config/registry-ca.pem" {
		t.Errorf("the Jobs: %v", got)
	}
	if got := text(t, render(t)); strings.Contains(got, "registry-ca") || strings.Contains(got, "PLOCEUS_REGISTRY_CA") || strings.Contains(got, `ca = [`) {
		t.Error("an authority that nobody named")
	}
}

// Catches: a registry address that the chart takes apart or writes back with a port, where Kubernetes would
// compare another address than the one the nodes know.
func TestTheRegistryAddressArrivesAsWritten(t *testing.T) {
	all := render(t, "--set", "registry.address=images.example")
	toml, _ := at(all["ConfigMap ploceus-system/buildkit"], "data", "buildkitd.toml").(string)
	if !strings.Contains(toml, "[registry.\"images.example\"]\n") {
		t.Errorf("the builder:\n%s", toml)
	}
	if got := text(t, all["StatefulSet ploceus-system/server"]); !strings.Contains(got, `{"name":"PLOCEUS_REGISTRY","value":"images.example"}`) {
		t.Errorf("the server: %s", got)
	}
}

// Catches: a builder that goes on with the authority or the settings of before, as it reads them when it starts.
func TestAnotherAuthorityOrSettingRestartsTheBuilder(t *testing.T) {
	dir := t.TempDir()
	one, two := write(t, filepath.Join(dir, "one.pem"), ca), write(t, filepath.Join(dir, "two.pem"), "-----BEGIN CERTIFICATE-----\nb3RoZXI=\n-----END CERTIFICATE-----\n")
	template := func(flags ...string) string {
		return text(t, at(render(t, flags...)["StatefulSet ploceus-system/buildkit"], "spec", "template"))
	}
	with := func(file string) []string {
		return []string{"--set", "registry.insecure=false", "--set-file", "registry.ca=" + file}
	}
	for name, c := range map[string][2][]string{
		"an authority":          {{"--set", "registry.insecure=false"}, with(one)},
		"another authority":     {with(one), with(two)},
		"without plain http":    {{"--set", "registry.insecure=true", "--set", "registry.login="}, {"--set", "registry.login="}},
		"another registry name": {nil, {"--set", "registry.address=images.example:443"}},
	} {
		if template(c[0]...) == template(c[1]...) {
			t.Errorf("%s: the same pods", name)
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

// Catches: a policy for the DNS on the node that opens more than port 53, sits in another namespace or names the whole
// 169.254.0.0/16; one that changes the policy "builds" with it; and one that an empty network.dns makes.
func TestTheDnsOfTheValuesOpensOnlyPort53(t *testing.T) {
	const key = "NetworkPolicy ploceus-builds/builds-dns"
	spec := text(t, at(render(t, "--set", "network.dns={169.254.10.11,169.254.20.12}")[key], "spec"))
	if want := `{"egress":[{"ports":[{"port":53,"protocol":"UDP"},{"port":53,"protocol":"TCP"}],"to":[{"ipBlock":{"cidr":"169.254.10.11/32"}},{"ipBlock":{"cidr":"169.254.20.12/32"}}]}],"podSelector":{},"policyTypes":["Egress"]}`; spec != want {
		t.Errorf("the spec:\n%s\nwant\n%s", spec, want)
	}
	before, after := render(t), render(t, "--set", "network.dns={169.254.10.11}")
	if !reflect.DeepEqual(before["NetworkPolicy ploceus-builds/builds"], after["NetworkPolicy ploceus-builds/builds"]) {
		t.Error("the policy builds changes with network.dns")
	}
	for name, flags := range map[string][]string{"left out": {"--set", "network.dns=null"}, "an empty list": {"--set-json", "network.dns=[]"}} {
		if o := render(t, flags...)[key]; o != nil {
			t.Errorf("%s: %s", name, text(t, o))
		}
	}
	if o := render(t)[key]; o != nil {
		t.Errorf("the default: %s", text(t, o))
	}
}

// Catches: a check of the network of builds that is installed as an ordinary pod, one with a token, or in a namespace
// the policy "builds" doesn't cover.
func TestTheBuildsCheckIsATest(t *testing.T) {
	pod := render(t)["Pod ploceus-builds/builds-check"]
	if pod == nil {
		t.Fatal("no Pod ploceus-builds/builds-check")
	}
	if at(pod, "metadata", "annotations", "helm.sh/hook") != "test" || at(pod, "spec", "automountServiceAccountToken") != false ||
		at(pod, "spec", "securityContext", "runAsUser") != float64(65534) || at(pod, "metadata", "namespace") != "ploceus-builds" {
		t.Errorf("%s", text(t, pod))
	}
}

// Catches: a check of the network of builds that says "builds: in order" when something is wrong, and one that says
// what is wrong for an ask that is good.
func TestTheBuildsCheckTellsOpenFromClosed(t *testing.T) {
	script, _ := at(render(t)["Pod ploceus-builds/builds-check"], "spec", "containers", 0, "args", 0).(string)
	for name, c := range map[string]struct {
		api, builder, webhook, meta string
		said                        string
		ok                          bool
	}{
		"in order":            {"0", "0", "28", "7", "builds: in order", true},
		"no names":            {"6", "0", "28", "7", "name the address of a DNS server on the node in network.dns", false},
		"names are dropped":   {"28 Resolving timed out after 5000 milliseconds", "0", "28", "7", "builds can't look up names", false},
		"no API server":       {"7", "0", "28", "7", "builds can't reach the API server (curl: 7)", false},
		"builder refuses us":  {"0", "56", "28", "7", "builds: in order", true},
		"webhook refused":     {"0", "56", "7", "28", "builds: in order", true},
		"no builder":          {"0", "28", "28", "7", "builds can't reach the builder (curl: 28)", false},
		"builder refused":     {"0", "7", "28", "7", "builds can't reach the builder (curl: 7)", false},
		"no builder name":     {"0", "6", "28", "7", "builds can't reach the builder (curl: 6)", false},
		"policy not enforced": {"0", "0", "0", "7", "this cluster doesn't enforce the policy", false},
		"no webhook name":     {"0", "0", "6", "7", "builds can't find the name webhook.ploceus-system.svc", false},
		"webhook connected":   {"0", "0", "56", "7", "this cluster doesn't enforce the policy \"builds\" (curl: 56)", false},
		"webhook unknown":     {"0", "0", "3", "7", "can't tell whether builds can reach other pods (curl: 3)", false},
		"cloud keys":          {"0", "0", "28", "0", "builds can reach the address where a cloud hands out keys", false},
		"every address 28":    {"28", "28", "28", "28", "builds can't reach the API server (curl: 28)", false},
	} {
		dir := t.TempDir()
		// What curl says comes only with -S.
		api, why, _ := strings.Cut(c.api, " ")
		write(t, filepath.Join(dir, "curl"), "#!/bin/sh\ncase \"$*\" in\n*kubernetes.default.svc*) case $1 in *S*) echo 'curl: ("+api+") "+why+"' >&2;; esac; exit "+api+";;\n*buildkit.ploceus-system*) exit "+c.builder+";;\n*webhook.ploceus-system.svc*) exit "+c.webhook+";;\n*169.254.169.254*) exit "+c.meta+";; esac\nexit 99\n")
		// The sleep of the retry would make the test wait on a machine that is busy.
		write(t, filepath.Join(dir, "sleep"), "#!/bin/sh\n")
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.ok || !strings.Contains(string(out), c.said) {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}
}

// Catches: a check that fails when the policy "builds" takes some seconds to hold for its own pod.
func TestTheBuildsCheckWaitsForAPolicyThatComesLate(t *testing.T) {
	script, _ := at(render(t)["Pod ploceus-builds/builds-check"], "spec", "containers", 0, "args", 0).(string)
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	write(t, count, "0")
	write(t, filepath.Join(dir, "curl"), "#!/bin/sh\ncase \"$*\" in\n*kubernetes.default.svc*) exit 0;;\n*buildkit.ploceus-system*) exit 0;;\n"+
		"*webhook.ploceus-system.svc*) n=$(( $(cat "+count+" ) + 1 )); echo \"$n\" > "+count+"\n[ \"$n\" -gt 2 ] && exit 28; exit 0;;\n"+
		"*169.254.169.254*) exit 28;;\nesac\nexit 99\n")
	write(t, filepath.Join(dir, "sleep"), "#!/bin/sh\n")
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "builds: in order") {
		t.Errorf("a policy that comes late: %v %s", err, out)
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
	for _, file := range []string{"up.sh", "chart.sh", "cluster.sh", "sign-in.sh", "values.yaml", "stand-in.yaml", "vault.yaml", "traefik.yaml", "address.yaml"} {
		write(t, filepath.Join(dir, "local", file), read(t, "../local/"+file))
	}
	write(t, filepath.Join(dir, "local/publish-infra.sh"), "#!/bin/sh\n")
	// The program that "go build" would make.
	write(t, filepath.Join(dir, "ploceus"), "#!/bin/sh\necho \"ploceus $*\" >> '"+dir+"/calls'\n")
	// Never that of this machine: it would ask the cluster that runs here.
	write(t, filepath.Join(dir, "bin/curl"), "#!/bin/sh\nprintf 404\n")
	for name, script := range programs {
		write(t, filepath.Join(dir, "bin", name), "#!/bin/sh\necho \""+name+" $*\" >> '"+dir+"/calls'\n"+script+"\n")
	}
	return dir, func() string { raw, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(raw) }
}

func run(dir, script string, args ...string) (string, error) { return given(dir, "", script, args...) }

// given runs a script of the checkout with what is on its stdin.
func given(dir, stdin, script string, args ...string) (string, error) {
	cmd := exec.Command(filepath.Join(dir, script), args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// openssl, faked: it writes the files it is asked for, and prints a fingerprint.
const openssl = `for a in "$@"; do case $last in -out|-keyout) echo x > "$a";; esac; last=$a; done
case "$*" in *-fingerprint*) echo "sha256 Fingerprint=AA:BB";; rand*) echo 0a1b2c3d;; esac`

// Catches: the certificate of the builder under another mark, so that each run restarts it; an installation that
// doesn't take over what exists, or one of a checkout that has built nothing.
func TestChartScript(t *testing.T) {
	// A cluster with the settings of the stand-in.
	dir, calls := checkout(t, map[string]string{"docker": "", "openssl": openssl,
		"kubectl": `case "$*" in *'get configmap ploceus-login'*) echo '{"data":{"login.yaml":"issuer: http://login.ploceus-login.svc:8080"}}';; esac`})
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
	for _, file := range []string{"tls.crt", "builder/daemon.pem", "registry-ca.pem", "admin.toolbox.yaml"} {
		write(t, filepath.Join(dir, ".state", file), "x")
	}
	says("nothing is built yet", "upgrade")
	if strings.Contains(calls(), "docker") {
		t.Errorf("ran helm:\n%s", calls())
	}

	const settings = " -f /values.yaml -f /login.yaml --set-file certificates.webhook.ca=/webhook.pem --set-string certificates.builder.fingerprint=AA:BB --set-string image=registry.local:5000/ploceus/ploceus@"
	const authority = " --set-file registry.ca=/registry-ca.pem"
	ask := func(want string, args ...string) {
		t.Helper()
		if out, err := run(dir, "local/chart.sh", args...); err != nil || !strings.Contains(calls(), want) {
			t.Errorf("%v: %v %s\nno %q in\n%s", args, err, out, want, calls())
		}
	}
	// Before the first image the builder is rendered all the same.
	ask("helm -n ploceus-system template ploceus /chart --no-hooks"+settings+"sha256:"+strings.Repeat("0", 64)+authority+" --show-only x\n", "template", "--show-only", "x")
	write(t, filepath.Join(dir, ".state/image.json"), `{"containerimage.digest":"`+digest+`"}`)
	ask("helm -n ploceus-system upgrade --install ploceus /chart --take-ownership --history-max 3"+settings+digest+authority+" --set-string login.address=http://127.0.0.1:18091\n", "upgrade")
	ask("kubectl -n ploceus-system rollout status statefulset/server --timeout=120s\ndocker ", "test")
	// A run of helm for each pod, each followed by the log of that pod.
	ask("helm -n ploceus-system test ploceus --filter name=network-check\nkubectl -n ploceus-system logs pod/network-check\ndocker ", "test")
	ask("helm -n ploceus-system test ploceus --filter name=builds-check\nkubectl -n ploceus-builds logs pod/builds-check\n", "test")
	// A helm that fails for one pod: the other runs all the same, both logs are asked for, and the first code that
	// isn't 0 ends the script.
	for _, c := range []struct{ network, builds, code int }{{3, 0, 3}, {0, 4, 4}, {3, 4, 3}} {
		write(t, filepath.Join(dir, "bin/docker"), fmt.Sprintf("#!/bin/sh\necho \"docker $*\" >> '%s/calls'\n"+
			"case \"$*\" in *name=network-check*) exit %d;; *name=builds-check*) exit %d;; esac\n", dir, c.network, c.builds))
		if err := os.Remove(filepath.Join(dir, "calls")); err != nil {
			t.Fatal(err)
		}
		out, err := run(dir, "local/chart.sh", "test")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != c.code {
			t.Errorf("test: %+v: %v %s", c, err, out)
		}
		asked := calls()
		for _, want := range []string{"--filter name=network-check\n", "--filter name=builds-check\n",
			"kubectl -n ploceus-system logs pod/network-check\n", "kubectl -n ploceus-builds logs pod/builds-check\n"} {
			if !strings.Contains(asked, want) {
				t.Errorf("test: %+v: no %q in\n%s", c, want, asked)
			}
		}
	}
}

// secrets are the password of the login that a checkout holds, and the login as it is sent.
func secrets(t *testing.T, dir string) (password, auth string) {
	t.Helper()
	var login struct {
		Auths map[string]struct{ Auth string }
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, ".state/registry.json"))), &login); err != nil {
		t.Fatal(err)
	}
	auth = login.Auths["registry.local:5000"].Auth
	raw, err := base64.StdEncoding.DecodeString(auth)
	user, password, _ := strings.Cut(string(raw), ":")
	if err != nil || user != "ploceus" || password == "" {
		t.Fatalf("%q %v", raw, err)
	}
	return password, auth
}

// Catches: a second run that stops halfway because somebody blocked the admin of the stand-in, and one that goes on
// after any other failure to name them.
func TestUpGoesOnWhenItsAdminIsBlocked(t *testing.T) {
	withStandIn(t)
	for said, goesOn := range map[string]bool{
		"error: alice is blocked since 2030-05-06T07:00:00Z; unblock first": true,
		"error: no rights": false,
	} {
		dir, calls := cluster(t)
		write(t, filepath.Join(dir, "ploceus"), "#!/bin/sh\necho \"ploceus $*\" >> '"+dir+"/calls'\n"+
			"case \"$*\" in 'people add'*) echo '"+said+"' >&2; exit 1;; esac\n")
		out, err := run(dir, "local/up.sh")
		if (err == nil) != goesOn || !strings.Contains(out, said) || strings.Contains(out, "going on: alice stays blocked") != goesOn ||
			strings.Contains(calls(), "apply -f local/login.yaml") != goesOn {
			t.Errorf("%s: %v\n%s", said, err, out)
		}
	}
}

// Catches: a cluster that goes on without images because the node doesn't hand over the login, or because the run
// stopped between the two; a registry that is left open for every other trouble of the node, or without TLS; and a
// message that says something else than how it is left.
func TestUpOpensTheRegistryAgain(t *testing.T) {
	const (
		refused = "*'crictl pull'*) [ ! -e $d/pushed ] || { echo 'unexpected status: 401 Unauthorized' >&2; exit 1; };;"
		busy    = "*'crictl pull'*) [ ! -e $d/pushed ] || { echo 'context deadline exceeded' >&2; exit 1; };;"
		isOpen  = ": the registry is open, without a login; run local/up.sh again"
	)
	for name, c := range map[string]struct {
		docker, said    string
		locked, staysSo bool // before the run, and after it
	}{
		"a node that doesn't take it":    {refused, "the running node doesn't take the login of the registry" + isOpen, false, false},
		"a registry that asked":          {refused, "the running node doesn't take the login of the registry" + isOpen, true, false},
		"another trouble, locked now":    {busy, "the node can't pull from the registry" + isOpen, false, false},
		"another trouble, locked before": {busy, "the node can't pull from the registry: the registry asks for a login; run local/up.sh again", true, true},
		"a registry that doesn't ask":    {"'cp '*/registry.login.yml' '*) exit;;", "the registry doesn't ask for the login and take it" + isOpen, false, false},
		"a registry that is silent":      {"*'curl -s -m 5'*) if [ -e $d/pushed ]; then cat >/dev/null; printf 000; exit; fi;;", "the registry doesn't ask for the login and take it: the registry doesn't answer, see docker logs ploceus-registry; run local/up.sh again", false, false},
		"a restart that fails":           {"'restart ploceus-registry') if [ -e $d/pushed ] && grep -q '^auth:' $r/config.yml; then exit 1; fi;;", "stopped before the node was seen to take the login" + isOpen, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			before(t, dir, c.docker)
			if c.locked {
				runs(t, dir)
			}
			out, err := run(dir, "local/up.sh")
			if err == nil || !strings.Contains(out, c.said) {
				t.Errorf("%v: %s", err, out)
			}
			if got := read(t, filepath.Join(dir, "registry/running.yml")); strings.Contains(got, "\nauth:\n") != c.staysSo || !strings.Contains(got, "\n  tls:\n") {
				t.Errorf("the registry:\n%s\n%s", got, calls())
			}
		})
	}
}

// Catches: a registry that is opened, or a run that ends, because one question got no answer.
func TestUpAsksAgainWithoutAnAnswer(t *testing.T) {
	for name, running := range map[string]bool{"a new registry": false, "one that asked": true} {
		dir, calls := cluster(t)
		if running {
			runs(t, dir)
		}
		// Every question to the registry gets no answer the first time.
		before(t, dir, "*'curl -s -m 5'*) if [ -e $d/missed ]; then rm $d/missed; else touch $d/missed; cat >/dev/null; printf 000; exit; fi;;")
		if out, err := run(dir, "local/up.sh"); err != nil {
			t.Errorf("%s: %v %s\n%s", name, err, out, calls())
		}
		if !strings.Contains(read(t, filepath.Join(dir, "registry/running.yml")), "\nauth:\n") {
			t.Errorf("%s: the registry is open:\n%s", name, calls())
		}
	}
}

// Catches: a second checkout that makes a login of its own, so that it can't push or the node can't pull, and a
// registry that keeps another password than that of the cluster.
func TestUpTakesTheLoginOfTheCluster(t *testing.T) {
	dir, calls := cluster(t)
	auth := base64.StdEncoding.EncodeToString([]byte("ploceus:of-the-cluster"))
	login := `{"auths":{"registry.local:5000":{"auth":"` + auth + `"}}}`
	write(t, filepath.Join(dir, "secret"), `{"data":{".dockerconfigjson":"`+base64.StdEncoding.EncodeToString([]byte(login))+`"}}`)
	runs(t, dir)
	write(t, filepath.Join(dir, ".state/registry.json"), `{"auths":{"registry.local:5000":{"auth":"b2xkOm9uZQ=="}}}`)
	write(t, filepath.Join(dir, "pw"), "another")
	if out, err := run(dir, "local/up.sh"); err != nil {
		t.Fatalf("%v: %s\n%s", err, out, calls())
	}
	if password, _ := secrets(t, dir); password != "of-the-cluster" || read(t, filepath.Join(dir, "pw")) != "of-the-cluster\n" {
		t.Errorf("%s, the registry takes %s", password, read(t, filepath.Join(dir, "pw")))
	}
	all := calls()
	if i, j := strings.Index(all, "/htpasswd ploceus-registry:"), strings.Index(all, "--metadata-file"); i < 0 || i > j {
		t.Errorf("builds before the registry takes the login:\n%s", all)
	}
}

// Catches: a push of the infra chart without the login, or with a folder that docker makes of a file that isn't there.
func TestTheInfraChartIsPushedWithTheLogin(t *testing.T) {
	dir, calls := checkout(t, map[string]string{"docker": ""})
	write(t, filepath.Join(dir, "local/publish-infra.sh"), read(t, "../local/publish-infra.sh"))
	push := func() string {
		was := len(calls())
		if out, err := run(dir, "local/publish-infra.sh", "demo", "1.0.0"); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return calls()[was:]
	}
	// Catches: a push that checks no certificate, or one with a folder that docker makes of an authority that isn't there.
	if out, err := run(dir, "local/publish-infra.sh", "demo", "1.0.0"); err == nil || !strings.Contains(out, "run local/up.sh") || calls() != "" {
		t.Errorf("without an authority: %v %q %s", err, out, calls())
	}
	write(t, filepath.Join(dir, ".state/registry-ca.pem"), ca)
	if got := push(); !strings.Contains(got, "/.state/registry-ca.pem:/registry-ca.pem:ro") || !strings.Contains(got, "--ca-file /registry-ca.pem") || strings.Contains(got, "plain-http") {
		t.Errorf("the authority: %s", got)
	} else if strings.Contains(got, "registry.json") || strings.Contains(got, "HELM_REGISTRY_CONFIG") {
		t.Errorf("without a login: %s", got)
	}
	write(t, filepath.Join(dir, ".state/registry.json"), "{}")
	if got := push(); !strings.Contains(got, "/.state/registry.json:/registry.json:ro -e HELM_REGISTRY_CONFIG=/registry.json alpine/k8s") {
		t.Errorf("with a login: %s", got)
	}

	// Catches: a push that the registry refuses and that ends without a word. The script of the container runs for real.
	src := folders(t, dir, "local/infra")
	write(t, filepath.Join(dir, "bin/helm"), "#!/bin/sh\ncase $1 in push) echo '401 Unauthorized' >&2; exit 1;; esac\n")
	write(t, filepath.Join(dir, "bin/docker"), "#!/bin/sh\nwhile [ \"$1\" != -euc ]; do shift; done\ns=$(echo \"$2\" | sed 's#/src#"+src+"#; s#/tmp/i#"+dir+"/copy#g')\nshift 2\nexec bash -euc \"$s\" \"$@\"\n")
	if out, err := run(dir, "local/publish-infra.sh", "demo", "1.0.0"); err == nil || !strings.Contains(out, "401 Unauthorized") {
		t.Errorf("%v: %q", err, out)
	}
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
			withStandIn(t)
			dir, calls := checkout(t, map[string]string{
				"openssl": openssl,
				"go":      "",
				"helm":    "",
				"sleep":   "",
				"curl":    "printf 200", // the address answers
				"docker": fakeLooks + `case "$*" in
*'cat /etc/rancher/k3s/k3s.yaml'*) echo 'server: https://127.0.0.1:6443';;
*--metadata-file*) for a in "$@"; do [ "$last" = --metadata-file ] && echo '{"containerimage.digest":"` + digest + `"}' > "$a"; last=$a; done;;
*' template ploceus '*) echo builder-part;;
*'curl -s -m 5'*) sent=$(cat); if [ -e "$0.locked" ] && [ -z "$sent" ]; then printf 401; else printf 200; fi;;
*' -i '*) cat >/dev/null;; # a fake that ends before up.sh has written stops it
'cp '*/registry.login.yml' '*) touch "$0.locked";;
esac`,
				"kubectl": fakeTraefik + `case "$*" in
*'get secret ploceus-login'*) ;;
*'get secret'*' -o json') echo '{}';;
*'apply -f -'|*'create -f -') cat >/dev/null;;
*'delete pod server-0'*--ignore-not-found*) ;;
*'delete pod server-0'*) echo 'Error from server (NotFound): pods "server-0" not found' >&2; exit 1;;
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
				"create -f -", // the client secret, before the server starts
				"delete secret -l owner=helm,name=ploceus,status in (pending-install,pending-upgrade,pending-rollback)",
				"create secret tls webhook-tls", // with its caBundle, so that a failed build leaves the old one
				" upgrade --install ploceus /chart --take-ownership",
				"ploceus people add alice --id 1001 --issuer http://login.ploceus.localhost:18088 --admin --yes",
				"apply -f local/login.yaml",
				"rollout restart deployment/login",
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
			// Before the address opens: with it, the server starts again to read its setting.
			before, _, _ := strings.Cut(all, "server check")
			if got := strings.Contains(before, "delete pod server-0"); got != c.deletes {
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

// Catches: a webhook that isn't asked about new pods or debug containers, that is asked about every change of a pod, or
// that doesn't see the containers that a webhook after it adds.
func TestTheWebhookIsAskedAboutPods(t *testing.T) {
	webhook := at(render(t)["MutatingWebhookConfiguration /ploceus"], "webhooks", 0)
	rules, _ := at(webhook, "rules").([]any)
	var pods []string
	for _, rule := range rules {
		if strings.Contains(text(t, at(rule, "resources")), "pods") {
			pods = append(pods, text(t, rule))
		}
	}
	want := []string{
		`{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE"],"resources":["pods"]}`,
		`{"apiGroups":[""],"apiVersions":["v1"],"operations":["UPDATE"],"resources":["pods/ephemeralcontainers"]}`,
	}
	if !slices.Equal(pods, want) || at(webhook, "reinvocationPolicy") != "IfNeeded" {
		t.Errorf("%v %v", pods, at(webhook, "reinvocationPolicy"))
	}
}

// Catches: a RUN step on the network of the pod of the builder, also by asking for it; and a builder that changes while
// its annotation stays the same, which the upgrade test takes for a mistake.
func TestARunStepHasANetworkOfItsOwn(t *testing.T) {
	const own = "--oci-worker-net=bridge"
	all := render(t)
	builder := at(all["StatefulSet ploceus-system/buildkit"], "spec", "template")
	args := text(t, at(builder, "spec", "containers", 0, "args"))
	config, _ := at(all["ConfigMap ploceus-system/buildkit"], "data", "buildkitd.toml").(string)
	if !strings.Contains(args, `"`+own+`"`) || strings.Count(args, "-net") != 1 {
		t.Errorf("args %s", args)
	}
	// Without an entitlement BuildKit refuses RUN --network=host.
	if said := args + config; strings.Contains(said, "entitlement") || strings.Contains(said, "network.host") {
		t.Errorf("%s", said)
	}
	authority, _ := at(all["ConfigMap ploceus-system/buildkit"], "data", "registry-ca.pem").(string)
	sum := func(network string) string {
		// The file of the settings ends with a newline that its hash doesn't have.
		return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSuffix(config, "\n")+authority+network)))
	}
	if got := at(builder, "metadata", "annotations", "ploceus.dev/settings"); got != sum(own) || got == sum("") {
		t.Errorf("annotation %v, want %s", got, sum(own))
	}
}

// Catches: a Job of the janitor that never ends and so keeps every next one from starting.
func TestTheJanitorHasADeadline(t *testing.T) {
	job := render(t)["CronJob ploceus-system/janitor"]
	if got := fmt.Sprint(at(job, "spec", "jobTemplate", "spec", "activeDeadlineSeconds")); got != "1800" {
		t.Error("the deadline is", got)
	}
}

// Catches: a janitor that may make or delete ConfigMaps in every environment. A claim needs no more than a patch.
func TestTheJanitorMayOnlyGetAndPatchTheRecordOfUse(t *testing.T) {
	var got []string
	for key, o := range render(t) {
		if !strings.HasSuffix(key, "/ploceus-janitor") || o["kind"] != "ClusterRole" {
			continue
		}
		for _, rule := range at(o, "rules").([]any) {
			if said := text(t, rule); strings.Contains(said, `"configmaps"`) || strings.Contains(said, `"*"`) {
				got = append(got, said)
			}
		}
	}
	want := `{"apiGroups":[""],"resourceNames":["ploceus-activity"],"resources":["configmaps"],"verbs":["get","patch"]}`
	if !slices.Equal(got, []string{want}) {
		t.Errorf("on ConfigMaps: %v", got)
	}
}

// Catches: a waker that may write an Ingress or a Service of an environment, or more of the door than it needs.
func TestTheWakerMayOnlyWriteTheDoor(t *testing.T) {
	all := render(t)
	var clusterRules []string
	for key, o := range all {
		if o["kind"] != "ClusterRole" || !strings.HasSuffix(key, "/ploceus-janitor") {
			continue
		}
		for _, rule := range at(o, "rules").([]any) {
			if said := text(t, rule); strings.Contains(said, `"ingresses"`) || strings.Contains(said, `"services"`) {
				clusterRules = append(clusterRules, said)
			}
		}
	}
	wantCluster := []string{
		`{"apiGroups":["networking.k8s.io"],"resources":["ingresses"],"verbs":["list"]}`,
		`{"apiGroups":[""],"resources":["services"],"verbs":["list"]}`,
	}
	if !slices.Equal(clusterRules, wantCluster) {
		t.Errorf("the ClusterRole: %v", clusterRules)
	}

	role := all["Role ploceus-system/door"]
	if role == nil {
		t.Fatal("no Role door")
	}
	var rules []string
	for _, rule := range at(role, "rules").([]any) {
		rules = append(rules, text(t, rule))
	}
	want := []string{
		`{"apiGroups":["networking.k8s.io"],"resources":["ingresses"],"verbs":["create"]}`,
		`{"apiGroups":["networking.k8s.io"],"resourceNames":["door"],"resources":["ingresses"],"verbs":["get","update","patch","delete"]}`,
		`{"apiGroups":[""],"resourceNames":["ploceus-door-hosts","ploceus-door-asks"],"resources":["configmaps"],"verbs":["get","patch"]}`,
	}
	if !slices.Equal(rules, want) {
		t.Errorf("the Role: %v", rules)
	}
	binding := all["RoleBinding ploceus-system/door"]
	if binding == nil || at(binding, "roleRef", "name") != "door" || at(binding, "subjects", 0, "name") != "janitor" || at(binding, "subjects", 0, "namespace") != "ploceus-system" {
		t.Errorf("the binding: %v", binding)
	}
	for _, name := range []string{visit.HostsMap, visit.AsksMap} {
		cm := all["ConfigMap ploceus-system/"+name]
		if cm == nil {
			t.Errorf("no ConfigMap %s", name)
			continue
		}
		if data, there := cm["data"].(map[string]any); there && len(data) > 0 {
			t.Errorf("ConfigMap %s has data", name)
		}
	}
}

// Catches: a door that is on without the setting, or one that is left off with it.
func TestTheDoorIsThereOnlyWhenAsked(t *testing.T) {
	// The local settings switch the door on. Without that line the chart's own default decides, which is off.
	unasked := values(t, strings.Replace(read(t, local), "wake: {onVisit: true}", "", 1))
	off := renderFrom(t, unasked)
	if off["ServiceAccount ploceus-system/door"] == nil || off["Role ploceus-system/door-page"] == nil || off["RoleBinding ploceus-system/door-page"] == nil {
		t.Error("the account of the door, or its Role, is not there without the setting")
	}
	for _, key := range []string{"Deployment ploceus-system/door", "Service ploceus-system/door", "NetworkPolicy ploceus-system/door"} {
		if off[key] != nil {
			t.Errorf("%s is there without the setting", key)
		}
	}
	if got := text(t, off["Deployment ploceus-system/waker"]); strings.Contains(got, "PLOCEUS_DOOR") {
		t.Errorf("the waker gets PLOCEUS_DOOR without the setting: %s", got)
	}

	on := renderFrom(t, unasked, "--set", "wake.onVisit=true")
	for _, key := range []string{"Deployment ploceus-system/door", "Service ploceus-system/door", "NetworkPolicy ploceus-system/door"} {
		if on[key] == nil {
			t.Errorf("no %s with the setting", key)
		}
	}
	if got := text(t, on["Deployment ploceus-system/waker"]); !strings.Contains(got, `{"name":"PLOCEUS_DOOR","value":"on"}`) {
		t.Errorf("the waker doesn't get PLOCEUS_DOOR: %s", got)
	}
}

// Catches: a Service of the door whose name or port differs from what DoorRules writes, and a pod that is not the one
// that answers the door.
func TestTheDoorServiceIsWhatTheRulesName(t *testing.T) {
	all := render(t)
	rules := visit.DoorRules([]string{"service.example"})
	if len(rules) != 1 || rules[0].HTTP == nil || len(rules[0].HTTP.Paths) != 1 || rules[0].HTTP.Paths[0].Backend.Service == nil {
		t.Fatalf("the rules: %v", rules)
	}
	backend := rules[0].HTTP.Paths[0].Backend.Service
	if backend.Port == nil {
		t.Fatal("the rules name no port")
	}
	service := all["Service ploceus-system/"+backend.Name]
	if service == nil {
		t.Fatalf("no Service %s", backend.Name)
	}
	if got := at(service, "spec", "ports", 0, "port"); got != float64(backend.Port.Number) {
		t.Errorf("the Service port is %v, the rules say %d", got, backend.Port.Number)
	}
	deployment := all["Deployment ploceus-system/"+backend.Name]
	if deployment == nil {
		t.Fatalf("no Deployment %s", backend.Name)
	}
	if got := at(deployment, "spec", "replicas"); got != float64(1) {
		t.Errorf("the Deployment has %v replicas", got)
	}
	if got := text(t, at(deployment, "spec", "template", "spec", "containers", 0, "args")); got != `["door"]` {
		t.Errorf("the args are %s", got)
	}
	if got := at(deployment, "spec", "template", "spec", "containers", 0, "readinessProbe", "httpGet", "port"); got != float64(backend.Port.Number) {
		t.Errorf("the readiness probe is on %v", got)
	}
	if got := at(deployment, "spec", "template", "spec", "containers", 0, "readinessProbe", "httpGet", "path"); got != "/healthz" {
		t.Errorf("the readiness probe asks %v", got)
	}
	if got := text(t, at(deployment, "spec", "template", "spec", "containers", 0, "env")); !strings.Contains(got, `{"name":"HOME","value":"/tmp"}`) {
		t.Errorf("the container has no HOME=/tmp: %s", got)
	}
	pod := at(deployment, "spec", "template", "spec")
	if at(pod, "securityContext", "runAsNonRoot") != true || at(pod, "securityContext", "runAsUser") != float64(65534) ||
		at(pod, "securityContext", "seccompProfile", "type") != "RuntimeDefault" ||
		at(pod, "containers", 0, "securityContext", "allowPrivilegeEscalation") != false ||
		at(pod, "containers", 0, "securityContext", "readOnlyRootFilesystem") != true ||
		text(t, at(pod, "containers", 0, "securityContext", "capabilities", "drop")) != `["ALL"]` {
		t.Errorf("the pod's security: %s", text(t, pod))
	}
}

// Catches: a door that everybody reaches, or one that the chart opens without saying where the ingress controller is.
func TestOnlyTheIngressControllerReachesTheDoor(t *testing.T) {
	want := `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"door","namespace":"ploceus-system"},"spec":{"ingress":[{"from":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"kube-system"}},"podSelector":{"matchLabels":{"app.kubernetes.io/name":"traefik"}}}],"ports":[{"port":8080}]}],"podSelector":{"matchLabels":{"app":"door"}},"policyTypes":["Ingress"]}}`
	if got := text(t, render(t)["NetworkPolicy ploceus-system/door"]); got != want {
		t.Errorf("the policy:\n%s\nwant\n%s", got, want)
	}
	for name, c := range map[string]struct {
		flags []string
		named string
	}{
		"no ingress controller": {[]string{"--set", "ingress=null"}, `ingress[./]namespace`},
		"no namespace":          {[]string{"--set", "ingress.namespace="}, `(?s)ingress.*namespace`},
		"no labels":             {[]string{"--set", "ingress.labels=null"}, `(?s)ingress.*labels`},
	} {
		out, err := helm(t, append([]string{"--set", "wake.onVisit=true"}, c.flags...)...)
		if err == nil || !regexp.MustCompile(c.named).MatchString(out) {
			t.Errorf("%s: %v: %.600s", name, err, out)
		}
	}
}

// Catches: a Role for the account door with a right that the page does not need.
func TestTheDoorAccountHasOnlyThePage(t *testing.T) {
	all := render(t)
	var bindings []string
	for key, o := range all {
		if o["kind"] != "RoleBinding" && o["kind"] != "ClusterRoleBinding" {
			continue
		}
		for _, subject := range at(o, "subjects").([]any) {
			if at(subject, "kind") == "ServiceAccount" && at(subject, "name") == "door" && at(subject, "namespace") == "ploceus-system" {
				bindings = append(bindings, key+" -> "+fmt.Sprint(at(o, "roleRef", "kind"))+" "+fmt.Sprint(at(o, "roleRef", "name")))
			}
		}
	}
	slices.Sort(bindings)
	if !slices.Equal(bindings, []string{"RoleBinding ploceus-system/door-page -> Role door-page"}) {
		t.Errorf("the account door is bound by %v", bindings)
	}
	role := all["Role ploceus-system/door-page"]
	if role == nil {
		t.Fatal("no Role door-page")
	}
	var rules []string
	for _, rule := range at(role, "rules").([]any) {
		rules = append(rules, text(t, rule))
	}
	want := []string{
		`{"apiGroups":[""],"resourceNames":["ploceus-door-hosts"],"resources":["configmaps"],"verbs":["get"]}`,
		`{"apiGroups":[""],"resourceNames":["ploceus-door-asks"],"resources":["configmaps"],"verbs":["get","patch"]}`,
	}
	if !slices.Equal(rules, want) {
		t.Errorf("the rules: %v", rules)
	}
}

// Catches: a setting that doesn't reach the server, a default that is another one, and a value that the chart takes
// although it lets in an environment or a whole namespace, or adds YAML.
func TestTheIngressControllerArrives(t *testing.T) {
	setting := func(flags ...string) any {
		return at(render(t, flags...)["ConfigMap ploceus-system/server-deploys"], "data", ingresscontroller.Setting)
	}
	for name, c := range map[string]struct {
		flags []string
		want  any
	}{
		"default":    {nil, `{"labels":{"app.kubernetes.io/name":"traefik"},"namespace":"kube-system"}`},
		"taken away": {[]string{"--set", "ingress=null", "--set", "wake.onVisit=false"}, nil},
		"elsewhere": {[]string{"--set", `ingress.namespace=gateway,ingress.labels.app=door,ingress.labels.app\.kubernetes\.io/name=null`},
			`{"labels":{"app":"door"},"namespace":"gateway"}`},
		"added": {[]string{"--set", "ingress.labels.app=door"}, `{"labels":{"app":"door","app.kubernetes.io/name":"traefik"},"namespace":"kube-system"}`},
	} {
		got := setting(c.flags...)
		if got != c.want {
			t.Errorf("%s: %v", name, got)
		}
		if given, _ := got.(string); given != "" {
			if _, err := ingresscontroller.Parse(given); err != nil {
				t.Errorf("%s: the server refuses it: %v", name, err)
			}
		}
	}
	for name, flags := range map[string][]string{
		"the shared infra":          {"--set", "ingress.namespace=ploceus-shared"},
		"the server":                {"--set", "ingress.namespace=ploceus-system"},
		"no namespace":              {"--set", "ingress.namespace="},
		"no name of a namespace":    {"--set", "ingress.namespace=Gate_way"},
		"no namespace at all":       {"--set", "ingress.namespace=null"},
		"no labels":                 {"--set", "ingress.labels=null"},
		"the only label taken":      {"--set", `ingress.labels.app\.kubernetes\.io/name=null`},
		"a value that adds YAML":    {"--set-json", `ingress.labels={"app":"a\"\n}"}`},
		"a value that is a number":  {"--set", "ingress.labels.app=1"},
		"a key with a space":        {"--set-json", `ingress.labels={"a b":"c"}`},
		"another field":             {"--set", "ingress.name=x"},
		"a prefix that is too long": {"--set-json", `ingress.labels={"` + strings.Repeat("a.", 127) + `a/b":"d"}`},
	} {
		if out, err := helm(t, flags...); err == nil || !strings.Contains(out, "ingress") {
			t.Errorf("%s passes: %v %s", name, err, out)
		}
	}
}

// page renders the chart with the address of the page, closed and then open, and gives what only the open one has.
func page(t *testing.T, address string, flags ...string) (closed, added map[string]object) {
	t.Helper()
	flags = append([]string{"--set", "login.clientID=app", "--set", "login.address=" + address}, flags...)
	closed, added = render(t, flags...), render(t, append(flags, "--set", "page.open=true")...)
	for key, o := range closed {
		if !reflect.DeepEqual(added[key], o) {
			t.Errorf("page.open changes %s", key)
		}
		delete(added, key)
	}
	return closed, added
}

// fromPage counts the objects that templates/page.yaml renders, whatever another file renders too.
func fromPage(t *testing.T, flags ...string) int {
	t.Helper()
	out, err := helm(t, flags...)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.Count(out, "# Source: ploceus/templates/page.yaml\n")
}

// Catches: an object of the file of the page that is there while the page is closed, or one more than the two.
func TestTheFileOfThePageRendersNothingElse(t *testing.T) {
	flags := []string{"--set", "login.clientID=app", "--set", "login.address=https://ploceus.example.test"}
	if n := fromPage(t, flags...); n != 0 {
		t.Error("closed:", n)
	}
	if n := fromPage(t, append(flags, "--set", "page.open=true")...); n != 2 {
		t.Error("open:", n)
	}
}

// Catches: a guide that opens the page without the check before it.
func TestTheGuideChecksBeforeItOpensThePage(t *testing.T) {
	_, section, found := strings.Cut(read(t, "../docs/guide.md"), "\n## Open the server for a team\n")
	section, _, _ = strings.Cut(section, "\n## ")
	// Each step is a paragraph of its own, or it renders inside the one before.
	check := strings.Index(section, "\n\n**4. The check**")
	command := strings.Index(section, "\nploceus server check https://")
	open := strings.Index(section, "\npage: {open: true}\n")
	if !found || check < 0 || command < check || open < command {
		t.Error("the check, its command and the opening:", check, command, open)
	}
}

// Catches: a way into the server that nobody asked for.
func TestThePageIsClosedByDefault(t *testing.T) {
	for name, flags := range map[string][]string{
		"the default":   nil,
		"an https page": {"--set", "login.clientID=app", "--set", "login.address=https://ploceus.example.test"},
		"no setting":    {"--set", "page=null"},
	} {
		for key, o := range render(t, flags...) {
			if strings.HasPrefix(key, "Ingress ") {
				t.Errorf("%s: %s", name, key)
			}
			selector := text(t, at(o, "spec", "podSelector"))
			if strings.HasPrefix(key, "NetworkPolicy ploceus-system/") && key != "NetworkPolicy ploceus-system/server" &&
				(selector == "{}" || strings.Contains(selector, `"app":"server"`)) {
				t.Errorf("%s: %s", name, key)
			}
		}
		if got := text(t, at(render(t, flags...)["NetworkPolicy ploceus-system/server"], "spec", "ingress")); got != "null" {
			t.Errorf("%s: the server lets in %s", name, got)
		}
	}
}

// Catches: a policy that lets in more than the ingress controller, http, another host, path or Service, no TLS, a host
// other than the one that the chart keeps environments from, and one object more.
func TestAnOpenPage(t *testing.T) {
	const (
		policy  = "NetworkPolicy ploceus-system/address"
		ingress = "Ingress ploceus-system/server"
	)
	in := func(namespace, labels string) string {
		return `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"address","namespace":"ploceus-system"},"spec":{"ingress":[{"from":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"` +
			namespace + `"}},"podSelector":{"matchLabels":` + labels + `}}],"ports":[{"port":8080}]}],"podSelector":{"matchLabels":{"app":"server"}},"policyTypes":["Ingress"]}}`
	}
	to := func(host, secret string) string {
		return `{"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":{"annotations":{"traefik.ingress.kubernetes.io/router.entrypoints":"websecure"},"name":"server","namespace":"ploceus-system"},"spec":{"rules":[{"host":"` +
			host + `","http":{"paths":[{"backend":{"service":{"name":"server","port":{"number":8080}}},"path":"/","pathType":"Prefix"}]}}],"tls":[{"hosts":["` +
			host + `"],"secretName":"` + secret + `"}]}}`
	}
	for name, c := range map[string]struct {
		address         string
		flags           []string
		policy, ingress string
	}{
		"the default": {"https://ploceus.example.test", nil,
			in("kube-system", `{"app.kubernetes.io/name":"traefik"}`), to("ploceus.example.test", "ploceus-tls")},
		"other settings": {"https://Ploceus.Example.Test.:8443/",
			[]string{"--set-string", "page.tls=123", "--set", `ingress.namespace=gateway,ingress.labels.app=door,ingress.labels.tier=edge,ingress.labels.app\.kubernetes\.io/name=null`},
			in("gateway", `{"app":"door","tier":"edge"}`), to("ploceus.example.test", "123")},
	} {
		_, added := page(t, c.address, c.flags...)
		if len(added) != 2 {
			t.Errorf("%s: %d objects: %s", name, len(added), text(t, added))
		}
		for key, want := range map[string]string{policy: c.policy, ingress: c.ingress} {
			if got := text(t, added[key]); got != want {
				t.Errorf("%s: %s", name, got)
			}
		}
	}
}

// Catches: a page opened with a setting that makes no safe address, or a message that doesn't name what to change.
func TestAPageIsNotOpened(t *testing.T) {
	const address = "https://ploceus.example.test"
	render(t, "--set", "page.open=true", "--set", "login.address="+address) // else every case could fail for another reason
	for name, c := range map[string]struct {
		address string
		flags   []string
		named   string
	}{
		"no address":            {"", nil, `login[./]address`},
		"no settings of login":  {"", []string{"--set", "login=null"}, `page\.open: login\.address`},
		"over http":             {"http://ploceus.example.test", nil, `login\.address`},
		"an IPv4 address":       {"https://10.0.0.1", nil, `login\.address`},
		"an IPv4 address short": {"https://10.1:8443", nil, `login\.address`},
		"an IPv4 address hex":   {"https://0x0a000001", nil, `login\.address`},
		"an IPv6 address":       {"https://[2001:db8::1]", nil, `login\.address`},
		"the IPv6 loopback":     {"https://[::1]", nil, `login\.address`},
		// Another domain: below ploceus.localhost, config.yaml refuses the name itself.
		"localhost":             {"https://localhost", []string{"--set", "domain=example.test"}, `page\.open: login\.address`},
		"localhost otherwise":   {"https://LocalHost.:8443", []string{"--set", "domain=example.test"}, `page\.open: login\.address`},
		"no host, only a port":  {"https://:8443", nil, `login\.address`},
		"no host, only a dot":   {"https://.", nil, `login\.address`},
		"every name of a host":  {"https://*.example.test", nil, `login\.address`},
		"no pod network":        {address, []string{"--set", "network.pods=null"}, `network\.pods`},
		"no ingress controller": {address, []string{"--set", "ingress=null"}, `ingress\.namespace`},
		"a wrong Secret name":   {address, []string{"--set", "page.tls=Page_TLS"}, `page[./]tls`},
		"no Secret name":        {address, []string{"--set", "page.tls="}, `page[./]tls`},
		"the name taken away":   {address, []string{"--set", "page.tls=null"}, `\btls\b`},
		"a word for open":       {address, []string{"--set-string", "page.open=false"}, `page[./]open`},
		"an unknown setting":    {address, []string{"--set", "page.host=x"}, `page\b.*\bhost\b`},
	} {
		out, err := helm(t, append([]string{"--set", "page.open=true", "--set", "login.address=" + c.address}, c.flags...)...)
		if err == nil || !regexp.MustCompile(c.named).MatchString(out) {
			t.Errorf("%s: %v: %.600s", name, err, out)
		}
	}
}
