package checkout

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// Listing is what of a working copy goes along: Paths are relative to Root, and Left says what stays behind and why.
type Listing struct {
	Root  string   // the folder of the repository
	Paths []string // relative to Root, with "/", sorted, each once
	Left  []Left   // what stays behind, sorted by path
}

// Left is one path that stays behind, with the reason for it.
type Left struct {
	Path   string
	Reason string
}

// The reasons a path stays behind.
const (
	whySecret    = "looks like a secret"
	whyRepo      = "another repository"
	whySubmodule = "submodule that isn't checked out"
	whyDeep      = "a submodule more than 10 deep"
	whyOutside   = "link to outside"
	whyLink      = "a folder on the way is a link"
	whyKind      = "not a file"
	whyName      = "name isn't UTF-8"
)

// maxSubmodules is how deep submodules are followed.
const maxSubmodules = 10

// Files is what of the working copy of the repository that dir is in goes along: what it tracks and what it doesn't
// ignore, of itself and of its initialised submodules. No content of a file is read. include names paths relative to
// dir, where the person stands, that go along although they look like a secret.
func Files(dir string, include []string) (Listing, error) {
	root, prefix, err := rootOf(dir)
	if err != nil {
		return Listing{}, err
	}
	w := &working{root: root, paths: map[string]bool{}, left: map[string]string{}}
	if err := w.list(root, "", 0); err != nil {
		return Listing{}, err
	}
	if err := w.take(prefix, include); err != nil {
		return Listing{}, err
	}
	l := Listing{Root: root}
	for p := range w.paths {
		l.Paths = append(l.Paths, p)
	}
	slices.Sort(l.Paths)
	for p, why := range w.left {
		l.Left = append(l.Left, Left{Path: p, Reason: why})
	}
	slices.SortFunc(l.Left, func(a, b Left) int { return cmp.Compare(a.Path, b.Path) })
	return l, nil
}

// rootOf is the folder of the repository that dir is in, and where dir stands in it.
func rootOf(dir string) (root, prefix string, err error) {
	if dir == "" {
		return "", "", errors.New("missing project directory")
	}
	if root, err = gitAlone(dir, "rev-parse", "--show-toplevel"); err != nil {
		if bare, _ := gitAlone(dir, "rev-parse", "--is-bare-repository"); strings.TrimSpace(bare) == "true" {
			return "", "", fmt.Errorf("%s is a git repository without a working copy", dir)
		}
		if errors.Is(err, exec.ErrNotFound) {
			return "", "", fmt.Errorf("%s can't be listed: git can't be run: %w", dir, err)
		}
		return "", "", fmt.Errorf("%s isn't a git repository: %s", dir, said(err))
	}
	if prefix, err = gitAlone(dir, "rev-parse", "--show-prefix"); err != nil {
		return "", "", fmt.Errorf("%s isn't a git repository: %s", dir, said(err))
	}
	return strings.TrimSuffix(root, "\n"), strings.TrimSuffix(prefix, "\n"), nil // a name may end in a space
}

// gitAlone runs git so that who runs the command has no say in which repository it reads or in what it prints: no
// GIT_DIR, no GIT_INDEX_FILE and nothing else of git from the environment, no pager, no hook, the same words in every
// locale. What the person set for git itself still counts, so the list is what git status shows them.
func gitAlone(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir, "--no-pager", "-c", "core.hooksPath=/dev/null"}, args...)...)
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "LC_ALL=C")
	out, err := cmd.Output()
	return string(out), err
}

// said is what git answered on an error.
func said(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return strings.TrimSpace(string(exit.Stderr))
	}
	return err.Error()
}

// working collects what goes along and what stays behind of one working copy.
type working struct {
	root  string            // the folder of the repository at the top
	paths map[string]bool   // relative to that folder
	left  map[string]string // and why one of them stays behind
}

// leave says why a path stays behind; the first reason is kept.
func (w *working) leave(p, why string) {
	if _, seen := w.left[p]; !seen {
		w.left[p] = why
	}
}

// list adds what the repository in dir holds, under the prefix that it has in the working copy.
func (w *working) list(dir, prefix string, depth int) error {
	all, err := gitAlone(dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return fmt.Errorf("%s can't be listed: %s", dir, said(err))
	}
	index, err := gitAlone(dir, "ls-files", "-z", "-s", "--cached")
	if err != nil {
		return fmt.Errorf("%s can't be listed: %s", dir, said(err))
	}
	tracked, gitlinks := readIndex(index)
	committed, err := committedIn(dir)
	if err != nil {
		return err
	}
	for _, name := range strings.Split(all, "\x00") {
		if name == "" {
			continue
		}
		p := prefix + strings.TrimSuffix(name, "/")
		known := tracked[name] && committed[name] // after git rm --cached it is a new file again, whatever HEAD holds
		switch {
		case !utf8.ValidString(p):
			w.leave(p, whyName) // the list goes out as JSON, which holds no such name
			continue
		case isGitName(p):
			continue // .git is never sent, also not the file of a worktree or of a submodule
		}
		if strings.HasSuffix(name, "/") {
			w.leave(p, whyRepo) // another repository, which ls-files gives as one folder
			continue
		}
		info, linkOnTheWay, err := look(dir, name) // before a gitlink is followed, which else leaves the repository
		if linkOnTheWay {
			w.leave(p, whyLink)
			continue
		}
		if gitlinks[name] && (err != nil || info.Mode()&fs.ModeSymlink == 0) { // one that is a link now goes as a link
			abs := filepath.Join(dir, filepath.FromSlash(name))
			switch {
			case depth >= maxSubmodules:
				w.leave(p, whyDeep)
			case !checkedOut(abs):
				w.leave(p, whySubmodule)
			default:
				if err := w.list(abs, p+"/", depth+1); err != nil {
					return err
				}
			}
			continue
		}
		if err != nil {
			continue // what isn't there stays behind without a word: a tracked file that was deleted, a path that is a folder now
		}
		switch info.Mode().Type() {
		case fs.ModeSymlink:
			target, err := os.Readlink(filepath.Join(dir, filepath.FromSlash(name)))
			switch {
			case err != nil:
			case !utf8.ValidString(target):
				w.leave(p, whyName)
			case !inside(p, target):
				w.leave(p, whyOutside)
			case secret(name, target, known):
				w.leave(p, whySecret)
			default:
				w.paths[p] = true
			}
		case 0:
			if secret(name, "", known) {
				w.leave(p, whySecret)
				continue
			}
			w.paths[p] = true
		case fs.ModeDir:
			// a path that is a folder now
		default:
			w.leave(p, whyKind) // a socket, a pipe or a device
		}
	}
	return nil
}

