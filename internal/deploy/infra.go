package deploy

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
	"github.com/vbrhino/ploceus/internal/wake"
	"golang.org/x/mod/semver"
	"sigs.k8s.io/yaml"
)

const (
	requiresKey = "ploceus.dev/requires"
	helmTimeout = 10 * time.Minute
	lockExpiry  = wake.Timeout + helmTimeout + 5*time.Minute // a deploy can wait and roll out inside the lock
)

var (
	versionRule = regexp.MustCompile(`^[0-9A-Za-z.,<>=~^*| +-]*$`)
)

// versionOK says whether this can be a version or a range of them; none starts with "-".
func versionOK(version string) bool {
	return !strings.HasPrefix(version, "-") && versionRule.MatchString(version)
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
func (c chart) expand(consumers map[string]kube.Needs) ([]string, error) {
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

// lock serialises infra changes in one environment; concurrent deploys wait for each other.
func lock(k kube.Cluster, repo string) (func(), error) {
	id := rand.Text() // tells our lock from another one
	unlock := func() { _, _ = k.Run(nil, "delete", "configmap", kube.InfraLock, "--ignore-not-found") }
	for attempt := 0; ; attempt++ {
		if stopAsked() { // another deploy can hold it for half an hour
			return nil, stop.ErrStopped
		}
		_, err := k.Run(nil, "create", "configmap", kube.InfraLock, "--from-literal=by="+repo, "--from-literal=since="+kube.Now(), "--from-literal=id="+id)
		if err == nil {
			return unlock, nil
		}
		var held struct{ Data map[string]string }
		unread := k.Get(&held, "configmap", kube.InfraLock)
		switch {
		case unread == nil && held.Data["id"] == id: // the create arrived, only its reply didn't
			if stopAsked() { // Ctrl-C can be what cut the reply off
				unlock()
				return nil, stop.ErrStopped
			}
			return unlock, nil
		case !strings.Contains(err.Error(), "already exists"):
			return nil, err
		case unread != nil:
			continue // released in the meantime
		}
		since, _ := time.Parse(time.RFC3339, held.Data["since"])
		if time.Since(since) > lockExpiry {
			unlock()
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
// It says whether the infra may have changed: what is up to date is seen without the lock and without a write.
func (m *manifest) ensureInfra(k kube.Cluster, s kube.State, vars map[string]string, rolling func() func()) (changed bool, err error) {
	if m.infra == nil {
		return false, nil
	}
	step("Prepare infra")
	mine, registered := s.Consumers[m.name]
	// Without the list of workloads there is something to write, and behind a lock somebody is changing it.
	if registered && !s.InfraBusy && s.Applied.Workloads != nil && reflect.DeepEqual(mine, *m.infra) {
		c, next, _, err := decideInfra(k, s.Consumers, s.Applied)
		if err != nil {
			return false, err
		}
		if sameInfra(s.Applied, next) {
			upToDate(c, next)
			sayShared(next.Shared)
			return false, nil
		}
	}
	return true, applyInfra(k, m.name, m.infra, vars, rolling)
}

func upToDate(c chart, next kube.Applied) {
	fmt.Fprintf(output, "infra %s: up to date (%s)\n", c.Version, strings.Join(next.Components, ", "))
}

func sayShared(shared []string) {
	if len(shared) > 0 {
		fmt.Fprintf(output, "infra shared: %s\n", strings.Join(shared, ", "))
	}
}

// unnoted is the rolling of a change that has no entry of its own.
func unnoted() func() { return func() {} }

// applyInfra calls rolling right before Helm changes the release, and what it gives right after.
func applyInfra(k kube.Cluster, repo string, mine *kube.Needs, vars map[string]string, rolling func() func()) error {
	consumers, _, err := k.Infra()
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

	consumers, current, err := k.Infra()
	if err != nil {
		return err
	}
	// Before Helm is asked about the release: of one that was cut off before a clean-up it says that another operation is
	// in progress, and a history that was forged could take volumes along. The record of the infra that is written at the end
	// has no mark, so a deploy that stops in between does this again.
	if current.Cleaned {
		if err := forgetRelease(k); err != nil {
			return err
		}
	}
	delete(consumers, repo)
	if mine != nil {
		consumers[repo] = *mine
	}
	c, next, aliases, err := decideInfra(k, consumers, current)
	if err != nil {
		return err
	}
	components, shared := next.Components, next.Shared
	if sameInfra(current, next) {
		upToDate(c, next)
	} else {
		if mine != nil { // Helm may set replicas, and that would pass the wake queue
			if err := wake.Await(k, output, wake.QueuedInfra); err != nil {
				return err
			}
		}
		fmt.Fprintf(output, "infra %s: rolling out %s\n", c.Version, strings.Join(components, ", "))
		next.Workloads = nil
		if current.Version != "" { // a rollout that stops halfway leaves new workloads behind an old list
			unfinished := current
			unfinished.Workloads = map[string][]string{} // not null: that is read from the release, which may be half applied
			if err := k.PatchInfra(unfinished, nil); err != nil {
				return err
			}
		}
		if err := dropAliases(k, aliases); err != nil { // an own copy needs the name first
			return err
		}
		rolled := rolling()
		err := rollOut(k, c, components, vars)
		rolled()
		if err != nil {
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
	sayShared(shared)
	return k.RecordInfra(repo, mine, next)
}

// forgetRelease removes the history of the Helm release of the infra, which Helm keeps in Secrets. What it installed
// stays, and Helm takes it up again.
func forgetRelease(k kube.Cluster) error {
	if _, err := k.Run(nil, "delete", "secrets", "-l", "owner=helm,name="+kube.InfraRelease, "--ignore-not-found"); err != nil {
		return fmt.Errorf("infra: the history of the release from before the clean-up can't be removed: %w", err)
	}
	return nil
}

// decideInfra works out what all repos need together and what is shared of it: the chart, the state to reach and the aliases.
func decideInfra(k kube.Cluster, consumers map[string]kube.Needs, current kube.Applied) (c chart, next kube.Applied, aliases []string, err error) {
	var running map[string][]string
	var unshared error
	var beside sync.WaitGroup
	beside.Go(func() { running, unshared = sharedInstalled(k) })
	c, err = resolve(k, consumers)
	beside.Wait()
	if err != nil {
		return c, next, nil, err
	}
	components, err := c.expand(consumers)
	if err != nil {
		return c, next, nil, err
	}
	if unshared != nil {
		return c, next, nil, unshared
	}
	components, shared := split(components, consumers, running)
	for _, name := range shared {
		aliases = append(aliases, running[name]...)
	}
	if current.Version != "" && current.Chart == config.Current.InfraChart && semver.Compare("v"+c.Version, "v"+current.Version) < 0 {
		return c, next, nil, fmt.Errorf("infra %s is running and %s allows at most %s; downgrading can damage data, use a new environment", current.Version, pins(consumers), c.Version)
	}
	next = kube.Applied{Chart: config.Current.InfraChart, Version: c.Version, Components: components, Shared: shared, Workloads: current.Workloads}
	return c, next, aliases, nil
}

// sameInfra says whether there is nothing to roll out.
func sameInfra(current, next kube.Applied) bool {
	return current.Chart == next.Chart && current.Version == next.Version && slices.Equal(current.Components, next.Components) && slices.Equal(current.Shared, next.Shared)
}

func pins(consumers map[string]kube.Needs) string {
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
func resolve(k kube.Cluster, consumers map[string]kube.Needs) (chart, error) {
	var rules []string
	for _, repo := range slices.Sorted(maps.Keys(consumers)) {
		if v := consumers[repo].Version; v != "" && !slices.Contains(rules, v) {
			rules = append(rules, v)
		}
	}
	var c chart
	out, said, err := printedBy(helm(k, nil, "show", "chart", config.Current.InfraChart, "--version", strings.Join(rules, ", ")))
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.Contains(said, "Could not locate a version") {
			return c, fmt.Errorf("no infra version satisfies %s", pins(consumers))
		}
		if exit != nil {
			return c, kube.Quoted{Summary: "the infra chart can't be read", Text: "infra chart: " + strings.TrimSpace(said)}
		}
		return c, err
	}
	if err := yaml.Unmarshal(out, &c); err != nil { // quotes what Helm printed
		return c, kube.Quoted{Summary: "the infra chart can't be read", Text: "infra chart: " + err.Error()}
	}
	return c, nil
}

func rollOut(k kube.Cluster, c chart, components []string, vars map[string]string) error {
	args := []string{"upgrade", "--install", kube.InfraRelease, config.Current.InfraChart, "--version", c.Version,
		"--wait", "--wait-for-jobs", "--timeout", helmTimeout.String(), "--history-max", "3"}
	files := map[string]string{}
	if config.Current.InfraValues != "" {
		raw, err := os.ReadFile(config.Current.InfraValues)
		if err != nil {
			return err
		}
		text := string(raw)
		for name, value := range vars {
			text = strings.ReplaceAll(text, "${"+name+"}", value)
		}
		file := filepath.Join(scratch(), k.NS+".infra-values.yaml")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			return err
		}
		defer os.Remove(file)
		files["/values.yaml"] = file
		args = append(args, "-f", "/values.yaml")
	}
	all := c.components()
	for _, name := range slices.Sorted(maps.Keys(all)) { // explicit for every part, so chart defaults never decide
		args = append(args, "--set", fmt.Sprintf("%s=%t", all[name], slices.Contains(components, name)))
	}
	cmd := helm(k, files, args...)
	quiet := k.Narrate(output)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := runToEnd(cmd)
	quiet()
	if err != nil {
		failure := kube.Quoted{Summary: "Helm can't roll out the infra", Text: cmp.Or(strings.TrimSpace(out.String()), err.Error())} // nothing printed: it never started
		if why, _ := k.Troubles(); len(why) > 0 {
			failure.Summary += "; " + strings.Join(why, "; ")
			failure.Text += "; " + strings.Join(why, "; ")
		}
		return k.CutOff(failure) // here, as what fails around Helm has nothing to do with the key
	}
	return nil
}

// source finds the component in the line that Helm writes above every object: a dependency goes by its alias there.
var source = regexp.MustCompile(`\A\s*# Source: [^/\n]+/charts/([^/\n]+)/`)

func infraWorkloads(k kube.Cluster, c chart, components []string) (map[string][]string, error) {
	// Not through helm: "get" refuses --plain-http.
	out, said, err := printedBy(tools.Command(k, nil, "", "helm", "--namespace", k.NS, "get", "manifest", kube.InfraRelease))
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, errors.New(strings.TrimSpace(said))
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
		runs[from[1]] = append(runs[from[1]], kube.ResourceName(o.Kind, o.Metadata.Name))
	}
	all := map[string][]string{}
	for _, name := range components {
		parts, err := c.expand(map[string]kube.Needs{name: {Needs: []string{name}}})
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

func helm(k kube.Cluster, files map[string]string, args ...string) *exec.Cmd {
	files = maps.Clone(files)
	if files == nil {
		files = map[string]string{}
	}
	ca, refused := registryCA()
	// Both say how our registry is reached: a chart from another one is none of their business.
	if strings.HasPrefix(config.Current.InfraChart, "oci://"+registry+"/") {
		if plainHTTP() {
			args = append(args, "--plain-http")
		}
		if ca != "" {
			files["/registry-ca.pem"] = ca
			args = append(args, "--ca-file", "/registry-ca.pem") // two arguments: a pod replaces whole ones
		}
	}
	var logins string
	if login := loginFile(); login != "" { // for Helm only: the commands of a repository never get it
		logins = "/registry.json"
		files[logins] = login
	}
	cmd := tools.Command(k, files, logins, append([]string{"helm", "--namespace", k.NS}, args...)...)
	cmd.Err = cmp.Or(refused, cmd.Err) // Helm doesn't start, also in a removal
	return cmd
}

// helmLogin names the file in which Helm finds logins.
const helmLogin = "HELM_REGISTRY_CONFIG"

// printedBy is what a command prints on stdout and on stderr, for one that a cancel and the limit of a Job can end.
func printedBy(cmd *exec.Cmd) (out []byte, said string, err error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = run(cmd)
	return stdout.Bytes(), stderr.String(), err
}

func InfraStatus(k kube.Cluster, out io.Writer) error {
	consumers, current, err := k.Infra()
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
