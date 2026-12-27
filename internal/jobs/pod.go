package jobs

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
)

// Folders are where the containers of a Job work, as its spec mounts them.
type Folders struct{ Source, State, Token, Kubeconfig, Log string }

// InPod is the folders of a pod.
var InPod = Folders{sourceDir, stateDir, tokenDir, kubeconfig, "/dev/termination-log"}

// Run is "job <step> <environment> <repository> [ref or seen]" in a pod: prepare, apply or destroy. prepare takes the
// ref, destroy the ID of the deploy that was on record. "job shared <version>" installs the shared infra.
func (f Folders) Run(out io.Writer, args []string) error {
	if len(args) == 2 && args[0] == Shared {
		return f.shared(out, args[1])
	}
	if len(args) < 3 || args[0] == "prepare" && len(args) != 4 {
		return errors.New("job takes prepare, apply or destroy, the environment and the repository, or shared and a version, and runs inside the cluster")
	}
	step, ns, repo := args[0], args[1], args[2]
	if err := f.writeKubeconfig(ns); err != nil {
		return err
	}
	if step == "destroy" {
		seen := ""
		if len(args) > 3 {
			seen = args[3]
		}
		why, err := f.why()
		if err != nil {
			return err
		}
		defer why.Close()
		return deploy.DestroyJob(out, why, repo, ns, seen)
	}
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	pod := deploy.Pod{Job: os.Getenv("PLOCEUS_JOB"), Name: os.Getenv("PLOCEUS_POD")}
	source := deploy.Source{Dir: filepath.Join(f.Source, "tree"), Name: repo}
	prepared := filepath.Join(f.State, "prepared.json")
	switch step {
	case "prepare":
		commit, err := os.ReadFile(filepath.Join(f.Source, "commit"))
		if err != nil {
			return err
		}
		source.Commit, source.Ref = strings.TrimSpace(string(commit)), args[3]
		p, err := deploy.PrepareJob(out, source, k, pod)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		return os.WriteFile(prepared, raw, 0o600)
	case "apply":
		raw, err := os.ReadFile(prepared)
		if err != nil {
			return err
		}
		var p deploy.Prepared
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		return deploy.ApplyJob(out, source, k, pod, p)
	}
	return errors.New("job takes prepare, apply or destroy")
}

// why is where Kubernetes reads why a container ended.
func (f Folders) why() (*os.File, error) {
	return os.OpenFile(f.Log, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
}

func (f Folders) shared(out io.Writer, version string) error {
	if err := f.writeKubeconfig(kube.SharedNS); err != nil {
		return err
	}
	why, err := f.why()
	if err != nil {
		return err
	}
	defer why.Close()
	return deploy.SharedJob(out, why, version)
}

// writeKubeconfig is for the rights of one environment: the token of its account, and its namespace, where a plain
// kubectl of the repository must land.
func (f Folders) writeKubeconfig(ns string) error {
	raw, err := json.Marshal(object{"apiVersion": "v1", "kind": "Config", "current-context": "environment",
		"clusters": []any{object{"name": "here", "cluster": object{"server": "https://kubernetes.default.svc", "certificate-authority": filepath.Join(f.Token, "ca.crt")}}},
		"users":    []any{object{"name": "job", "user": object{"tokenFile": filepath.Join(f.Token, "token")}}},
		"contexts": []any{object{"name": "environment", "context": object{"cluster": "here", "user": "job", "namespace": ns}}},
	})
	if err != nil {
		return err
	}
	return os.WriteFile(f.Kubeconfig, raw, 0o600)
}
