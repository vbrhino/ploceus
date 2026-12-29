package laptop

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	signin "github.com/vbrhino/ploceus/internal/login"
)

// defaultAddress is where the server of the local cluster is when it has an address with a name.
func defaultAddress() string { return "http://ui." + config.Domain + config.HTTPPort }

// forwarding is the cluster as a port-forward to the server needs it: with the key of a cluster admin. named is the
// address of the server when it has a name: it answers at no other then, so nothing is forwarded.
func forwarding(ctx context.Context) (k kube.Cluster, named string, err error) {
	k, err = kube.Admin()
	if errors.Is(err, os.ErrNotExist) {
		again, wrong := getAKey()
		if wrong != nil {
			return k, "", wrong
		}
		return k, "", fmt.Errorf("no admin.yaml in %s, which a port-forward needs: %s", config.Home(), again)
	}
	if err != nil {
		return k, "", err
	}
	k.NS, k.Context = "ploceus-system", ctx
	named, err = signin.ClusterAddress(k)
	switch {
	case err != nil && refusedKey(err.Error()):
		err = errKeyRefused()
	case err != nil:
		err = fmt.Errorf("can't reach the server: %w", err)
	}
	return k, named, err
}

// refusedKey says whether the cluster doesn't know the key. The words after it differ, by what kubectl had asked.
func refusedKey(said string) bool {
	return strings.Contains(said, "You must be logged in to the server") || strings.Contains(said, "provide credentials")
}

func errKeyRefused() error {
	again, err := getAKey()
	if err != nil {
		return err
	}
	return fmt.Errorf("the cluster no longer knows the key in admin.yaml; %s", again)
}

// getAKey is what a message says to do without a key that works. For a cluster elsewhere only "cluster use" brings one:
// "login" takes a cluster on this machine only.
func getAKey() (string, error) {
	there, err := kube.Elsewhere()
	switch {
	case err != nil:
		return "", err
	case there:
		return "choose the cluster again with ploceus cluster use", nil
	}
	return "sign in at the address of the server: ploceus login " + defaultAddress(), nil
}

// OpenServer keeps a port-forward to the server in the cluster until ctx ends, and makes it again after it broke. The
// address goes to out; why there is no connection for the moment goes to errs.
func OpenServer(ctx context.Context, out, errs io.Writer, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return fmt.Errorf("the UI only listens on 127.0.0.1, not %q", addr)
	}
	k, named, err := forwarding(ctx)
	if err != nil {
		return err
	}
	if named != "" {
		return fmt.Errorf("the page of the server is at %s, and a port-forward doesn't reach it: open it there", named)
	}
	opened, said := false, ""
	for ctx.Err() == nil {
		why, err := forward(k.Command("port-forward", "--address", host, "pod/server-0", port+":8080"), func() {
			if !opened {
				fmt.Fprintf(out, "Ploceus UI: http://%s\n", addr)
			}
			opened, said = true, ""
		})
		if ctx.Err() == nil {
			if refusedKey(why) {
				return errKeyRefused()
			}
			last := why[strings.LastIndex(why, "\n")+1:]
			if last == "" && err != nil {
				last = err.Error()
			}
			// What never worked, such as a port that is taken, is for the person to repair.
			if !opened {
				return fmt.Errorf("can't reach the server: %s", last)
			}
			if last != said { // once, not at every try
				fmt.Fprintf(errs, "no connection to the server, trying again: %s\n", last)
				said = last
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
	return nil
}

// forward runs one port-forward to its end, calls open when it forwards, and gives what kubectl said against it.
func forward(cmd *exec.Cmd, open func()) (why string, err error) {
	var said bytes.Buffer
	cmd.Stderr = &said
	lines, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	for scan := bufio.NewScanner(lines); scan.Scan(); {
		if strings.HasPrefix(scan.Text(), "Forwarding from") {
			open()
		}
	}
	err = cmd.Wait()
	return strings.TrimSpace(said.String()), err
}
