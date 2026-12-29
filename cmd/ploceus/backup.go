package main

import (
	"errors"
	"fmt"
	"io"
	"os"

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
