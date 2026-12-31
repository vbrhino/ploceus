package secrets

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

const (
	hook       = "-n ploceus-system get deployment webhook"
	builder    = "-n ploceus-system get statefulset buildkit"
	deploys    = "-n ploceus-system get configmap server-deploys"
	signIn     = "-n ploceus-system get -o json configmap ploceus-login"
	hookTLS    = "-n ploceus-system get secret webhook-tls"
	builderTLS = "-n ploceus-system get secret buildkit-tls"
	client     = "-n ploceus-builds get secret builder-client"
	registry   = "-n ploceus-builds get secret registry-login"
	secret     = "-n ploceus-system get secret ploceus-login"

	mark = "SECRET-MARK"
)

func workload(name string) string {
	return `{"spec":{"template":{"spec":{"volumes":[{"name":"config","configMap":{"name":"c"}},{"name":"x","secret":{"secretName":"` + name + `"}}]}}}}`
}

// given is what kubectl gives for the format: the type, and each key with + or - for a value or none.
func given(kind string, keys ...string) string {
	return `"` + kind + `"` + "\n" + strings.Join(keys, "\n") + "\n"
}

// whole is an installation with every Secret, by the start of the call that reads it.
func whole() map[string]string {
	return map[string]string{
		hook:       workload("webhook-tls"),
		builder:    workload("buildkit-tls"),
		deploys:    `{"data":{"PLOCEUS_REGISTRY_LOGIN_SECRET":"registry-login"}}`,
		signIn:     `{"data":{"login.yaml":"clientID: app\n"}}`,
		hookTLS:    given("kubernetes.io/tls", "+tls.crt", "+tls.key"),
		builderTLS: given("Opaque", "+ca.pem", "+cert.pem", "+key.pem"),
		client:     given("Opaque", "+ca.pem", "+cert.pem", "+key.pem"),
		registry:   given("kubernetes.io/dockerconfigjson", "+.dockerconfigjson"),
		secret:     given("Opaque", "+client-secret"),
	}
}

func file(call string) string { return regexp.MustCompile(`[^A-Za-z0-9.]`).ReplaceAllString(call, "_") }

// run checks against a kubectl that answers the reads it is given. A read it wasn't given finds nothing; one with a
// refusal fails, and of a Secret after it wrote what a failing template writes. Whoever asks for a Secret as a whole gets its value.
func run(t *testing.T, answers, refusals map[string]string) (lines []string, calls []string, err error) {
	t.Helper()
	logged := kubetest.Kubectl(t, "false")
	dir := os.Getenv("PLOCEUS_HOME")
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1; exit;;
  *"get -o json secret"*|*"get secret"*"-o json"*|*"get secret"*"-o yaml"*) echo ` + mark + `; exit;;
esac
s="$*"; case "$s" in *" --ignore-not-found"*) s=${s%% --ignore-not-found*};; esac
f=$(printf %s "$s" | tr -c 'A-Za-z0-9.' _)
if [ -f "$f.refused" ]; then
  case "$*" in *"get secret"*) echo ` + mark + `;; esac
  cat "$f.refused" >&2; exit 1
