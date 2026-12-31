// Package secrets says which Secrets of an installation are missing or unfit, and what waits for each, and makes the
// certificates among them. The chart names them and never holds them. A value is never read, and a Secret never replaced.
package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/webhook"
)

const system = "ploceus-system" // where the server is

// format makes kubectl give the type of a Secret, then a line per key: + with a value, - without one. No value leaves
// it. No index into .data, which fails on a Secret without any, and then kubectl prints the whole object.
const format = `{{if .type}}{{printf "%q" .type}}{{println}}{{range $key, $value := .data}}{{if $value}}+{{else}}-{{end}}{{println $key}}{{end}}{{end}}`

type need struct {
	namespace, name string
	keys            []string
	kind            string // the type it has to have; empty: any
	waits           string // what doesn't work without it
}

var (
	webhookNeed = need{keys: []string{path.Base(webhook.CertFile), path.Base(webhook.KeyFile)},
		waits: "the webhook can't start without it, and without the webhook no pod, Ingress, volume or NetworkPolicy is made in an environment, and no pod, Ingress or NetworkPolicy in the shared infra"}
	builderKeys = []string{deploy.BuilderCA, deploy.BuilderCert, deploy.BuilderKey}
	builderNeed = need{keys: builderKeys, waits: "the builder can't start without it, and without the builder no image is built"}
	clientNeed  = need{namespace: jobs.Namespace, name: jobs.BuilderSecret, keys: builderKeys, waits: "no deploy of the server goes through without it"}
)

type check struct {
	out        io.Writer
	k          kube.Cluster
	total, bad int
}

// Check writes a line per Secret that the installation needs, as the cluster says which, and fails when one of them
// isn't there, isn't fit, or couldn't be read.
func Check(out io.Writer) error {
	k, err := kube.Admin()
	if err != nil {
		return fmt.Errorf("server secrets is for cluster admins: %w", err)
	}
	c := &check{out: out, k: k}

	// The chart's own objects say whether there is an installation: the namespace is made before it.
	hook, noHook := c.object("deployment", "webhook")
	builder, noBuilder := c.object("statefulset", "buildkit")
	deploys, noDeploys := c.object("configmap", jobs.SettingsMap)
	if hook == "" && noHook == nil && builder == "" && noBuilder == nil && deploys == "" && noDeploys == nil {
		return errors.New(`the platform isn't installed in this cluster: install it with its chart, see "Install with the chart" in the guide`)
	}

	c.mounted("webhook", "Deployment "+system+"/webhook", hook, noHook, webhookNeed)
	c.mounted("builder", "StatefulSet "+system+"/buildkit", builder, noBuilder, builderNeed)
	c.secret(clientNeed)
	c.registry(deploys, noDeploys)
	c.signIn()
	c.page()

	if c.bad > 0 {
		return fmt.Errorf("%d of %d Secrets aren't in order", c.bad, c.total)
	}
	fmt.Fprintln(out, "every Secret is there")
	return nil
}

// object is one object of the server as JSON, and empty when there is none. Never for a Secret.
func (c *check) object(kind, name string) (string, error) {
	return c.k.In(system).Run(nil, "get", kind, name, "--ignore-not-found", "-o", "json")
}

// read is an object of the chart, which has to be there.
func read(into any, raw string, err error) error {
	switch {
	case err != nil:
		return err
	case raw == "":
		return errors.New("it isn't there")
	}
	return json.Unmarshal([]byte(raw), into)
}

func (c *check) line(what, format string, args ...any) {
	fmt.Fprintln(c.out, kube.OneLine(what+": "+fmt.Sprintf(format, args...), 1000))
}

// unknown counts a Secret whose name, or need, couldn't be read.
func (c *check) unknown(which, from string, err error) {
	c.total++
	c.bad++
	c.line("the Secret of "+which, "couldn't read %s: %v", from, err)
}

// mounted is the Secret that the one Secret volume of a workload names.
func (c *check) mounted(which, from, raw string, err error, n need) {
	name, err := volume(raw, err)
	if err != nil {
		c.unknown("the "+which, from, err)
		return
	}
	n.namespace, n.name = system, name
	c.secret(n)
}

