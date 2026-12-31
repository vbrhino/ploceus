package secrets

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

const namespace = "get namespace ploceus-system"

// cluster is a kubectl that answers the reads it is given and takes what is made. It keeps what comes on its stdin in a
// folder of its own, apart from that of ploceus.
type cluster struct {
	t           *testing.T
	home, taken string
	calls       func() string
}

func fake(t *testing.T, answers, refusals map[string]string) cluster {
	t.Helper()
	c := cluster{t: t, taken: t.TempDir()}
	kubetest.Kubectl(t, "false")
	c.home = os.Getenv("PLOCEUS_HOME")
	script := `#!/bin/sh
d="` + c.taken + `"; echo "$*" >> "$d/calls"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1; exit;;
  *"create -f -"*)
    cat > "$d/input"
    name=$(sed 's/.*"name":"\([^"]*\)".*/\1/' "$d/input")
    cp "$d/input" "$d/made-$name"
    if [ -f "$d/fail-$name" ]; then
      cat "$d/fail-$name" >&2; echo >&2
      if [ -f "$d/echo" ]; then
        # The keys first, decoded and as sent: what comes late in a long error is cut off anyway.
        tr ',{}' '\n\n\n' < "$d/input" | sed -n 's/^"[a-z.]*key[a-z.]*":"\(.*\)"$/\1/p' | while read -r v; do
          echo "$v" | base64 -d >&2; echo "was $v" >&2
        done
        cat "$d/input" >&2; echo >&2
      fi
      exit 1
    fi
    if [ -f "$d/no-version" ]; then printf 'uid-%s' "$name"; else printf 'uid-%s rv-%s' "$name" "$name"; fi; exit;;
  *"delete --raw"*)
    cat > "$d/deleted"
    if [ -f "$d/fail-delete" ]; then cat "$d/fail-delete" >&2; exit 1; fi
    exit;;
  *"get -o json secret"*|*"get secret"*"-o json"*|*"get secret"*"-o yaml"*) echo ` + mark + `; exit;;
esac
s="$*"; case "$s" in *" --ignore-not-found"*) s=${s%% --ignore-not-found*};; esac
f="$d/$(printf %s "$s" | tr -c 'A-Za-z0-9.' _)"
if [ -f "$f.refused" ]; then cat "$f.refused" >&2; exit 1; fi
if [ -f "$f" ]; then cat "$f"; fi
`
	if err := os.WriteFile(filepath.Join(c.home, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for call, answer := range answers {
		c.put(file(call), answer)
	}
	for call, refusal := range refusals {
		c.put(file(call)+".refused", refusal)
	}
	c.calls = func() string { b, _ := os.ReadFile(filepath.Join(c.taken, "calls")); return string(b) }
	return c
}

func (c cluster) put(name, text string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.taken, name), []byte(text), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c cluster) run(yes bool) (stdout, said string, err error) {
	var out, errs strings.Builder
	err = Make(&out, &errs, yes)
	return out.String(), errs.String(), err
}

// writes are the calls that change something.
func (c cluster) writes() (writes []string) {
	for _, call := range strings.Split(c.calls(), "\n") {
		for _, verb := range []string{"create", "apply", "patch", "replace", "delete", "edit", "label", "annotate"} {
			if slices.Contains(strings.Fields(call), verb) {
				writes = append(writes, call)
				break
			}
		}
	}
	return writes
}

type manifest struct {
	Kind, Type string
	Metadata   struct{ Name, Namespace string }
	Data       map[string][]byte
}

func (c cluster) made(name string) manifest {
	c.t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.taken, "made-"+name))
	if err != nil {
		c.t.Fatal(err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		c.t.Fatal(err)
	}
	return m
}

// installedWithout is an installed chart without these Secrets.
func installedWithout(gone ...string) map[string]string {
	answers := whole()
	for _, call := range gone {
		delete(answers, call)
	}
	return answers
}

const (
	makeWebhook = "-n ploceus-system create -f - -o jsonpath={.metadata.uid} {.metadata.resourceVersion}"
	makeBuilds  = "-n ploceus-builds create -f - -o jsonpath={.metadata.uid} {.metadata.resourceVersion}"
)

