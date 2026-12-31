package lifetime

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/ingresscontroller"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/machine"
)

//go:embed env.yaml.tmpl
var envTemplate string

// Create makes an environment, or makes it again, and stores the credentials for it on this machine. One with a person
// gets none: the API server refuses a token there.
func Create(out io.Writer, ns, owner string, own map[string]string) error {
	if err := kube.OnlyHere("env create"); err != nil {
		return err
	}
	if !kube.EnvironmentName(ns) || !kube.NamePattern.MatchString(owner) {
		return errors.New("env create needs a valid <ns> and --owner")
	}
	if _, own := own["warning"]; own {
		return errors.New("the warning is the same for every environment; use policy set")
	}
	if _, err := DefaultPolicy.with(own); err != nil {
		return err
	}
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	var existing kube.Namespace
	switch err := k.Get(&existing, "namespace", ns); {
	case err != nil && !strings.Contains(err.Error(), "NotFound"): // unknown is not the same as absent
		return err
	case err == nil && !existing.Managed():
		return foreign(ns)
	case err == nil && existing.Metadata.Labels[kube.OwnerLabel] != owner:
		return fmt.Errorf("environment %q belongs to %s", ns, existing.Metadata.Labels[kube.OwnerLabel])
	case err == nil && existing.Metadata.DeletionTimestamp != nil:
		return beingDeleted(ns)
	case err == nil && existing.Closed(): // a cluster admin is let through by the API server
		return errors.New(kube.ClosedWhy(ns))
	}
	// Before anything is written: without it the policy of the environment can't be made.
	controller, err := ingressOf(k, ns, existing.Metadata.Name == "")
	if err != nil {
		return err
	}
	if existing.Metadata.Name != "" { // a use, before its times and its rights are written
		if err := k.In(ns).Touch(); err != nil && !strings.Contains(err.Error(), "NotFound") {
			return err
		}
	}
	p, err := ReadPolicy(k)
	if err != nil {
		return err
	}
	if p, err = p.with(own); err != nil {
		return err
	}
	if err := followPolicy(k, existing, own); err != nil {
		return err
	}
	_, person := existing.Metadata.Labels[kube.PersonLabel]
	namespace, rest, err := render(values{NS: ns, Owner: owner, Own: own, Developer: !person, Ingress: controller})
	if err != nil {
		return err
	}
	if existing.Metadata.Name == "" { // there is none yet
		if err := tellApart(k, ns); err != nil {
			return err
		}
	}
	keys := writeCredentials
	if person {
		keys = nil
	}
	return settle(out, k, append(namespace, rest...), ns, owner, p, keys)
}

// Clash refuses a new environment whose name ends on a dash and the name of another one, or the reverse: a host
// ending on the longer one ends on the shorter one too, so it could be of either.
type Clash struct{ New, Other string }

func (c Clash) Error() string {
	if c.Other == kube.SharedNS {
		return fmt.Sprintf("environment %q can't be made: an address can't tell it apart from the shared infra in %s; pick another name", c.New, c.Other)
	}
	return fmt.Sprintf("environment %q can't be made beside environment %q: one name ends the other, so an address can't tell them apart; pick another name", c.New, c.Other)
}

// clashes gives the environment that a new one with this name can't be told apart from, or "".
func clashes(ns string, existing []kube.Namespace) string {
	for _, n := range existing {
		if other := n.Metadata.Name; strings.HasSuffix(ns, "-"+other) || strings.HasSuffix(other, "-"+ns) {
			return other
		}
	}
	return ""
}

// OfTheIngress refuses a new environment in the namespace of the ingress controller: its people could make pods there
// that every environment lets in.
type OfTheIngress struct{ NS string }

func (e OfTheIngress) Error() string {
	return fmt.Sprintf("environment %q can't be made: it is the namespace of the ingress controller, the setting ingress of the chart; pick another name", e.NS)
}

