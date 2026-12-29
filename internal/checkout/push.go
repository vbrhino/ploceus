package checkout

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

var busyPause = 5 * time.Second // between tries of a commit that has to wait; tests are quicker

var stopAsked = stop.Asked // tests replace it: the flag behind it can't be reset

func git(dir string, args ...string) (string, error) {
	raw, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	return strings.TrimSpace(string(raw)), err
}

func rememberedFile() string { return filepath.Join(config.Home(), "push.json") }

func remembered() map[string]string {
	all := map[string]string{}
	if raw, err := os.ReadFile(rememberedFile()); err == nil {
		_ = json.Unmarshal(raw, &all)
	}
	return all
}

// DefaultEnvironment is the one this folder was last pushed to, or the only one there is.
func DefaultEnvironment(root string) (string, error) {
	files, err := filepath.Glob(filepath.Join(config.Home(), "*.toolbox.yaml"))
	if err != nil {
		return "", err
	}
	var names []string
	for _, f := range files {
		if name := strings.TrimSuffix(filepath.Base(f), ".toolbox.yaml"); name != "admin" {
			names = append(names, name)
		}
	}
	last := remembered()[root]
	for _, name := range names {
		// One that was remembered and has no file is not swapped for the only one that has.
		if name == last || last == "" && len(names) == 1 {
			return name, nil
		}
	}
	available := ""
	if len(names) > 0 {
		available = ". Available: " + strings.Join(names, ", ")
	}
	return "", fmt.Errorf("which environment? add -n <ns>; it is remembered for this folder%s", available)
}

func RepoRoot(dir string) (string, error) {
	if dir == "" {
		dir = "."
	}
	root, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", errors.New("not a git repository; use deploy <dir> to send files that are not in git")
	}
	return root, nil
}

// Push deploys the last commit of a checkout. With watch it goes on doing that for every new commit.
func Push(out io.Writer, dir, ns string, watch bool) error {
	if err := kube.OnlyHere("push"); err != nil {
		return err
	}
	root, err := RepoRoot(dir)
	if err != nil {
		return err
	}
	if ns == "" {
		if ns, err = DefaultEnvironment(root); err != nil {
			return err
		}
	}
	if _, err := kube.Developer(ns); err != nil {
		return err
	}
	all := remembered()
	all[root] = ns
	raw, err := json.Marshal(all)
	if err != nil {
		return err
	}
	if err := os.WriteFile(rememberedFile(), raw, 0o600); err != nil {
		return err
	}
	defer stop.Gently()()
	sent, waiting := "", ""
	for !stopAsked() {
		head, err := git(root, "rev-parse", "HEAD")
		if err != nil {
			return errors.New("this repository has no commits yet")
		}
		if head != sent {
			if head != waiting {
				announce(out, root, ns, head)
			}
			err := pushCommit(out, root, ns, head)
			if watch && errors.Is(err, deploy.ErrRunning) { // it ends by itself, so this commit must not be lost
				if head != waiting {
					fmt.Fprintf(out, "error: %v\nthis commit follows when that one has ended; Ctrl-C to stop\n", err)
					waiting = head
				}
				pause()
				continue
			}
			sent, waiting = head, ""
			if err != nil {
				// One that was overtaken stopped too, but the watch goes on.
				if !watch || !errors.Is(err, deploy.ErrOvertaken) && errors.Is(err, stop.ErrStopped) {
					return err
				}
				fmt.Fprintln(out, "error:", err)
			}
			if watch {
				fmt.Fprintln(out, "waiting for the next commit; Ctrl-C to stop")
			}
		}
		if !watch {
			return nil
		}
		time.Sleep(time.Second)
	}
	return nil
}

func pause() {
	for range 5 {
		if !stopAsked() {
			time.Sleep(busyPause / 5)
		}
	}
}

// branch names what is checked out: the branch, or the short commit without one.
func branch(root string) string {
	name, _ := git(root, "rev-parse", "--abbrev-ref", "HEAD")
	if name == "HEAD" {
		name, _ = git(root, "rev-parse", "--short", "HEAD")
	}
	return name
}

func announce(out io.Writer, root, ns, commit string) {
	subject, _ := git(root, "log", "-1", "--format=%h %s", commit)
	fmt.Fprintf(out, "push %s to %s\n", subject, ns)
	if open, _ := git(root, "status", "--porcelain"); open != "" {
		fmt.Fprintf(out, "note: %d uncommitted files stay behind\n", strings.Count(open, "\n")+1)
	}
}

func pushCommit(out io.Writer, root, ns, commit string) error {
	started := time.Now()
	if err := send(root, ns, commit, branch(root), false); err != nil {
		return err
	}
	short, _ := git(root, "log", "-1", "--format=%h", commit)
	fmt.Fprintf(out, "%s runs in %s after %s\n", short, ns, time.Since(started).Round(time.Second))
	return nil
}
