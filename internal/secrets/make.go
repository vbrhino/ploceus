package secrets

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/webhook"
)

const install = `"Install with the chart" in the guide`

type maker struct {
	check  // its out is for what is said; stdout gets the values alone
	stdout io.Writer
	yes    bool
	would  bool // --yes would make something
}

// Make makes the Secrets of the webhook and the builder that are missing, when yes says so, and else says what it would
// do. It only ever creates: a Secret that is there stays. It fails when one of them isn't in order or can't be made.
func Make(stdout, said io.Writer, yes bool) error {
	k, err := kube.Admin()
	if err != nil {
		return fmt.Errorf("server secrets is for cluster admins: %w", err)
	}
	m := &maker{check: check{out: said, k: k}, stdout: stdout, yes: yes}

	hook, noHook := m.object("deployment", "webhook")
	builder, noBuilder := m.object("statefulset", "buildkit")
	deploys, noDeploys := m.object("configmap", jobs.SettingsMap)
	if hook == "" && noHook == nil && builder == "" && noBuilder == nil && deploys == "" && noDeploys == nil {
		err = m.beforeTheChart()
	} else {
		err = m.installed(hook, noHook, builder, noBuilder, deploys, noDeploys)
	}
	if m.would {
		fmt.Fprintln(said, "nothing was changed: --yes does it")
	}
	if err == nil && m.bad > 0 {
		err = errors.New("not every Secret of the webhook and the builder is in order")
	}
	return err
}

func (m *maker) beforeTheChart() error {
	fmt.Fprintln(m.out, "the chart isn't installed: the names are its defaults; a Secret of another name in the values is made by hand")
	namespace, err := m.k.Run(nil, "get", "namespace", system, "--ignore-not-found", "-o", "name")
	if err != nil {
		return fmt.Errorf("couldn't read the namespace %s, so nothing is made: %w", system, err)
	}
	hook := webhookNeed
	hook.namespace, hook.name = system, "webhook-tls"
	f, err := m.look(hook)
	if err != nil {
		return fmt.Errorf("couldn't read Secret %s/%s, so nothing is made: %w", system, hook.name, err)
	}
	switch {
	case namespace != "":
	case !m.yes:
		m.would = true
		m.line("Namespace "+system, "would be made")
	default:
		if _, err := m.create("", map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]string{"name": system}}); err != nil {
			return fmt.Errorf("couldn't make the namespace %s: %w", system, err)
		}
		m.line("Namespace "+system, "made")
	}
	if err := m.webhook(hook, f, false); err != nil {
		return err
	}
	m.line("Secret "+system+"/buildkit-tls and "+jobs.Namespace+"/"+jobs.BuilderSecret,
		"wait for the chart, which makes %s; run this again after it", jobs.Namespace)
	return nil
}

// installed reads all of it before it makes anything: with a part that can't be read, nothing is made.
func (m *maker) installed(hook string, noHook error, builder string, noBuilder error, deploys string, noDeploys error) error {
	var unread []string
	missed := func(what string, err error) {
		unread = append(unread, kube.OneLine("couldn't read "+what+": "+err.Error(), 1000))
	}
	seen := func(n need) found {
		f, err := m.look(n)
		if err != nil {
			missed("Secret "+n.namespace+"/"+n.name, err)
		}
		return f
	}
	// mounted is the Secret that a workload names, and as the cluster has it.
	mounted := func(n need, from, raw string, err error) (need, found) {
		n.namespace = system
		if n.name, err = volume(raw, err); err != nil {
			missed(from, err)
			return n, found{}
		}
		return n, seen(n)
	}

	hookNeed, atHook := mounted(webhookNeed, "Deployment "+system+"/webhook", hook, noHook)
	serverNeed, atServer := mounted(builderNeed, "StatefulSet "+system+"/buildkit", builder, noBuilder)
	atClient := seen(clientNeed)

	var others []need
	var settings struct{ Data map[string]string }
	if err := read(&settings, deploys, noDeploys); err != nil {
		missed("ConfigMap "+system+"/"+jobs.SettingsMap, err)
	} else if name := settings.Data[jobs.LoginSetting]; name != "" {
		others = append(others, need{namespace: jobs.Namespace, name: name, keys: []string{jobs.LoginKey}, kind: "kubernetes.io/dockerconfigjson",
			waits: `make it as in ` + install})
	}
	if set, err := login.ClusterSet(m.k); err != nil {
		missed("ConfigMap "+system+"/"+login.Object, err)
	} else if set {
		others = append(others, need{namespace: system, name: login.Object, keys: []string{path.Base(login.SecretFile)},
			waits: `make it as in "Signing in" in the guide`})
	}
	at := make([]found, len(others))
	for i, n := range others {
		at[i] = seen(n)
	}
	if len(unread) > 0 {
		return fmt.Errorf("nothing is made, as not all of the installation could be read:\n%s", strings.Join(unread, "\n"))
	}

	if err := m.webhook(hookNeed, atHook, true); err != nil {
		return err
	}
	if err := m.builder(serverNeed, atServer, atClient); err != nil {
		return err
	}
	for i, n := range others {
		if !at[i].there {
			m.line("Secret "+n.namespace+"/"+n.name, "isn't there; %s", n.waits)
		} else if len(at[i].wrong) > 0 {
			m.line("Secret "+n.namespace+"/"+n.name, "%s; delete it and %s", strings.Join(at[i].wrong, ", "), n.waits)
		}
	}
	return nil
}