// ingressOf is the setting of the cluster for an environment that a cluster admin makes or makes again.
func ingressOf(k kube.Cluster, ns string, isNew bool) (ingresscontroller.Controller, error) {
	controller, err := ingresscontroller.Read(k)
	switch {
	case err != nil:
		return controller, fmt.Errorf("environment %q isn't made: %w", ns, err)
	case isNew && ns == controller.Namespace:
		return controller, OfTheIngress{ns}
	}
	return controller, nil
}

// tellApart says whether an environment that isn't there may be made: not when the others can't be read.
func tellApart(k kube.Cluster, ns string) error {
	all, err := k.Environments()
	if err != nil {
		return err
	}
	// The shared infra has hosts of its own too, and is no environment.
	var infra kube.Namespace
	infra.Metadata.Name = kube.SharedNS
	if other := clashes(ns, append(all, infra)); other != "" {
		return Clash{ns, other}
	}
	return nil
}

// followPolicy takes away the times of an environment that aren't given again: an apply leaves what the server wrote.
func followPolicy(k kube.Cluster, n kube.Namespace, own map[string]string) error {
	var off []string
	for name, key := range timeKeys {
		_, given := own[name]
		if _, has := n.Metadata.Annotations[key]; has && !given {
			off = append(off, key+"-")
		}
	}
	if len(off) == 0 {
		return nil
	}
	slices.Sort(off)
	_, err := k.Run(nil, append([]string{"annotate", "namespace", n.Metadata.Name}, off...)...)
	return err
}

func foreign(ns string) error {
	return fmt.Errorf("namespace %q exists and is not a Ploceus environment", ns)
}

func beingDeleted(ns string) error {
	return fmt.Errorf("environment %q is still being deleted; try again in a moment", ns)
}

// Holder is who an environment of the server belongs to.
type Holder struct {
	Person, Team string
	Owner        string // the name to show, made to fit a label
	// Own are the times that a new one starts with; one that exists keeps its own.
	Own map[string]string
}

// Claim makes the Namespace of an environment of the server, or finds the one that this holder may finish. The server
// writes it once, with kubectl create: of two at once one gets it. Finishing one changes none of its times; person and
// team change only when a global admin gives it away. room says why the team of h gets no new one; finishing
// one that exists doesn't ask it.
func Claim(k kube.Cluster, ns string, h Holder, room func() error) (kube.Namespace, error) {
	var n kube.Namespace
	if !kube.EnvironmentName(ns) || h.Person == "" || h.Team == "" {
		return n, errors.New("an environment needs a valid name, a person and a team")
	}
	doc, _, err := render(values{NS: ns, Owner: h.Owner, Person: h.Person, Team: h.Team, Own: h.Own})
	if err != nil {
		return n, err
	}
	controller, err := ingresscontroller.Here()
	if err != nil {
		return n, err
	}
	for again := false; ; again = true {
		switch err := k.Get(&n, "namespace", ns); {
		case err == nil:
			return n, mayFinish(n, ns, h)
		case !strings.Contains(err.Error(), "NotFound"):
			return n, err
		}
		if ns == controller.Namespace {
			return n, OfTheIngress{ns}
		}
		if err := tellApart(k, ns); err != nil {
			return n, err
		}
		if err := room(); err != nil {
			return n, err
		}
		_, err := k.Run(doc, "create", "-f", "-")
		if err == nil {
			n.Metadata.Name = ns
			n.Metadata.Labels = map[string]string{kube.EnvLabel: "true", kube.OwnerLabel: h.Owner, kube.PersonLabel: h.Person, kube.TeamLabel: h.Team}
			n.Metadata.Annotations = map[string]string{}
			for name, text := range h.Own {
				n.Metadata.Annotations[timeKeys[name]] = text
			}
			return n, nil
		}
		if again || !strings.Contains(err.Error(), "(AlreadyExists)") {
			return n, err
		}
	}
}