// readIndex is which paths the index holds, and which of them are submodules.
func readIndex(index string) (tracked, gitlinks map[string]bool) {
	tracked, gitlinks = map[string]bool{}, map[string]bool{}
	for _, line := range strings.Split(index, "\x00") {
		if fields, name, ok := strings.Cut(line, "\t"); ok {
			tracked[name] = true
			if strings.HasPrefix(fields, "160000 ") { // in the middle of a merge a path has more than one line
				gitlinks[name] = true
			}
		}
	}
	return tracked, gitlinks
}

// committedIn is what HEAD of the repository in dir holds: nothing without a commit. What is only staged is new.
func committedIn(dir string) (map[string]bool, error) {
	committed := map[string]bool{}
	// git answers nothing for a HEAD without a commit, and then all is new.
	if head, _ := gitAlone(dir, "rev-parse", "--verify", "--quiet", "HEAD"); head == "" {
		return committed, nil
	}
	all, err := gitAlone(dir, "ls-tree", "-r", "-z", "--name-only", "--full-tree", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("%s can't be listed: %s", dir, said(err))
	}
	for _, name := range strings.Split(all, "\x00") {
		committed[name] = true
	}
	return committed, nil
}

// checkedOut says whether a gitlink has a repository of its own under its path.
func checkedOut(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// isGitName says whether .git is the whole path or one of its folders.
func isGitName(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

// look is os.Lstat that follows no link on the way either; it says when a folder on the way is a link.
func look(dir, name string) (os.FileInfo, bool, error) {
	for i := range len(name) {
		if name[i] != '/' {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name[:i])))
		if err != nil {
			return nil, false, err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			return nil, true, nil
		case !info.IsDir():
			return nil, false, fmt.Errorf("%q on the way isn't a folder", name[:i])
		}
	}
	info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name)))
	return info, false, err
}

// inside says whether the target of the link at p stays in the working copy. ".." may only come first: after a name it
// goes up from where that name leads, which is another place when the name is a link.
func inside(p, target string) bool {
	if path.IsAbs(target) {
		return false
	}
	up, named := strings.Count(p, "/"), false
	for part := range strings.SplitSeq(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if up--; up < 0 || named {
				return false
			}
		default:
			named = true
		}
	}
	return true
}

// secret says whether the name of a new file, or the name that a link points to, says a secret is in it. What is known,
// tracked and committed both, is in the history of the repository already.
func secret(name, target string, known bool) bool {
	if known {
		return false
	}
	return secretBase(path.Base(name)) || target != "" && secretBase(path.Base(target))
}

// secretEndings, secretNames and secretExamples are what a file with a secret, and what only shows how to fill it in,
// is commonly called.
var (
	secretEndings  = []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kubeconfig"}
	secretNames    = []string{"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "credentials", "credentials.json", ".npmrc", ".netrc", ".pypirc", "settings.xml", "kubeconfig"}
	secretExamples = []string{"example", "sample", "template"}
)

func secretBase(base string) bool {
	lower := strings.ToLower(base)
	switch {
	case lower == ".env":
		return true
	case strings.HasPrefix(lower, ".env."):
		return !slices.Contains(secretExamples, lower[len(".env."):])
	case slices.Contains(secretNames, lower):
		return true
	}
	return slices.ContainsFunc(secretEndings, func(end string) bool { return strings.HasSuffix(lower, end) })
}

// take lets the paths that the person named go along, although they look like a secret. Nothing else changes: what
// stays behind for another reason stays behind, and a path that doesn't go along at all is an error that says so.
func (w *working) take(prefix string, include []string) error {
	for _, name := range include {
		slash := filepath.ToSlash(name)
		p := path.Join(prefix, slash)
		switch reason, left := w.left[p]; {
		case name == "" || path.IsAbs(slash) || p == "" || p == ".." || strings.HasPrefix(p, "../"):
			return fmt.Errorf("include %q: it isn't a file of this repository", name)
		case left && reason == whySecret:
			delete(w.left, p)
			w.paths[p] = true
		case left:
			return fmt.Errorf("include %q stays behind: %s", name, reason)
		case w.paths[p]:
			return fmt.Errorf("include %q goes along already", name)
		default:
			return fmt.Errorf("include %q: %w", name, w.absent(p))
		}
	}
	return nil
}

// absent says why a path that git doesn't list can't be included.
func (w *working) absent(p string) error {
	info, err := os.Lstat(filepath.Join(w.root, filepath.FromSlash(p)))
	switch {
	case err != nil:
		return errors.New("there is no such file")
	case info.IsDir():
		return errors.New("it is a folder, not a file")
	default:
		return errors.New("git ignores it")
	}
}
