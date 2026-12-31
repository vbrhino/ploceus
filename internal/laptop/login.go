package laptop

// Signing in to the server on the command line: the browser says yes, and this command gets a session of its own.

import (
	"cmp"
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

// Login signs in with the page of the server and writes the kubeconfig that asks for keys. address is that of the
// server; without one it is the kept one, and without that that of the local cluster. With addr, and only then, the
// server is reached by a port-forward, its page at addr. With a session that still works there no browser is needed.
func Login(out io.Writer, address, addr string, noBrowser bool, now func() time.Time) error {
	dir, err := stateDir()
	if err != nil {
		return err
	}
	server, err := serverOf(dir, address)
	if err != nil {
		return err
	}
	switch {
	case server != "" && addr != "":
		return errors.New("--addr goes with a port-forward to the server, not with an address, also not a kept one, which ploceus logout forgets")
	case addr != "":
		if host, _, err := net.SplitHostPort(addr); err != nil || host != "127.0.0.1" {
			return fmt.Errorf("the page is at 127.0.0.1, not %q", addr)
		}
	case server == "":
		c, chosen, err := kube.ReadChoice()
		if err != nil {
			return err
		}
		if chosen && !kube.Local(c.Server) {
			return fmt.Errorf("this folder belongs to the cluster at %s, not to the local one: name the address of its server: ploceus login %s",
				c.Server, cmp.Or(c.Login, "<address>"))
		}
		if server, err = parseServer(defaultAddress()); err != nil {
			return err
		}
	}
	// Typing the address of a server elsewhere is the choice of the cluster that it names.
	typed := address != "" && !kube.OnThisMachine(server)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if server != "" {
		if err := answers(ctx, server); err != nil {
			return err
		}
	}
	s, err := readLogin(dir)
	if err == nil && s.Server == server && now().Before(s.Until) {
		of, unread := ofTheFolder(s)
		if unread != nil {
			return unread
		}
		if of {
			var renewed signedIn
			if renewed, err = currentKey(ctx, dir, true, now, nil); err == nil {
				return signed(out, dir, renewed)
			}
		}
	}
	// Only without a session: a server that can't be reached is no reason to sign in again.
	if err != nil && !errors.Is(err, errNotSignedIn) && !errors.Is(err, errSessionOver) {
		return err
	}
	if err = browserSignIn(ctx, out, dir, server, addr, typed, noBrowser, now); err != nil {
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
	if _, err := currentKey(ctx, dir, true, now, nil); err != nil {
		return signInAdvice(fmt.Errorf("signed in, but there is no key yet: %w", err))
	}
	return nil
}

// answers looks whether the server is there, before somebody is sent to it: the browser would only show an error, and
// this command would wait for it.
func answers(ctx context.Context, server string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/", nil)
	if err != nil {
		return err
	}
	res, err := toServer.Do(req)
	if err == nil {
		res.Body.Close()
		if res.StatusCode == http.StatusOK || res.StatusCode == http.StatusTooManyRequests {
			return nil
		}
		err = fmt.Errorf("status %d", res.StatusCode)
	}
	if !kube.OnThisMachine(server) {
		return fmt.Errorf("the server doesn't answer at %s (%w)", server, err)
	}
	return fmt.Errorf("the server doesn't answer at %s: look whether local/up.sh opened that address (%w)", server, err)
}

// serverOf is the address that is given, or else the one that is kept.
func serverOf(dir, address string) (string, error) {
	if address != "" {
		return parseServer(address)
	}
	kept, err := readKept(dir)
	if errors.Is(err, errNotSignedIn) {
		err = nil
	}
	return kept.Server, err
}

// ofTheFolder says whether the cluster of a kept sign-in is one that the folder takes as it is.
func ofTheFolder(s signedIn) (bool, error) {
	c, chosen, err := kube.ReadChoice()
	if err != nil || !chosen {
		return err == nil && kube.Local(s.Cluster), err
	}
	named, err := kube.Named(s.Cluster, s.Authority)
	return err == nil && c.Same(named), nil
}

const errNotHere = unusable("the server names a cluster that isn't at 127.0.0.1, and only one on this machine can be used; " +
	"an admin looks at cluster.address in the values of the chart")

// takeCluster refuses the cluster that the server of s named, or makes the record of the folder what it has to be
// before the sign-in is kept. It runs under the lock of the sign-in. typed says that the address of the server was
// typed and isn't on this machine. scheme and port are what the server told for the addresses that it shows, as the
// record can keep them; a server of before tells none.
func takeCluster(out io.Writer, s signedIn, typed bool, now time.Time, scheme, port string) error {
	old, chosen, err := kube.ReadChoice()
	if err != nil {
		return unusable(err.Error())
	}
	local := kube.Local(s.Cluster)
	if !chosen && local {
		return nil
	}
	if !local && kube.OnThisMachine(s.Cluster) {
		return errNotHere
	}
	if !local && !chosen && !typed {
		if s.Server == "" || kube.OnThisMachine(s.Server) {
			return errNotHere
		}
		return unusable("this folder has no cluster yet, and the server names one elsewhere: type its address to choose it: ploceus login " + s.Server)
	}
	c, err := kube.Named(s.Cluster, s.Authority)
	if err != nil {
		return unusable("the server names a cluster that can't be taken: " + err.Error() + "; an admin looks at cluster.address in the values of the chart")
	}
	if chosen && !old.Same(c) {
		undo := "ploceus logout"
		if old.How == kube.ByAdmin {
			undo = "ploceus cluster forget"
		}
		return unusable(kube.OneLine(fmt.Sprintf("the server names the cluster %s with certificate %s, and this folder belongs to %s with certificate %s: "+
			"run %s and sign in again, or name another folder for it with PLOCEUS_HOME", c.Server, c.Certificate, old.Server, old.Certificate, undo), 600))
	}
	if err := kube.FitsFiles(c); err != nil {
		return unusable(err.Error())
	}
	if _, err := fmt.Fprintln(out, kube.OneLine("cluster "+c.Server+" with certificate "+c.Certificate, 400)); err != nil {
		return err
	}
	// The record of an admin stays theirs, and only a typed address changes where a record says to sign in. What the
	// server shows is no part of that choice: every sign-in brings it up to date.
	if chosen && (old.How == kube.ByAdmin || !typed) {
		if old.Scheme == scheme && old.Port == port {
			return nil
		}
		old.Scheme, old.Port = scheme, port
		return kube.WriteChoice(old)
	}
	c.How, c.Login, c.Chosen = kube.ByLoginAt, s.Server, now.UTC()
	c.Scheme, c.Port = scheme, port
	return kube.WriteChoice(c)
}

// signed writes the kubeconfig and says who is signed in, and how to use it.
func signed(out io.Writer, dir string, s signedIn) error {
	path, err := writeKubeconfig(dir, s)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "signed in as %s until %s\nexport KUBECONFIG=%s\n", s.Login, clock(s.Until), kube.ShellWord(path))
	return err
}

func clock(t time.Time) string { return t.Local().Format("2 Jan 15:04") }

// writeKubeconfig names the cluster and this command, and no secret. It stays after a logout: without it kubectl would
// pass over KUBECONFIG and ask localhost:8080, and nobody would read what to do.
func writeKubeconfig(dir string, s signedIn) (string, error) {
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	const name = "ploceus"
	raw, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": name,
		"clusters": []any{map[string]any{"name": name, "cluster": map[string]any{"server": s.Cluster, "certificate-authority-data": []byte(s.Authority)}}},
		"users": []any{map[string]any{"name": name, "user": map[string]any{"exec": map[string]any{
			"apiVersion": "client.authentication.k8s.io/v1", "command": program, "args": []string{"credentials"},
			"env": []any{map[string]string{"name": "PLOCEUS_HOME", "value": dir}}, "interactiveMode": "Never", "provideClusterInfo": true}}}},
		"contexts": []any{map[string]any{"name": name, "context": map[string]any{"cluster": name, "user": name, "namespace": "ploceus-system"}}},
	})
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, loginKubeconfig), writeFile(dir, loginKubeconfig, raw)
}

