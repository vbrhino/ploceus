package checkout

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kubetest"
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
