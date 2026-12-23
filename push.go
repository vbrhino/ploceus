package main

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
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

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

// defaultEnvironment is the one this folder was last pushed to, or the only one there is.
func defaultEnvironment(root string) (string, error) {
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
		if name == last || len(names) == 1 {
			return name, nil
		}
	}
	return "", fmt.Errorf("which environment? add -n <ns>; it is remembered for this folder. Available: %s", strings.Join(names, ", "))
}

func repoRoot(dir string) (string, error) {
	if dir == "" {
		dir = "."
	}
	root, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", errors.New("not a git repository; use deploy <dir> to send files that are not in git")
	}
	return root, nil
}

// push deploys the last commit of a checkout. With watch it goes on doing that for every new commit.
func push(out io.Writer, dir, ns string, watch bool) error {
	root, err := repoRoot(dir)
	if err != nil {
		return err
	}
	if ns == "" {
		if ns, err = defaultEnvironment(root); err != nil {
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
	sent := ""
	for !stop.Asked() {
		head, err := git(root, "rev-parse", "HEAD")
		if err != nil {
			return errors.New("this repository has no commits yet")
		}
		if head != sent {
			sent = head
			if err := pushCommit(out, root, ns, head); err != nil {
				if !watch || errors.Is(err, stop.ErrStopped) {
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

func pushCommit(out io.Writer, root, ns, commit string) error {
	subject, _ := git(root, "log", "-1", "--format=%h %s", commit)
	fmt.Fprintf(out, "push %s to %s\n", subject, ns)
	if open, _ := git(root, "status", "--porcelain"); open != "" {
		fmt.Fprintf(out, "note: %d uncommitted files stay behind\n", strings.Count(open, "\n")+1)
	}
	branch, _ := git(root, "rev-parse", "--abbrev-ref", "HEAD")
	if branch == "HEAD" { // detached
		branch = commit[:7]
	}
	started := time.Now()
	if err := deploy(root, ns, deployOptions{ref: commit, label: branch}); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s runs in %s after %s\n", strings.Fields(subject)[0], ns, time.Since(started).Round(time.Second))
	return nil
}