// shortCode is what the terminal shows and the person types on the page, cut from the challenge that the page sends.
func shortCode(challenge string) string { return challenge[:4] + "-" + challenge[4:8] }

// unusable is an answer that another try with the same server can't better.
type unusable string

func (u unusable) Error() string { return string(u) }

// lasting is the refusal of a server that keeps the code because it can't tell the cluster, as one that ends the
// command. That status, and no words, tells it apart from a fault that passes.
func lasting(err error) error {
	var no refused
	if errors.As(err, &no) && no.status == http.StatusNotImplemented {
		return unusable("the server can't tell where the cluster is: an admin sets cluster.address in the values of the chart; " +
			"when it is set, the output of the server says what is wrong")
	}
	return err
}

// browserSignIn has a signed-in page say yes, takes the code that it brings to a listener of this command, and keeps
// the session that the code and the secret give.
func browserSignIn(ctx context.Context, out io.Writer, dir, server, addr string, typed, noBrowser bool, now func() time.Time) error {
	var random [32]byte
	_, _ = rand.Read(random[:]) // it never fails
	secret := base64.RawURLEncoding.EncodeToString(random[:])
	challenge := people.Challenge(secret)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()

	// Through a port-forward the page is reached at addr. When that port is taken, it has to be the one of "ploceus ui
	// --cluster" there, and this command talks through a port of its own: the secret never goes to a port that something
	// else listens on.
	port, taken := "", false
	if server == "" {
		_, port, _ = net.SplitHostPort(addr)
		if free, err := net.Listen("tcp", addr); errors.Is(err, syscall.EADDRINUSE) {
			taken, port = true, ""
		} else if err != nil {
			return err
		} else if err := free.Close(); err != nil {
			return err
		}
	}
	forward, err := reachServer(ctx, server, port)
	if err != nil {
		return err
	}
	defer func() { forward.close() }()
	page := forward.address
	if taken {
		page = "http://" + addr
		fmt.Fprintf(out, "%s is taken: the page there has to be the one of ploceus ui --cluster\n", addr)
	}

	var (
		one  sync.Mutex // one code at a time
		over bool
		done = make(chan struct{})
		bad  = make(chan error, 1)
	)
	own := listener.Addr().String()
	redeem := func(ctx context.Context, code string) (signedIn, error) {
		select {
		case <-forward.ended: // it can have broken while the browser was waited for
			again, err := reachServer(context.WithoutCancel(ctx), server, "")
			if err != nil {
				return signedIn{}, err
			}
			forward = again
		default:
		}
		var answer struct {
			Session, Login     string
			Seconds            int
			Cluster, Authority string
			Scheme, Port       string
		}
		asked := now()
		if err := post(ctx, forward.address, "terminal/session", "", map[string]string{"code": code, "secret": secret}, &answer); err != nil {
			return signedIn{}, lasting(err)
		}
		// Never with the answer in the error: whoever gave it can have put anything there.
		if answer.Cluster == "" || answer.Authority == "" {
			return signedIn{}, unusable("the server doesn't say where the cluster is: it is older than this command; an admin updates it")
		}
		// The name is printed and kept: one line of it, and nothing that was sent.
		login := kube.OneLine(veil(answer.Login, answer.Session, code, secret), 100)
		s := signedIn{Session: answer.Session, Login: login, Until: asked.Add(time.Duration(answer.Seconds) * time.Second),
			Server: server, Cluster: answer.Cluster, Authority: answer.Authority}
		end := func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keyWait)
			defer cancel()
			var left struct{ Left []string }
			_ = post(ctx, forward.address, "signout", answer.Session, struct{}{}, &left) // as well as it goes
		}
		return s, locked(dir, func() error {
			scheme, port := kube.Fit(answer.Scheme, answer.Port) // a wrong one isn't kept, and the login goes on
			if err := takeCluster(out, s, typed, now(), scheme, port); err != nil {
				end() // nobody keeps it
				return err
			}
			// Before the sign-in: beside one, the kubeconfig that a logout left counts as a key of its cluster.
			if _, err := writeKubeconfig(dir, s); err != nil {
				return err
			}
			return writeLogin(dir, s)
		})
	}
	answers := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			http.Error(w, err.Error(), http.StatusForbidden)
			if errors.As(err, new(unusable)) {
				over = true
				bad <- err
				return
			}
			fmt.Fprintln(out, "not signed in:", err)
			return
		}
		over = true
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "Signed in as %s. Go back to your terminal.\n", s.Login)
		close(done)
	})}
	failed := make(chan error, 1)
	go func() { failed <- answers.Serve(listener) }()
	// The browser gets its answer before the listener goes.
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = answers.Shutdown(end)
		_ = answers.Close()
	}()

	machine, err := os.Hostname()
	if err != nil {
		machine = "an unknown machine"
	}
	_, ownPort, _ := net.SplitHostPort(own)
	address := page + "/#/terminal/" + challenge + "/" + ownPort + "/" + url.PathEscape(machine)
	fmt.Fprintf(out, "Type this code in the browser: %s\n%s\n", shortCode(challenge), address)
	if !noBrowser {
		openBrowser(address)
	}
	select {
	case <-done:
		return nil
	case err := <-failed:
		return err
	case err := <-bad:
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

// Logout ends the session, here first: what is kept says that it is leaving before the server is asked, and goes also
// when the server can't be reached.
func Logout(out io.Writer) error { return logout(out, keyWait) }

// logout waits that long for the server.
func logout(out io.Writer, wait time.Duration) error {
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return err
	}
	file := filepath.Join(dir, loginFile)
	notSignedIn := func() error {
		_, err := fmt.Fprintln(out, "not signed in")
		return err
	}
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		// A record without a session is what a sign-in or a logout that was cut off leaves.
		made, err := madeBySigningIn()
		switch {
		case err != nil:
			return err
		case !made:
			return notSignedIn()
		}
	}
	return locked(dir, func() (result error) {
		s, err := readKept(dir)
		if err != nil && !errors.Is(err, errNotSignedIn) {
			return err
		}
		session := cmp.Or(s.Session, s.Leaving) // the second of a logout that was cut off
		if session == "" || s.Cluster == "" {
			if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return errors.Join(forgetChoice(), notSignedIn())
		}
		leaving := s
		leaving.Session, leaving.Key, leaving.Leaving = "", "", session
		if err := writeLogin(dir, leaving); err != nil {
			return err
		}
		var answer struct{ Left []string }
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		forward, err := reachServer(ctx, s.Server, "")
		if err == nil {
			defer forward.close()
			err = post(ctx, forward.address, "signout", session, struct{}{}, &answer)
		}
		err = late(ctx, err)
		if err := os.Remove(file); err != nil {
			return err
		}
		// After the session: a record that can't be read doesn't keep it from being ended.
		defer func() { result = errors.Join(result, forgetChoice()) }()
		return serverSaid(out, s, session, answer.Left, err)
	})
}

