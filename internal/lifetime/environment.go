package lifetime

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

//go:embed env.yaml.tmpl
var envTemplate string

func Create(out io.Writer, ns, owner string, own map[string]string) error {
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
		return fmt.Errorf("namespace %q exists and is not a Ploceus environment", ns)
	case err == nil && existing.Metadata.Labels[kube.OwnerLabel] != owner:
		return fmt.Errorf("environment %q belongs to %s", ns, existing.Metadata.Labels[kube.OwnerLabel])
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
	if _, err := k.Run([]byte(doc.String()), "apply", "-f", "-"); err != nil {
		return err
	}
	if len(config.Current.Variables) == 0 {
		return finish(out, k, ns, owner, p)
	}
	if _, err := k.In(ns).Run(nil, "wait", "--for=condition=Ready", "externalsecret/ploceus-variables", "--timeout=150s"); err != nil {
		return fmt.Errorf("vault variables did not arrive: %w", err)
	}
	return finish(out, k, ns, owner, p)
}

func finish(out io.Writer, k kube.Cluster, ns, owner string, p Policy) error {
	if err := k.In(ns).Touch(); err != nil { // apply leaves an announced deletion in place
		return err
	}
	if err := writeCredentials(k.In(ns), ns); err != nil {
		return err
	}
	fmt.Fprintf(out, "environment %s ready for %s: %s\n", ns, owner, p)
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
	var n kube.Namespace
	if err := k.Get(&n, "namespace", ns); err != nil {
		return err
	}
	if !n.Managed() {
		return fmt.Errorf("namespace %q is not a Ploceus environment", ns)
	}
	if _, err := k.Run(nil, "delete", "namespace", ns); err != nil {
		return err
	}
	for _, suffix := range []string{".yaml", ".toolbox.yaml"} {
		_ = os.Remove(filepath.Join(config.Home(), ns+suffix))
	}
	fmt.Fprintln(out, "deleted", ns)
	return nil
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
