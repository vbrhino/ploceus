package kube

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
)

var NamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// outside says that this program runs for a person, not as a part of Ploceus in a pod.
var outside bool

// Outside holds for the rest of the process: a shell in a pod doesn't choose a cluster for a person.
func Outside() { outside = true }

// InCluster tells whether this program runs in the cluster as a part of Ploceus, so not for a person.
func InCluster() bool { return !outside && os.Getenv("KUBERNETES_SERVICE_HOST") != "" }

// PodKubeconfig names the setting of a pod that holds the file kubectl reads there.
const PodKubeconfig = "PLOCEUS_KUBECONFIG"

// RunLimit is the longest that one call may take of the waker, the janitor, the loops of the server and its audit log,
// one about the people, one of "cluster check", one of a change for the page, one of the start of a run and of the look
// at its pod while its source is sent, and the follow of a run: its reads and its question for the end. The other reads
// for the page end with their request.
const RunLimit = 30 * time.Second

// DoorLimit is the longest that one call of the door may take. All calls of one answer share a deadline below the
// 10 s after which the server stops writing.
const DoorLimit = 8 * time.Second

// Cluster talks to the API server with one identity: a developer (namespace) or the admin.
type Cluster struct {
	Config, NS string
	// Steady calls aren't interrupted by Ctrl-C. Where kubectl has a kubeconfig file, or runs outside a pod, it gives up
	// a request after 8 s; in a pod without a file only Limit ends a call.
	Steady bool
	// Limit is the longest that one Run may take; zero is no limit.
	Limit time.Duration
	// Context ends the calls with it; nil where only Limit ends them.
	Context  context.Context
	OwnClock bool // Time asks this machine: asking the cluster takes the right to create
	Toolbox  Toolbox
	// developer is the environment whose developer this is; empty for any other identity.
	developer string
}

// CutOff is err of a command in the container of the toolbox, with what the end of its key can have done.
func (k Cluster) CutOff(err error) error {
	if k.Toolbox == nil {
		return err
	}
	return k.Toolbox.CutOff(err)
}

// Step says that a command in the container of the toolbox begins.
func (k Cluster) Step() {
	if k.Toolbox != nil {
		k.Toolbox.Step()
	}
}

// Toolbox is the key in the container of the toolbox, of a deploy that has no file of its environment.
type Toolbox interface {
	// Folder gives the folder that holds the kubeconfig for the container, with a key that is good.
	Folder() (string, error)
	// Step says that a command of the repository begins in the container.
	Step()
	// CutOff adds to the error of a command in that container what the end of its key can have done.
	CutOff(err error) error
}

func Admin() (Cluster, error) { return open("admin", "") }

// EnvironmentName tells whether ns can be an environment. "admin" never is one: its credentials are those of the admin.
func EnvironmentName(ns string) bool { return NamePattern.MatchString(ns) && ns != "admin" }

func Developer(ns string) (Cluster, error) {
	if !EnvironmentName(ns) {
		return Cluster{}, fmt.Errorf("invalid or missing namespace %q (use -n)", ns)
	}
	k, err := open(ns, ns)
	if InCluster() {
		return k, err
	}
	// Only without a file: one that the API server refuses is never passed over for another key.
	if errors.Is(err, os.ErrNotExist) {
		if k, err = open(LoginFile, ns); errors.Is(err, os.ErrNotExist) {
			err = noKey(ns, err)
		}
	}
	k.developer = ns
	return k, err
}

// noKey is the error of an environment without a file and without a sign-in. A folder of a cluster elsewhere takes a
// sign-in at its own server alone, so the address is named.
func noKey(ns string, err error) error {
	c, there, unread := elsewhere()
	switch {
	case unread != nil:
		return unread
	case there:
		return fmt.Errorf("no credentials for %q: run ploceus login %s, or put %s.yaml of this cluster into %s: %w",
			ns, cmp.Or(c.Login, "<address of its server>"), ns, config.Home(), err)
	}
	return fmt.Errorf("no credentials for %q: run ploceus login: %w", ns, err)
}

// LoginFile is the kubeconfig that "ploceus login" writes, without its ".yaml". No environment can have this name.
const LoginFile = "login_key"

// ByLogin tells whether this is a developer with the key of "ploceus login".
func (k Cluster) ByLogin() bool {
	return k.developer != "" && filepath.Base(k.Config) == LoginFile+".yaml"
}

// advice is what to do about an error of kubectl with the credentials of a developer.
func (k Cluster) advice(said string) string {
	switch {
	case k.developer == "":
	case !k.ByLogin():
		if strings.Contains(said, "You must be logged in to the server") || strings.Contains(said, "provide credentials") {
			if c, there, err := elsewhere(); err != nil || there {
				return "\nthe API server refuses " + k.Config + ": remove that file, so that the key of your sign-in is used, and run ploceus login " +
					cmp.Or(c.Login, "<address>")
			}
			return "\nthe API server refuses " + k.Config + ": remove that file, so that the key of your sign-in is used, and run ploceus login. " +
				"An environment without a person gets a new file from a cluster admin: ploceus env create " + k.developer + " --owner <who>"
		}
	// Not every "forbidden": a quota and a policy refuse with that word too.
	case k.NS == k.developer && strings.Contains(said, `is forbidden: User "system:serviceaccount:ploceus-people:`) && strings.Contains(said, " cannot "):
		return "\nyou may not change environment " + k.NS + ": check its name, or ask its owner to share it with you, or an admin of its team"
	}
	return ""
}