// Catches: anything made, or a YAML for values that no certificate backs, without --yes.
func TestNothingIsMadeWithoutYes(t *testing.T) {
	for name, answers := range map[string]map[string]string{
		"before the chart": {},
		"after it":         installedWithout(hookTLS, builderTLS, client),
	} {
		t.Run(name, func(t *testing.T) {
			c := fake(t, answers, nil)
			stdout, said, err := c.run(false)
			if err != nil || stdout != "" || len(c.writes()) != 0 {
				t.Errorf("%v, stdout %q, writes %q", err, stdout, c.writes())
			}
			for _, want := range []string{"would be made", "nothing was changed"} {
				if !strings.Contains(said, want) {
					t.Errorf("said %q, want %q", said, want)
				}
			}
		})
	}
}

// Catches: before the chart, the builder's pair made in a namespace that isn't there, the namespace not made, or made
// when it is there.
func TestBeforeTheChart(t *testing.T) {
	for name, c := range map[string]struct {
		answers map[string]string
		writes  []string
	}{
		"no namespace": {map[string]string{}, []string{"create -f - -o jsonpath={.metadata.uid} {.metadata.resourceVersion}", makeWebhook}},
		"a namespace":  {map[string]string{namespace: "namespace/ploceus-system\n"}, []string{makeWebhook}},
	} {
		t.Run(name, func(t *testing.T) {
			k := fake(t, c.answers, nil)
			_, said, err := k.run(true)
			if err != nil || !slices.Equal(k.writes(), c.writes) {
				t.Errorf("%v, writes %q", err, k.writes())
			}
			if len(c.writes) == 2 && k.made("ploceus-system").Kind != "Namespace" {
				t.Errorf("%+v is no namespace", k.made("ploceus-system"))
			}
			for _, want := range []string{"the names are its defaults", "run this again after it"} {
				if !strings.Contains(said, want) {
					t.Errorf("said %q, want %q", said, want)
				}
			}
			if strings.Contains(said, "until then no pod") {
				t.Error("told of an upgrade without a chart:", said)
			}
		})
	}
}

// Catches: a Secret that is there written over, made again, or changed by another verb than create.
func TestASecretIsNeverReplaced(t *testing.T) {
	t.Run("all there", func(t *testing.T) {
		c := fake(t, whole(), nil)
		stdout, said, err := c.run(true)
		if err != nil || stdout != "" || len(c.writes()) != 0 {
			t.Errorf("%v %q %q %s", err, stdout, c.writes(), said)
		}
	})
	t.Run("there and unfit", func(t *testing.T) {
		answers := whole()
		answers[hookTLS] = given("kubernetes.io/tls", "+tls.crt")
		c := fake(t, answers, nil)
		stdout, said, err := c.run(true)
		failed(t, err, "not every Secret")
		if stdout != "" || len(c.writes()) != 0 || !strings.Contains(said, "Secret ploceus-system/webhook-tls: it has no tls.key; it is never replaced: delete it") {
			t.Errorf("%q %q %s", stdout, c.writes(), said)
		}
	})
	t.Run("it came meanwhile", func(t *testing.T) {
		c := fake(t, installedWithout(hookTLS), nil)
		c.put("fail-webhook-tls", `Error from server (AlreadyExists): secrets "webhook-tls" already exists`)
		stdout, _, err := c.run(true)
		failed(t, err, "couldn't make Secret ploceus-system/webhook-tls: kubectl create: Error from server (AlreadyExists)")
		if stdout != "" || !slices.Equal(c.writes(), []string{makeWebhook}) {
			t.Errorf("%q %q", stdout, c.writes())
		}
	})
}

// Catches: one of the builder's set made beside one of an authority that is gone, or beside an unfit one.
func TestHalfASetOfTheBuilder(t *testing.T) {
	for name, c := range map[string]struct {
		gone, there, absent string
	}{
		"the builder's is there": {client, "ploceus-system/buildkit-tls", "ploceus-builds/builder-client"},
		"the client's is there":  {builderTLS, "ploceus-builds/builder-client", "ploceus-system/buildkit-tls"},
	} {
		t.Run(name, func(t *testing.T) {
			k := fake(t, installedWithout(c.gone), nil)
			_, said, err := k.run(true)
			failed(t, err, "not every Secret")
			want := "Secret " + c.there + " is there and " + c.absent + " isn't: nothing is made, as the authority of the one is gone: delete " + c.there + " and run this again, which makes both"
			if len(k.writes()) != 0 || !strings.Contains(said, want) {
				t.Errorf("%q %s", k.writes(), said)
			}
		})
	}
	t.Run("both, one unfit", func(t *testing.T) {
		answers := whole()
		answers[client] = given("Opaque", "+ca.pem")
		k := fake(t, answers, nil)
		_, said, err := k.run(true)
		failed(t, err, "not every Secret")
		if len(k.writes()) != 0 || !strings.Contains(said, "builder-client: it has no cert.pem") || !strings.Contains(said, "delete both, then run this again") {
			t.Errorf("%q %s", k.writes(), said)
		}
	})
}

