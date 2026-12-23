// Ploceus: development environments on plain Kubernetes, driven by one ploceus.yaml per repo.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

const usage = `ploceus <command> [args] [flags]

  env create <ns> --owner <who> [--sleep-after 8h] [--delete-after 7d]
                                        without these it follows the policy
  env delete <ns> --yes
  env persist <ns> [--off]              never sleep or delete this environment
  env extend <ns>                       call off an announced deletion; idle time starts again
  env list                              owners, and which environments will be deleted when
  policy                                when environments sleep and when they are deleted
  policy set [--sleep-after 8h] [--delete-after 7d] [--warning 3d]
                                        for cluster admins; holds at once for every environment without own times
  check  <dir>...                       is this ploceus.yaml valid?
  deploy <dir>  -n <ns>                 infra it needs first, then build, push and run the deploy section
      [--ref branch]                    another branch than the working copy
  push   [dir] [-n ns] [--watch]        deploy the last commit of this repo; --watch does it for every new commit
  connect -n <ns>                       every service of the environment on localhost
  run <workload> -n <ns> -- <command>   run a service here, with its variables, against the environment
      [--env-file f]                    write those variables to a file for an IDE
      [--replace]                       in its place: its traffic comes here and it stops in the cluster
      [--port 8080:9090]                with --replace: the command listens on 9090 instead of 8080
  shared install [--version v]          for cluster admins: run the shareable infra once for everyone
  ui [--addr 127.0.0.1:18090]           catalog and environments in the browser
  status | sleep  -n <ns>
  wake [repo] -n <ns> [--no-wait]       queue what sleeps; infra first, and only while a node has room
  logs | restart <workload>  -n <ns>
  destroy <repo>  -n <ns>               remove a repo and the infra only it needed; volumes stay
  mcp                                   MCP server on stdio
  janitor | waker | webhook | relay             run inside the cluster`

var (
	nsPattern    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
	domain       = env("PLOCEUS_DOMAIN", "ploceus.localhost")
	httpPort     = env("PLOCEUS_HTTP_PORT", ":18088")
	registry     = env("PLOCEUS_REGISTRY", "registry.local:5000")
	builder      = env("PLOCEUS_BUILDKIT", "tcp://127.0.0.1:18034")
	toolboxImage = env("PLOCEUS_TOOLBOX", "alpine/k8s:1.34.1")
)

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func home() string {
	if v := os.Getenv("PLOCEUS_HOME"); v != "" {
		return v
	}
	exe, err := os.Executable()
	if err != nil {
		return ".state"
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil { // the command may be linked into a folder on the PATH
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), ".state")
}

func inCluster() bool { return os.Getenv("KUBERNETES_SERVICE_HOST") != "" }

// kube talks to the API server with one identity: a developer (namespace) or the admin.
type kube struct {
	config, ns string
	steady     bool // calls end in time, and Ctrl-C doesn't interrupt them
}

func admin() (kube, error) { return open("admin", "") }

func developer(ns string) (kube, error) {
	if !nsPattern.MatchString(ns) {
		return kube{}, fmt.Errorf("invalid or missing namespace %q (use -n)", ns)
	}
	return open(ns, ns)
}

// open refuses every API server that is not on this machine.
func open(identity, ns string) (kube, error) {
	if inCluster() {
		return kube{ns: ns}, nil
	}
	k := kube{config: filepath.Join(home(), identity+".yaml"), ns: ns}
	if _, err := os.Stat(k.config); err != nil {
		return k, fmt.Errorf("no credentials for %q: %w", identity, err)
	}
	server, err := k.run(nil, "config", "view", "--minify", "-o", "jsonpath={.clusters[0].cluster.server}")
	if err != nil {
		return k, err
	}
	u, err := url.Parse(server)
	if err != nil || u.Hostname() != "127.0.0.1" {
		return k, fmt.Errorf("refusing non-local API server %q", server)
	}
	return k, nil
}

func (k kube) in(ns string) kube { k.ns = ns; return k }

func (k kube) command(args ...string) *exec.Cmd {
	if k.ns != "" {
		args = append([]string{"-n", k.ns}, args...)
	}
	if k.steady {
		args = append([]string{"--request-timeout=8s"}, args...)
	}
	cmd := exec.Command("kubectl", args...)
	if k.steady {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	cmd.Env = k.environ()
	return cmd
}

func (k kube) run(stdin []byte, args ...string) (string, error) {
	cmd := k.command(args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("kubectl %s: %s", args[0], strings.TrimSpace(errs.String()))
	}
	return out.String(), nil
}

func (k kube) get(into any, args ...string) error {
	out, err := k.run(nil, append([]string{"get", "-o", "json"}, args...)...)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(out), into)
}

