package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

const oneOfThisMachine = "this folder takes a cluster on this machine only"

func showCluster(out io.Writer) error {
	c, chosen, err := kube.ReadChoice()
	if err != nil {
		return err
	}
	if !chosen {
		_, err = fmt.Fprintln(out, oneOfThisMachine)
		return err
	}
	how := "by an admin"
	if c.How == kube.ByLoginAt {
		how = "by signing in at " + c.Login
	}
	_, err = fmt.Fprintf(out, "API server   %s\ncertificate  %s\nchosen       %s, %s\n", c.Server, c.Certificate, how, c.Chosen.UTC().Format(time.RFC3339))
	return err
}

// forgetCluster asks no cluster. The key goes before the record: a run that is cut off is run again and finds it.
func forgetCluster(out io.Writer) error {
	c, chosen, err := kube.ReadChoice()
	if err != nil {
		return err
	}
	if !chosen {
		_, err = fmt.Fprintln(out, oneOfThisMachine+"; nothing removed")
		return err
	}
	if c.How == kube.ByLoginAt {
		return errors.New("this cluster was chosen by signing in: use ploceus logout")
	}
	key := filepath.Join(config.Home(), "admin.yaml")
	switch err := os.Remove(key); {
	case err == nil:
		if _, err := fmt.Fprintln(out, "removed", key); err != nil {
			return err
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	if err := kube.RemoveChoice(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "removed", kube.ChoiceFile())
	return err
}