// Catches: half a set left behind, another Secret of that name deleted than the one this run made, or one that somebody
// wrote to since.
func TestTheFirstIsTakenBack(t *testing.T) {
	const refused = "Error from server (Forbidden): no"
	for name, c := range map[string]struct {
		deletes bool
		want    string
	}{
		"deleted":     {true, "Secret ploceus-builds/builder-client, which was made before it, is deleted again"},
		"not deleted": {false, "Secret ploceus-builds/builder-client was made and is left, as it couldn't be deleted"},
	} {
		t.Run(name, func(t *testing.T) {
			k := fake(t, installedWithout(builderTLS, client), nil)
			k.put("fail-buildkit-tls", refused)
			if !c.deletes {
				k.put("fail-delete", "Error from server (Conflict): changed")
			}
			_, said, err := k.run(true)
			failed(t, err, "couldn't make Secret ploceus-system/buildkit-tls")
			failed(t, err, c.want)
			// What is left may hold the values of somebody else by now, so the next run judges it.
			if !c.deletes {
				failed(t, err, "run this again, which says what to do")
				if strings.Contains(err.Error(), "delete it") {
					t.Error("told to delete it:", err)
				}
			}
			want := []string{makeBuilds, makeWebhook, "delete --raw /api/v1/namespaces/ploceus-builds/secrets/builder-client -f -"}
			if !slices.Equal(k.writes(), want) {
				t.Errorf("writes %q %s", k.writes(), said)
			}
			var options struct {
				Preconditions struct{ UID, ResourceVersion string }
			}
			raw, err := os.ReadFile(filepath.Join(k.taken, "deleted"))
			if err != nil || json.Unmarshal(raw, &options) != nil || options.Preconditions.UID != "uid-builder-client" || options.Preconditions.ResourceVersion != "rv-builder-client" {
				t.Errorf("%v: deleted with %s", err, raw)
			}
		})
	}
}

// Catches: a Secret deleted of which kubectl didn't say which version was made.
func TestNothingIsDeletedWithoutItsVersion(t *testing.T) {
	c := fake(t, installedWithout(builderTLS, client), nil)
	c.put("fail-buildkit-tls", "Error from server (Forbidden): no")
	c.put("no-version", "")
	_, _, err := c.run(true)
	failed(t, err, "Secret ploceus-builds/builder-client was made and is left")
	if !slices.Equal(c.writes(), []string{makeBuilds, makeWebhook}) {
		t.Error(c.writes())
	}
}

// Catches: a run that stopped after the Secret of the webhook arrived, and nothing that points to its authority: not at
// the error of the create, and not at the next run, before the chart or after it.
func TestTheAuthorityCanBeReadBack(t *testing.T) {
	const readBack = `kubectl -n ploceus-system get secret webhook-tls -o jsonpath='{.data.tls\.crt}' | base64 -d`
	for name, answers := range map[string]map[string]string{"after the chart": whole(), "before it": {hookTLS: whole()[hookTLS]}} {
		t.Run(name, func(t *testing.T) {
			_, said, err := fake(t, answers, nil).run(true)
			if err != nil || !strings.Contains(said, "certificates.webhook.ca") || !strings.Contains(said, readBack) {
				t.Error(err, said)
			}
		})
	}
	t.Run("the answer is lost", func(t *testing.T) {
		c := fake(t, installedWithout(hookTLS), nil)
		c.put("fail-webhook-tls", "Unable to connect to the server: EOF")
		_, _, err := c.run(true)
		failed(t, err, "it may have arrived all the same")
		failed(t, err, readBack)
	})
}

// secretsOf are all that would show a key: the text of its PEM, and as it goes into a manifest.
func secretsOf(t *testing.T, m manifest) (pieces []string) {
	t.Helper()
	for key, value := range m.Data {
		if !strings.Contains(key, "key") {
			continue
		}
		pieces = append(pieces, base64.StdEncoding.EncodeToString(value)[:40])
		block, _ := pem.Decode(value)
		if block == nil {
			t.Fatal("no PEM in", key)
		}
		pieces = append(pieces, strings.Split(string(value), "\n")[1])
	}
	if len(pieces) == 0 {
		t.Fatal("no key in", m.Metadata.Name)
	}
	return pieces
}

