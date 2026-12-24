// Package checkout is a repository on this machine and what is done with it: its place in the catalog, its branches and
// the deploy of one of its commits.
package checkout

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/stop"
)

var run = deploy.Run // tests look at what would go out

// Deploy sends the working copy of a checkout, or a ref of it from a copy that is removed afterwards. With build it
// builds also when the source is the same.
func Deploy(dir, ns, ref string, build bool) error {
	name := ref
	if ref == "HEAD" {
		name = branch(dir)
	}
	return send(dir, ns, ref, name, build)
}

// send is Deploy with the name that the environment shows for the ref.
func send(dir, ns, ref, name string, build bool) error {
	defer stop.Gently()() // from before there is a copy to clean up
	source := deploy.Source{Dir: dir, Ref: name, Build: build}
	if ref == "" {
		source.Commit, _ = git(dir, "rev-parse", "HEAD")
		return run(source, ns)
	}
	source.CheckingOut = time.Now()
	copied, commit, err := checkout(dir, ref)
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Dir(copied))
	source.Dir, source.Commit = copied, commit
	return run(source, ns)
}

// Branches lists what is already fetched; it does not contact the remote.
func Branches(dir string) []string {
	out, err := exec.Command("git", "-C", dir, "for-each-ref", "--sort=-committerdate", "--count=40",
		"--format=%(refname:short)", "refs/heads", "refs/remotes/origin").Output()
	list := []string{}
	if err != nil {
		return list
	}
	for _, b := range strings.Fields(string(out)) {
		if b != "origin" && b != "origin/HEAD" {
			list = append(list, b)
		}
	}
	return list
}

// checkout unpacks a ref next to the state, so the working copy of the user is never touched.
func checkout(dir, ref string) (path, commit string, err error) {
	if strings.HasPrefix(ref, "-") {
		return "", "", errors.New("invalid ref")
	}
	if dir == "" { // git and Abs would both take the current folder
		return "", "", errors.New("missing project directory")
	}
	raw, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
	if err != nil {
		return "", "", errors.New("unknown ref " + ref)
	}
	commit = strings.TrimSpace(string(raw))
	parent, err := os.MkdirTemp(config.Home(), "src-")
	if err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(parent)
		}
	}()
	full, err := folder(dir)
	if err != nil {
		return "", "", err
	}
	path = filepath.Join(parent, filepath.Base(full)) // the directory name is the fallback project name
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", "", err
	}
	archive := filepath.Join(parent, "src.tar")
	if out, err := exec.Command("git", "-C", dir, "archive", "-o", archive, commit).CombinedOutput(); err != nil {
		return "", "", errors.New(string(out))
	}
	if out, err := exec.Command("tar", "-xf", archive, "-C", path).CombinedOutput(); err != nil {
		return "", "", errors.New(string(out))
	}
	return path, commit, nil
}

// folder is the full path of dir, for its name: "." and ".." are none. Git follows ".." through a symlink, so there the
// answer comes from git. Any other path keeps its own name, also when it is a symlink.
func folder(dir string) (string, error) {
	if filepath.Base(dir) != ".." {
		return filepath.Abs(dir)
	}
	top, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	prefix, err := git(dir, "rev-parse", "--show-prefix")
	return filepath.Join(top, prefix), err
}