// kept says of a Secret that is there that it stays, and why one that is unfit has to go first.
func (m *maker) kept(n need, f found) {
	what := "Secret " + n.namespace + "/" + n.name
	if len(f.wrong) == 0 {
		m.line(what, "there")
		return
	}
	m.bad++
	m.line(what, "%s; it is never replaced: delete it, then run this again", strings.Join(f.wrong, ", "))
}

func (m *maker) webhook(n need, f found, installed bool) error {
	what := "Secret " + n.namespace + "/" + n.name
	// A run that stopped after the Secret arrived has not printed its authority.
	readBack := fmt.Sprintf("its authority has to be in certificates.webhook.ca of the values, or no pod is made in an environment; "+
		"of a self-signed one, as made here, this prints it: kubectl -n %s get secret %s -o jsonpath='{.data.tls\\.crt}' | base64 -d", n.namespace, n.name)
	switch {
	case f.there:
		m.kept(n, f)
		if len(f.wrong) == 0 {
			m.line(what, "%s", readBack)
		}
		return nil
	case !m.yes:
		m.would = true
		m.line(what, "would be made, with a certificate of %d years; its authority goes on stdout, for the values", years)
		return nil
	}
	c, err := webhookCertificate()
	if err != nil {
		return err
	}
	if _, err := m.secretOf(n, "kubernetes.io/tls", map[string][]byte{
		path.Base(webhook.CertFile): c.cert, path.Base(webhook.KeyFile): c.key}); err != nil {
		return fmt.Errorf("%w; it may have arrived all the same: if it is there, %s", err, readBack)
	}
	m.line(what, "made; put what is on stdout into the values")
	// At once: a failure further on must not lose it.
	_, err = fmt.Fprintf(m.stdout, "certificates:\n  webhook:\n    ca: |\n      %s\n",
		strings.ReplaceAll(strings.TrimSpace(string(c.cert)), "\n", "\n      "))
	if installed {
		fmt.Fprintln(m.out, "the chart is installed: upgrade it with these values; until then no pod is made in an environment")
	}
	return err
}

