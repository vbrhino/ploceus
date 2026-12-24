package laptop

// Signing in to the server on the command line: the browser says yes, and this command gets a session of its own.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// loginWait is how long the answer of the browser is waited for.
var loginWait = 10 * time.Minute

// Login signs in with the page of the server, which the browser reaches at addr, and writes the kubeconfig that asks
// for keys. With a session that still works no browser is needed.
func Login(out io.Writer, addr string, noBrowser bool, now func() time.Time) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return fmt.Errorf("the page is at 127.0.0.1, not %q", addr)
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	s, err := readLogin(dir)
	if err == nil && now().Before(s.Until) {
		var renewed signedIn
		if renewed, err = currentKey(ctx, dir, true, now); err == nil {
			return signed(out, dir, renewed)
		}
	}
	// Only without a session: a server that can't be reached is no reason to sign in again.
	if err != nil && !errors.Is(err, errNotSignedIn) && !errors.Is(err, errSessionOver) {
		return err
	}
	if err = browserSignIn(ctx, out, dir, addr, port, noBrowser, now); err != nil {
		return err
	}
	// The session is kept by now. The kubeconfig comes before the key: with it, kubectl asks again for one that can't be
	// had yet.
	if s, err = readLogin(dir); err != nil {
		return err
	}
	if err := signed(out, dir, s); err != nil {
		return err
	}
	if _, err := currentKey(ctx, dir, true, now); err != nil {
		return fmt.Errorf("signed in, but there is no key yet: %w", err)
	}
	return nil
}

// signed writes the kubeconfig and says who is signed in, and how to use it.
func signed(out io.Writer, dir string, s signedIn) error {
	path, err := writeKubeconfig(dir)
	if err != nil {
		return err
	}
	if strings.ContainsFunc(path, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-", r)
	}) {
		path = "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	}
	_, err = fmt.Fprintf(out, "signed in as %s until %s\nexport KUBECONFIG=%s\n", s.Login, clock(s.Until), path)
	return err
}

func clock(t time.Time) string { return t.Local().Format("2 Jan 15:04") }

// writeKubeconfig names the cluster and this command, and no secret. It stays after a logout: without it kubectl would
// pass over KUBECONFIG and ask localhost:8080, and nobody would read what to do.
func writeKubeconfig(dir string) (string, error) {
	k, err := kube.Invited()
	if err != nil {
		return "", err
	}
	cluster, err := kube.OwnCluster(k)
	if err != nil {
		return "", err
	}
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	const name = "ploceus"
	raw, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": name,
		"clusters": []any{map[string]any{"name": name, "cluster": cluster}},
		"users": []any{map[string]any{"name": name, "user": map[string]any{"exec": map[string]any{
			"apiVersion": "client.authentication.k8s.io/v1", "command": program, "args": []string{"credentials"},
			"env": []any{map[string]string{"name": "PLOCEUS_HOME", "value": dir}}, "interactiveMode": "Never", "provideClusterInfo": false}}}},
		"contexts": []any{map[string]any{"name": name, "context": map[string]any{"cluster": name, "user": name, "namespace": "ploceus-system"}}},
	})
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, loginKubeconfig), writeFile(dir, loginKubeconfig, raw)
}

// shortCode is what the terminal and the page both show, cut from the challenge that the page sends.
func shortCode(challenge string) string { return challenge[:4] + "-" + challenge[4:8] }