// mayFinish says why an environment that exists isn't finished for this holder. It goes by the key, never by a name.
func mayFinish(n kube.Namespace, ns string, h Holder) error {
	labels := n.Metadata.Labels
	switch {
	case !n.Managed():
		return foreign(ns)
	case n.Metadata.DeletionTimestamp != nil:
		return beingDeleted(ns)
	case labels[kube.PersonLabel] == "":
		return fmt.Errorf("environment %q has no person: a cluster admin finishes it: ploceus env create %s --owner %s", ns, ns, labels[kube.OwnerLabel])
	case labels[kube.PersonLabel] != h.Person:
		return fmt.Errorf("environment %q belongs to another person, shown as %s; pick another name", ns, labels[kube.OwnerLabel])
	case labels[kube.TeamLabel] != h.Team:
		return fmt.Errorf("environment %q belongs to team %s, not to team %s; pick team %s", ns, labels[kube.TeamLabel], h.Team, labels[kube.TeamLabel])
	case n.Closed():
		return errors.New(kube.ClosedWhy(ns))
	}
	return nil
}

// CreateIn gives a Namespace that Claim made or found the rest of an environment. It hands out no credentials: the
// server can't check who asks. The policy is read before the Namespace is claimed: one that can't be read leaves none
// behind without the rest.
func CreateIn(out io.Writer, k kube.Cluster, n kube.Namespace, p Policy) error {
	ns, owner := n.Metadata.Name, n.Metadata.Labels[kube.OwnerLabel]
	p, err := p.with(ownTimes(n))
	if err != nil {
		return err
	}
	// A use, before anything is written. A new one has no record, or no right of the server in it, yet.
	if err := k.In(ns).Touch(); err != nil && !strings.Contains(err.Error(), "NotFound") && !kube.Forbidden(err) {
		return err
	}
	_, person := n.Metadata.Labels[kube.PersonLabel]
	controller, err := ingresscontroller.Here()
	if err != nil {
		return err
	}
	_, rest, err := render(values{NS: ns, Owner: owner, Developer: !person, Ingress: controller})
	if err != nil {
		return err
	}
	doc, err := fenced(without(rest), ns)
	if err != nil {
		return err
	}
	// The records are made apart, and only when they aren't there: an apply over one that was made otherwise changes it,
	// which the server has no right to.
	return settle(out, k, doc, ns, owner, p, nil, records...)
}

// fenced adds the policy that closes the way by the machine, so that it stands before the first pod.
func fenced(doc []byte, ns string) ([]byte, error) {
	at, err := machine.Address()
	if err != nil || !at.IsValid() {
		return doc, err
	}
	policy, err := machine.Object(ns, at)
	return slices.Concat(doc, []byte("\n---\n"), policy), err
}

// records are the ConfigMaps of the template that deploys write.
var records = []string{kube.InfraState, kube.ReposState}

// without leaves the records out of a rendered template.
func without(doc []byte) []byte {
	all := slices.DeleteFunc(strings.Split(string(doc), "\n---\n"), func(object string) bool {
		return slices.ContainsFunc(records, func(name string) bool { return strings.Contains(object, "{name: "+name+",") })
	})
	return []byte(strings.Join(all, "\n---\n"))
}

type values struct {
	NS, Owner, Person, Team string
	Own                     map[string]string // times of its own
	Developer               bool              // with the account developer: only where the Namespace has no person
	Ingress                 ingresscontroller.Controller
}

// bare is a text that YAML reads as that text without quotes, apart from keywords.
var bare = regexp.MustCompile(`^[a-z][a-z./-]*$`)

// word writes a text into YAML, so that it stays one text and adds nothing.
func word(s string) string {
	if bare.MatchString(s) && !slices.Contains([]string{"true", "false", "null", "yes", "no", "on", "off", "y", "n"}, s) {
		return s
	}
	quoted, _ := json.Marshal(s) // of a string it can't fail; JSON is YAML
	return string(quoted)
}

// words writes labels as a YAML map in one line, sorted.
func words(labels map[string]string) string {
	var all []string
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		all = append(all, word(key)+": "+word(labels[key]))
	}
	return "{" + strings.Join(all, ", ") + "}"
}