// builder makes the two Secrets of one authority, or neither: the key of the authority is gone, so one of them alone
// can't be made to fit the other.
func (m *maker) builder(server need, atServer, atClient found) error {
	of := func(n need) string { return "Secret " + n.namespace + "/" + n.name }
	if atServer.there != atClient.there {
		there, gone, f := server, clientNeed, atServer
		if atClient.there {
			there, gone, f = clientNeed, server, atClient
		}
		m.bad++
		state := "is there"
		if len(f.wrong) > 0 {
			state += ", but " + strings.Join(f.wrong, ", ")
		}
		m.line(of(there)+" "+state+" and "+gone.namespace+"/"+gone.name+" isn't",
			"nothing is made, as the authority of the one is gone: delete %s/%s and run this again, which makes both", there.namespace, there.name)
		return nil
	}
	if atServer.there {
		if len(atServer.wrong)+len(atClient.wrong) == 0 {
			m.kept(server, atServer)
			m.kept(clientNeed, atClient)
			return nil
		}
		m.bad++
		for _, s := range []struct {
			n need
			f found
		}{{server, atServer}, {clientNeed, atClient}} {
			if len(s.f.wrong) > 0 {
				m.line(of(s.n), "%s", strings.Join(s.f.wrong, ", "))
			}
		}
		m.line(of(server)+" and "+clientNeed.namespace+"/"+clientNeed.name,
			"are one set of one authority and are never replaced: delete both, then run this again")
		return nil
	}
	if !m.yes {
		m.would = true
		m.line(of(clientNeed)+" and "+server.namespace+"/"+server.name, "would be made, of one authority, with certificates of %d years", years)
		return nil
	}
	authority, serverCertificate, clientCertificate, err := builderCertificates()
	if err != nil {
		return err
	}
	keys := func(c issued) map[string][]byte {
		return map[string][]byte{deploy.BuilderCA: authority, deploy.BuilderCert: c.cert, deploy.BuilderKey: c.key}
	}
	first, err := m.secretOf(clientNeed, "Opaque", keys(clientCertificate))
	if err != nil {
		return err
	}
	if _, err := m.secretOf(server, "Opaque", keys(serverCertificate)); err != nil {
		if left := m.takeBack(clientNeed, first); left != nil {
			return fmt.Errorf("%w; %s was made and is left, as it couldn't be deleted (%w): run this again, which says what to do", err, of(clientNeed), left)
		}
		return fmt.Errorf("%w; %s, which was made before it, is deleted again", err, of(clientNeed))
	}
	m.line(of(clientNeed), "made")
	m.line(of(server), "made")
	fmt.Fprintf(m.out, "a builder that already runs takes them only after: kubectl -n %s rollout restart statefulset/buildkit, which ends the builds that run\n", system)
	return nil
}

// made is which object a create made, and as which version.
type made struct{ uid, version string }

// takeBack deletes a Secret that this run made: no other one of that name, and not one that was written to since.
func (m *maker) takeBack(n need, it made) error {
	if it.uid == "" || it.version == "" {
		return errors.New("kubectl didn't say which one it made")
	}
	options, err := kube.DeleteOptions(map[string]string{"uid": it.uid, "resourceVersion": it.version})
	if err != nil {
		return err
	}
	_, err = m.k.Run(options, "delete", "--raw", "/api/v1/namespaces/"+n.namespace+"/secrets/"+n.name, "-f", "-")
	return err
}

// secretOf creates a Secret and says which one. The values only go to kubectl on stdin, and no error repeats them.
func (m *maker) secretOf(n need, kind string, data map[string][]byte) (made, error) {
	it, err := m.create(n.namespace, map[string]any{"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]string{"name": n.name, "namespace": n.namespace}, "type": kind, "data": data})
	if err == nil {
		return it, nil
	}
	values := make([][]byte, 0, len(data))
	for _, v := range data {
		values = append(values, v)
	}
	said := kube.OneLine(without(err.Error(), values), 1000)
	if said == "" {
		said = "what kubectl said repeats what was sent to it, and isn't shown"
	}
	return made{}, fmt.Errorf("couldn't make Secret %s/%s: %s", n.namespace, n.name, said)
}

// create is the only way anything is made: it fails on what is there.
func (m *maker) create(ns string, object map[string]any) (made, error) {
	raw, err := json.Marshal(object)
	if err != nil {
		return made{}, err
	}
	said, err := m.k.In(ns).Run(raw, "create", "-f", "-", "-o", "jsonpath={.metadata.uid} {.metadata.resourceVersion}")
	uid, version, _ := strings.Cut(strings.TrimSpace(said), " ")
	return made{uid, version}, err
}

// without drops each line that holds 16 characters of a value, as text or as it is sent: kubectl can repeat its input.
func without(said string, values [][]byte) string {
	const piece = 16
	var sent []string
	for _, v := range values {
		sent = append(sent, base64.StdEncoding.EncodeToString(v))
		sent = append(sent, strings.Split(string(v), "\n")...)
	}
	holds := func(line string) bool {
		for _, s := range sent {
			if strings.HasPrefix(s, "-----") {
				continue
			}
			for i := 0; i+piece <= len(s); i++ {
				if strings.Contains(line, s[i:i+piece]) {
					return true
				}
			}
		}
		return strings.Contains(line, "PRIVATE KEY")
	}
	var kept []string
	for _, line := range strings.Split(said, "\n") {
		if !holds(line) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}
