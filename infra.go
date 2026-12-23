package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/semver"
	"sigs.k8s.io/yaml"
)

const (
	infraState   = "ploceus-infra"
	infraLock    = "ploceus-infra-lock"
	infraKey     = "_applied"
	infraRelease = "infra"
	requiresKey  = "ploceus.dev/requires"
	helmTimeout  = 10 * time.Minute
	lockExpiry   = wakeTimeout + helmTimeout + 5*time.Minute // a deploy can wait and roll out inside the lock
)

var (
	versionRule = regexp.MustCompile(`^[0-9A-Za-z.,<>=~^*| +-]*$`)
)

// needs is what one repo declares in ploceus.yaml under infra. No version means: the latest release.
type needs struct {
	Version string   `json:"version,omitempty"`
	Needs   []string `json:"needs"`
	Own     []string `json:"own,omitempty"` // private copies of components that also run centrally
}

type applied struct {
	Chart      string   `json:"chart"`
	Version    string   `json:"version"`
	Components []string `json:"components"`
	Shared     []string `json:"shared,omitempty"` // used here, running centrally
	// Component -> the infra workloads to wait for, those of what it requires included. Null when not read yet, empty when a
	// rollout didn't finish.
	Workloads map[string][]string `json:"workloads"`
}

type chart struct {
	Version      string            `json:"version"`
	Annotations  map[string]string `json:"annotations"`
	Dependencies []struct {
		Name, Alias, Condition string
	} `json:"dependencies"`
}

// components maps each switchable part of the chart to its condition.
func (c chart) components() map[string]string {
	all := map[string]string{}
	for _, d := range c.Dependencies {
		name := d.Name
		if d.Alias != "" {
			name = d.Alias
		}
		if d.Condition != "" {
			all[name] = d.Condition
		}
	}
	return all
}

// expand adds what the chart says a component needs itself, e.g. "db-seed=postgres".
func (c chart) expand(consumers map[string]needs) ([]string, error) {
	requires := map[string][]string{}
	for _, rule := range strings.Fields(c.Annotations[requiresKey]) {
		from, to, _ := strings.Cut(rule, "=")
		requires[from] = strings.Split(to, ",")
	}
	known := c.components()
	wanted := map[string]bool{}
	var add func(name, by string) error
	add = func(name, by string) error {
		if _, ok := known[name]; !ok {
			return fmt.Errorf("%s needs %q, which infra %s does not have; available: %s", by, name, c.Version, strings.Join(slices.Sorted(maps.Keys(known)), ", "))
		}
		if wanted[name] {
			return nil
		}
		wanted[name] = true
		for _, r := range requires[name] {
			if err := add(r, name); err != nil {
				return err
			}
		}
		return nil
	}
	for _, repo := range slices.Sorted(maps.Keys(consumers)) {
		for _, name := range consumers[repo].Needs {
			if err := add(name, repo); err != nil {
				return nil, err
			}
		}
	}
	return slices.Sorted(maps.Keys(wanted)), nil
}

func (k kube) infra() (map[string]needs, applied, error) {
	var cm struct{ Data map[string]string }
	var current applied
	consumers := map[string]needs{}
	if err := k.get(&cm, "configmap", infraState); err != nil {
		return nil, current, err
	}
	for key, raw := range cm.Data {
		var n needs
		var err error
		if key == infraKey {
			err = json.Unmarshal([]byte(raw), &current)
		} else if err = json.Unmarshal([]byte(raw), &n); err == nil {
			consumers[key] = n
		}
		if err != nil {
			return nil, current, fmt.Errorf("%s/%s: %w", infraState, key, err)
		}
	}
	return consumers, current, nil
}

// lock serialises infra changes in one environment; concurrent deploys wait for each other.
func lock(k kube, repo string) (func(), error) {
	for attempt := 0; ; attempt++ {
		_, err := k.run(nil, "create", "configmap", infraLock, "--from-literal=by="+repo, "--from-literal=since="+now())
		if err == nil {
			return func() { _, _ = k.run(nil, "delete", "configmap", infraLock, "--ignore-not-found") }, nil
		}
		if !strings.Contains(err.Error(), "already exists") {
			return nil, err
		}
		var held struct{ Data map[string]string }
		if k.get(&held, "configmap", infraLock) != nil {
			continue // released in the meantime
		}
		since, _ := time.Parse(time.RFC3339, held.Data["since"])
		if time.Since(since) > lockExpiry {
			_, _ = k.run(nil, "delete", "configmap", infraLock, "--ignore-not-found")
			continue
		}
		if attempt == 0 {
			fmt.Fprintf(output, "infra: waiting for the deploy of %s\n", held.Data["by"])
		}
		time.Sleep(time.Second)
	}
}

