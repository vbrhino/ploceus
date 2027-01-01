package deploy

import (
	"encoding/base64"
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

// askScript looks for images in the registry. Its exit code says why nothing is done; it prints nothing.
const askScript = `set -euo pipefail
failed=0 # of the first transfer that failed
codes=$({ cat; for image in $1; do printf 'url = "%s"\noutput = "/dev/null"\n' "$image"; done; } |
  curl -sI -m 5 --fail-early -w '%{http_code}\n' -H 'Accept: ` + manifestTypes + `' -K -) || failed=$? # stdin holds the login
case $failed in 60|77) exit 90;; esac # the certificate
case $codes in *401*) exit 89;; esac
[ "$(sort -u <<<"$codes")" = 200 ] || exit 88`

// deployScript works on a copy, because the deploy commands rewrite k8s files in place. The variables come on stdin, so
// that none has a say in docker or in what comes before the commands; all of it is read, so that no command can.
// env gives them to the shell of the commands: it takes every name, a shell can't set each one (UID, api.token).
const deployScript = `set -euo pipefail
src=$1; shift
mkdir -p /work && cd /work
tar -C "$src" --exclude=./.git --exclude=node_modules --exclude=target -cf - . | tar -xf -
variables=()
while IFS= read -r -d ''; do variables+=("$REPLY"); done # NAME=value, each with a zero byte behind it
exec env -- "${variables[@]}" "$BASH" -c '` + commandsScript + `' deploy "$@"`

// commandsScript runs the deploy commands. It stands in single quotes in deployScript, so it has none itself.
const commandsScript = `set -euo pipefail
export PLOCEUS_ENV=/tmp/ploceus.env; touch "$PLOCEUS_ENV"
while [ $# -gt 0 ]; do
  echo "==> $(date -u +%FT%TZ) $1"; c=$2; shift 2
  echo "+ $c"
  set -a; . "$PLOCEUS_ENV"; set +a
  bash -eo pipefail -c "$c"
done`

const imageGoneCode, refusedCode, untrustedCode = 88, 89, 90 // as in askScript

var errImageGone = errors.New("the registry doesn't have the last image any more")

// Source is what a deploy sends: a folder, and what the environment is told about it.
type Source struct {
	Dir, Commit string
	Ref         string    // the name to show; empty is the working copy
	Build       bool      // also when the source is the same
	CheckingOut time.Time // since when the folder was being made; zero when it was there
	Name        string    // of the repository in the catalog, for a pod: the folder says nothing there
}

var (
	registry = config.Env("PLOCEUS_REGISTRY", "registry.local:5000")
	builder  = config.Env("PLOCEUS_BUILDKIT", "tcp://127.0.0.1:18034")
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
	if err := kube.OnlyHere("deploy"); err != nil {
		return err
	}
	defer stop.Gently()()
	defer stop.OvertakenEnded() // after the beat has ended, which can set it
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
	k, key, err := withToolboxKey(k, m.dir) // before anything is written
	if err != nil {
		return err
	}
	defer key.close()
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
	printed := newPrinter(io.MultiWriter(os.Stdout, log), 0)
	output = printed
	key.shows(printed.keep)
	key.announce(output)
	took, before, err := timed(a, func() error { return m.deployTo(k, s, a) })
	printed.flush()
	if a.overtaken() {
		err = overtakenError{ns, err}
	}
	if err != nil {
		err = printed.hideIn(err)
		fmt.Fprintf(log, "error: %v\n==> %s Failed\n", err, kube.Now()) // main prints the error itself
		return err
	}
	step("Done")
	printTimes(output, took, before)
	return nil
}

// Prepared is what Prepare hands to Apply. It holds no values of variables: Apply reads those itself.
type Prepared struct {
	Commit, Ref string
	Builds      map[string]kube.Build
	Vars        map[string]string // PLOCEUS_BUILD_*
	Unchecked   []string          // images that the registry has to have before the deploy commands start
	Begun       time.Time         // of the steps so far, when another process does Apply
	Steps       []string
	At          []time.Duration
}

// deployTo is both halves of a deploy, after another.
func (m *manifest) deployTo(k kube.Cluster, s Source, a *attempt) error {
	p, vars, err := m.prepare(k, s, a)
	if err != nil {
		return err
	}
	for {
		err = m.apply(k, vars, a, p)
		if !errors.Is(err, errImageGone) {
			return err
		}
		fmt.Fprintf(output, "%v, so it is built again\n", err)
		if err := m.images(k, vars, nil, &p); err != nil { // without the last ones nothing is reused, so there is no third round
			return err
		}
	}
}

// prepare does all that comes before the deploy commands: the infra and the builds.
func (m *manifest) prepare(k kube.Cluster, s Source, a *attempt) (p Prepared, vars map[string]string, err error) {
	p = Prepared{Commit: s.Commit, Ref: s.Ref}
	step("Read manifest")
	if err := m.refusal(); err != nil {
		return p, nil, err
	}
	if stopAsked() { // a deploy that is cancelled wakes nothing
		return p, nil, stop.ErrStopped
	}
	if err := k.Touch(); err != nil { // before reading: from here on the janitor leaves the environment awake
		return p, nil, err
	}
	state, err := m.look(k)
	if err != nil {
		return p, nil, err
	}
	woken, waiting := 0, slices.ContainsFunc(state.Workloads, wake.Unsettled)
	if waiting {
		wakeFor := m.name // only this repo and the infra; what else sleeps can go on sleeping
		if _, known := state.Repos[m.name]; !known {
			wakeFor = wake.InfraOnly
		}
		if woken, err = wake.Request(k, wakeFor); err != nil {
			return p, nil, err
		}
	}
	if vars, err = m.variables(k, s.Commit, a); err != nil {
		return p, nil, err
	}
	fmt.Fprintf(output, "%d images, %d deploy commands\n", len(m.build), len(m.deploy))
	a.infra = true
	changed, err := m.ensureInfra(k, state, vars, a.rolling)
	if err != nil {
		return p, nil, err
	}
	a.infra = false
	if waiting || changed { // else nothing is queued or starting
		if err := m.awaitNeeds(k, woken); err != nil {
			return p, nil, err
		}
	}
	last := state.Repos[m.name].Builds
	if s.Build {
		last = nil
	}
	return p, vars, m.images(k, vars, last, &p)
}

// refusal is why nothing of this deploy can start.
func (m *manifest) refusal() error {
	if len(m.issues) > 0 {
		return errors.New(strings.Join(m.issues, "; "))
	}
	_, err := registryCA() // before the login goes anywhere
	return err
}

// variables gives what the infra and the commands get from the environment, and has their values masked from here on.
func (m *manifest) variables(k kube.Cluster, commit string, a *attempt) (map[string]string, error) {
	vars, err := variables(k)
	if err != nil {
		return nil, err
	}
	a.secrets = slices.Collect(maps.Values(vars)) // before our own are added
	if p, ok := output.(*printer); ok {
		p.hide(a.secrets)
	}
	vars["PLOCEUS_NAMESPACE"], vars["PLOCEUS_NAME"], vars["PLOCEUS_DOMAIN"] = k.NS, m.name, config.Domain
	vars["PLOCEUS_GIT_COMMIT"] = commit
	return vars, nil
}

// apply runs the deploy commands, records them and waits until what they applied runs.
func (m *manifest) apply(k kube.Cluster, vars map[string]string, a *attempt, p Prepared) error {
	state, ran, err := m.runCommands(k, vars, a, p.Unchecked) // the state is read again: building takes a while
	if err != nil {
		return err
	}
	step("Wait until it runs") // before the record: writing it is no part of the last command
	created, resources := kube.Now(), ran.applied()
	if known := state.Repos[m.name].Created; known != "" {
		created = known
	}
	_ = a.stillOurs()  // the beat can be behind; an entry that can't be read keeps nothing from a deploy whose commands succeeded
	if a.overtaken() { // the record is that of the newer deploy
		a.list(resources) // also what was known at the start, which may be on no record or list any more
		return stop.ErrStopped
	}
	if err := m.record(k, a, state, &kube.Repo{Commit: p.Commit, Ref: p.Ref, Created: created, At: kube.Now(),
		Manifest: m.text, Resources: resources, Builds: p.Builds}); err != nil {
		return err
	}
	a.applied = true
	after, same, note := alreadyRuns(k, state.Workloads, resources)
	warnUnprobed(output, after, resources)
	if !stopAsked() {
		if same {
			fmt.Fprintln(output, "no deployment or statefulset changed, and they already run")
			return nil
		}
		if note != "" { // a deploy that watches a moment without a word leaves a slow or failed test without a trace
			fmt.Fprintln(output, note)
		}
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

// runCommands runs the deploy section. It returns the environment as it was right before, and what the commands made.
func (m *manifest) runCommands(k kube.Cluster, vars map[string]string, a *attempt, unchecked []string) (
	state kube.State, ran *collector, err error,
) {
	step("Start the deploy commands")
	if state, err = m.look(k); err != nil {
		return state, nil, err
	}
	if err := a.stillOurs(); err != nil {
		return state, nil, err
	}
	if err := askRegistry(k, unchecked); err != nil {
		return state, nil, err
	}
	args := []string{"bash", "-c", deployScript, "deploy", "/src"}
	for i, command := range m.deploy {
		args = append(args, m.deployNames[i], command)
	}
	given, err := onStdin(vars)
	if err != nil {
		return state, nil, err
	}
	cmd := tools.Command(k, map[string]string{"/src": m.dir}, "", args...)
	cmd.Stdin = strings.NewReader(given)
	stdout, stderr := piped(output), piped(output)
	names := collect(a, slices.Concat(state.Repos[m.name].Resources, state.Leftovers[m.name]), m.deployNames)
	cmd.Stdout, cmd.Stderr = io.MultiWriter(stdout, watch, names), stderr
	watch.step = k.Step
	err = run(cmd)
	watch.step = nil
	stdout.Close()
	stderr.Close()
	names.end(err != nil)
	if err != nil {
		return state, nil, k.CutOff(fmt.Errorf("deploy command%s: %w", names.failedStep(), err))
	}
	return state, names, nil
}

// askRegistry looks for the images that couldn't be looked up before. It gets the login of the registry, so it runs in a
// command of its own that gets none of the variables of the environment.
func askRegistry(k kube.Cluster, unchecked []string) error {
	if len(unchecked) == 0 {
		return nil
	}
	files := map[string]string{}
	settings, sent, err := askSettings(files)
	if err != nil {
		return err
	}
	cmd := tools.Command(k, files, "", "bash", "-c", askScript, "ask", strings.Join(unchecked, " "))
	cmd.Stdin = strings.NewReader(settings)
	printed := piped(output)
	cmd.Stdout, cmd.Stderr = printed, printed
	err = run(cmd)
	printed.Close()
	if err == nil {
		return nil
	}
	if why := notFound(err, sent); why != nil {
		return why
	}
	return k.CutOff(fmt.Errorf("asking the registry for the last images: %w", err))
}

// onStdin is what deployScript reads the variables from.
func onStdin(vars map[string]string) (string, error) {
	var all strings.Builder
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		if strings.Contains(vars[name], "\x00") { // what follows it would be another variable
			return "", fmt.Errorf("variable %s holds a zero byte, which no environment can take", name)
		}
		all.WriteString(name + "=" + vars[name] + "\x00")
	}
	return all.String(), nil
}

// notFound reads why askScript didn't find the images; nil for any other end.
func notFound(err error, sent bool) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return nil
	}
	switch exit.ExitCode() {
	case imageGoneCode:
		return errImageGone
	case refusedCode:
		return loginRefused(sent)
	case untrustedCode:
		return untrusted()
	}
	return nil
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

// images gives every entry under build its image, in p and as variables. It builds, unless the last one here was made
// from the same source and the registry has it; where that can't be asked yet, the address goes to p.Unchecked.
func (m *manifest) images(k kube.Cluster, vars map[string]string, last map[string]kube.Build, p *Prepared) error {
	p.Builds, p.Vars, p.Unchecked = map[string]kube.Build{}, map[string]string{}, nil
	for _, name := range slices.Sorted(maps.Keys(m.build)) {
		if stopAsked() {
			return stop.ErrStopped
		}
		step("Build " + name)
		b, repo := m.build[name], k.NS+"/"+strings.ToLower(m.name)+"-"+strings.ToLower(name)
		args := b.expand(vars)
		context, err := m.src.real(b.context)
		if err != nil {
			return fmt.Errorf("build %s: %w", name, err)
		}
		dockerfile, err := m.src.real(filepath.Join(b.context, b.dockerfile))
		if err != nil {
			return fmt.Errorf("build %s: %w", name, err)
		}
		how := append([]string{builder, registry, repo, b.target, b.dockerfile, os.Getenv("DOCKER_DEFAULT_PLATFORM"), os.Getenv("SOURCE_DATE_EPOCH")}, inherited(args)...)
		source, err := fingerprint(m.src, b, how)
		if err != nil {
			source = "" // the builder tells when something is wrong with it
		}
		build := last[name]
		reuse := reusable(build, source, time.Now())
		if reuse {
			address := registryURL() + "/v2/" + repo + "/manifests/" + build.Digest
			switch has, asked, err := tools.Has(address); {
			case err != nil:
				return fmt.Errorf("build %s: %w", name, err)
			case !asked:
				p.Unchecked = append(p.Unchecked, address)
			case !has:
				fmt.Fprintf(output, "%v, so it is built again\n", errImageGone)
				reuse = false
			}
		}
		if reuse {
			fmt.Fprintln(output, "same source as the last build, so not built again; ploceus deploy --build builds anyway")
		} else {
			text, _ := m.src.read(filepath.Join(b.context, b.dockerfile)) // the builder says what is wrong with it
			if err := refuseOldFrontend(text); err != nil {
				return fmt.Errorf("build %s: %w", name, err)
			}
			digest, err := tools.Build(k, Build{Context: context, Dockerfile: dockerfile, Repo: repo, Target: b.target, Args: args}, output)
			if err != nil {
				return fmt.Errorf("build %s: %w", name, err)
			}
			build = kube.Build{Digest: digest, At: kube.Now()}
			// Somebody may have saved a file while it was built: then nobody knows what is in the image.
			if again, err := fingerprint(m.src, b, how); err == nil && again == source {
				build.Source = source
			}
		}
		p.Builds[name] = build
		prefix := "PLOCEUS_BUILD_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_"
		p.Vars[prefix+"REGISTRY"], p.Vars[prefix+"REPOSITORY"], p.Vars[prefix+"SHA"] = registry, repo, build.Digest
		p.Vars[prefix+"IMAGE"] = registry + "/" + repo + "@" + build.Digest
	}
	maps.Copy(vars, p.Vars)
	if stopAsked() {
		return stop.ErrStopped
	}
	return nil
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
	if plainHTTP() {
		return "http://" + registry
	}
	return "https://" + registry
}
