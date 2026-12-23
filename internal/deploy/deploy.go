package deploy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/stop"
	"github.com/vbrhino/ploceus/internal/wake"
)

// deployScript works on a copy, because the deploy commands rewrite k8s files in place.
const deployScript = `set -euo pipefail
mkdir -p /work && cd /work
tar -C /src --exclude=./.git --exclude=node_modules --exclude=target -cf - . | tar -xf -
export PLOCEUS_ENV=/tmp/ploceus.env; touch "$PLOCEUS_ENV"
while [ $# -gt 0 ]; do
  echo "==> $(date -u +%FT%TZ) $1"; c=$2; shift 2
  echo "+ $c"
  set -a; . "$PLOCEUS_ENV"; set +a
  bash -eo pipefail -c "$c"
done`

type Options struct {
	Ref   string // what to deploy; empty is the working copy
	label string // the name to show for it, when that differs
}

func (o Options) shown() string {
	if o.label != "" {
		return o.label
	}
	return o.Ref
}

var (
	registry     = config.Env("PLOCEUS_REGISTRY", "registry.local:5000")
	builder      = config.Env("PLOCEUS_BUILDKIT", "tcp://127.0.0.1:18034")
	toolboxImage = config.Env("PLOCEUS_TOOLBOX", "alpine/k8s:1.34.1")
)

func stream(cmd *exec.Cmd) error {
	cmd.Stdout, cmd.Stderr = output, output
	return cmd.Run()
}

// output receives everything a deploy prints; Run also copies it to a log file for the UI.
var output io.Writer = os.Stdout

func step(name string) {
	watch.begin(name, time.Since(watch.begun))
	fmt.Fprintf(output, "==> %s %s\n", kube.Now(), name)
}

func LogFile(ns, repo string) string {
	return filepath.Join(config.Home(), "logs", ns, filepath.Base(repo)+".log")
}

func Run(dir, ns string, o Options) error {
	defer stop.Gently()()
	watch = &stopwatch{begun: time.Now()}
	raw, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	commit := strings.TrimSpace(string(raw))
	if o.Ref == "HEAD" {
		o.label = branch(dir)
	}
	if o.Ref != "" {
		watch.begin("Check out", 0) // not in the log, which doesn't exist yet
		copied, at, err := checkout(dir, o.Ref)
		if err != nil {
			return err
		}
		defer os.RemoveAll(filepath.Dir(copied))
		dir, commit = copied, at
	}
	m, err := load(dir)
	if err != nil {
		return err
	}
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	file := LogFile(ns, m.name)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	a, err := begin(k, m.name, commit, o.shown())
	if err != nil {
		return err
	}
	_ = log.Truncate(0) // not before: the deploy that runs writes to the same file
	output = io.MultiWriter(os.Stdout, log)
	took, before, err := timed(a, func() error { return m.deployTo(k, commit, o, a) })
	if err != nil {
		fmt.Fprintf(log, "error: %v\n==> %s Failed\n", err, kube.Now()) // main prints the error itself
		return err
	}
	step("Done")
	printTimes(output, took, before)
	return nil
}

func (m *manifest) deployTo(k kube.Cluster, commit string, o Options, a *attempt) error {
	step("Read manifest")
	if len(m.issues) > 0 {
		return errors.New(strings.Join(m.issues, "; "))
	}
	if err := lease.RefuseReplaced(k, m.name); err != nil {
		return err
	}
	if stopAsked() { // a deploy that is cancelled wakes nothing
		return stop.ErrStopped
	}
	if err := k.Touch(); err != nil {
		return err
	}
	repos, err := k.Repos()
	if err != nil {
		return err
	}
	wakeFor := m.name // only this repo and the infra; what else sleeps can go on sleeping
	if _, known := repos[m.name]; !known {
		wakeFor = wake.InfraOnly
	}
	woken, err := wake.Request(k, wakeFor)
	if err != nil {
		return err
	}
	vars, err := variables(k)
	if err != nil {
		return err
	}
	a.secrets = slices.Collect(maps.Values(vars)) // before our own are added
	vars["PLOCEUS_NAMESPACE"], vars["PLOCEUS_NAME"], vars["PLOCEUS_DOMAIN"] = k.NS, m.name, config.Domain
	vars["PLOCEUS_GIT_COMMIT"] = commit
	fmt.Fprintf(output, "%d images, %d deploy commands\n", len(m.build), len(m.deploy))
	a.infra = true
	if err := m.ensureInfra(k, vars); err != nil {
		return err
	}
	a.infra = false
	if err := m.awaitNeeds(k, woken); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(m.build)) {
		if stopAsked() {
			return stop.ErrStopped
		}
		step("Build " + name)
		if err := m.buildImage(k, name, m.build[name], vars); err != nil {
			return fmt.Errorf("build %s: %w", name, err)
		}
	}
	if stopAsked() {
		return stop.ErrStopped
	}
	if err := lease.RefuseReplaced(k, m.name); err != nil { // building takes a while
		return err
	}
	step("Start the deploy commands")
	before, _ := k.Workloads() // unreadable: nothing counts as unchanged
	if err := a.stillOurs(); err != nil {
		return err
	}
	args := []string{"bash", "-c", deployScript, "deploy"}
	for i, command := range m.deploy {
		args = append(args, m.deployNames[i], command)
	}
	var log bytes.Buffer
	cmd := toolbox(k, []string{"-v", m.dir + ":/src:ro"}, vars, args...)
	cmd.Stdout, cmd.Stderr = io.MultiWriter(output, &log, watch), output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("deploy command%s: %w", m.failedStep(log.String()), err)
	}
	step("Wait until it runs") // before the record: writing it is no part of the last command
	created, resources := kube.Now(), appliedResources(log.String())
	if repos, err := k.Repos(); err == nil && repos[m.name].Created != "" {
		created = repos[m.name].Created
	}
	if err := k.RecordRepo(m.name, &kube.Repo{Commit: commit, Ref: o.shown(), Created: created, At: kube.Now(),
		Manifest: m.text, Resources: resources}); err != nil {
		return err
	}
	a.applied = true
	after, _ := k.Workloads() // unreadable: nothing to warn about, and nothing counts as unchanged
	warnUnprobed(output, after, resources)
	if !stopAsked() && alreadyRuns(k, before, after, resources) {
		fmt.Fprintln(output, "no deployment or statefulset changed, and they already run")
		return nil
	}
	return awaitReady(k, output, resources)
}