// render fills in the template: the Namespace, which comes first, and everything in it.
func render(v values) (namespace, rest []byte, err error) {
	var doc strings.Builder
	err = template.Must(template.New("env").Funcs(template.FuncMap{"word": word, "words": words}).Parse(envTemplate)).Execute(&doc, map[string]any{
		"NS": v.NS, "Owner": v.Owner, "Person": v.Person, "Team": v.Team, "Own": v.Own, "Developer": v.Developer, "Now": kube.Now(), "Ingress": v.Ingress,
		"Store": config.Current.SecretStore, "Variables": config.Current.Variables,
	})
	first, others, _ := strings.Cut(doc.String(), "\n---\n")
	return []byte(first + "\n---\n"), []byte(others), err
}

// settle applies doc, makes the named ConfigMaps that are missing and waits for the variables; keys nil hands out no
// credentials.
func settle(out io.Writer, k kube.Cluster, doc []byte, ns, owner string, p Policy, keys func(kube.Cluster, string) error, missing ...string) error {
	if err := apply(k, doc); err != nil {
		return err
	}
	for _, name := range missing {
		if _, err := k.In(ns).Run(nil, "create", "configmap", name); err != nil && !strings.Contains(err.Error(), "already exists") {
			return err
		}
	}
	if len(config.Current.Variables) > 0 {
		// The last limit on a request wins: the one of the server would cut the wait off. So would a limit on the call.
		waiting := k.In(ns)
		if waiting.Limit > 0 {
			waiting.Limit = variablesWait
		}
		if _, err := waiting.Run(nil, "wait", "--for=condition=Ready", "externalsecret/ploceus-variables", "--timeout=150s", "--request-timeout=160s"); err != nil {
			return fmt.Errorf("vault variables did not arrive: %w", err)
		}
	}
	return finish(out, k, ns, owner, p, keys)
}

// variablesWait is the limit on the call that waits for the variables: a little above what it waits itself.
var variablesWait = 170 * time.Second

// apply repeats what is refused for want of a right: the server gets its rights in a new environment from the template
// itself, and they arrive a moment later. It also repeats when the loop of the server made the policy of the machine
// between the look and the write of kubectl.
func apply(k kube.Cluster, doc []byte) error {
	_, err := k.Run(doc, "apply", "-f", "-")
	// A policy that refuses doesn't change its mind, whatever its refusal is called.
	passes := func() bool {
		return kube.Forbidden(err) && !strings.Contains(err.Error(), "ValidatingAdmissionPolicy") ||
			err != nil && strings.Contains(err.Error(), `"`+machine.Name+`" already exists`)
	}
	for try := 1; try < 10 && passes(); try++ {
		time.Sleep(time.Second)
		_, err = k.Run(doc, "apply", "-f", "-")
	}
	return err
}

func finish(out io.Writer, k kube.Cluster, ns, owner string, p Policy, keys func(kube.Cluster, string) error) error {
	if err := k.In(ns).Touch(); err != nil { // apply leaves an announced deletion in place
		return err
	}
	if keys != nil {
		if err := keys(k.In(ns), ns); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "environment %s ready for %s: %s\n", ns, owner, p)
	if keys == nil {
		fmt.Fprintln(out, "no credentials were made: this environment is used through the server")
	}
	return nil
}

// writeCredentials stores a kubeconfig that holds only the developer's namespaced token.
func writeCredentials(k kube.Cluster, ns string) error {
	token, err := k.Run(nil, "create", "token", "developer", "--duration=720h")
	if err != nil {
		return err
	}
	own, err := kube.OwnCluster(k)
	if err != nil {
		return err
	}
	for file, server := range map[string]string{ns + ".yaml": "", ns + ".toolbox.yaml": config.Env("PLOCEUS_TOOLBOX_SERVER", "https://ploceus-k3s:6443")} {
		cluster := own
		if server != "" {
			cluster = leftOut(cluster, "server")
			cluster["server"] = server
		}
		b, err := kubeconfig("ploceus-"+ns, ns, cluster, token)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(config.Home(), file), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// kubeconfig holds one token, and nothing of who made it.
func kubeconfig(name, ns string, cluster map[string]any, token string) ([]byte, error) {
	return json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": name,
		"clusters": []any{map[string]any{"name": name, "cluster": cluster}},
		"users":    []any{map[string]any{"name": name, "user": map[string]any{"token": strings.TrimSpace(token)}}},
		"contexts": []any{map[string]any{"name": name, "context": map[string]any{"cluster": name, "user": name, "namespace": ns}}},
	})
}

