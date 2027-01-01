package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/checkout"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

// runFlags are the flags that belong to a command after --, never to list or stop; follow takes --out, --quiet and --json of them.
var runFlags = []string{"image", "memory", "cpu", "timeout", "include", "wake", "report", "cache", "cache-size", "fresh", "out", "detach", "quiet", "json"}

// refuseRunFlags says which flag of a run was given to list, stop or follow.
func refuseRunFlags(verb string, given map[string]bool) error {
	var took []string
	for _, name := range runFlags {
		if given[name] {
			took = append(took, "--"+name)
		}
	}
	if len(took) == 0 {
		return nil
	}
	return fmt.Errorf("ploceus exec %s takes no %s", verb, strings.Join(took, ", "))
}

// validRunID says whether id has the shape of the first eight characters of a UID.
func validRunID(id string) bool {
	if len(id) != kube.RunIDLength {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// execEnvironment finds the environment as exec does: -n, else the one of the checkout.
func execEnvironment(ns string) (string, error) {
	if ns != "" {
		return ns, nil
	}
	root, err := checkout.RepoRoot("")
	if err == nil {
		ns, err = checkout.DefaultEnvironment(root)
	}
	if err != nil {
		return "", errors.New("which environment? add -n <ns>")
	}
	return ns, nil
}

// listRuns prints the runs as status does, without the heading, or says that there are none.
func listRuns(out io.Writer, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	jobs, pods, err := readRuns(k)
	if err != nil {
		return err
	}
	list := runs.From(jobs, pods, time.Now())
	if len(list) == 0 {
		_, err = fmt.Fprintf(out, "no runs in %s\n", ns)
		return err
	}
	return runRows(out, list)
}

// stopRun stops a run by its id and prints what runs.Stop says.
func stopRun(out io.Writer, ns, id string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	said, err := runs.Stop(k, id)
	if errors.Is(err, runs.ErrNone) {
		return fmt.Errorf("there is no run %s in %s; ploceus exec list shows them", id, ns)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, said)
	return err
}

// execListStop says whether these arguments name list or stop of exec, without a command after --.
func execListStop(pos []string, dashed bool) bool {
	return !dashed && len(pos) > 1 && pos[0] == "exec" && (pos[1] == "list" || pos[1] == "stop")
}