// Catches: a key in an argument, in what is printed, in an error, also one of a kubectl that repeats its input, or in a
// file of the folder of ploceus.
func TestAKeyIsSeenNowhere(t *testing.T) {
	for _, fail := range []string{"", "webhook-tls", "builder-client", "buildkit-tls"} {
		t.Run("fails "+fail, func(t *testing.T) {
			c := fake(t, installedWithout(hookTLS, builderTLS, client), nil)
			if fail != "" {
				c.put("fail-"+fail, "error: could not take it")
				c.put("echo", "")
			}
			stdout, said, err := c.run(true)
			seen := stdout + said + c.calls()
			if (err != nil) != (fail != "") {
				t.Fatal(err)
			}
			if err != nil {
				seen += err.Error()
				if !strings.Contains(err.Error(), "could not take it") {
					t.Error("what kubectl said is gone:", err)
				}
			}
			if err := filepath.WalkDir(c.home, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				raw, err := os.ReadFile(path)
				seen += string(raw)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			made, _ := filepath.Glob(filepath.Join(c.taken, "made-*"))
			if len(made) == 0 {
				t.Fatal("nothing was made")
			}
			pieces := []string{"PRIVATE KEY"}
			for _, f := range made {
				pieces = append(pieces, secretsOf(t, c.made(strings.TrimPrefix(filepath.Base(f), "made-")))...)
			}
			for _, piece := range pieces {
				if strings.Contains(seen, piece) {
					t.Fatalf("%q is seen in:\n%s", piece, seen)
				}
			}
		})
	}
}

func certificate(t *testing.T, raw []byte) *x509.Certificate {
	t.Helper()
	block, rest := pem.Decode(raw)
	if block == nil || len(rest) != 0 {
		t.Fatalf("not one PEM block: %q", raw)
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func pair(t *testing.T, m manifest, cert, key string) tls.Certificate {
	t.Helper()
	p, err := tls.X509KeyPair(m.Data[cert], m.Data[key])
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func pool(t *testing.T, raw []byte) *x509.CertPool {
	t.Helper()
	p := x509.NewCertPool()
	p.AddCert(certificate(t, raw))
	return p
}

// ask is one request to a TLS server, by the name that the certificate has to be for.
func ask(t *testing.T, s *httptest.Server, c *tls.Config) error {
	t.Helper()
	transport := &http.Transport{TLSClientConfig: c}
	defer transport.CloseIdleConnections()
	res, err := (&http.Client{Transport: transport, Timeout: time.Minute}).Get(s.URL)
	if err == nil {
		res.Body.Close()
	}
	return err
}

func serve(t *testing.T, c *tls.Config) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	s.TLS = c
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// Catches: a builder that refuses the deploys, by the name that they ask or by 127.0.0.1, and one that takes its own
// certificate from who connects.
func TestTheBuilderTakesItsClient(t *testing.T) {
	c := fake(t, installedWithout(builderTLS, client), nil)
	if _, _, err := c.run(true); err != nil {
		t.Fatal(err)
	}
	builderSecret, clientSecret := c.made("buildkit-tls"), c.made("builder-client")
	for _, m := range []manifest{builderSecret, clientSecret} {
		if m.Kind != "Secret" || m.Type != "Opaque" || len(m.Data) != 3 {
			t.Errorf("%+v", m)
		}
	}
	at, err := url.Parse(jobs.BuilderAddress)
	if err != nil {
		t.Fatal(err)
	}
	server := pair(t, builderSecret, "cert.pem", "key.pem")
	s := serve(t, &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool(t, builderSecret.Data["ca.pem"])})
	roots := pool(t, clientSecret.Data["ca.pem"])
	for _, name := range []string{at.Hostname(), "127.0.0.1"} {
		if err := ask(t, s, &tls.Config{RootCAs: roots, ServerName: name, Certificates: []tls.Certificate{pair(t, clientSecret, "cert.pem", "key.pem")}}); err != nil {
			t.Errorf("by %s: %v", name, err)
		}
	}
	if err := ask(t, s, &tls.Config{RootCAs: roots, ServerName: at.Hostname(), Certificates: []tls.Certificate{server}}); err == nil {
		t.Error("the builder takes its own certificate from who connects")
	}
	clientAsServer := serve(t, &tls.Config{Certificates: []tls.Certificate{pair(t, clientSecret, "cert.pem", "key.pem")}})
	if err := ask(t, clientAsServer, &tls.Config{RootCAs: roots, ServerName: at.Hostname()}); err == nil {
		t.Error("the certificate of the client passes as that of a builder")
	}
}

// Catches: certificates that end soon, or aren't of the kind that is promised.
func TestTheCertificates(t *testing.T) {
	c := fake(t, installedWithout(hookTLS, builderTLS, client), nil)
	if _, _, err := c.run(true); err != nil {
		t.Fatal(err)
	}
	all := []*x509.Certificate{certificate(t, c.made("webhook-tls").Data["tls.crt"]), certificate(t, c.made("buildkit-tls").Data["ca.pem"]),
		certificate(t, c.made("buildkit-tls").Data["cert.pem"]), certificate(t, c.made("builder-client").Data["cert.pem"])}
	serials := map[string]bool{}
	for _, x := range all {
		key, ok := x.PublicKey.(*ecdsa.PublicKey)
		if !ok || key.Curve != elliptic.P256() {
			t.Error(x.Subject, "isn't ECDSA P-256")
		}
		if x.NotAfter.Before(time.Now().AddDate(10, 0, -1)) || x.NotAfter.After(time.Now().AddDate(10, 0, 1)) || !x.NotBefore.Before(time.Now()) {
			t.Error(x.Subject, x.NotBefore, x.NotAfter)
		}
		// 128 random bits are shorter than 100 once in 2^28.
		if x.SerialNumber.BitLen() < 100 || x.SerialNumber.BitLen() > 128 {
			t.Error(x.Subject, "has serial", x.SerialNumber)
		}
		serials[x.SerialNumber.String()] = true
	}
	if len(serials) != 4 {
		t.Error("serial numbers", serials)
	}
}

// printed is the authority on stdout, which has nothing but the piece for the values.
func printed(t *testing.T, stdout string) string {
	t.Helper()
	var values map[string]any
	if err := yaml.UnmarshalStrict([]byte(stdout), &values); err != nil {
		t.Fatalf("%v: %q", err, stdout)
	}
	certificates, _ := values["certificates"].(map[string]any)
	webhook, _ := certificates["webhook"].(map[string]any)
	ca, _ := webhook["ca"].(string)
	if len(values) != 1 || len(certificates) != 1 || len(webhook) != 1 || ca == "" {
		t.Fatalf("not certificates.webhook.ca alone: %q", stdout)
	}
	return ca
}

// Catches: a piece that isn't YAML for the values, or something else on stdout; an API server that refuses the webhook,
// which trusts this authority alone; an upgrade that isn't told of an installed chart.
func TestTheWebhookAndItsAuthority(t *testing.T) {
	c := fake(t, installedWithout(hookTLS), nil)
	stdout, said, err := c.run(true)
	if err != nil {
		t.Fatal(err)
	}
	ca := printed(t, stdout)
	m := c.made("webhook-tls")
	if m.Type != "kubernetes.io/tls" || m.Metadata.Namespace != "ploceus-system" || ca != string(m.Data["tls.crt"]) {
		t.Errorf("%+v %q", m.Metadata, ca)
	}
	s := serve(t, &tls.Config{Certificates: []tls.Certificate{pair(t, m, "tls.crt", "tls.key")}})
	if err := ask(t, s, &tls.Config{RootCAs: pool(t, []byte(ca)), ServerName: "webhook.ploceus-system.svc"}); err != nil {
		t.Error(err)
	}
	if !strings.Contains(said, "until then no pod is made in an environment") {
		t.Error(said)
	}
}

// Catches: the authority of the webhook, which is made, lost because the builder's fails after it.
func TestTheAuthorityIsKeptWhenTheBuilderFails(t *testing.T) {
	c := fake(t, installedWithout(hookTLS, builderTLS, client), nil)
	c.put("fail-builder-client", "Error from server (Forbidden): no")
	stdout, _, err := c.run(true)
	failed(t, err, "couldn't make Secret ploceus-builds/builder-client")
	printed(t, stdout)
	if slices.ContainsFunc(c.writes(), func(w string) bool { return strings.HasPrefix(w, "delete") }) {
		t.Error(c.writes())
	}
}

// Catches: a refused read taken for a Secret, a namespace or an installation that isn't there.
func TestAnUnreadableClusterIsLeftAlone(t *testing.T) {
	const forbidden = "Error from server (Forbidden): no"
	for name, c := range map[string]struct {
		answers map[string]string
		refused string
	}{
		"the workload":              {installedWithout(hookTLS), hook},
		"the settings of deploys":   {installedWithout(hookTLS), deploys},
		"sign-in":                   {installedWithout(hookTLS), signIn},
		"a Secret":                  {installedWithout(builderTLS), client},
		"the login of the registry": {installedWithout(hookTLS), registry},
		"the namespace":             {map[string]string{}, namespace},
		"before the chart":          {map[string]string{}, hook},
		"its Secret":                {map[string]string{}, hookTLS},
	} {
		t.Run(name, func(t *testing.T) {
			k := fake(t, c.answers, map[string]string{c.refused: forbidden})
			stdout, _, err := k.run(true)
			failed(t, err, "Forbidden")
			failed(t, err, "nothing is made")
			if stdout != "" || len(k.writes()) != 0 {
				t.Errorf("%q %q", stdout, k.writes())
			}
		})
	}
}

// Catches: a new pair for the builder without a word that the one that runs keeps the old one.
func TestARunningBuilderIsToldOfTheRestart(t *testing.T) {
	c := fake(t, installedWithout(builderTLS, client), nil)
	_, said, err := c.run(true)
	if err != nil || !strings.Contains(said, "a builder that already runs takes them only after: kubectl -n ploceus-system rollout restart statefulset/buildkit") {
		t.Error(err, said)
	}
}

// Catches: a part of the installation that is gone told as a Secret that "isn't there", or made around.
func TestPartOfAnInstallationMakesNothing(t *testing.T) {
	for call, what := range map[string]string{
		hook:    "couldn't read Deployment ploceus-system/webhook: it isn't there",
		builder: "couldn't read StatefulSet ploceus-system/buildkit: it isn't there",
		deploys: "couldn't read ConfigMap ploceus-system/server-deploys: it isn't there",
	} {
		t.Run(what, func(t *testing.T) {
			c := fake(t, installedWithout(call, hookTLS), nil)
			_, _, err := c.run(true)
			failed(t, err, what)
			if len(c.writes()) != 0 {
				t.Error(c.writes())
			}
		})
	}
}

// Catches: --yes offered where it would make nothing.
func TestYesIsOfferedOnlyWhereItHelps(t *testing.T) {
	for name, answers := range map[string]map[string]string{"all there": whole(), "half a set": installedWithout(client)} {
		t.Run(name, func(t *testing.T) {
			_, said, _ := fake(t, answers, nil).run(false)
			if strings.Contains(said, "--yes") {
				t.Error(said)
			}
		})
	}
}

// Catches: an error without a reason, when all that kubectl said held what was sent.
func TestAnErrorThatOnlyRepeatsIsSaidSo(t *testing.T) {
	c := fake(t, installedWithout(hookTLS), nil)
	c.put("fail-webhook-tls", "PRIVATE KEY")
	_, _, err := c.run(true)
	failed(t, err, "couldn't make Secret ploceus-system/webhook-tls: what kubectl said repeats what was sent to it, and isn't shown")
}

// Catches: a missing login of the registry or of sign-in that isn't told, or told without where to read.
func TestTheLoginsAreNamed(t *testing.T) {
	c := fake(t, installedWithout(registry, secret), nil)
	_, said, err := c.run(true)
	if err != nil || len(c.writes()) != 0 {
		t.Error(err, c.writes())
	}
	for _, want := range []string{
		`Secret ploceus-builds/registry-login: isn't there; make it as in "Install with the chart" in the guide`,
		`Secret ploceus-system/ploceus-login: isn't there; make it as in "Signing in" in the guide`,
	} {
		if !strings.Contains(said, want+"\n") {
			t.Errorf("said %q, want %q", said, want)
		}
	}
}

// Catches: a run without the admin's credentials that makes something, says nothing, or is not told why it did not.
func TestOnlyAdminsMake(t *testing.T) {
	c := fake(t, whole(), nil)
	if err := os.Remove(filepath.Join(c.home, "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	stdout, said, err := c.run(true)
	failed(t, err, "server secrets is for cluster admins")
	if stdout != "" || said != "" || len(c.writes()) != 0 {
		t.Errorf("%q %q %q", stdout, said, c.writes())
	}
}