// browserSignIn has a signed-in page say yes, takes the code that it brings to a listener of this command, and keeps
// the session that the code and the secret give.
func browserSignIn(ctx context.Context, out io.Writer, dir, addr, port string, noBrowser bool, now func() time.Time) error {
	var random [32]byte
	_, _ = rand.Read(random[:]) // it never fails
	secret := base64.RawURLEncoding.EncodeToString(random[:])
	challenge := people.Challenge(secret)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()

	// The page is reached at addr. When that port is taken, it has to be the one of "ploceus ui --cluster" there, and
	// this command talks through a port of its own: the secret never goes to a port that something else listens on.
	taken := false
	if free, err := net.Listen("tcp", addr); errors.Is(err, syscall.EADDRINUSE) {
		taken, port = true, ""
	} else if err != nil {
		return err
	} else if err := free.Close(); err != nil {
		return err
	}
	forward, err := openTunnel(ctx, port)
	if err != nil {
		return err
	}
	defer func() { forward.close() }()
	page := forward.address
	if taken {
		page = addr
		fmt.Fprintf(out, "%s is taken: the page there has to be the one of ploceus ui --cluster\n", addr)
	}

	var (
		one  sync.Mutex // one code at a time
		over bool
		done = make(chan struct{})
	)
	own := listener.Addr().String()
	redeem := func(ctx context.Context, code string) (signedIn, error) {
		select {
		case <-forward.ended: // it can have broken while the browser was waited for
			again, err := openTunnel(context.WithoutCancel(ctx), "")
			if err != nil {
				return signedIn{}, err
			}
			forward = again
		default:
		}
		var answer struct {
			Session, Login string
			Seconds        int
		}
		asked := now()
		if err := post(ctx, forward.address, "terminal/session", "", map[string]string{"code": code, "secret": secret}, &answer); err != nil {
			return signedIn{}, err
		}
		s := signedIn{Session: answer.Session, Login: answer.Login, Until: asked.Add(time.Duration(answer.Seconds) * time.Second)}
		return s, locked(dir, func() error { return writeLogin(dir, s) })
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		one.Lock()
		defer one.Unlock()
		// A page elsewhere doesn't know the port, and a name that leads here isn't the address.
		if over || r.Host != own || r.Method != http.MethodGet || r.URL.Path != "/" || code == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		s, err := redeem(r.Context(), code)
		if err != nil {
			fmt.Fprintln(out, "not signed in:", err)
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		over = true
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "Signed in as %s. Go back to your terminal.\n", s.Login)
		close(done)
	})}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	// The browser gets its answer before the listener goes.
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(end)
		_ = server.Close()
	}()

	machine, err := os.Hostname()
	if err != nil {
		machine = "an unknown machine"
	}
	_, ownPort, _ := net.SplitHostPort(own)
	address := "http://" + page + "/#/terminal/" + challenge + "/" + ownPort + "/" + url.PathEscape(machine)
	fmt.Fprintf(out, "Say yes in the browser, if it shows the code %s:\n%s\n", shortCode(challenge), address)
	if !noBrowser {
		openBrowser(address)
	}
	select {
	case <-done:
		return nil
	case err := <-failed:
		return err
	case <-ctx.Done():
		return errors.New("stopped before the browser said yes")
	case <-time.After(loginWait):
		return errors.New("nobody said yes in the browser; run ploceus login again")
	}
}

// openBrowser is a try: the address is printed, so failing is no error.
func openBrowser(address string) {
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	cmd := exec.Command(program, address)
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// Logout ends the session, here first: what is kept goes also when the server can't be reached.
func Logout(out io.Writer) error {
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return err
	}
	if _, err := readLogin(dir); errors.Is(err, errNotSignedIn) {
		_, err = fmt.Fprintln(out, "not signed in")
		return err
	}
	return locked(dir, func() error {
		s, err := readLogin(dir)
		if errors.Is(err, errNotSignedIn) { // signed out meanwhile
			_, err = fmt.Fprintln(out, "not signed in")
			return err
		}
		if err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(dir, loginFile)); err != nil {
			return err
		}
		var answer struct{ Left []string }
		ctx, cancel := context.WithTimeout(context.Background(), keyWait)
		defer cancel()
		forward, err := openTunnel(ctx, "")
		if err == nil {
			defer forward.close()
			err = post(ctx, forward.address, "signout", s.Session, struct{}{}, &answer)
		}
		var no refused
		switch {
		case errors.As(err, &no) && no.status == http.StatusUnauthorized: // over already
		case errors.As(err, &no):
			return fmt.Errorf("signed out here; the server said %q, so the session ends there by itself at %s", no.said, clock(s.Until))
		case err != nil:
			return fmt.Errorf("signed out here; the server couldn't be reached, so the session ends there by itself at %s (%w)", clock(s.Until), err)
		}
		if len(answer.Left) > 0 {
			for _, line := range answer.Left {
				fmt.Fprintln(out, line)
			}
			return errors.New("signed out, but your key for Kubernetes isn't ended")
		}
		_, err = fmt.Fprintln(out, "signed out")
		return err
	})
}
