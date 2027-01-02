// Ploceus: development environments on plain Kubernetes, driven by one ploceus.yaml per repo.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/address"
	"github.com/vbrhino/ploceus/internal/checkout"
	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/laptop"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/mcp"
	"github.com/vbrhino/ploceus/internal/offload"
	"github.com/vbrhino/ploceus/internal/readiness"
	"github.com/vbrhino/ploceus/internal/relay"
	"github.com/vbrhino/ploceus/internal/secrets"
	"github.com/vbrhino/ploceus/internal/server"
	"github.com/vbrhino/ploceus/internal/stop"
	"github.com/vbrhino/ploceus/internal/visit"
	"github.com/vbrhino/ploceus/internal/wake"
	"github.com/vbrhino/ploceus/internal/webhook"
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
  check  <dir>...                       is this ploceus.yaml valid? ends with 1 when one of them can't be deployed
  deploy <dir>  -n <ns>                 infra it needs first, then build, push and run the deploy section
      [--ref branch]                    another branch than the working copy; HEAD is the last commit
      [--build]                         build, also when the source is the same
      [--until-eof]                     stop after the step it is in when stdin closes, for programs that start it
  push   [dir] [-n ns] [--watch]        deploy the last commit of this repo; --watch does it for every new commit
  connect -n <ns>                       every service of the environment on localhost
  run <workload> -n <ns> -- <command>   run a service here, with its variables, against the environment
      [--env-file f]                    write those variables to a file for an IDE
      [--replace]                       in its place: its traffic comes here and it stops in the cluster;
                                        without a command and with --env-file: you start and stop it yourself, from an IDE
      [--port 8080:9090]                with --replace: your program listens on 9090 instead of 8080
  exec [-n <ns>] [--image <image>] [--memory 4Gi] [--cpu 2] [--timeout 1h]
      [--include <path>]... [--wake] [--report <pattern>]... [--cache <path>]... [--out <folder>]
      [--cache-size 10Gi] [--fresh] [--detach] [--quiet] [--json] -- <command>
                                        run a command or the tests of a build in the environment, from the working copy;
                                        --report brings files back, a pattern from the root of the repository;
                                        --cache keeps a folder, written out in full, for the next run;
                                        --fresh starts with an empty volume: the caches of the repository go,
                                        and the logs of its ended runs;
                                        --cache-size is the size of a volume that is made, 1Gi to 100Gi;
                                        --detach prints the id of the run once it started, and leaves it;
                                        --quiet keeps the log in its file and prints none of it;
                                        --json does that and prints how the run ended as one JSON object
  exec follow <id> [-n <ns>] [--out <folder>] [--quiet] [--json]
                                        follow a run by its id: its log, its reports and its exit code
  exec list [-n <ns>]                   list the runs of an environment
  exec stop <id> [-n <ns>]              stop a run, by its id
  shared install [--version v]          for cluster admins: run the shareable infra once for everyone
  ui [--addr 127.0.0.1:18090]           catalog and environments in the browser
      [--cluster]                       those of the server in the cluster, at 18091: for cluster admins, by a
                                        port-forward, while the server has no address with a name
  server check [address]                for cluster admins: what keeps an address of the server from coming on; only reads
  server secrets                        for cluster admins: which Secrets of the installation are missing or
                                        unfit, and what waits for each; without --make it only reads, and never a value
      [--make] [--yes]                  make those of the webhook and the builder that are missing, never over one that
                                        is there; --make says what it would do, and --yes does it
  login [<address>] [--no-browser]      sign in to the server through the browser; kubectl then gets keys of an hour.
                                        Without an address: the last one, else that of the local cluster.
                                        A cluster elsewhere is chosen by typing its server's address
      [--addr 127.0.0.1:18091]          for cluster admins, by a port-forward instead: where the browser reaches it
  logout                                end that session, and the keys of all your machines; a cluster that was chosen
                                        by signing in is forgotten
  credentials                           kubectl runs this, for a key
  audit [-n ns] [--person name] [--since 7d]
                                        for cluster admins: who asked the server for which change, newest first
  people                                for cluster admins: who may use this installation
  people add <github name> [--admin] [--yes]
      [--id id --issuer address]        let somebody in, as global admin with --admin; writes only with --yes.
                                        With --id GitHub isn't asked
  backup                                for cluster admins: what people decided, as one file on stdout; it names people
  backup list                           for cluster admins: the copies that the cluster made by itself, newest first
  backup get <name>                     print one of them
  restore <file> [--give name]... [--take thing]... [--yes]
                                        for cluster admins: put a backup back; what holds here wins. --give adds what
                                        the file has more for a person, --take puts back a thing such as limits/blue or
                                        catalog/shop. Writes only with --yes
  status | sleep  -n <ns>
  explain [workload] -n <ns>            why something doesn't run: the causes in order, what to do about each, and
                                        the telling lines of the log
      [--json]                          the same as one JSON document, for a script
  compare <a> <b>                       what differs between two environments: commits, infra, workloads and which
                                        variables, never their values
  wake [repo] -n <ns> [--no-wait]       queue what sleeps; infra first, and only while a node has room
  logs <workload|id> -n <ns>            last log lines of a workload, or of a run by its id
  restart <workload>  -n <ns>
  destroy <repo>  -n <ns>               remove a repo and the infra only it needed; volumes stay
  mcp [--read-only]                     MCP server on stdio; with --read-only an agent can look and change nothing
  server | janitor | waker | webhook | door | relay | copies
                                        run inside the cluster
  fetch <name> <address> <ref> [--insecure]
                                        run inside the cluster: the files of one commit in /source
  job prepare|apply|destroy <ns> <repo> [ref|seen]
                                        run inside the cluster: the containers of a deploy that the server started
  cluster                               which cluster the folder of the credentials takes
  cluster use --kubeconfig f --context name [--yes]
                                        for cluster admins: choose a cluster elsewhere, with a copy of their key;
                                        writes only with --yes
  cluster check -f <values.yaml>        for cluster admins: what in the cluster is in the way of an installation
                                        with these values of the chart; only reads
  cluster forget                        remove that choice, and the key of the admin who made it
  version                               which build this is`

// printVersion prints what Go stamped on the build: the tag, or a pseudo-version of a checkout.
func printVersion(out io.Writer) error {
	_, err := fmt.Fprintln(out, "ploceus", buildVersion())
	return err
}

func buildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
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

// firstWords are the first two arguments that are no flags, for a command whose flags didn't parse.
func firstWords(fs *flag.FlagSet, args []string) (words []string) {
	for i := 0; i < len(args) && len(words) < 2; i++ {
		a := args[i]
		if a == "-" || !strings.HasPrefix(a, "-") {
			words = append(words, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		if name == "" || strings.Contains(name, "=") {
			continue
		}
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		i++
	}
	return words
}

// leaveCluster is called for a command that a person types. Only main sets it: kube.Outside holds for the whole process.
var leaveCluster = func() {}

// inAPod says whether the command is one that runs as a part of Ploceus in a pod.
func inAPod(pos []string) bool {
	if len(pos) == 0 {
		return false
	}
	switch pos[0] {
	case "server":
		return len(pos) == 1 // "server check" and "server secrets" are typed
	case "janitor", "waker", "webhook", "door", "relay", "fetch", "credential", "job", "offload", "copies":
		return true
	}
	return false
}

func main() {
	leaveCluster = kube.Outside
	if err := dispatch(os.Args[1:], os.Stdout); err != nil {
		var code exitCode
		if errors.As(err, &code) { // who ends with a code of its own says what there is to say
			os.Exit(int(code))
		}
		var exit *exec.ExitError
		if len(os.Args) > 1 && os.Args[1] == "guard" && errors.As(err, &exit) { // ploceus itself reports it
			os.Exit(max(exit.ExitCode(), 1))
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// exitCode ends ploceus with that code and no message.
type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit code %d", int(c)) }

//nolint:gocyclo // a flat list of commands
func dispatch(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("ploceus", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	ns := fs.String("n", "", "")
	owner := fs.String("owner", "", "")
	times := map[string]string{}
	for name := range lifetime.DefaultPolicy.Fields() {
		fs.Func(name, "", func(s string) error { times[name] = s; return nil })
	}
	off := fs.Bool("off", false, "")
	yes := fs.Bool("yes", false, "")
	makeThem := fs.Bool("make", false, "")
	ref := fs.String("ref", "", "")
	since := fs.String("since", "", "")
	valuesFile := fs.String("f", "", "")
	person := fs.String("person", "", "")
	build := fs.Bool("build", false, "")
	untilEOF := fs.Bool("until-eof", false, "")
	readOnly := fs.Bool("read-only", false, "")
	version := fs.String("version", "", "")
	noWait := fs.Bool("no-wait", false, "")
	addr := fs.String("addr", "", "")
	watch := fs.Bool("watch", false, "")
	cluster := fs.Bool("cluster", false, "")
	kubeconfig := fs.String("kubeconfig", "", "")
	kubeContext := fs.String("context", "", "")
	envFile := fs.String("env-file", "", "")
	replace := fs.Bool("replace", false, "")
	insecure := fs.Bool("insecure", false, "")
	noBrowser := fs.Bool("no-browser", false, "")
	asJSON := fs.Bool("json", false, "")
	admin := fs.Bool("admin", false, "")
	id := fs.String("id", "", "")
	issuer := fs.String("issuer", "", "")
	var give, take []string
	fs.Func("give", "", func(s string) error { give = append(give, s); return nil })
	fs.Func("take", "", func(s string) error { take = append(take, s); return nil })
	folders := offload.InPod
	fs.StringVar(&folders.Chunks, "chunks", folders.Chunks, "")
	fs.StringVar(&folders.Ctl, "ctl", folders.Ctl, "")
	fs.StringVar(&folders.Work, "work", folders.Work, "")
	fs.StringVar(&folders.Out, "out", folders.Out, "")
	tools := fs.String("tools", offload.ToolsDir, "")
	volume := fs.String("volume", "", "")
	var keep []string
	fs.Func("keep", "", func(s string) error { keep = append(keep, s); return nil })
	dir := fs.String("dir", "", "")
	timeout := fs.Duration("timeout", 0, "")
	image := fs.String("image", "", "")
	memory := fs.String("memory", "", "")
	cpu := fs.String("cpu", "", "")
	wakeFlag := fs.Bool("wake", false, "")
	detach := fs.Bool("detach", false, "")
	quiet := fs.Bool("quiet", false, "")
	var include []string
	fs.Func("include", "", func(s string) error { include = append(include, s); return nil })
	var reports []string
	fs.Func("report", "", func(s string) error { reports = append(reports, s); return nil })
	var cache []string
	fs.Func("cache", "", func(s string) error { cache = append(cache, s); return nil })
	fresh := fs.Bool("fresh", false, "")
	cacheSize := fs.String("cache-size", "", "")
	from := fs.Int64("from", 0, "")
	ports := map[int]int{}
	fs.Func("port", "", func(s string) error { return laptop.AddPort(ports, s) })
	var command []string
	dashed := false
	if i := slices.Index(args, "--"); i >= 0 {
		args, command, dashed = args[:i], args[i+1:], true
	}
	read := false // the flags are read, so --json counts
	failExec := func(err error) error {
		fmt.Fprintln(os.Stderr, "error:", err)
		report := runReport{Environment: *ns, State: offload.RunNotStarted, Reason: err.Error()}
		report.print(read && *asJSON, out, exitCode(125))
		return exitCode(125)
	}
	pos, err := parse(fs, args)
	if err != nil {
		words := firstWords(fs, args)
		if len(words) > 0 && words[0] == "exec" && (dashed || len(words) == 1 || words[1] != "list" && words[1] != "stop") {
			return failExec(err)
		}
		return err
	}
	read = true
	isExec := len(pos) > 0 && pos[0] == "exec"
	if !inAPod(pos) {
		leaveCluster()
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	// A command that would take them for its cluster would act on that of the folder.
	if !slices.Equal(pos[:min(len(pos), 2)], []string{"cluster", "use"}) {
		var takes []string
		for _, name := range []string{"kubeconfig", "context"} {
			if given[name] {
				takes = append(takes, "--"+name)
			}
		}
		if len(takes) > 0 {
			err := fmt.Errorf("only ploceus cluster use takes %s", strings.Join(takes, " and "))
			if isExec && !execListStop(pos, dashed) {
				return failExec(err)
			}
			return err
		}
	}
	if given["f"] && !slices.Equal(pos[:min(len(pos), 2)], []string{"cluster", "check"}) {
		err := errors.New("only ploceus cluster check takes -f")
		if isExec && !execListStop(pos, dashed) {
			return failExec(err)
		}
		return err
	}
	if len(pos) > 0 && pos[0] == "guard" {
		return laptop.GuardMain(command)
	}
	if len(pos) > 0 && pos[0] == "reaper" {
		return laptop.ReaperMain(os.Stdin)
	}
	if len(pos) > 0 && pos[0] == "relay" {
		return relay.Main(pos[1:])
	}
	if len(pos) > 0 && pos[0] == "credential" { // git asks for the key, in the pod that fetches
		return credential(out, pos[1:])
	}
	if len(pos) > 0 && pos[0] == "fetch" {
		return fetchRepo(out, pos[1:], *insecure)
	}
	// The pod of a run, in an image that Ploceus doesn't know: before any config.
	if len(pos) > 0 && pos[0] == "offload" {
		return offloadInPod(out, folders, *tools, *volume, keep, pos[1:], offload.Command{Args: command, Reports: reports, Dir: *dir, Timeout: *timeout}, *from)
	}
	if len(pos) > 0 && pos[0] == "version" { // a broken config doesn't stop it
		return printVersion(out)
	}
	if len(pos) > 0 && pos[0] == "credentials" { // nor kubectl, which runs this
		return laptop.Credentials(out, time.Now)
	}
	if err := config.Load(); err != nil {
		if isExec && !execListStop(pos, dashed) {
			return failExec(err)
		}
		return err
	}
	if len(pos) > 0 && pos[0] == "job" {
		return jobs.InPod.Run(out, pos[1:])
	}
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	verb := arg(0)
	if verb == "env" || verb == "shared" || (verb == "backup" || verb == "copies") && len(pos) > 1 || (verb == "cluster" && len(pos) > 1) || (verb == "policy" || verb == "server" || verb == "people") && len(pos) > 1 {
		verb += " " + arg(1)
	}
	switch verb {
	case "cluster":
		return showCluster(out)
	case "cluster use":
		return useCluster(out, *kubeconfig, *kubeContext, *yes)
	case "cluster check":
		if len(pos) != 2 || *valuesFile == "" {
			return errors.New("cluster check needs -f <values.yaml> and takes no more words")
		}
		return readiness.Check(out, *valuesFile)
	case "cluster forget":
		return forgetCluster(out)
	case "env create":
		return lifetime.Create(out, arg(2), *owner, times)
	case "env delete":
		return lifetime.Delete(out, arg(2), *yes)
	case "env persist":
		return lifetime.Persist(out, arg(2), !*off)
	case "env extend":
		return lifetime.Extend(out, arg(2))
	case "env list":
		return lifetime.List(out)
	case "policy":
		return lifetime.ShowPolicy(out)
	case "policy set":
		return lifetime.SetPolicy(out, times)
	case "shared install":
		return deploy.InstallShared(out, *version)
	case "check":
		return deploy.Check(out, pos[1:])
	case "deploy":
		if *untilEOF {
			stop.WhenClosed(os.Stdin)
		}
		return checkout.Deploy(arg(1), *ns, *ref, *build)
	case "push":
		return checkout.Push(out, arg(1), *ns, *watch)
	case "connect", "run", "exec":
		if execListStop(pos, dashed) {
			switch pos[1] {
			case "list":
				if err := refuseRunFlags("list", given); err != nil {
					return err
				}
				if len(pos) != 2 {
					return errors.New("ploceus exec list takes no more words")
				}
				ns, err := execEnvironment(*ns)
				if err != nil {
					return err
				}
				return listRuns(out, ns)
			case "stop":
				if err := refuseRunFlags("stop", given); err != nil {
					return err
				}
				if len(pos) != 3 {
					return errors.New("ploceus exec stop takes one id")
				}
				id := pos[2]
				if !validRunID(id) {
					return fmt.Errorf("%q is no run id: it is 8 characters of 0-9 and a-f", id)
				}
				ns, err := execEnvironment(*ns)
				if err != nil {
					return err
				}
				return stopRun(out, ns, id)
			}
		}
		if verb == "exec" && !dashed && len(pos) > 1 && pos[1] == "follow" {
			others := maps.Clone(given)
			delete(others, "out")
			delete(others, "quiet")
			delete(others, "json")
			if err := refuseRunFlags("follow", others); err != nil {
				return failExec(err)
			}
			if len(pos) != 3 {
				return failExec(errors.New("ploceus exec follow takes one id"))
			}
			id := pos[2]
			if !validRunID(id) {
				return failExec(fmt.Errorf("%q is no run id: it is 8 characters of 0-9 and a-f", id))
			}
			env, err := execEnvironment(*ns)
			if err != nil {
				return failExec(err)
			}
			return runFollow(out, os.Stderr, followOptions{NS: env, ID: id, Out: folders.Out, OutGiven: given["out"], Quiet: *quiet, JSON: *asJSON})
		}
		if verb == "exec" && len(pos) > 1 {
			return failExec(fmt.Errorf("ploceus exec takes no %q before --; put the command after --", pos[1]))
		}
		env, err := execEnvironment(*ns)
		if err != nil {
			if verb == "exec" {
				return failExec(err)
			}
			return err
		}
		if verb == "connect" {
			return laptop.Connect(out, env)
		}
		if verb == "run" {
			return laptop.Run(out, env, arg(1), *envFile, command, *replace, ports)
		}
		if err := runExec(out, os.Stderr, execOptions{NS: env, Image: *image, Memory: *memory, CPU: *cpu, Timeout: *timeout,
			Given: given, Include: include, Reports: reports, Cache: cache, Fresh: *fresh, CacheSize: *cacheSize, Out: folders.Out, Wake: *wakeFlag, Detach: *detach, Quiet: *quiet, JSON: *asJSON, Command: command}); err != nil {
			var code exitCode
			if errors.As(err, &code) {
				return err
			}
			return failExec(err)
		}
		return nil
	case "audit":
		return showAudit(out, os.Stderr, *ns, *person, *since)
	case "people":
		return showPeople(out, os.Stderr)
	case "people add":
		return addPerson(out, arg(2), *id, *issuer, *admin, *yes)
	case "backup":
		return runBackup(out, os.Stderr)
	case "backup list":
		return listCopies(out)
	case "backup get":
		return getCopy(out, arg(2))
	case "copies":
		return keepCopies(os.Stderr)
	case "copies list":
		return podCopies(out, copiesDir)
	case "copies get":
		return podCopy(out, copiesDir, arg(2))
	case "restore":
		return runRestore(out, arg(1), give, take, *yes)
	case "status":
		return status(out, *ns)
	case "explain":
		return explainEnvironment(out, *ns, arg(1), *asJSON)
	case "compare":
		return compareEnvironments(out, pos[1:])
	case "logs":
		return logs(out, *ns, arg(1))
	case "sleep", "wake":
		return sleepWake(out, *ns, verb, arg(1), !*noWait)
	case "destroy":
		if *untilEOF {
			stop.WhenClosed(os.Stdin)
		}
		return deploy.Destroy(out, arg(1), *ns)
	case "restart":
		return lifetime.Restart(out, arg(1), *ns)
	case "ui":
		if *cluster {
			return openServer(out, uiAddr(*addr, true))
		}
		return serveUI(uiAddr(*addr, false))
	case "server":
		return server.Run()
	case "login":
		return laptop.Login(out, arg(1), *addr, *noBrowser, time.Now)
	case "logout":
		return laptop.Logout(out)
	case "server check":
		return address.Check(out, arg(2), server.Policies())
	case "server secrets":
		others := len(given)
		for _, name := range []string{"make", "yes"} {
			if given[name] {
				others--
			}
		}
		if len(pos) > 2 || others > 0 {
			return errors.New("server secrets takes no words, and no flags but --make and --yes")
		}
		if *yes && !*makeThem {
			return errors.New("server secrets takes --yes with --make only")
		}
		if *makeThem {
			return secrets.Make(out, os.Stderr, *yes)
		}
		return secrets.Check(out)
	case "mcp":
		protocol := os.Stdout
		os.Stdout = os.Stderr // a stray print must not break the protocol
		return mcp.Serve(os.Stdin, protocol, *readOnly)
	case "janitor":
		return lifetime.Janitor(out)
	case "waker":
		latest := &wake.Latest{}
		go visit.Tend(context.Background(), os.Stderr, latest)
		return wake.Run(latest)
	case "webhook":
		return webhook.Serve()
	case "door":
		return visit.Run()
	}
	return fmt.Errorf("unknown command\n%s", usage)
}

// offloadInPod is what runs in the containers of the pod of a run, and what
// kubectl exec asks in "io".
func offloadInPod(out io.Writer, folders offload.Folders, tools, volume string, keep, pos []string, command offload.Command, from int64) error {
	verb := strings.Join(pos, " ")
	switch verb {
	case "run":
		if len(command.Args) == 0 {
			return errors.New("offload run needs a command after --")
		}
		end, err := offload.Run(folders, command, out)
		if end.Message != "" {
			fmt.Fprintln(os.Stderr, "ploceus:", end.Message)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "ploceus:", err)
		}
		if end.Exit != 0 {
			return exitCode(end.Exit)
		}
		return err
	case "prepare":
		if volume == "" && len(keep) > 0 {
			return errors.New("offload prepare --keep needs --volume")
		}
		if err := offload.Prepare(tools); err != nil || volume == "" {
			return err
		}
		return offload.PrepareVolume(volume, keep)
	case "io":
		return folders.Hold()
	case "missing", "receive", "start":
		if code := folders.Answer(verb, os.Stdin, out, os.Stderr); code != 0 {
			return exitCode(code)
		}
		return nil
	case "log":
		return folders.Log(from, out)
	case "end":
		err := folders.End(out)
		if errors.Is(err, offload.ErrNoEnd) {
			return exitCode(3)
		}
		return err
	case "reports":
		if code := folders.AnswerReport(from, out, os.Stderr); code != 0 {
			return exitCode(code)
		}
		return nil
	case "done":
		return folders.Done()
	}
	return fmt.Errorf("unknown command\n%s", usage)
}

// uiAddr is where the page is served. That of the server has a port of its own: it is the address of the settings of
// sign-in.
func uiAddr(addr string, cluster bool) string {
	if cluster {
		return cmp.Or(addr, "127.0.0.1:18091")
	}
	return cmp.Or(addr, "127.0.0.1:18090")
}
