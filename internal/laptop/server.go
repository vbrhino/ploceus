package laptop

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// OpenServer keeps a port-forward to the server in the cluster until ctx ends, and makes it again after it broke. The
// address goes to out; why there is no connection for the moment goes to errs.
func OpenServer(ctx context.Context, out, errs io.Writer, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return fmt.Errorf("the UI only listens on 127.0.0.1, not %q", addr)
	}
	k, err := kube.Invited()
	if err != nil {
		return err
	}
	k.NS, k.Context = "ploceus-system", ctx
	opened, said := false, ""
	for ctx.Err() == nil {
		why, err := forward(k.Command("port-forward", "--address", host, "pod/server-0", port+":8080"), func() {
			if !opened {
				fmt.Fprintf(out, "Ploceus UI: http://%s\n", addr)
			}
			opened, said = true, ""
		})
		if ctx.Err() == nil {
			// The words after it differ, by what kubectl had asked when the cluster refused.
			if strings.Contains(why, "You must be logged in to the server") || strings.Contains(why, "provide credentials") {
				return errors.New("the cluster no longer knows you; ask an admin for a new invitation: ploceus server invite <name>")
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