// late is err, and that the time was up when it was. That ends the forward too, and what breaks by it can come first.
func late(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	return errors.Join(err, ctx.Err())
}

// serverSaid is what a logout says of how the server took the end of the session: err, and left of it.
func serverSaid(out io.Writer, s signedIn, session string, left []string, err error) error {
	ends := s.Renew.Add(keyMargin) // of the last key that was had
	var no refused
	switch {
	case errors.As(err, &no) && no.status == http.StatusUnauthorized && !s.Renew.IsZero() && time.Now().Before(ends):
		return fmt.Errorf("signed out here; the session was over already, so your key for Kubernetes isn't ended: it can work until %s", clock(ends))
	case errors.As(err, &no) && no.status == http.StatusUnauthorized: // over already
	case errors.As(err, &no) && no.status != http.StatusGatewayTimeout: // which is no answer of the cluster
		return fmt.Errorf("signed out here; the server said %q, so the session ends there by itself at %s", no.said, clock(s.Until))
	case err != nil:
		// The server may have ended the session and not the key, and asked again it doesn't get to that. It can take
		// longer than this waits, so what ends the key is said here.
		still := ""
		if key, _, _ := strings.Cut(session, "."); people.IsKey(key) && !s.Renew.IsZero() && time.Now().Before(ends) {
			still = fmt.Sprintf("; your key for Kubernetes may not be ended: it can work until %s, and an admin can end it: kubectl -n %s delete serviceaccount %s",
				clock(ends), people.Namespace, people.AccountOf(key))
		}
		if no.status != 0 || errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("signed out here; the server didn't answer in time, so the session ends there by itself at %s at the latest%s", clock(s.Until), still)
		}
		return fmt.Errorf("signed out here; the server couldn't be reached, so the session ends there by itself at %s%s (%w)", clock(s.Until), still, err)
	}
	if len(left) > 0 {
		for _, line := range left {
			fmt.Fprintln(out, veil(line, session))
		}
		return errors.New("signed out, but your key for Kubernetes isn't ended")
	}
	_, err = fmt.Fprintln(out, "signed out")
	return err
}

// madeBySigningIn says whether the folder has a record that was made by signing in.
func madeBySigningIn() (bool, error) {
	c, chosen, err := kube.ReadChoice()
	return chosen && c.How == kube.ByLoginAt, err
}

// forgetChoice removes a record that was made by signing in. That of an admin stays.
func forgetChoice() error {
	made, err := madeBySigningIn()
	if err != nil || !made {
		return err
	}
	return kube.RemoveChoice()
}