// environ drops proxies and any other cluster configuration.
func (k kube) environ() []string {
	var keep []string
	for _, kv := range os.Environ() {
		key := strings.ToUpper(strings.SplitN(kv, "=", 2)[0])
		if key == "KUBECONFIG" || strings.HasSuffix(key, "_PROXY") {
			continue
		}
		keep = append(keep, kv)
	}
	if k.config != "" {
		keep = append(keep, "KUBECONFIG="+k.config)
	}
	return keep
}

func stream(cmd *exec.Cmd) error {
	cmd.Stdout, cmd.Stderr = output, output
	return cmd.Run()
}

// parse accepts flags before, between and after positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func main() {
	if err := dispatch(os.Args[1:], os.Stdout); err != nil {
		var exit *exec.ExitError
		if len(os.Args) > 1 && os.Args[1] == "guard" && errors.As(err, &exit) { // ploceus itself reports it
			os.Exit(max(exit.ExitCode(), 1))
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

//nolint:gocyclo // a flat list of commands
func dispatch(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("ploceus", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	ns := fs.String("n", "", "")
	owner := fs.String("owner", "", "")
	times := map[string]string{}
	for name := range defaultPolicy.fields() {
		fs.Func(name, "", func(s string) error { times[name] = s; return nil })
	}
	off := fs.Bool("off", false, "")
	yes := fs.Bool("yes", false, "")
	dep := deployOptions{}
	fs.StringVar(&dep.ref, "ref", "", "")
	version := fs.String("version", "", "")
	noWait := fs.Bool("no-wait", false, "")
	addr := fs.String("addr", "127.0.0.1:18090", "")
	watch := fs.Bool("watch", false, "")
	envFile := fs.String("env-file", "", "")
	replace := fs.Bool("replace", false, "")
	ports := map[int]int{}
	fs.Func("port", "", func(s string) error { return addPort(ports, s) })
	var command []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, command = args[:i], args[i+1:]
	}
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 && pos[0] == "guard" {
		return guardMain(command)
	}
	if len(pos) > 0 && pos[0] == "reaper" {
		return reaperMain(os.Stdin)
	}
	if len(pos) > 0 && pos[0] == "relay" {
		return relayMain(pos[1:])
	}
	if err := loadConfig(); err != nil {
		return err
	}
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	verb := arg(0)
	if verb == "env" || verb == "shared" || verb == "policy" && len(pos) > 1 {
		verb += " " + arg(1)
	}
	switch verb {
	case "env create":
		return envCreate(out, arg(2), *owner, times)
	case "env delete":
		return envDelete(out, arg(2), *yes)
	case "env persist":
		return envPersist(out, arg(2), !*off)
	case "env extend":
		return envExtend(out, arg(2))
	case "env list":
		return envList(out)
	case "policy":
		return policyShow(out)
	case "policy set":
		return policySet(out, times)
	case "shared install":
		return sharedInstall(out, *version)
	case "check":
		return check(out, pos[1:])
	case "deploy":
		return deploy(arg(1), *ns, dep)
	case "push":
		return push(out, arg(1), *ns, *watch)
	case "connect", "run":
		if *ns == "" {
			root, err := repoRoot("")
			if err == nil {
				*ns, err = defaultEnvironment(root)
			}
			if err != nil {
				return errors.New("which environment? add -n <ns>")
			}
		}
		if verb == "connect" {
			return connect(out, *ns)
		}
		return runLocal(out, *ns, arg(1), *envFile, command, *replace, ports)
	case "status":
		return status(out, *ns)
	case "logs":
		return logs(out, *ns, arg(1))
	case "sleep", "wake":
		return sleepWake(out, *ns, verb, arg(1), !*noWait)
	case "destroy":
		return destroy(out, arg(1), *ns)
	case "restart":
		return restart(out, arg(1), *ns)
	case "ui":
		return serveUI(*addr)
	case "mcp":
		return mcp(os.Stdin, os.Stdout)
	case "janitor":
		return janitor(out)
	case "waker":
		return waker()
	case "webhook":
		return webhook()
	}
	return fmt.Errorf("unknown command\n%s", usage)
}
