package checkout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/stop"
)

// repository is a checkout on main with one commit, and in the working copy a change that isn't committed.
func repository(t *testing.T) (dir, head string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "shop")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(dir, "file"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("committed")
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-qm", "v1"}} {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	head, err := git(dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	write("working copy")
	return dir, head
}

// instead replaces the deploy for one test.
func instead(t *testing.T, with func(deploy.Source, string) error) {
	was := run
	run = with
	t.Cleanup(func() { run = was })
}

// Catches: the working copy goes out in place of a ref, HEAD loses the name of its branch, the time of checking out is
// not counted, the copy stays behind after a deploy that failed, or a relative folder has no name for the copy.
func TestARefIsUnpackedBesideTheCheckout(t *testing.T) {
	dir, head := repository(t)
	state := t.TempDir()
	t.Setenv("PLOCEUS_HOME", state)
	var sent deploy.Source
	var text []byte
	failed := errors.New("no luck")
	instead(t, func(s deploy.Source, _ string) error {
		sent = s
		text, _ = os.ReadFile(filepath.Join(s.Dir, "file"))
		return failed
	})
	if err := Deploy(dir, "alpha", "HEAD", false); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if string(text) != "committed" || sent.Commit != head || sent.Ref != "main" || sent.CheckingOut.IsZero() || filepath.Base(sent.Dir) != "shop" {
		t.Errorf("%q %+v", text, sent)
	}
	if left, err := os.ReadDir(state); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v %v", left, err)
	}
	t.Chdir(dir)
	if err := Deploy(".", "alpha", "main", false); !errors.Is(err, failed) || filepath.Base(sent.Dir) != "shop" {
		t.Errorf("%v %+v", err, sent)
	}
	// ".." through a symlink: git goes to the folder above the target, not to the one that holds the link.
	sub, link := filepath.Join(dir, "sub"), filepath.Join(t.TempDir(), "link")
	if err := errors.Join(os.Mkdir(sub, 0o700), os.Symlink(sub, link)); err != nil {
		t.Fatal(err)
	}
	t.Chdir(link)
	if err := Deploy("..", "alpha", "main", false); !errors.Is(err, failed) || filepath.Base(sent.Dir) != "shop" {
		t.Errorf("%v %+v", err, sent)
	}
	if err := Deploy(dir, "alpha", "", true); !errors.Is(err, failed) || string(text) != "working copy" || sent != (deploy.Source{Dir: dir, Commit: head, Build: true}) {
		t.Errorf("%v %q %+v", err, text, sent)
	}
}

// Catches: a forgotten folder with a ref deploys the folder that the command runs in.
func TestARefWithoutAFolderIsRefused(t *testing.T) {
	dir, _ := repository(t)
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	t.Chdir(dir)
	instead(t, func(s deploy.Source, _ string) error {
		t.Errorf("deployed %+v", s)
		return nil
	})
	if err := Deploy("", "alpha", "main", false); err == nil || err.Error() != "missing project directory" {
		t.Error(err)
	}
}

