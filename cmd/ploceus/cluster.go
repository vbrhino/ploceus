package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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

// useCluster chooses that context of that file for the folder. Without yes it only says what it would choose.
func useCluster(out io.Writer, file, context string, yes bool) error {
	if file == "" || context == "" {
		return errors.New("cluster use needs --kubeconfig <file> and --context <name>")
	}
	c, err := kube.Look(file, context)
	if err != nil {
		return err
	}
	if err := kube.Fits(c.Choice); err != nil {
		return err
	}
	said := fmt.Sprintf("API server       %q\ncertificate      %s\n", c.Choice.Server, c.Choice.Certificate)
	if c.ServerName != "" {
		said += fmt.Sprintf("tls-server-name  %q\n", c.ServerName)
	}
	said += "signs in         with " + strings.Join(c.SignsIn, "\n                 with ") + "\n"
	if _, err := io.WriteString(out, said); err != nil {
		return err
	}
	if !yes {
		abs, err := filepath.Abs(file)
		if err != nil {
			return err
		}
		command := fmt.Sprintf("ploceus cluster use --kubeconfig %s --context %s --yes", kube.ShellWord(abs), kube.ShellWord(context))
		if folder := os.Getenv("PLOCEUS_HOME"); folder != "" {
			folder, err = filepath.Abs(folder)
			if err != nil {
				return err
			}
			command = "PLOCEUS_HOME=" + kube.ShellWord(folder) + " " + command
		}
		_, err = fmt.Fprintf(out, "nothing is written; to choose this cluster for %s, with a copy of this key there:\n  %s\n",
			config.Home(), command)
		return err
	}
	c.Choice.Chosen = time.Now().UTC()
	record, key, err := kube.Choose(c)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "wrote %s\nwrote %s\n", record, key)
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
	if err := signedInAt(config.Home()); err != nil {
		return err
	}
	removed, err := kube.RemoveKey(c)
	for _, path := range removed {
		if _, err := fmt.Fprintln(out, "removed", path); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	if err := kube.RemoveChoice(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "removed", kube.ChoiceFile())
	return err
}

// signedInAt refuses while dir holds a session. The kubeconfig that a logout leaves is no sign-in.
func signedInAt(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, "login.json")); err == nil {
		return errors.New("there is a sign-in in this folder: run ploceus logout first")
	}
	return nil
}
