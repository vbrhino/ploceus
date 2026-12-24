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
	"regexp"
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
for image in $1; do # before anything is printed: the exit code then says that these have to be built again
  [ "$(curl -sI -m 5 -o /dev/null -w '%{http_code}' -H 'Accept: application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json' "$image")" = 200 ] || exit 88
done; shift
mkdir -p /work && cd /work
tar -C /src --exclude=./.git --exclude=node_modules --exclude=target -cf - . | tar -xf -
export PLOCEUS_ENV=/tmp/ploceus.env; touch "$PLOCEUS_ENV"
while [ $# -gt 0 ]; do
  echo "==> $(date -u +%FT%TZ) $1"; c=$2; shift 2
  echo "+ $c"
  set -a; . "$PLOCEUS_ENV"; set +a
  bash -eo pipefail -c "$c"
done`

const imageGoneCode = 88 // as in deployScript

var errImageGone = errors.New("the registry doesn't have the last image any more")

// Source is what a deploy sends: a folder, and what the environment is told about it.
type Source struct {
	Dir, Commit string
	Ref         string    // the name to show; empty is the working copy
	Build       bool      // also when the source is the same
	CheckingOut time.Time // since when the folder was being made; zero when it was there
}

var (
	registry     = config.Env("PLOCEUS_REGISTRY", "registry.local:5000")
	builder      = config.Env("PLOCEUS_BUILDKIT", "tcp://127.0.0.1:18034")
	toolboxImage = config.Env("PLOCEUS_TOOLBOX", "alpine/k8s:1.34.1")
)

// output receives everything a deploy prints; Run also copies it to a log file for the UI.
var output io.Writer = os.Stdout

func step(name string) {
	watch.begin(name, time.Since(watch.begun))
	fmt.Fprintf(output, "==> %s %s\n", kube.Now(), name)
}

func LogFile(ns, repo string) string {
	return filepath.Join(config.Home(), "logs", ns, filepath.Base(repo)+".log")
}

func Run(s Source, ns string) error {
	defer stop.Gently()()
	watch = &stopwatch{begun: time.Now()}
	if !s.CheckingOut.IsZero() {
		watch.begun = s.CheckingOut
		watch.begin("Check out", 0) // not in the log, which doesn't exist yet
	}
	m, err := load(s.Dir)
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
	a, err := begin(k, m.name, s.Commit, s.Ref)
	if err != nil {
		return err
	}
	_ = log.Truncate(0) // not before: the deploy that runs writes to the same file
	output = io.MultiWriter(os.Stdout, log)
	took, before, err := timed(a, func() error { return m.deployTo(k, s, a) })
	if err != nil {
		fmt.Fprintf(log, "error: %v\n==> %s Failed\n", err, kube.Now()) // main prints the error itself
		return err
	}
	step("Done")
	printTimes(output, took, before)
	return nil
}

func (m *manifest) deployTo(k kube.Cluster, s Source, a *attempt) error {
	step("Read manifest")
	if len(m.issues) > 0 {
		return errors.New(strings.Join(m.issues, "; "))
	}
	if stopAsked() { // a deploy that is cancelled wakes nothing
		return stop.ErrStopped
	}
	if err := k.Touch(); err != nil { // before reading: from here on the janitor leaves the environment awake
		return err
	}
	state, err := m.look(k)
	if err != nil {
		return err
	}
	woken, waiting := 0, slices.ContainsFunc(state.Workloads, wake.Unsettled)
	if waiting {
		wakeFor := m.name // only this repo and the infra; what else sleeps can go on sleeping
		if _, known := state.Repos[m.name]; !known {
			wakeFor = wake.InfraOnly
		}
		if woken, err = wake.Request(k, wakeFor); err != nil {
			return err
		}
	}
	vars, err := variables(k)
	if err != nil {
		return err
	}
	a.secrets = slices.Collect(maps.Values(vars)) // before our own are added
	vars["PLOCEUS_NAMESPACE"], vars["PLOCEUS_NAME"], vars["PLOCEUS_DOMAIN"] = k.NS, m.name, config.Domain
	vars["PLOCEUS_GIT_COMMIT"] = s.Commit
	fmt.Fprintf(output, "%d images, %d deploy commands\n", len(m.build), len(m.deploy))
	a.infra = true
	changed, err := m.ensureInfra(k, state, vars)
	if err != nil {
		return err
	}
	a.infra = false
	if waiting || changed { // else nothing is queued or starting
		if err := m.awaitNeeds(k, woken); err != nil {
			return err
		}
	}
	last := state.Repos[m.name].Builds
	if s.Build {
		last = nil
	}
	builds, state, log, err := m.release(k, vars, a, last) // the state is read again: building takes a while
	if err != nil {
		return err
	}
	step("Wait until it runs") // before the record: writing it is no part of the last command
	created, resources := kube.Now(), appliedResources(log)
	if known := state.Repos[m.name].Created; known != "" {
		created = known
	}
	if err := k.RecordRepo(m.name, &kube.Repo{Commit: s.Commit, Ref: s.Ref, Created: created, At: kube.Now(),
		Manifest: m.text, Resources: resources, Builds: builds}); err != nil {
		return err
	}
	a.applied = true
	after, same := alreadyRuns(k, state.Workloads, resources)
	warnUnprobed(output, after, resources)
	if !stopAsked() && same {
		fmt.Fprintln(output, "no deployment or statefulset changed, and they already run")
		return nil
	}
	return awaitReady(k, output, resources)
}

// look reads what a deploy decides on, and refuses one that would start a second version beside a laptop.
func (m *manifest) look(k kube.Cluster) (kube.State, error) {
	state, err := k.State()
	if err != nil {
		return state, err
	}
	return state, lease.RefuseReplaced(state, m.name)
}

// release builds what changed and runs the deploy commands. An image that the registry lost is built again.
func (m *manifest) release(k kube.Cluster, vars map[string]string, a *attempt, last map[string]kube.Build) (builds map[string]kube.Build, state kube.State, printed string, err error) {
	for ; ; last = nil { // without the last ones nothing is reused, so there is no third round
		var reused []string
		if builds, reused, err = m.images(k, vars, last); err != nil {
			return nil, state, "", err
		}
		if stopAsked() {
			return nil, state, "", stop.ErrStopped
		}
		state, printed, err = m.runCommands(k, vars, a, reused)
		if !errors.Is(err, errImageGone) {
			return builds, state, printed, err
		}
		fmt.Fprintf(output, "%v, so it is built again\n", err)
	}
}

// runCommands runs the deploy section. It returns the environment as it was right before, and what the commands printed.
func (m *manifest) runCommands(k kube.Cluster, vars map[string]string, a *attempt, reused []string) (state kube.State, printed string, err error) {
	step("Start the deploy commands")
	if state, err = m.look(k); err != nil {
		return state, "", err
	}
	if err := a.stillOurs(); err != nil {
		return state, "", err
	}
	args := []string{"bash", "-c", deployScript, "deploy", strings.Join(reused, " ")}
	for i, command := range m.deploy {
		args = append(args, m.deployNames[i], command)
	}
	var log bytes.Buffer
	cmd := toolbox(k, []string{"-v", m.dir + ":/src:ro"}, vars, args...)
	cmd.Stdout, cmd.Stderr = io.MultiWriter(output, &log, watch), output
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if len(reused) > 0 && log.Len() == 0 && errors.As(err, &exit) && exit.ExitCode() == imageGoneCode {
			return state, "", errImageGone
		}
		return state, "", fmt.Errorf("deploy command%s: %w", m.failedStep(log.String()), err)
	}
	return state, log.String(), nil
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

// images gives every entry under build its image. It builds, unless the last one here was made from the same source;
// those also come back as addresses to look up in the registry, which only the cluster network reaches.
func (m *manifest) images(k kube.Cluster, vars map[string]string, last map[string]kube.Build) (all map[string]kube.Build, reused []string, err error) {
	all = map[string]kube.Build{}
	for _, name := range slices.Sorted(maps.Keys(m.build)) {
		if stopAsked() {
			return nil, nil, stop.ErrStopped
		}
		step("Build " + name)
		b, repo := m.build[name], k.NS+"/"+strings.ToLower(m.name)+"-"+strings.ToLower(name)
		args, context := b.expand(vars), filepath.Join(m.dir, b.context)
		how := append([]string{builder, registry, repo, b.target, b.dockerfile, os.Getenv("DOCKER_DEFAULT_PLATFORM"), os.Getenv("SOURCE_DATE_EPOCH")}, inherited(args)...)
		source, err := fingerprint(context, b, how)
		if err != nil {
			source = "" // the builder tells when something is wrong with it
		}
		build := last[name]
		if reusable(build, source, time.Now()) {
			fmt.Fprintln(output, "same source as the last build, so not built again; ploceus deploy --build builds anyway")
			reused = append(reused, registryURL()+"/v2/"+repo+"/manifests/"+build.Digest)
		} else {
			digest, err := buildImage(k, context, repo, b, args)
			if err != nil {
				return nil, nil, fmt.Errorf("build %s: %w", name, err)
			}
			build = kube.Build{Digest: digest, At: kube.Now()}
			// Somebody may have saved a file while it was built: then nobody knows what is in the image.
			if again, err := fingerprint(context, b, how); err == nil && again == source {
				build.Source = source
			}
		}
		all[name] = build
		prefix := "PLOCEUS_BUILD_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_"
		vars[prefix+"REGISTRY"], vars[prefix+"REPOSITORY"], vars[prefix+"SHA"] = registry, repo, build.Digest
		vars[prefix+"IMAGE"] = registry + "/" + repo + "@" + build.Digest
	}
	return all, reused, nil
}

func (b buildSpec) expand(vars map[string]string) (args []string) {
	for _, a := range b.args {
		args = append(args, os.Expand(a, func(v string) string { return vars[v] }))
	}
	return args
}

// inherited gives an argument without a value the one that docker takes from the environment. One that isn't set there
// stays without: docker then leaves it out, which is something else than empty.
func inherited(args []string) (all []string) {
	for _, a := range args {
		if value, set := os.LookupEnv(a); set && !strings.Contains(a, "=") {
			a += "=" + value
		}
		all = append(all, a)
	}
	return all
}

func registryURL() string {
	if config.Env("PLOCEUS_PLAIN_HTTP", "true") == "true" {
		return "http://" + registry
	}
	return "https://" + registry
}

// builderName is as in local/up.sh. "buildx create" leaves a builder that exists as it is, so one that is asked for
// differently needs another name.
const builderName = "ploceus-tls"

// oldFrontend matches a "syntax" line with a version of docker/dockerfile that doesn't know BUILDKIT_CACHE_MOUNT_NS.
var oldFrontend = regexp.MustCompile(`(?i)syntax.*docker/dockerfile:((0\.\d+|1\.0)(\.\d+)?|1\.1\.[0-2])-experimental`)

// neverConnected says whether buildx gave up before the build began. It waits for the builder and then only says that
// time ran out, also when the certificate is refused.
func neverConnected(printed string) bool {
	return strings.Contains(printed, "[internal] waiting for connection") && !strings.Contains(printed, "[internal] load build definition")
}

func refuseOldFrontend(dockerfile string) error {
	raw, _ := os.ReadFile(dockerfile) // the builder says what is wrong with it
	for i, line := range strings.Split(string(raw), "\n") {
		if oldFrontend.MatchString(line) {
			return fmt.Errorf("line %d of the Dockerfile: this version of docker/dockerfile shares cache folders between environments, use docker/dockerfile:1", i+1)
		}
	}
	return nil
}

// createBuilder gives the arguments that tell buildx where the builder is and with which certificate to ask it.
func createBuilder() ([]string, error) {
	certs, err := filepath.Abs(filepath.Join(config.Home(), "builder"))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(certs, "cert.pem")); err != nil { // no path: the reason goes into the cluster
		return nil, errors.New("there is no certificate for the builder: local/up.sh makes the folder .state/builder, which belongs beside the credentials")
	}
	args := []string{"buildx", "create", "--name", builderName, "--driver", "remote"}
	for _, opt := range []string{"cacert=ca.pem", "cert=cert.pem", "key=key.pem"} {
		name, file, _ := strings.Cut(opt, "=")
		args = append(args, "--driver-opt", name+"="+filepath.Join(certs, file))
	}
	return append(args, builder), nil
}

// buildImage builds on the cluster and exports the image by digest: unchanged content means no new rollout.
func buildImage(k kube.Cluster, context, repo string, b buildSpec, values []string) (digest string, err error) {
	meta := filepath.Join(config.Home(), fmt.Sprintf("build-%d.json", os.Getpid()))
	defer os.Remove(meta)
	environ := append(k.Environ(), "BUILDX_CONFIG="+filepath.Join(config.Home(), "buildx"))
	if err := refuseOldFrontend(filepath.Join(context, b.dockerfile)); err != nil {
		return "", err
	}
	how, err := createBuilder()
	if err != nil {
		return "", err
	}
	create := exec.Command("docker", how...)
	create.Env = environ
	if out, err := create.CombinedOutput(); err != nil && !strings.Contains(string(out), "existing instance") {
		return "", kube.Quoted{Summary: "docker buildx create failed", Text: string(out)}
	}
	args := []string{"buildx", "--builder", builderName, "build", context, "-f", filepath.Join(context, b.dockerfile),
		"--provenance=false", "--metadata-file", meta, "--progress=plain",
		"--output", "type=image,push=true,name=" + registry + "/" + repo + ":dev"}
	if b.target != "" {
		args = append(args, "--target", b.target)
	}
	for _, a := range values {
		args = append(args, "--build-arg", a)
	}
	// "RUN --mount=type=cache" folders are shared by name between all builds: each environment gets its own.
	args = append(args, "--build-arg", "BUILDKIT_CACHE_MOUNT_NS="+k.NS)
	cmd := exec.Command("docker", args...)
	cmd.Env = environ
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = output, io.MultiWriter(output, &said)
	if err := cmd.Run(); err != nil {
		if neverConnected(said.String()) {
			err = fmt.Errorf("the builder can't be reached with this certificate: is the cluster up? If so, run local/up.sh: %w", err)
		}
		return "", err
	}
	raw, err := os.ReadFile(meta)
	if err != nil {
		return "", err
	}
	var result struct {
		Digest string `json:"containerimage.digest"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("build result: %w", err)
	}
	if result.Digest == "" {
		return "", errors.New("no digest in build result")
	}
	return result.Digest, nil
}
