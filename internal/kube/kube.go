package kube

import (
	"bytes"
	"encoding/json"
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

// InCluster tells whether this program runs in the cluster.
func InCluster() bool { return os.Getenv("KUBERNETES_SERVICE_HOST") != "" }

// Cluster talks to the API server with one identity: a developer (namespace) or the admin.
type Cluster struct {
	Config, NS string
	Steady     bool // calls end in time, and Ctrl-C doesn't interrupt them
}

func Admin() (Cluster, error) { return open("admin", "") }

// EnvironmentName tells whether ns can be an environment. "admin" never is one: its credentials are those of the admin.
func EnvironmentName(ns string) bool { return NamePattern.MatchString(ns) && ns != "admin" }

func Developer(ns string) (Cluster, error) {
	if !EnvironmentName(ns) {
		return Cluster{}, fmt.Errorf("invalid or missing namespace %q (use -n)", ns)
	}
	return open(ns, ns)
}

// open refuses every API server that is not on this machine.
func open(identity, ns string) (Cluster, error) {
	if InCluster() {
		return Cluster{NS: ns}, nil
	}
	k := Cluster{Config: filepath.Join(config.Home(), identity+".yaml"), NS: ns}
	if _, err := os.Stat(k.Config); err != nil {
		return k, fmt.Errorf("no credentials for %q: %w", identity, err)
	}
	server, err := k.Run(nil, "config", "view", "--minify", "-o", "jsonpath={.clusters[0].cluster.server}")
	if err != nil {
		return k, err
	}
	u, err := url.Parse(server)
	if err != nil || u.Hostname() != "127.0.0.1" {
		return k, fmt.Errorf("refusing non-local API server %q", server)
	}
	return k, nil
}

func (k Cluster) In(ns string) Cluster { k.NS = ns; return k }

func (k Cluster) Command(args ...string) *exec.Cmd {
	if k.NS != "" {
		args = append([]string{"-n", k.NS}, args...)
	}
	if k.Steady {
		args = append([]string{"--request-timeout=8s"}, args...)
	}
	cmd := exec.Command("kubectl", args...)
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

func (k Cluster) Run(stdin []byte, args ...string) (string, error) {
	cmd := k.Command(args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return out.String(), Quoted{"kubectl " + args[0] + " failed", fmt.Sprintf("kubectl %s: %s", args[0], strings.TrimSpace(errs.String()))}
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

// Time is that of the cluster; the clock of a laptop can be far off.
func (k Cluster) Time() (time.Time, error) {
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
	if k.Config != "" {
		keep = append(keep, "KUBECONFIG="+k.Config)
	}
	return keep
}

func Now() string { return time.Now().UTC().Format(time.RFC3339) }