fi
if [ -f "$f" ]; then cat "$f"; fi
`
	write := func(name, text string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("kubectl", script, 0o700)
	for call, answer := range answers {
		write(file(call), answer, 0o600)
	}
	for call, refusal := range refusals {
		write(file(call)+".refused", refusal, 0o600)
	}
	var out strings.Builder
	err = Check(&out)
	all := out.String()
	if err != nil {
		all += err.Error() + "\n"
	}
	if strings.Contains(all, mark) {
		t.Errorf("a value came over:\n%s", all)
	}
	return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"), strings.Split(strings.TrimSpace(logged()), "\n"), err
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func failed(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error %v, want %q", err, want)
	}
}

var everything = []string{
	"Secret ploceus-system/webhook-tls: there",
	"Secret ploceus-system/buildkit-tls: there",
	"Secret ploceus-builds/builder-client: there",
	"Secret ploceus-builds/registry-login: there",
	"Secret ploceus-system/ploceus-login: there",
	"every Secret is there",
}

// Catches: a value of a Secret asked for, by any call, or printed.
func TestNoValueComesOver(t *testing.T) {
	lines, calls, err := run(t, whole(), nil)
	if err != nil {
		t.Error(err)
	}
	expect(t, lines, everything...)
	asked := 0
	for _, call := range calls {
		if strings.Contains(call, "secret ") {
			asked++
			if !strings.HasSuffix(call, " --ignore-not-found -o go-template="+format) {
				t.Errorf("asked for more than type and keys: %s", call)
			}
		}
	}
	if asked != 5 {
		t.Errorf("%d calls for a Secret: %q", asked, calls)
	}
}

// Catches: a format that gives values, or that fails on a Secret without data, where kubectl prints the whole object.
func TestTheFormatGivesNoValue(t *testing.T) {
	tmpl := template.Must(template.New("kubectl").Parse(format))
	value := base64.StdEncoding.EncodeToString([]byte(mark))
	for want, object := range map[string]map[string]any{
		given("Opaque", "-empty", "+full"): {"type": "Opaque", "data": map[string]any{"full": value, "empty": ""}},
		`"Opaque"` + "\n":                  {"type": "Opaque"},
		"":                                 {"items": []any{}},
	} {
		var out strings.Builder
		if err := tmpl.Execute(&out, object); err != nil || out.String() != want {
			t.Errorf("%v: %q, want %q", err, out.String(), want)
		}
	}
}

// Catches: the names of the values of the chart taken for granted.
func TestSecretsOfAnotherName(t *testing.T) {
	c := whole()
	c[hook], c[builder] = workload("our-hook"), workload("our-builder")
	c["-n ploceus-system get secret our-hook"], c["-n ploceus-system get secret our-builder"] = c[hookTLS], c[builderTLS]
	delete(c, hookTLS)
	delete(c, builderTLS)
	lines, calls, err := run(t, c, nil)
	if err != nil {
		t.Error(err)
	}
	expect(t, lines[:2], "Secret ploceus-system/our-hook: there", "Secret ploceus-system/our-builder: there")
	if all := strings.Join(calls, "\n"); strings.Contains(all, "webhook-tls") || strings.Contains(all, "buildkit-tls") {
		t.Error(all)
	}
}

// Catches: a registry without a login, and sign-in that nobody set, counted as missing.
func TestWhatTheInstallationDoesNotNeed(t *testing.T) {
	for name, c := range map[string]struct{ read, answer, secret string }{
		"a registry without a login": {deploys, `{"data":{"PLOCEUS_REGISTRY_LOGIN_SECRET":""}}`, registry},
		"sign-in that nobody set":    {signIn, `{"data":{"login.yaml":"{}\n"}}`, secret},
	} {
		t.Run(name, func(t *testing.T) {
			answers := whole()
			answers[c.read] = c.answer
			delete(answers, c.secret)
			lines, calls, err := run(t, answers, nil)
			if err != nil || len(lines) != 5 || lines[4] != "every Secret is there" {
				t.Errorf("%v %q", err, lines)
			}
			for _, call := range calls {
				if strings.HasPrefix(call, c.secret+" ") {
					t.Error("asked", call)
				}
			}
		})
	}
}

// Catches: a key that is empty or missing, or a wrong type, that passes.
func TestAnUnfitSecret(t *testing.T) {
	for name, c := range map[string]struct {
		call, answer string
		line         int
		want         string
	}{
		"an empty key": {secret, given("Opaque", "-client-secret"), 4,
			"Secret ploceus-system/ploceus-login: client-secret is empty; sign-in is off without it"},
		"no key": {hookTLS, given("kubernetes.io/tls", "+tls.crt"), 0,
			"Secret ploceus-system/webhook-tls: it has no tls.key; the webhook can't start without it, and without the webhook no pod, Ingress, volume or NetworkPolicy is made in an environment, and no pod, Ingress or NetworkPolicy in the shared infra"},
		"no data": {client, `"Opaque"` + "\n", 2,
			"Secret ploceus-builds/builder-client: it has no ca.pem, it has no cert.pem, it has no key.pem; no deploy of the server goes through without it"},
		"a wrong type": {registry, given("Opaque", "+.dockerconfigjson"), 3,
			"Secret ploceus-builds/registry-login: it is of type Opaque, not kubernetes.io/dockerconfigjson; delete it and make it with that type"},
		"another answer": {builderTLS, mark, 1,
			"Secret ploceus-system/buildkit-tls: couldn't be read: the answer of kubectl isn't the one that was asked for"},
	} {
		t.Run(name, func(t *testing.T) {
			answers := whole()
			answers[c.call] = c.answer
			lines, _, err := run(t, answers, nil)
			failed(t, err, "1 of 5 Secrets aren't in order")
			want := slices.Clone(everything[:5])
			want[c.line] = c.want
			expect(t, lines, want...)
		})
	}
}

// Catches: success while one of the Secrets isn't there.
func TestOneIsMissing(t *testing.T) {
	c := whole()
	delete(c, builderTLS)
	lines, _, err := run(t, c, nil)
	failed(t, err, "1 of 5 Secrets aren't in order")
	want := slices.Clone(everything[:5])
	want[1] = "Secret ploceus-system/buildkit-tls: isn't there; the builder can't start without it, and without the builder no image is built"
	expect(t, lines, want...)
}

// Catches: a refusal told as "isn't there", so that an admin makes what exists, and what a failed kubectl wrote shown.
func TestWhatCannotBeReadIsSaidAsSuch(t *testing.T) {
	const forbidden = "Error from server (Forbidden): no"
	for name, c := range map[string]struct {
		call, said string
		line       int
	}{
		"a Secret":                   {hookTLS, "Secret ploceus-system/webhook-tls: couldn't be read: ", 0},
		"the workload":               {builder, "the Secret of the builder: couldn't read StatefulSet ploceus-system/buildkit: ", 1},
		"the settings of deploys":    {deploys, "the Secret of the login of the registry: couldn't read ConfigMap ploceus-system/server-deploys: ", 3},
		"the settings of signing in": {signIn, "the Secret of sign-in: couldn't read ConfigMap ploceus-system/ploceus-login: ", 4},
	} {
		t.Run(name, func(t *testing.T) {
			lines, _, err := run(t, whole(), map[string]string{c.call: forbidden})
			failed(t, err, "1 of 5 Secrets aren't in order")
			if len(lines) != 5 || !strings.HasPrefix(lines[c.line], c.said) || !strings.Contains(lines[c.line], "Forbidden") || strings.Contains(lines[c.line], "isn't there") {
				t.Errorf("%q", lines)
			}
		})
	}
}

// Catches: five missing Secrets told of a cluster without Ploceus, and a refusal taken for that.
func TestNothingInstalled(t *testing.T) {
	lines, calls, err := run(t, map[string]string{}, nil)
	failed(t, err, "the platform isn't installed in this cluster")
	if strings.Join(lines, "") != "" || strings.Contains(strings.Join(calls, "\n"), "secret") {
		t.Errorf("%q %q", lines, calls)
	}
	for _, call := range []string{hook, builder, deploys} {
		_, _, err = run(t, map[string]string{}, map[string]string{call: "Error from server (Forbidden): no"})
		failed(t, err, "Secrets aren't in order")
	}
}

// Catches: an installation that lacks one of its own objects told as no installation.
func TestPartOfAnInstallation(t *testing.T) {
	for _, call := range []string{hook, builder, deploys} {
		answers := whole()
		delete(answers, call)
		_, _, err := run(t, answers, nil)
		failed(t, err, "1 of 5 Secrets aren't in order")
	}
}

// Catches: a certificate of the page that is missing or unfit and passes, one asked for while the page is closed, a name
// taken for granted, and an Ingress that can't be read passed over.
func TestTheCertificateOfThePage(t *testing.T) {
	const (
		ingress = "-n ploceus-system get ingress server"
		tls     = "-n ploceus-system get secret our-page"
		open    = `{"spec":{"tls":[{"hosts":["ploceus.example.test"],"secretName":"our-page"}]}}`
		waits   = "without it browsers get a certificate of the ingress controller that isn't for the page"
	)
	for name, c := range map[string]struct {
		ingress, secret string
		want            string // the line of the page; empty: none
		bad             bool
	}{
		"there":          {open, given("kubernetes.io/tls", "+tls.crt", "+tls.key"), "Secret ploceus-system/our-page: there", false},
		"missing":        {open, "", "Secret ploceus-system/our-page: isn't there; " + waits, true},
		"no key":         {open, given("kubernetes.io/tls", "+tls.crt"), "Secret ploceus-system/our-page: it has no tls.key; " + waits, true},
		"no certificate": {open, given("kubernetes.io/tls", "-tls.crt", "+tls.key"), "Secret ploceus-system/our-page: tls.crt is empty; " + waits, true},
		"no Ingress":     {"", "", "", false},
		"no TLS":         {`{"spec":{"rules":[]}}`, "", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			answers := whole()
			if c.ingress != "" {
				answers[ingress] = c.ingress
			}
			if c.secret != "" {
				answers[tls] = c.secret
			}
			lines, calls, err := run(t, answers, nil)
			want := slices.Clone(everything[:5])
			if c.want != "" {
				want = append(want, c.want)
			}
			if c.bad {
				failed(t, err, "1 of 6 Secrets aren't in order")
			} else {
				want = append(want, everything[5])
				if err != nil {
					t.Error(err)
				}
			}
			expect(t, lines, want...)
			if c.want == "" && strings.Contains(strings.Join(calls, "\n"), "our-page") {
				t.Error(calls)
			}
		})
	}
	for name, c := range map[string]struct{ answer, refusal string }{
		"refused":   {"", "Error from server (Forbidden): no"},
		"no object": {"nonsense", ""},
	} {
		t.Run(name, func(t *testing.T) {
			answers, refusals := whole(), map[string]string{}
			if c.refusal != "" {
				refusals[ingress] = c.refusal
			} else {
				answers[ingress] = c.answer
			}
			lines, _, err := run(t, answers, refusals)
			failed(t, err, "1 of 6 Secrets aren't in order")
			if len(lines) != 6 || !strings.HasPrefix(lines[5], "the Secret of the page: couldn't read Ingress ploceus-system/server: ") {
				t.Errorf("%q", lines)
			}
		})
	}
}