// open refuses every API server that is not on this machine, or, in a folder with a record, not the one of the record.
func open(identity, ns string) (Cluster, error) {
	if InCluster() {
		k := Cluster{Config: os.Getenv(PodKubeconfig), NS: ns}
		if k.Config == "" {
			return k, nil
		}
		// kubectl passes over a file that isn't there.
		if _, err := os.Stat(k.Config); err != nil {
			return k, fmt.Errorf("no kubeconfig at %s, which %s names; install the platform again: %w", k.Config, PodKubeconfig, err)
		}
		return k, nil
	}
	k := Cluster{Config: filepath.Join(config.Home(), identity+".yaml"), NS: ns}
	if _, err := os.Stat(k.Config); err != nil {
		return k, fmt.Errorf("no credentials for %q: %w", identity, err)
	}
	choice, chosen, err := ReadChoice()
	if err != nil {
		return k, err
	}
	if chosen {
		return k, k.matches(choice)
	}
	server, err := k.Run(nil, "config", "view", "--minify", "-o", "jsonpath={.clusters[0].cluster.server}")
	if err != nil {
		return k, err
	}
	if !Local(server) {
		return k, unsigned(identity, fmt.Errorf("refusing non-local API server %q", server))
	}
	return k, nil
}

// unsigned is refusal, or, of the kubeconfig that a logout leaves, that nobody is signed in: the folder has no record.
func unsigned(identity string, refusal error) error {
	if identity != LoginFile {
		return refusal
	}
	return errors.New("you aren't signed in: run ploceus login <address>")
}

// ShellWord is s as one word of a command for a shell.
func ShellWord(s string) string {
	plain := func(r rune) bool {
		return strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-", r)
	}
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !plain(r) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Local tells whether the address of an API server is one on this machine.
func Local(server string) bool {
	u, err := url.Parse(server)
	return err == nil && u.Hostname() == "127.0.0.1"
}

// Forbidden tells whether the API server refused a call for want of a right.
func Forbidden(err error) bool { return err != nil && strings.Contains(err.Error(), "(Forbidden)") }

func (k Cluster) In(ns string) Cluster { k.NS = ns; return k }

func (k Cluster) Command(args ...string) *exec.Cmd {
	if k.NS != "" {
		args = append([]string{"-n", k.NS}, args...)
	}
	// Given --request-timeout, kubectl no longer takes the account of its pod by itself: without a file it asks localhost.
	if k.Steady && (k.Config != "" || !InCluster()) {
		args = append([]string{"--request-timeout=8s"}, args...)
	}
	cmd := exec.Command("kubectl", args...)
	if k.Context != nil {
		cmd = exec.CommandContext(k.Context, "kubectl", args...)
		cmd.WaitDelay = time.Second // what kubectl started can hold its output open
	}
	if k.Steady {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	cmd.Env = k.Environ()
	return cmd
}

// Quoted is an error with the output of a command in it. That output can hold anything, so where an error is kept,
// only the summary is.
type Quoted struct{ Summary, Text string }

func (q Quoted) Error() string { return q.Text }

// overdue is what the error of a call that took longer than Limit says. It reads as no answer of the API server.
const overdue = "didn't end within"

var errOverdue = errors.New(overdue)

// TimedOut says whether a call took longer than Limit. A write may have arrived or not.
func TimedOut(err error) bool { return err != nil && strings.Contains(err.Error(), overdue) }

func (k Cluster) Run(stdin []byte, args ...string) (string, error) {
	if k.Limit > 0 {
		parent := k.Context
		if parent == nil {
			parent = context.Background()
		}
		ctx, done := context.WithTimeoutCause(parent, k.Limit, errOverdue)
		defer done()
		k.Context = ctx
	}
	cmd := k.Command(args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(errs.String())
		// What kubectl wrote before it was stopped is left out: it is no answer, and could be read as one.
		if k.Limit > 0 && errors.Is(context.Cause(k.Context), errOverdue) {
			said = fmt.Sprintf("%s %s", overdue, k.Limit)
		}
		return out.String(), Quoted{"kubectl " + args[0] + " failed", fmt.Sprintf("kubectl %s: %s%s", args[0], said, k.advice(said))}
	}
	return out.String(), nil
}

func (k Cluster) Get(into any, args ...string) error {
	out, err := k.Run(nil, append([]string{"get", "-o", "json"}, args...)...)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(out), into)
}

// Time is that of the cluster; the clock of a laptop can be far off. A pod of the server has the time of its node, and
// those are kept equal.
func (k Cluster) Time() (time.Time, error) {
	if k.OwnClock {
		return time.Now().UTC(), nil
	}
	// The server stamps what it would create, and creates nothing.
	out, err := k.Run(nil, "create", "configmap", "ploceus-clock", "--dry-run=server", "-o", "jsonpath={.metadata.creationTimestamp}")
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, out)
}

// TimeOrLocal is Time, and ours when the cluster can't be asked: for a stamp that only measures, where going on matters more.
func (k Cluster) TimeOrLocal() time.Time {
	now, err := k.Time()
	if err != nil {
		return time.Now()
	}
	return now
}

// Environ drops proxies and any other cluster configuration.
func (k Cluster) Environ() []string {
	var keep []string
	for _, kv := range os.Environ() {
		key := strings.ToUpper(strings.SplitN(kv, "=", 2)[0])
		if key == "KUBECONFIG" || strings.HasSuffix(key, "_PROXY") {
			continue
		}
		keep = append(keep, kv)
	}
	switch {
	case k.Config != "":
		keep = append(keep, "KUBECONFIG="+k.Config)
	case InCluster():
		// kubectl then takes the account of its pod. Without the variable, a file in a home folder comes first.
		keep = append(keep, "KUBECONFIG="+os.DevNull)
	}
	return keep
}

func Now() string { return time.Now().UTC().Format(time.RFC3339) }
