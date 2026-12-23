package main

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
	"time"
)

const (
	defaultSleep  = 8 * time.Hour
	defaultDelete = 15 * 24 * time.Hour

	ownerLabel      = "ploceus.dev/owner"
	envLabel        = "ploceus.dev/env"
	sleepAnnotation = "ploceus.dev/sleep-after"
	delAnnotation   = "ploceus.dev/delete-after"
	replicasKey     = "ploceus.dev/replicas"
	awakeLabel      = "ploceus.dev/keep-awake"
	keepLabel       = "ploceus.dev/persistent"
	activity        = "ploceus-activity"
)

//go:embed platform/env.yaml.tmpl
var envTemplate string

type namespace struct {
	Metadata struct {
		Name              string
		Labels            map[string]string
		Annotations       map[string]string
		DeletionTimestamp *string
	}
}

func (n namespace) managed() bool { return n.Metadata.Labels[envLabel] == "true" }

func envCreate(out io.Writer, ns, owner string, sleepAfter, deleteAfter time.Duration) error {
	if !nsPattern.MatchString(ns) || ns == "admin" || !nsPattern.MatchString(owner) {
		return errors.New("env create needs a valid <ns> and --owner")
	}
	if sleepAfter < time.Minute || deleteAfter <= sleepAfter {
		return errors.New("--sleep-after must be at least 1m and --delete-after longer than that; use env persist to keep an environment")
	}
	k, err := admin()
	if err != nil {
		return err
	}
	var existing namespace
	switch err := k.get(&existing, "namespace", ns); {
	case err != nil && !strings.Contains(err.Error(), "NotFound"): // unknown is not the same as absent
		return err
	case err == nil && !existing.managed():
		return fmt.Errorf("namespace %q exists and is not a Ploceus environment", ns)
	case err == nil && existing.Metadata.Labels[ownerLabel] != owner:
		return fmt.Errorf("environment %q belongs to %s", ns, existing.Metadata.Labels[ownerLabel])
	}
	var doc strings.Builder
	err = template.Must(template.New("env").Parse(envTemplate)).Execute(&doc, map[string]any{
		"NS": ns, "Owner": owner, "Sleep": sleepAfter, "Delete": deleteAfter, "Now": now(),
		"Store": cfg.SecretStore, "Variables": cfg.Variables,
	})
	if err != nil {
		return err
	}
	if _, err := k.run([]byte(doc.String()), "apply", "-f", "-"); err != nil {
		return err
	}
	if len(cfg.Variables) == 0 {
		return finish(out, k, ns, owner, sleepAfter, deleteAfter)
	}
	if _, err := k.in(ns).run(nil, "wait", "--for=condition=Ready", "externalsecret/ploceus-variables", "--timeout=60s"); err != nil {
		return fmt.Errorf("vault variables did not arrive: %w", err)
	}
	return finish(out, k, ns, owner, sleepAfter, deleteAfter)
}

func finish(out io.Writer, k kube, ns, owner string, sleepAfter, deleteAfter time.Duration) error {
	if err := k.in(ns).touch(); err != nil { // apply leaves an announced deletion in place
		return err
	}
	if err := writeCredentials(k.in(ns), ns); err != nil {
		return err
	}
	fmt.Fprintf(out, "environment %s ready for %s (sleep after %s, delete after %s)\n", ns, owner, sleepAfter, deleteAfter)
	return nil
}

// writeCredentials stores a kubeconfig that holds only the developer's namespaced token.
func writeCredentials(k kube, ns string) error {
	token, err := k.run(nil, "create", "token", "developer", "--duration=720h")
	if err != nil {
		return err
	}
	var cfg struct {
		Clusters []struct{ Cluster map[string]any }
	}
	raw, err := k.run(nil, "config", "view", "--raw", "--minify", "-o", "json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return err
	}
	for file, server := range map[string]string{ns + ".yaml": "", ns + ".toolbox.yaml": env("PLOCEUS_TOOLBOX_SERVER", "https://ploceus-k3s:6443")} {
		cluster := cfg.Clusters[0].Cluster
		if server != "" {
			cluster = without(cluster, "server")
			cluster["server"] = server
		}
		name := "ploceus-" + ns
		b, err := json.Marshal(map[string]any{
			"apiVersion": "v1", "kind": "Config", "current-context": name,
			"clusters": []any{map[string]any{"name": name, "cluster": cluster}},
			"users":    []any{map[string]any{"name": name, "user": map[string]any{"token": strings.TrimSpace(token)}}},
			"contexts": []any{map[string]any{"name": name, "context": map[string]any{"cluster": name, "user": name, "namespace": ns}}},
		})
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(home(), file), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func envPersist(out io.Writer, ns string, on bool) error {
	k, err := admin()
	if err != nil {
		return err
	}
	var n namespace
	if err := k.get(&n, "namespace", ns); err != nil {
		return err
	}
	if !n.managed() {
		return fmt.Errorf("namespace %q is not a Ploceus environment", ns)
	}
	change := keepLabel + "=true"
	if !on {
		change = keepLabel + "-"
	}
	if err := k.in(ns).touch(); err != nil { // idle time starts now, not when it was made persistent
		return err
	}
	_, err = k.run(nil, "label", "namespace", ns, "--overwrite", change)
	fmt.Fprintf(out, "%s persistent: %t\n", ns, on)
	return err
}

func envDelete(out io.Writer, ns string, yes bool) error {
	if !yes {
		return errors.New("env delete removes everything in the namespace; repeat with --yes")
	}
	k, err := admin()
	if err != nil {
		return err
	}
	var n namespace
	if err := k.get(&n, "namespace", ns); err != nil {
		return err
	}
	if !n.managed() {
		return fmt.Errorf("namespace %q is not a Ploceus environment", ns)
	}
	if _, err := k.run(nil, "delete", "namespace", ns); err != nil {
		return err
	}
	for _, suffix := range []string{".yaml", ".toolbox.yaml"} {
		_ = os.Remove(filepath.Join(home(), ns+suffix))
	}
	fmt.Fprintln(out, "deleted", ns)
	return nil
}

func environments(k kube) ([]namespace, error) {
	var l struct{ Items []namespace }
	err := k.get(&l, "namespaces", "-l", envLabel+"=true")
	return l.Items, err
}

func envList(out io.Writer) error {
	k, err := admin()
	if err != nil {
		return err
	}
	envs, err := environments(k)
	if err != nil {
		return err
	}
	ends, err := deletions(k, envs)
	for _, n := range envs {
		name, warning := n.Metadata.Name, ""
		if at, ok := ends[name]; ok {
			warning = fmt.Sprintf("\twill be deleted after %s; to keep it: ploceus env extend %s", at.Local().Format("2006-01-02 15:04"), name)
		}
		fmt.Fprintf(out, "%s\towner=%s%s\n", name, n.Metadata.Labels[ownerLabel], warning)
	}
	return err
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// touch records activity: idle time counts from here and an announced deletion is off.
func (k kube) touch() error {
	_, err := k.run(nil, "patch", "configmap", activity, "--type=merge", "-p", `{"data":{"last":"`+now()+`","`+deleteAtKey+`":null}}`)
	return err
}