// ensureInfra brings the environment's shared infra to what all its repos need together, before this repo is deployed.
// A repo that says nothing about infra changes nothing; "needs: []" gives up what it asked for earlier.
func (m *manifest) ensureInfra(k kube, vars map[string]string) error {
	if m.infra == nil {
		return nil
	}
	step("Prepare infra")
	return applyInfra(k, m.name, m.infra, vars)
}

func applyInfra(k kube, repo string, mine *needs, vars map[string]string) error {
	consumers, _, err := k.infra()
	if err != nil {
		return err
	}
	if _, registered := consumers[repo]; mine == nil && !registered {
		return nil
	}
	interrupted := make(chan os.Signal, 1) // stay alive long enough to release the lock
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupted)
	unlock, err := lock(k, repo)
	if err != nil {
		return err
	}
	defer unlock()

	consumers, current, err := k.infra()
	if err != nil {
		return err
	}
	delete(consumers, repo)
	if mine != nil {
		consumers[repo] = *mine
	}
	c, err := resolve(k, consumers)
	if err != nil {
		return err
	}
	components, err := c.expand(consumers)
	if err != nil {
		return err
	}
	running, err := sharedInstalled(k)
	if err != nil {
		return err
	}
	components, shared := split(components, consumers, running)
	var aliases []string
	for _, name := range shared {
		aliases = append(aliases, running[name]...)
	}
	if current.Version != "" && current.Chart == cfg.InfraChart && semver.Compare("v"+c.Version, "v"+current.Version) < 0 {
		return fmt.Errorf("infra %s is running and %s allows at most %s; downgrading can damage data, use a new environment", current.Version, pins(consumers), c.Version)
	}
	next := applied{Chart: cfg.InfraChart, Version: c.Version, Components: components, Shared: shared, Workloads: current.Workloads}
	if current.Chart == next.Chart && current.Version == next.Version && slices.Equal(current.Components, next.Components) && slices.Equal(current.Shared, next.Shared) {
		fmt.Fprintf(output, "infra %s: up to date (%s)\n", c.Version, strings.Join(components, ", "))
	} else {
		if mine != nil { // Helm may set replicas, and that would pass the wake queue
			if err := awaitWake(k, output, queuedInfra); err != nil {
				return err
			}
		}
		fmt.Fprintf(output, "infra %s: rolling out %s\n", c.Version, strings.Join(components, ", "))
		next.Workloads = nil
		if current.Version != "" { // a rollout that stops halfway leaves new workloads behind an old list
			unfinished := current
			unfinished.Workloads = map[string][]string{} // not null: that is read from the release, which may be half applied
			if err := k.patchInfra(unfinished, nil); err != nil {
				return err
			}
		}
		if err := dropAliases(k, aliases); err != nil { // an own copy needs the name first
			return err
		}
		if err := rollOut(k, c, components, vars); err != nil {
			return fmt.Errorf("infra: %w", err)
		}
		if err := applyAliases(k, aliases); err != nil {
			return err
		}
	}
	if next.Workloads == nil {
		if next.Workloads, err = infraWorkloads(k, c, slices.Concat(components, shared)); err != nil {
			fmt.Fprintf(output, "infra: services will wait for all of it, because its parts can't be read: %v\n", err)
		}
	}
	if len(shared) > 0 {
		fmt.Fprintf(output, "infra shared: %s\n", strings.Join(shared, ", "))
	}
	return k.recordInfra(repo, mine, next)
}

func (k kube) recordInfra(repo string, mine *needs, state applied) error {
	data := map[string]any{repo: nil}
	if mine != nil {
		raw, err := json.Marshal(mine)
		if err != nil {
			return err
		}
		data[repo] = string(raw)
	}
	return k.patchInfra(state, data)
}

// patchInfra stores what runs, along with other keys of ploceus-infra.
func (k kube) patchInfra(state applied, data map[string]any) error {
	stateJSON, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	data[infraKey] = string(stateJSON)
	patch, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return err
	}
	_, err = k.run(nil, "patch", "configmap", infraState, "--type=merge", "-p", string(patch))
	return err
}

func pins(consumers map[string]needs) string {
	var all []string
	for _, repo := range slices.Sorted(maps.Keys(consumers)) {
		if v := consumers[repo].Version; v != "" {
			all = append(all, repo+" ("+v+")")
		}
	}
	if len(all) == 0 {
		return "the registry"
	}
	return strings.Join(all, ", ")
}