// gitAs runs git as somebody with a name of their own, whatever the machine that tests has.
func gitAs(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// withRemote is a checkout of a repository whose remote knows more than it: feature/x is only fetched, feature/y is
// here at another commit than at the remote, and origin/HEAD points to main.
func withRemote(t *testing.T) (dir string, at map[string]string) {
	t.Helper()
	top, at := t.TempDir(), map[string]string{}
	seed := filepath.Join(top, "seed")
	if err := os.Mkdir(seed, 0o700); err != nil {
		t.Fatal(err)
	}
	commit := func(where, text string) string {
		if err := os.WriteFile(filepath.Join(where, "file"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		gitAs(t, where, "add", "-A")
		gitAs(t, where, "commit", "-qm", text)
		return gitAs(t, where, "rev-parse", "HEAD")
	}
	gitAs(t, seed, "init", "-q", "-b", "main")
	at["old"] = commit(seed, "first")
	gitAs(t, seed, "tag", "v1")
	at["main"] = commit(seed, "second")
	gitAs(t, top, "clone", "-q", "--bare", "seed", "origin.git")
	// two branches of the remote, made one after the other so that their commits differ
	work := filepath.Join(top, "work")
	gitAs(t, top, "clone", "-q", "origin.git", "work")
	for _, name := range []string{"feature/x", "feature/y"} {
		gitAs(t, work, "checkout", "-qb", name)
		at["remote/"+name] = commit(work, name)
		gitAs(t, work, "push", "-q", "origin", name)
	}
	dir = filepath.Join(top, "here")
	gitAs(t, top, "clone", "-q", "origin.git", "here")
	gitAs(t, dir, "checkout", "-qb", "feature/y") // a local branch of the same name, at another commit
	at["local/feature/y"] = commit(dir, "mine")
	return dir, at
}

// Catches: a branch beyond the first 40, a tag or a commit that is refused; a branch that is only at the remote that
// isn't found; a local one of that name that doesn't win; the name that was typed that isn't the one the environment
// shows; and what git doesn't know, or what begins with "-", that goes out anyway.
func TestARefIsWhatGitKnows(t *testing.T) {
	dir, at := withRemote(t)
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	// 150 branches on the first commit: none of them is among the 40 newest of any list.
	refs := strings.Builder{}
	for n := range 150 {
		fmt.Fprintf(&refs, "create refs/heads/b%03d %s\n", n, at["old"])
	}
	cmd := exec.Command("git", "-C", dir, "update-ref", "--stdin")
	cmd.Stdin = strings.NewReader(refs.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref: %v\n%s", err, out)
	}
	var sent []deploy.Source
	instead(t, func(s deploy.Source, _ string) error {
		sent = append(sent, s)
		return nil
	})
	for name, want := range map[string]string{
		"main": at["main"], "v1": at["old"], at["old"]: at["old"], "b000": at["old"], "b149": at["old"],
		"feature/x": at["remote/feature/x"], "feature/y": at["local/feature/y"], // a name of the remote, and a local one
	} {
		if err := Deploy(dir, "alpha", name, false); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := sent[len(sent)-1]; got.Commit != want || got.Ref != name {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// Catches: what git doesn't know, or what would be an option of git, starting a job.
	for _, c := range []struct{ ref, said string }{{"nope", "unknown ref nope"}, {"-x", "invalid ref"}} {
		if err := Deploy(dir, "alpha", c.ref, false); err == nil || err.Error() != c.said {
			t.Errorf("%s: %v", c.ref, err)
		}
	}
	// The remote by its own name goes as well, and nothing else came out of it.
	if err := Deploy(dir, "alpha", "origin/feature/x", false); err != nil || sent[len(sent)-1].Commit != at["remote/feature/x"] {
		t.Errorf("origin/feature/x: %v %+v", err, sent[len(sent)-1])
	}
	if len(sent) != 8 {
		t.Errorf("%d deploys", len(sent))
	}
}

// locked takes the output of a push while the test reads it.
type locked struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *locked) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *locked) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// Catches: a watch that drops the commit of a refused deploy, says so at every try, or shows a commit for its branch.
func TestAWatchPushesTheCommitThatHadToWait(t *testing.T) {
	dir, head := repository(t)
	kubetest.Kubectl(t, kubetest.Environment("alice"))
	var mu sync.Mutex
	var sent, names []string
	instead(t, func(s deploy.Source, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		names = append(names, s.Ref)
		if sent = append(sent, s.Commit); len(sent) < 4 {
			return fmt.Errorf("%w of shop runs in alpha", deploy.ErrRunning)
		}
		return nil
	})
	pause, asked := busyPause, stopAsked
	done := make(chan struct{})
	busyPause = 10 * time.Millisecond
	stopAsked = func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	t.Cleanup(func() { busyPause, stopAsked = pause, asked })
	said := &locked{}
	ended := make(chan error, 1)
	go func() { ended <- Push(said, dir, "alpha", true) }()
	kubetest.Eventually(t, "the commit is deployed", func() bool { return strings.Contains(said.String(), "waiting for the next commit") })
	close(done)
	if err := <-ended; err != nil {
		t.Error(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 4 || sent[3] != head || names[3] != "main" || strings.Count(said.String(), "this commit follows") != 1 {
		t.Errorf("%v\n%s", sent, said)
	}
}

// Catches: a watch that ends when another deploy overtook its own, sends that commit again, or can't be ended by
// Ctrl-C after it.
func TestAWatchGoesOnAfterADeployThatWasOvertaken(t *testing.T) {
	for name, overtaken := range map[string]error{
		"which stopped":    errors.Join(deploy.ErrOvertaken, stop.ErrStopped),
		"which ended well": deploy.ErrOvertaken,
	} {
		t.Run(name, func(t *testing.T) {
			dir, head := repository(t)
			kubetest.Kubectl(t, kubetest.Environment("alice"))
			var mu sync.Mutex
			var sent []string
			instead(t, func(s deploy.Source, _ string) error {
				mu.Lock()
				defer mu.Unlock()
				sent = append(sent, s.Commit)
				return overtaken
			})
			asked := stopAsked
			done := make(chan struct{})
			stopAsked = func() bool {
				select {
				case <-done:
					return true
				default:
					return false
				}
			}
			t.Cleanup(func() { stopAsked = asked })
			said := &locked{}
			ended := make(chan error, 1)
			go func() { ended <- Push(said, dir, "alpha", true) }()
			waits := func(n int) func() bool {
				return func() bool { return strings.Count(said.String(), "waiting for the next commit") == n }
			}
			kubetest.Eventually(t, "it waits", waits(1))
			commit := exec.Command("git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-qam", "v2")
			if out, err := commit.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			kubetest.Eventually(t, "the next commit goes", waits(2))
			close(done)
			if err := <-ended; err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(sent) != 2 || sent[0] != head || sent[1] == head || !strings.Contains(said.String(), "error: another deploy or a destroy") {
				t.Errorf("%v\n%s", sent, said)
			}
		})
	}
}

// Catches: the watch helper mode of the test program that runs on without an end.
func TestWatchHelperEnds(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestCtrlCEndsAWatchOfAnOvertakenDeploy$")
	cmd.Env = append(os.Environ(), "WATCHES=1", "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
	kubetest.EndsByKill(t, cmd)
}

// Catches: a Ctrl-C while a deploy is overtaken that doesn't end the watch.
func TestCtrlCEndsAWatchOfAnOvertakenDeploy(t *testing.T) {
	if os.Getenv("WATCHES") != "" { // the flag that asks to stop can't be reset, so this runs in its own process
		kubetest.EndsWithin(2 * time.Minute)
		dir, _ := repository(t)
		kubetest.Kubectl(t, kubetest.Environment("alice"))
		instead(t, func(deploy.Source, string) error {
			stop.Ask()
			return errors.Join(deploy.ErrOvertaken, stop.ErrStopped)
		})
		if err := Push(io.Discard, dir, "alpha", true); err != nil {
			t.Fatal(err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCtrlCEndsAWatchOfAnOvertakenDeploy$")
	cmd.Env = append(os.Environ(), "WATCHES=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v: %s", err, out)
	}
}