func volume(raw string, err error) (string, error) {
	var workload struct {
		Spec struct {
			Template struct {
				Spec struct {
					Volumes []struct {
						Secret *struct{ SecretName string }
					}
				}
			}
		}
	}
	if err = read(&workload, raw, err); err != nil {
		return "", err
	}
	var names []string
	for _, v := range workload.Spec.Template.Spec.Volumes {
		if v.Secret != nil {
			names = append(names, v.Secret.SecretName)
		}
	}
	if len(names) != 1 {
		return "", fmt.Errorf("it has %d volumes of a Secret, not one", len(names))
	}
	return names[0], nil
}

func (c *check) registry(raw string, err error) {
	var settings struct{ Data map[string]string }
	if err := read(&settings, raw, err); err != nil {
		c.unknown("the login of the registry", "ConfigMap "+system+"/"+jobs.SettingsMap, err)
		return
	}
	if name := settings.Data[jobs.LoginSetting]; name != "" {
		c.secret(need{namespace: jobs.Namespace, name: name, keys: []string{jobs.LoginKey}, kind: "kubernetes.io/dockerconfigjson",
			waits: "no deploy, removal or shared install of the server goes through without it"})
	}
}

func (c *check) signIn() {
	set, err := login.ClusterSet(c.k)
	switch {
	case err != nil:
		c.unknown("sign-in", "ConfigMap "+system+"/"+login.Object, err)
	case set:
		c.secret(need{namespace: system, name: login.Object, keys: []string{path.Base(login.SecretFile)}, waits: "sign-in is off without it"})
	}
}

// page is the certificate that the Ingress of the page names, where there is such an Ingress.
func (c *check) page() {
	raw, err := c.object("ingress", "server")
	var ingress struct {
		Spec struct{ TLS []struct{ SecretName string } }
	}
	if err == nil && raw != "" {
		err = json.Unmarshal([]byte(raw), &ingress)
	}
	if err != nil {
		c.unknown("the page", "Ingress "+system+"/server", err)
		return
	}
	for _, tls := range ingress.Spec.TLS {
		if tls.SecretName != "" {
			c.secret(need{namespace: system, name: tls.SecretName, keys: []string{"tls.crt", "tls.key"},
				waits: "without it browsers get a certificate of the ingress controller that isn't for the page"})
		}
	}
}

// found is a Secret as the cluster has it. wrong says why it is unfit, after what follows from that.
type found struct {
	there        bool
	wrong, after []string
}

// look reads the type and the names of the keys of a Secret.
func (c *check) look(n need) (f found, err error) {
	// What kubectl wrote before it failed is left alone: it can hold the object.
	got, err := c.k.In(n.namespace).Run(nil, "get", "secret", n.name, "--ignore-not-found", "-o", "go-template="+format)
	if err != nil || got == "" {
		return f, err
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	kind, err := strconv.Unquote(lines[0])
	if err != nil {
		return f, errors.New("the answer of kubectl isn't the one that was asked for")
	}
	f.there = true
	for _, key := range n.keys {
		switch {
		case slices.Contains(lines[1:], "+"+key):
		case slices.Contains(lines[1:], "-"+key):
			f.wrong = append(f.wrong, key+" is empty")
		default:
			f.wrong = append(f.wrong, "it has no "+key)
		}
	}
	if len(f.wrong) > 0 {
		f.after = append(f.after, n.waits)
	}
	// Nothing reads the type, so nothing is said to wait for it.
	if n.kind != "" && kind != n.kind {
		f.wrong = append(f.wrong, fmt.Sprintf("it is of type %s, not %s", kind, n.kind))
		f.after = append(f.after, "delete it and make it with that type")
	}
	return f, nil
}

func (c *check) secret(n need) {
	c.total++
	what := "Secret " + n.namespace + "/" + n.name
	f, err := c.look(n)
	switch {
	case err != nil:
		c.line(what, "couldn't be read: %v", err)
	case !f.there:
		c.line(what, "isn't there; %s", n.waits)
	case len(f.wrong) > 0:
		c.line(what, "%s; %s", strings.Join(f.wrong, ", "), strings.Join(f.after, "; "))
	default:
		c.line(what, "there")
		return
	}
	c.bad++
}