// resolve lets Helm pick the highest released version that satisfies every repo.
func resolve(k kube, consumers map[string]needs) (chart, error) {
	var rules []string
	for _, repo := range slices.Sorted(maps.Keys(consumers)) {
		if v := consumers[repo].Version; v != "" && !slices.Contains(rules, v) {
			rules = append(rules, v)
		}
	}
	var c chart
	out, err := helm(k, nil, "show", "chart", cfg.InfraChart, "--version", strings.Join(rules, ", ")).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "Could not locate a version") {
			return c, fmt.Errorf("no infra version satisfies %s", pins(consumers))
		}
		if exit != nil {
			return c, fmt.Errorf("infra chart: %s", strings.TrimSpace(string(exit.Stderr)))
		}
		return c, err
	}
	return c, yaml.Unmarshal(out, &c)
}

func rollOut(k kube, c chart, components []string, vars map[string]string) error {
	args := []string{"upgrade", "--install", infraRelease, cfg.InfraChart, "--version", c.Version,
		"--wait", "--wait-for-jobs", "--timeout", helmTimeout.String(), "--history-max", "3"}
	var mounts []string
	if cfg.InfraValues != "" {
		raw, err := os.ReadFile(cfg.InfraValues)
		if err != nil {
			return err
		}
		text := string(raw)
		for name, value := range vars {
			text = strings.ReplaceAll(text, "${"+name+"}", value)
		}
		file := filepath.Join(home(), k.ns+".infra-values.yaml")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			return err
		}
		defer os.Remove(file)
		mounts = []string{"-v", file + ":/values.yaml:ro"}
		args = append(args, "-f", "/values.yaml")
	}
	all := c.components()
	for _, name := range slices.Sorted(maps.Keys(all)) { // explicit for every part, so chart defaults never decide
		args = append(args, "--set", fmt.Sprintf("%s=%t", all[name], slices.Contains(components, name)))
	}
	cmd := helm(k, mounts, args...)
	quiet := k.narrate(output)
	out, err := cmd.CombinedOutput()
	quiet()
	if err != nil {
		text := strings.TrimSpace(string(out))
		if why, _ := k.troubles(); len(why) > 0 {
			text += "; " + strings.Join(why, "; ")
		}
		return errors.New(text)
	}
	return nil
}

// source finds the component in the line that Helm writes above every object: a dependency goes by its alias there.
var source = regexp.MustCompile(`\A\s*# Source: [^/\n]+/charts/([^/\n]+)/`)

func infraWorkloads(k kube, c chart, components []string) (map[string][]string, error) {
	// Not through k.helm: "get" refuses --plain-http.
	out, err := toolbox(k, nil, nil, "helm", "--namespace", k.ns, "get", "manifest", infraRelease).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	if err != nil {
		return nil, err
	}
	return c.workloads(string(out), components)
}

// workloads maps components to workloads, from the manifest of the release.
func (c chart) workloads(manifest string, components []string) (map[string][]string, error) {
	runs := map[string][]string{}
	for _, doc := range strings.Split("\n"+manifest, "\n---\n") {
		from := source.FindStringSubmatch(doc)
		var o struct {
			Kind     string
			Metadata struct{ Name string }
		}
		if from == nil || yaml.Unmarshal([]byte(doc), &o) != nil || (o.Kind != "Deployment" && o.Kind != "StatefulSet") {
			continue // a workload that ends up in no component makes services wait for all infra
		}
		runs[from[1]] = append(runs[from[1]], resourceName(o.Kind, o.Metadata.Name))
	}
	all := map[string][]string{}
	for _, name := range components {
		parts, err := c.expand(map[string]needs{name: {Needs: []string{name}}})
		if err != nil {
			return nil, err
		}
		all[name] = []string{} // stored as [], not null: a job has nothing to wait for
		for _, part := range parts {
			all[name] = append(all[name], runs[part]...)
		}
	}
	return all, nil
}

func helm(k kube, mounts []string, args ...string) *exec.Cmd {
	if env("PLOCEUS_PLAIN_HTTP", "true") == "true" {
		args = append(args, "--plain-http")
	}
	return toolbox(k, mounts, nil, append([]string{"helm", "--namespace", k.ns}, args...)...)
}

func infraStatus(k kube, out io.Writer) error {
	consumers, current, err := k.infra()
	if err != nil || current.Version == "" {
		return err
	}
	fmt.Fprintf(out, "infra %s: %s\n", current.Version, strings.Join(current.Components, ", "))
	if len(current.Shared) > 0 {
		fmt.Fprintf(out, "infra shared: %s\n", strings.Join(current.Shared, ", "))
	}
	for _, repo := range slices.Sorted(maps.Keys(consumers)) {
		version := consumers[repo].Version
		if version == "" {
			version = "latest"
		}
		fmt.Fprintf(out, "  %s needs %s (%s)\n", repo, strings.Join(consumers[repo].Needs, ", "), version)
	}
	return nil
}
