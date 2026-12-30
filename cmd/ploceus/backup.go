package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/backup"
	"github.com/vbrhino/ploceus/internal/kube"
)

// runBackup writes the file in one write, after everything is read, and names what isn't in it.
func runBackup(out, problems io.Writer) error {
	k, err := kube.Admin()
	if err != nil {
		return fmt.Errorf("a backup is for cluster admins: %w", err)
	}
	text, missing, err := backup.Make(k, buildVersion())
	if err != nil {
		return err
	}
	if _, err := out.Write(text); err != nil {
		return err
	}
	for _, line := range missing {
		fmt.Fprintln(problems, kube.OneLine(line, 300))
	}
	if len(missing) > 0 {
		return errors.New("the backup is not complete")
	}
	return nil
}

// copiesDir is where the volume of the copies is mounted in their pod.
const copiesDir = "/copies"

// keepCopies is what the pod of the copies runs.
func keepCopies(log io.Writer) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	backup.KeepCopies(k, buildVersion(), copiesDir, log)
	return nil
}

// podCopies and podCopy are what kubectl exec asks in that pod.
func podCopies(out io.Writer, dir string) error {
	all, err := backup.Copies(dir)
	if err != nil {
		return err
	}
	for _, c := range all {
		line := fmt.Sprintf("%s  %d bytes", c.Name, c.Size)
		if !c.Complete() {
			line += "  not complete"
		}
		if !strings.HasPrefix(c.Name, c.Day()) { // named after a copy of a clock that was ahead
			line += "  made " + c.Written.Format(time.RFC3339)
		}
		fmt.Fprintln(out, line)
	}
	return nil
}

func podCopy(out io.Writer, dir, name string) error {
	text, err := backup.ReadCopy(dir, name)
	if err != nil {
		return err
	}
	_, err = out.Write(text)
	return err
}

// copiesCluster is the cluster as a cluster admin has it, with the pod of the copies.
func copiesCluster() (kube.Cluster, error) {
	k, err := kube.Admin()
	if err != nil {
		return k, fmt.Errorf("the copies are for cluster admins: %w", err)
	}
	k = k.In(backup.CopiesNamespace)
	there, err := k.Run(nil, "get", "deployment", "copies", "--ignore-not-found", "-o", "name")
	if err == nil && strings.TrimSpace(there) == "" {
		err = errors.New("no copies are made here: set backup.copies to true in the values of the chart and upgrade")
	}
	return k, err
}

func askPod(k kube.Cluster, what ...string) (string, error) {
	return k.Run(nil, append([]string{"exec", "deployment/copies", "--", "ploceus", "copies"}, what...)...)
}

func listCopies(out io.Writer) error {
	k, err := copiesCluster()
	if err != nil {
		return err
	}
	// Before the pod is asked: a pod that doesn't answer can be what the note tells of.
	problem, err := k.Run(nil, "get", "configmap", backup.CopiesNote, "-o", "jsonpath={.data.problem}")
	switch {
	case err != nil && strings.Contains(err.Error(), "(NotFound)"):
		problem = "configmap " + backup.CopiesNote + " is missing, so how the copies go isn't known: an upgrade of the chart makes it again"
	case err != nil:
		return err
	}
	if problem != "" {
		fmt.Fprintln(out, "problem:", kube.OneLine(problem, 300))
	}
	list, err := askPod(k, "list")
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, list)
	return err
}

// getCopy asks the pod for one of the names that it lists, and writes it only when it arrived whole.
func getCopy(out io.Writer, name string) error {
	if !backup.IsCopy(name) {
		return fmt.Errorf("%q is no name of a copy: ploceus backup list names them", name)
	}
	k, err := copiesCluster()
	if err != nil {
		return err
	}
	list, err := askPod(k, "list")
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(strings.Split(list, "\n"), func(line string) bool { return strings.HasPrefix(line, name+" ") }) {
		return fmt.Errorf("there is no copy %s: ploceus backup list names them", name)
	}
	text, err := askPod(k, "get", name)
	if err != nil {
		return err
	}
	if !backup.Whole([]byte(text)) {
		return fmt.Errorf("copy %s did not arrive whole", name)
	}
	_, err = io.WriteString(out, text)
	return err
}

// mostRead is more than a backup may be, so that a larger one is refused and not cut.
const mostRead = 16 << 20

// runRestore reads the file before it asks the cluster for anything.
func runRestore(out io.Writer, path string, give, take []string, yes bool) error {
	if path == "" {
		return errors.New("restore needs the file of ploceus backup")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	text, err := io.ReadAll(io.LimitReader(f, mostRead))
	if err != nil {
		return err
	}
	k, err := kube.Admin()
	if err != nil {
		return fmt.Errorf("a restore is for cluster admins: %w", err)
	}
	return backup.Restore(out, k, text, give, take, yes)
}