// awaitNeeds waits for what this deploy needs, also when somebody else woke it. Without an infra section and with nothing
// queued here it doesn't: a neighbour's broken infra must not block this deploy.
func (m *manifest) awaitNeeds(k kube.Cluster, woken int) error {
	if woken == 0 && m.infra == nil {
		return nil
	}
	use, err := wake.ReadInfraUse(k) // after the rollout, which may have changed it
	if err != nil {
		return err
	}
	if woken > 0 {
		step("Wake what this needs")
	}
	return wake.Await(k, output, use.OfDeploy(m.name, m.infra))
}

// toolbox runs a command in the image that holds kubectl, kustomize, helm and envsubst, with the developer's credentials.
func toolbox(k kube.Cluster, mounts []string, vars map[string]string, command ...string) *exec.Cmd {
	args := []string{"run", "--rm", "--network", config.Env("PLOCEUS_NETWORK", "ploceus"),
		"-v", strings.TrimSuffix(k.Config, ".yaml") + ".toolbox.yaml:/kubeconfig:ro", "-e", "KUBECONFIG=/kubeconfig"}
	args = append(args, mounts...)
	environ := k.Environ()
	for name, value := range vars { // values travel through the environment, not the process list
		args = append(args, "-e", name)
		environ = append(environ, name+"="+value)
	}
	cmd := exec.Command("docker", append(append(args, toolboxImage), command...)...)
	cmd.Env = environ
	return cmd
}

// variables reads the secret that External Secrets fills from the vault.
func variables(k kube.Cluster) (map[string]string, error) {
	vars := map[string]string{}
	if len(config.Current.Variables) == 0 {
		return vars, nil
	}
	var s struct{ Data map[string]string }
	if err := k.Get(&s, "secret", "ploceus-variables"); err != nil {
		return nil, err
	}
	for name, v := range s.Data {
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, err
		}
		vars[name] = string(b)
	}
	return vars, nil
}

// buildImage builds on the cluster and exports the image by digest: unchanged content means no new rollout.
func (m *manifest) buildImage(k kube.Cluster, name string, b buildSpec, vars map[string]string) error {
	repo := k.NS + "/" + strings.ToLower(m.name) + "-" + strings.ToLower(name)
	meta := filepath.Join(config.Home(), fmt.Sprintf("build-%d.json", os.Getpid()))
	defer os.Remove(meta)
	environ := append(k.Environ(), "BUILDX_CONFIG="+filepath.Join(config.Home(), "buildx"))
	create := exec.Command("docker", "buildx", "create", "--name", "ploceus", "--driver", "remote", builder)
	create.Env = environ
	if out, err := create.CombinedOutput(); err != nil && !strings.Contains(string(out), "existing instance") {
		return kube.Quoted{Summary: "docker buildx create failed", Text: string(out)}
	}
	context := filepath.Join(m.dir, b.context)
	args := []string{"buildx", "--builder", "ploceus", "build", context, "-f", filepath.Join(context, b.dockerfile),
		"--provenance=false", "--metadata-file", meta, "--progress=plain",
		"--output", "type=image,push=true,name=" + registry + "/" + repo + ":dev"}
	if b.target != "" {
		args = append(args, "--target", b.target)
	}
	for _, a := range b.args {
		args = append(args, "--build-arg", os.Expand(a, func(v string) string { return vars[v] }))
	}
	cmd := exec.Command("docker", args...)
	cmd.Env = environ
	if err := stream(cmd); err != nil {
		return err
	}
	raw, err := os.ReadFile(meta)
	if err != nil {
		return err
	}
	var result struct {
		Digest string `json:"containerimage.digest"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("build result: %w", err)
	}
	if result.Digest == "" {
		return errors.New("no digest in build result")
	}
	prefix := "PLOCEUS_BUILD_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_"
	vars[prefix+"REGISTRY"], vars[prefix+"REPOSITORY"], vars[prefix+"SHA"] = registry, repo, result.Digest
	vars[prefix+"IMAGE"] = registry + "/" + repo + "@" + result.Digest
	return nil
}
