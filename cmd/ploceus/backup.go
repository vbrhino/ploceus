package main

import (
	"errors"
	"fmt"
	"io"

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
