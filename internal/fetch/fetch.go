// Package fetch gets one commit of one repository into a folder. In the cluster it is the one container that has the key
// of the repository, and it ends before anything of the repository runs.
package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Folders are where a fetch works, as the pod mounts them.
type Folders struct {
	Git        string // the repository that git makes; no other container gets it
	Source     string // the files in tree/, the number of the commit in commit
	Credential string // the files token and, when the server wants a name, username
	Log        string // where Kubernetes reads why a container ended

	// waits are the pauses between the tries to connect: one try more than there are.
	waits []time.Duration
	// slow is how long a try takes that timed out: git words that as a refusal, and it is not tried again.
	slow time.Duration
}

// Pod is the folders of a pod.
var Pod = Folders{Git: "/git", Source: "/source", Credential: "/credential", Log: "/dev/termination-log",
	waits: []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second},
	slow:  5 * time.Second}

// Request is what to fetch.
type Request struct {
	Name     string // of the repository in the catalog
	Address  string
	Ref      string // a branch, or the whole number of a commit
	Insecure bool   // the address may start with http://
}

// redirected is what git says of an answer that sends it elsewhere.
var redirected = regexp.MustCompile(`returned error: 3\d\d`)

// unreachable is what git says when no connection was made, so that the server was asked nothing. The start of the line
// matters: a server can put any words in what it sends.
var unreachable = regexp.MustCompile(`(?m)^fatal: unable to access '.*': .*(Could not connect to server|Couldn't connect to server|Connection refused)$`)

// protocols are those that git may use, besides what Request allows. A test adds file.
var protocols = []string{"https"}

