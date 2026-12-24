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
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

//go:embed env.yaml.tmpl
var envTemplate string

// Create makes an environment, or makes it again, and stores the credentials for it on this machine.
func Create(out io.Writer, ns, owner string, own map[string]string) error {
	return create(out, ns, owner, own, kube.Admin, writeCredentials)
}

// CreateIn is Create for the server, with a cluster that the caller opened. It hands out no credentials: the server can't
// check who asks.
func CreateIn(out io.Writer, k kube.Cluster, ns, owner string) error {
	return create(out, ns, owner, nil, func() (kube.Cluster, error) { return k, nil }, nil)
}

// create hands out credentials with keys; nil makes none.
func create(out io.Writer, ns, owner string, own map[string]string, open func() (kube.Cluster, error), keys func(kube.Cluster, string) error) error {
	if !kube.EnvironmentName(ns) || !kube.NamePattern.MatchString(owner) {
		return errors.New("env create needs a valid <ns> and --owner")
	}
	if _, own := own["warning"]; own {
		return errors.New("the warning is the same for every environment; use policy set")
	}
	if _, err := DefaultPolicy.with(own); err != nil {
		return err
	}
	k, err := open()
	if err != nil {
		return err
	}
	var existing kube.Namespace
	switch err := k.Get(&existing, "namespace", ns); {
	case err != nil && !strings.Contains(err.Error(), "NotFound"): // unknown is not the same as absent
		return err
	case err == nil && !existing.Managed():
		return fmt.Errorf("namespace %q exists and is not a Ploceus environment", ns)
	case err == nil && existing.Metadata.Labels[kube.OwnerLabel] != owner:
		return fmt.Errorf("environment %q belongs to %s", ns, existing.Metadata.Labels[kube.OwnerLabel])
	case err == nil && existing.Metadata.DeletionTimestamp != nil:
		return fmt.Errorf("environment %q is still being deleted; try again in a moment", ns)
	}
	if keys == nil { // only an admin changes times, and apply drops what the template doesn't say
		own = ownTimes(existing)
	}
	p, err := ReadPolicy(k)
	if err != nil {
		return err
	}
	if p, err = p.with(own); err != nil {
		return err
	}
	var doc strings.Builder
	err = template.Must(template.New("env").Parse(envTemplate)).Execute(&doc, map[string]any{
		"NS": ns, "Owner": owner, "Own": own, "Now": kube.Now(),
		"Store": config.Current.SecretStore, "Variables": config.Current.Variables,
	})
	if err != nil {
		return err
	}
	if err := apply(k, []byte(doc.String())); err != nil {
		return err
	}
	if len(config.Current.Variables) > 0 {
		// The last limit on a request wins: the one of the server would cut the wait off.
		if _, err := k.In(ns).Run(nil, "wait", "--for=condition=Ready", "externalsecret/ploceus-variables", "--timeout=150s", "--request-timeout=160s"); err != nil {
			return fmt.Errorf("vault variables did not arrive: %w", err)
		}
	}
	return finish(out, k, ns, owner, own, p, keys)
}

// apply repeats what is refused for want of a right: the server gets its rights in a new environment from the template
// itself, and they arrive a moment later.
func apply(k kube.Cluster, doc []byte) error {
	_, err := k.Run(doc, "apply", "-f", "-")
	for try := 1; try < 10 && kube.Forbidden(err); try++ {
		time.Sleep(time.Second)
		_, err = k.Run(doc, "apply", "-f", "-")
	}
	return err
}

func finish(out io.Writer, k kube.Cluster, ns, owner string, own map[string]string, p Policy, keys func(kube.Cluster, string) error) error {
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
		command := "ploceus env create " + ns + " --owner " + owner
		for _, name := range slices.Sorted(maps.Keys(own)) { // without them the command would drop them
			command += " --" + name + " " + own[name]
		}
		fmt.Fprintf(out, "no credentials were made; to connect or run, or to deploy from your machine, a cluster admin runs: %s\n", command)
	}
	return nil
}

// writeCredentials stores a kubeconfig that holds only the developer's namespaced token.
func writeCredentials(k kube.Cluster, ns string) error {
	token, err := k.Run(nil, "create", "token", "developer", "--duration=720h")
	if err != nil {
		return err
	}
	own, err := ownCluster(k)
	if err != nil {
		return err
	}
	for file, server := range map[string]string{ns + ".yaml": "", ns + ".toolbox.yaml": config.Env("PLOCEUS_TOOLBOX_SERVER", "https://ploceus-k3s:6443")} {
		cluster := own
		if server != "" {
			cluster = without(cluster, "server")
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

// ownCluster is the address and certificate of the cluster that k talks to, without its credentials.
func ownCluster(k kube.Cluster) (map[string]any, error) {
	var cfg struct {
		Clusters []struct{ Cluster map[string]any }
	}
	raw, err := k.Run(nil, "config", "view", "--raw", "--minify", "-o", "json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, err
	}
	if len(cfg.Clusters) == 0 {
		return nil, errors.New("the kubeconfig names no cluster")
	}
	return cfg.Clusters[0].Cluster, nil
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
	return PersistIn(out, k, ns, on)
}

// PersistIn is Persist with a cluster that the caller opened.
func PersistIn(out io.Writer, k kube.Cluster, ns string, on bool) error {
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
	if err := k.In(ns).Touch(); err != nil { // idle time starts now, not when it was made persistent
		return err
	}
	_, err := k.Run(nil, "label", "namespace", ns, "--overwrite", change)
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
		name, warning := n.Metadata.Name, ""
		if at, ok := ends[name]; ok {
			warning = fmt.Sprintf("\twill be deleted after %s; to keep it: ploceus env extend %s", at.Local().Format("2006-01-02 15:04"), name)
		}
		fmt.Fprintf(out, "%s\towner=%s%s\n", name, n.Metadata.Labels[kube.OwnerLabel], warning)
	}
	return err
}

func without(o map[string]any, key string) map[string]any {
	c := map[string]any{}
	for k, v := range o {
		if k != key {
			c[k] = v
		}
	}
	return c
}