func Persist(out io.Writer, ns string, on bool) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	var n kube.Namespace
	if err := k.Get(&n, "namespace", ns); err != nil {
		return err
	}
	if !n.Managed() {
		return fmt.Errorf("namespace %q is not a Ploceus environment", ns)
	}
	change := kube.KeepLabel + "=true"
	if !on {
		change = kube.KeepLabel + "-"
	}
	if err := renew(k.In(ns)); err != nil { // idle time starts now, not when it was made persistent
		return err
	}
	_, err = k.Run(nil, "label", "namespace", ns, "--overwrite", change)
	fmt.Fprintf(out, "%s persistent: %t\n", ns, on)
	return err
}

func Delete(out io.Writer, ns string, yes bool) error {
	if !yes {
		return errors.New("env delete removes everything in the namespace; repeat with --yes")
	}
	if !kube.EnvironmentName(ns) { // its files are removed below, and admin.yaml is no environment's
		return fmt.Errorf("invalid or missing namespace %q", ns)
	}
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	if err := deleteNamespace(k, ns); err != nil {
		return err
	}
	for _, suffix := range []string{".yaml", ".toolbox.yaml"} {
		_ = os.Remove(filepath.Join(config.Home(), ns+suffix))
	}
	fmt.Fprintln(out, "deleted", ns)
	return nil
}

// DeleteIn is Delete for the server: there are no files to remove, and it doesn't wait until the namespace is gone,
// which takes longer than a call of the server may.
func DeleteIn(out io.Writer, k kube.Cluster, ns string) error {
	if err := deleteNamespace(k, ns, "--wait=false"); err != nil {
		return err
	}
	fmt.Fprintln(out, ns, "is being deleted")
	return nil
}

func deleteNamespace(k kube.Cluster, ns string, flags ...string) error {
	var n kube.Namespace
	if err := k.Get(&n, "namespace", ns); err != nil {
		return err
	}
	if !n.Managed() {
		return fmt.Errorf("namespace %q is not a Ploceus environment", ns)
	}
	_, err := k.Run(nil, append([]string{"delete", "namespace", ns}, flags...)...)
	return err
}

func List(out io.Writer) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	envs, err := k.Environments()
	if err != nil {
		return err
	}
	p, err := ReadPolicy(k)
	if err != nil {
		return err
	}
	ends, err := Deletions(k, p, envs)
	for _, n := range envs {
		name := n.Metadata.Name
		fmt.Fprintf(out, "%s\towner=%s%s\n", name, n.Metadata.Labels[kube.OwnerLabel], ends[name].warning(name))
	}
	return err
}

// warning is what "env list" adds about an environment: its announced deletion, and why it can't expire.
func (o Outlook) warning(ns string) string {
	text := ""
	if o.Deleting {
		text = "\tbeing deleted"
	}
	if !o.At.IsZero() {
		text = fmt.Sprintf("\twill be deleted after %s; to keep it: ploceus env extend %s", o.At.Local().Format("2006-01-02 15:04"), ns)
		if o.Later {
			text += " (later than the policy gives)"
		}
	}
	if o.Stays != "" {
		text += "\tcan't expire: " + o.Stays
		switch way := o.WayOut(false); {
		case way != "":
			text += "; " + way
		case !o.NoExtend:
			text += "; to end that: ploceus env extend " + ns
		}
	}
	return text
}

func leftOut(o map[string]any, key string) map[string]any {
	c := map[string]any{}
	for k, v := range o {
		if k != key {
			c[k] = v
		}
	}
	return c
}