// Run puts the files of the commit in Source. Why it failed also goes to the log of Kubernetes, in our own words only.
func (f Folders) Run(ctx context.Context, out io.Writer, r Request) (err error) {
	defer func() {
		if err != nil {
			f.tell(err.Error())
		}
	}()
	if err := r.check(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	fmt.Fprintf(out, "==> %s Fetch\n%s, %s\n", kube.Now(), r.Address, r.Ref)
	repo, tree, note := filepath.Join(f.Git, "repo"), filepath.Join(f.Source, "tree"), filepath.Join(f.Source, "commit")
	// A container that starts again finds what the one before it left.
	for _, old := range []string{note, repo, tree} {
		if err := os.RemoveAll(old); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(tree, 0o755); err != nil {
		return err
	}
	commit, err := f.get(ctx, out, r, repo, tree)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("fetching %s took more than ten minutes", r.Address)
	case ctx.Err() != nil:
		return errors.New("stopped before the end")
	}
	if err != nil {
		return err
	}
	// Last: with it, the files are all there.
	if err := os.WriteFile(note, []byte(commit+"\n"), 0o644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "commit %s\n", commit)
	return err
}

func (r Request) check() error {
	if !kube.NamePattern.MatchString(r.Name) {
		return errors.New("that is no name of a repository")
	}
	if err := CheckRef(r.Ref); err != nil {
		return err
	}
	for _, p := range protocols {
		if p != "https" && strings.HasPrefix(r.Address, p+":") {
			return nil
		}
	}
	return CheckAddress(r.Address, r.Insecure)
}

func (f Folders) get(ctx context.Context, out io.Writer, r Request, repo, tree string) (string, error) {
	// Without a template there are no hooks.
	if _, err := f.git(ctx, out, "init", "--quiet", "--bare", "--template=", repo); err != nil {
		return "", errors.New("git can't make a repository: see the log")
	}
	want := r.Ref
	if !commitPattern.MatchString(want) {
		want = "refs/heads/" + want
	}
	allowed := protocols
	if r.Insecure {
		allowed = append([]string{"http"}, allowed...)
	}
	args := []string{"--git-dir=" + repo, "-c", "credential.helper=", "-c", "credential.helper=" + f.helper(), "-c", "protocol.allow=never"}
	for _, p := range allowed {
		if strings.HasPrefix(r.Address, p+":") {
			args = append(args, "-c", "protocol."+p+".allow=always")
		}
	}
	args = append(args, "-c", "http.followRedirects=false", "-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=60",
		"fetch", "--quiet", "--depth", "1", "--no-tags", "--no-recurse-submodules", "--", r.Address, want)
	if said, err := f.connect(ctx, out, args); err != nil {
		return "", f.why(ctx, r, said)
	}
	found, err := f.git(ctx, io.Discard, "--git-dir="+repo, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s is not a commit", r.Ref)
	}
	commit := strings.TrimSpace(found)
	if _, err := f.git(ctx, out, "--git-dir="+repo, "--work-tree="+tree, "-c", "core.hooksPath=/dev/null", "checkout", "--quiet", "--force", commit, "--", "."); err != nil {
		return "", fmt.Errorf("the files of commit %s can't be written: see the log", commit)
	}
	return commit, f.submodules(ctx, out, repo, commit)
}

// connect runs a git command that asks a server, again while there is no connection: the network of a new pod, or the
// Service of the server, can come a moment late.
func (f Folders) connect(ctx context.Context, out io.Writer, args []string) (string, error) {
	for try := 0; ; try++ {
		began := time.Now()
		said, err := f.git(ctx, out, args...)
		if err == nil || try == len(f.waits) || time.Since(began) >= f.slow || !unreachable.MatchString(said) {
			return said, err
		}
		fmt.Fprintf(out, "no connection yet; trying again in %g s\n", f.waits[try].Seconds())
		select {
		case <-ctx.Done():
			return said, ctx.Err()
		case <-time.After(f.waits[try]):
		}
	}
}

// submodules names what was not fetched: an address that the repository chooses never sees the key.
func (f Folders) submodules(ctx context.Context, out io.Writer, repo, commit string) error {
	list, err := f.git(ctx, out, "--git-dir="+repo, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return fmt.Errorf("the files of commit %s can't be listed: see the log", commit)
	}
	var names []string
	for _, entry := range strings.Split(list, "\x00") {
		if about, name, found := strings.Cut(entry, "\t"); found && strings.HasPrefix(about, "160000 ") {
			names = append(names, fmt.Sprintf("%q", name))
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(out, "submodules are not fetched: %s\n", strings.Join(names, ", "))
	}
	return nil
}

// git runs one command of git with an environment made from nothing, so that no setting of a machine or a repository
// takes part. What it says goes to the log; what it prints is the answer, or on an error what it said.
func (f Folders) git(ctx context.Context, log io.Writer, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.WaitDelay = time.Second // what git started can hold its output open
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	err := cmd.Run()
	_, _ = log.Write(said.Bytes())
	if err != nil {
		return said.String(), err
	}
	return out.String(), nil
}

// why turns what git said into one line that says what to do.
func (f Folders) why(ctx context.Context, r Request, said string) error {
	has := func(texts ...string) bool {
		for _, text := range texts {
			if strings.Contains(said, text) {
				return true
			}
		}
		return false
	}
	// Only when git was sent on: a server may send any other visitor to a page to log in.
	if redirected.MatchString(said) {
		if to := moved(ctx, r.Address); to != "" {
			return fmt.Errorf("%s moved to %s: correct its entry, or wait until its organisation is read again", r.Address, to)
		}
	}
	switch {
	case unreachable.MatchString(said):
		return fmt.Errorf("can't reach %s: the Git server doesn't answer; check the address in the catalog, and whether pods in ploceus-builds may reach it", r.Address)
	case has("Authentication failed", "could not read Username", "could not read Password", "returned error: 403"):
		if !f.keyed() {
			return fmt.Errorf("no access to %s: %s", r.Address, needsEntry)
		}
		return fmt.Errorf("no access to %s: the key of %s doesn't open it; check the Secret that the catalog names", r.Address, r.Name)
	case has("not our ref", "unadvertised object") || commitPattern.MatchString(r.Ref) && has("couldn't find remote ref"):
		return errors.New("commit not found, or the server doesn't give single commits")
	case has("couldn't find remote ref") && shortPattern.MatchString(r.Ref):
		return fmt.Errorf("branch %s doesn't exist; for a commit, use the whole commit number", r.Ref)
	case has("couldn't find remote ref"):
		return fmt.Errorf("branch %s doesn't exist", r.Ref)
	case has("not found", "returned error: 404"):
		if !f.keyed() {
			return fmt.Errorf("there is no repository at %s: %s", r.Address, needsEntry)
		}
		return fmt.Errorf("there is no repository at %s, or the key of %s doesn't open it", r.Address, r.Name)
	}
	return fmt.Errorf("can't fetch %s: see the log", r.Address)
}

// Without a key there is no telling the two apart.
const needsEntry = "it is private or gone; a private one needs an entry in ploceus-catalog with a credential"

// keyed says whether this fetch has a key.
func (f Folders) keyed() bool {
	_, err := os.Stat(filepath.Join(f.Credential, "token"))
	return err == nil
}

// moved is where an address leads that has moved, and empty for one that hasn't. git doesn't say, and following it would
// send the key to another server: this asks without one.
func moved(ctx context.Context, address string) string {
	if !strings.HasPrefix(address, "http") {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ask, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(address, "/")+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return ""
	}
	client := http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(ask)
	if err != nil {
		return ""
	}
	_ = res.Body.Close()
	to, err := res.Location()
	if res.StatusCode < 300 || res.StatusCode > 399 || err != nil {
		return ""
	}
	clean := url.URL{Scheme: to.Scheme, Host: to.Host, Path: strings.TrimSuffix(to.Path, "/info/refs")}
	return clean.String()
}

// tell leaves why it failed where Kubernetes reads it. Outside a pod that file isn't there.
func (f Folders) tell(why string) {
	log, err := os.OpenFile(f.Log, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return
	}
	defer log.Close()
	_, _ = log.WriteString(why)
}
