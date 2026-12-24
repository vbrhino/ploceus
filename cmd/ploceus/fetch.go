package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/vbrhino/ploceus/internal/fetch"
)

// fetchRepo is the first container of a pod that builds: it gets one commit of a repository into the pod.
func fetchRepo(out io.Writer, args []string, insecure bool) error {
	if len(args) != 3 {
		return errors.New("fetch takes the name, the address and the branch or commit of a repository")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return fetch.Pod.Run(ctx, out, fetch.Request{Name: args[0], Address: args[1], Ref: args[2], Insecure: insecure})
}

// credential is hidden: git runs it, with the folder of the key and what it wants.
func credential(out io.Writer, args []string) error {
	if len(args) != 2 {
		return errors.New("credential takes a folder and get, store or erase")
	}
	return fetch.Credential(out, args[0], args[1])
}
