package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// Tools runs what a deploy needs. A laptop does it in containers of docker; in a pod everything is at hand.
type Tools interface {
	// Command runs in the image with kubectl, kustomize, helm and envsubst. files maps a name in it to a file or folder
	// here, and the command names it by that name. logins is the name in files of the file with the logins of Helm, or
	// empty. The command takes no other variables: those of an environment would have a say in the program that runs it.
	Command(k kube.Cluster, files map[string]string, logins string, command ...string) *exec.Cmd
	// Build builds, pushes and returns the digest.
	Build(k kube.Cluster, b Build, out io.Writer) (digest string, err error)
	// Has says whether the registry has the image. asked is false where the registry can't be reached from here: then
	// it is asked right before the deploy commands. A registry that wants another login is an error, not an image that is gone.
	Has(image string) (has, asked bool, err error)
}

// Build is one image to make. Context and Dockerfile are paths on this machine.
type Build struct {
	Context, Dockerfile string
	Repo, Target        string
	Args                []string
}

// tools is how this process runs them: a pod sets its own.
var tools Tools = docker{}

// scratch gives the folder for files that live as long as a step: a pod can't write beside its program.
var scratch = config.Home

const manifestTypes = "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json"

// oldFrontend matches a "syntax" line with a version of docker/dockerfile that doesn't know BUILDKIT_CACHE_MOUNT_NS.
var oldFrontend = regexp.MustCompile(`(?i)syntax.*docker/dockerfile:((0\.\d+|1\.0)(\.\d+)?|1\.1\.[0-2])-experimental`)

func refuseOldFrontend(dockerfile []byte) error {
	for i, line := range strings.Split(string(dockerfile), "\n") {
		if oldFrontend.MatchString(line) {
			return fmt.Errorf("line %d of the Dockerfile: this version of docker/dockerfile shares cache folders between environments, use docker/dockerfile:1", i+1)
		}
	}
	return nil
}

// digestOf reads what the builder wrote about its build.
func digestOf(metadata string) (string, error) {
	raw, err := os.ReadFile(metadata)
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
