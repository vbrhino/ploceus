package deploy

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

var toolboxImage = config.Env("PLOCEUS_TOOLBOX", "alpine/k8s:1.34.1")

// docker is the Tools of a laptop: it has no more than docker.
type docker struct{}

// Command runs in a container of the toolbox image, with the developer's credentials.
func (docker) Command(k kube.Cluster, files map[string]string, logins string, command ...string) *exec.Cmd {
	mount, at := strings.TrimSuffix(k.Config, ".yaml")+".toolbox.yaml:/kubeconfig:ro", "/kubeconfig"
	var noKey error
	switch {
	case k.Toolbox != nil:
		var folder string
		folder, noKey = k.Toolbox.Folder()
		mount, at = folder+":/kube:ro", "/kube/config"
	case k.ByLogin(): // there is no such file, and docker would make a folder of that name
		noKey = errors.New("there is no key for the toolbox")
	}
	args := []string{"run", "--rm", "-i", "--network", config.Env("PLOCEUS_NETWORK", "ploceus"), "-v", mount, "-e", "KUBECONFIG=" + at}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		args = append(args, "-v", files[name]+":"+name+":ro")
	}
	environ := k.Environ()
	if logins != "" {
		args, environ = append(args, "-e", helmLogin), append(environ, helmLogin+"="+logins)
	}
	cmd := exec.Command("docker", append(append(args, toolboxImage), command...)...)
	cmd.Env, cmd.Err = environ, cmp.Or(noKey, cmd.Err)
	return cmd
}

// Has leaves the question to askRegistry: the registry is only reached on the network of the cluster.
func (docker) Has(string) (has, asked bool, err error) { return false, false, nil }

// loginEnv holds a login for docker, beside those in its config.json.
const loginEnv = "DOCKER_AUTH_CONFIG"

// builderName is as in local/up.sh. "buildx create" leaves a builder that exists as it is, so one that is asked for
// differently needs another name.
const builderName = "ploceus-tls"

// neverConnected says whether buildx gave up before the build began. It waits for the builder and then only says that
// time ran out, also when the certificate is refused.
func neverConnected(printed string) bool {
	return strings.Contains(printed, "[internal] waiting for connection") && !strings.Contains(printed, "[internal] load build definition")
}

// whyNotBuilt adds to the error of a build what to do, where what buildx printed doesn't say it.
func whyNotBuilt(printed string, sent bool, err error) error {
	switch {
	case neverConnected(printed):
		return fmt.Errorf("the builder can't be reached with this certificate: is the cluster up? If so, run local/up.sh: %w", err)
	case refusedByRegistry(printed) && sent:
		return fmt.Errorf("%w; an old Docker doesn't hand it over, so update Docker if that didn't help: %w", loginRefused(true), err)
	case refusedByRegistry(printed):
		return fmt.Errorf("%w: %w", loginRefused(false), err)
	}
	return err
}

// The files that who asks the builder shows it, and the keys of the Secrets of the builder.
const (
	BuilderCA   = "ca.pem"
	BuilderCert = "cert.pem"
	BuilderKey  = "key.pem"
)

// createBuilder gives the arguments that tell buildx where the builder is and with which certificate to ask it.
func createBuilder() ([]string, error) {
	certs, err := filepath.Abs(filepath.Join(config.Home(), "builder"))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(certs, BuilderCert)); err != nil { // no path: the reason goes into the cluster
		return nil, errors.New("there is no certificate for the builder: local/up.sh makes the folder .state/builder, which belongs beside the credentials")
	}
	args := []string{"buildx", "create", "--name", builderName, "--driver", "remote"}
	for _, opt := range []string{"cacert=" + BuilderCA, "cert=" + BuilderCert, "key=" + BuilderKey} {
		name, file, _ := strings.Cut(opt, "=")
		args = append(args, "--driver-opt", name+"="+filepath.Join(certs, file))
	}
	return append(args, builder), nil
}

// Build builds on the cluster and exports the image by digest: unchanged content means no new rollout.
func (docker) Build(k kube.Cluster, b Build, out io.Writer) (digest string, err error) {
	meta := filepath.Join(config.Home(), fmt.Sprintf("build-%d.json", os.Getpid()))
	defer os.Remove(meta)
	environ := append(k.Environ(), "BUILDX_CONFIG="+filepath.Join(config.Home(), "buildx"))
	how, err := createBuilder()
	if err != nil {
		return "", err
	}
	create := exec.Command("docker", how...)
	create.Env = environ
	if said, err := create.CombinedOutput(); err != nil && !strings.Contains(string(said), "existing instance") {
		return "", kube.Quoted{Summary: "docker buildx create failed", Text: string(said)}
	}
	args := []string{"buildx", "--builder", builderName, "build", b.Context, "-f", b.Dockerfile,
		"--provenance=false", "--metadata-file", meta, "--progress=plain",
		"--output", "type=image,push=true,name=" + registry + "/" + b.Repo + ":dev"}
	if b.Target != "" {
		args = append(args, "--target", b.Target)
	}
	for _, a := range b.Args {
		args = append(args, "--build-arg", a)
	}
	// "RUN --mount=type=cache" folders are shared by name between all builds: each environment gets its own.
	args = append(args, "--build-arg", "BUILDKIT_CACHE_MOUNT_NS="+k.NS)
	login := loginFile()
	if login != "" {
		raw, err := os.ReadFile(login)
		if err != nil {
			return "", err
		}
		environ = append(environ, loginEnv+"="+string(raw)) // for this call only; the user's own settings stay as they are
	}
	cmd := exec.Command("docker", args...)
	cmd.Env = environ
	stdout, stderr := piped(out), piped(out)
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, io.MultiWriter(stderr, &said)
	err = cmd.Run()
	stdout.Close()
	stderr.Close()
	if err != nil {
		return "", whyNotBuilt(said.String(), login != "", err)
	}
	return digestOf(meta)
}
