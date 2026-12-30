package laptop

// What `ploceus login` keeps, and the key for Kubernetes that kubectl asks `ploceus credentials` for.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

const (
	loginFile       = "login.json"
	loginKubeconfig = kube.LoginFile + ".yaml"
	keyMargin       = 5 * time.Minute // a key is renewed this long before it ends
	keyWait         = 20 * time.Second
)

var (
	errNotSignedIn = errors.New("not signed in: run ploceus login")
	errSessionOver = errors.New("your session is over: run ploceus login")
	// One text for every reason, with nothing of what was read.
	errOtherCluster = errors.New("this kubeconfig is of another cluster than your sign-in: start the command again, or run ploceus login <address> for the other one")
)

// signInAdvice names the address of a cluster elsewhere, which a login without one refuses.
func signInAdvice(err error) error {
	if !errors.Is(err, errNotSignedIn) && !errors.Is(err, errSessionOver) {
		return err
	}
	c, chosen, readErr := kube.ReadChoice()
	if readErr != nil || !chosen || kube.Local(c.Server) {
		return err
	}
	address := c.Login
	if address == "" {
		if dir, err := filepath.Abs(config.Home()); err == nil {
			if s, _ := readKept(dir); s.Server != "" {
				address = s.Server
			}
		}
	}
	return fmt.Errorf("%w %s", err, cmp.Or(address, "<address of its server>"))
}

// signedIn is what is kept of a sign-in. The times are of the clock of this machine.
type signedIn struct {
	Session string    `json:"session"`
	Login   string    `json:"login"`
	Until   time.Time `json:"until"`
	Key     string    `json:"key,omitempty"`
	Asked   time.Time `json:"asked,omitzero"` // before the question for the key
	Renew   time.Time `json:"renew,omitzero"`
	// Server is the address that the session was made at; empty for a port-forward.
	Server    string                     `json:"server,omitempty"`
	Cluster   string                     `json:"cluster,omitempty"`   // the address of the API server
	Authority string                     `json:"authority,omitempty"` // of the API server, PEM
	Leaving   string                     `json:"leaving,omitempty"`   // the session while a logout asks the server to end it
	more      map[string]json.RawMessage // the fields of a newer version, which stay at a change
}

var keptFields = []string{"session", "login", "until", "key", "asked", "renew", "server", "cluster", "authority", "leaving"}

// good tells whether the key can be used. A clock that was put back makes it old, not one that is dead.
func (s signedIn) good(now time.Time) bool {
	return s.Key != "" && !now.Before(s.Asked) && now.Before(s.Renew)
}

// stateDir is the folder of the state, for its owner alone.
func stateDir() (string, error) {
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, os.Chmod(dir, 0o700)
}

// writeFile writes beside the file and renames: a reader sees one or the other, and nobody else reads it, whatever was
// there before.
func writeFile(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, name+".*") // made with 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // nothing is left of it once it is renamed
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// locked runs what changes the files of the sign-in, one program at a time. do reads what is there again.
func locked(dir string, do func() error) error {
	f, err := os.OpenFile(filepath.Join(dir, "login.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // that lets the lock go
	for {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return err
	}
	return do()
}

// readKept is what is in the file, whether it is a sign-in or not: without one it gives errNotSignedIn.
func readKept(dir string) (signedIn, error) {
	var s signedIn
	raw, err := os.ReadFile(filepath.Join(dir, loginFile))
	if errors.Is(err, os.ErrNotExist) {
		return s, errNotSignedIn
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal(raw, &s) != nil || json.Unmarshal(raw, &s.more) != nil {
		return signedIn{}, errNotSignedIn // nothing to use, and signing in writes it anew
	}
	for _, known := range keptFields {
		delete(s.more, known)
	}
	return s, nil
}

// readLogin gives errNotSignedIn when there is no sign-in to use.
func readLogin(dir string) (signedIn, error) {
	s, err := readKept(dir)
	if err == nil && (s.Session == "" || s.Cluster == "") {
		return signedIn{}, errNotSignedIn
	}
	return s, err
}

func writeLogin(dir string, s signedIn) error {
	raw, err := json.Marshal(s)
	if err == nil && len(s.more) > 0 {
		all := maps.Clone(s.more)
		if err = json.Unmarshal(raw, &all); err == nil {
			raw, err = json.Marshal(all)
		}
	}
	if err != nil {
		return err
	}
	return writeFile(dir, loginFile, raw)
}

// parseServer is the one form of the address of the server that a person gives.
func parseServer(address string) (string, error) {
	// Without the address in it: it can hold a password.
	refused := errors.New("the address of the server is https://host or https://host:port, or http:// for 127.0.0.1, localhost and names on .localhost; without a path, query, user or fragment")
	normal, err := people.Issuer(address)
	if err != nil || strings.Contains(address, "#") || strings.HasSuffix(strings.TrimRight(address, "/"), ":") {
		return "", refused
	}
	u, err := url.Parse(normal)
	if err != nil || u.Path != "" || u.Scheme == "http" && u.Hostname() != "127.0.0.1" && !localName(u.Hostname()) {
		return "", refused
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", refused
		}
	}
	return normal, nil
}

func localName(host string) bool {
	host = strings.ToLower(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// dialHere connects to localhost and the names under it without asking DNS, which could name another machine.
func dialHere(ctx context.Context, network, address string) (net.Conn, error) {
	if host, port, err := net.SplitHostPort(address); err == nil && localName(host) {
		address = net.JoinHostPort("127.0.0.1", port)
	}
	return (&net.Dialer{}).DialContext(ctx, network, address)
}

// serverTunnel is the way to the server: its address, or a port-forward made by a kubectl of our own, whose port alone
// gets a secret.
type serverTunnel struct {
	address string
	ended   chan struct{}
	close   func()
}

// reachServer goes to the address of a sign-in, and without one forwards a port: the two never stand in for each other.
func reachServer(ctx context.Context, server, port string) (*serverTunnel, error) {
	if server != "" {
		return &serverTunnel{address: server, close: func() {}}, nil
	}
	forward, err := openTunnel(ctx, port)
	if err != nil {
		return nil, err
	}
	forward.address = "http://" + forward.address
	return forward, nil
}

// openTunnel forwards a port of 127.0.0.1, any free one when port is empty. It ends with ctx, and with this program.
// It goes with the key of a cluster admin, never with login_key.yaml: that would ask this program for a key, for ever.
func openTunnel(ctx context.Context, port string) (*serverTunnel, error) {
	k, named, err := forwarding(ctx)
	if err != nil {
		return nil, err
	}
	if named != "" {
		return nil, fmt.Errorf("the page of the server is at %s, and a port-forward doesn't reach it: sign in there with ploceus login %s", named, named)
	}
	child, cancel := context.WithCancel(ctx)
	c := k.Command("port-forward", "--address", "127.0.0.1", "pod/server-0", port+":8080")
	cmd := exec.CommandContext(child, c.Path, c.Args[1:]...)
	cmd.Env, cmd.SysProcAttr, cmd.WaitDelay = c.Env, &syscall.SysProcAttr{Setpgid: true}, time.Second
	var said bytes.Buffer
	cmd.Stderr = &said
	stdout, err := cmd.StdoutPipe()
	var wait func() error
	if err == nil {
		wait, err = startReaped(cmd)
	}
	if err != nil {
		cancel()
		return nil, err
	}
	found, ended := make(chan string, 1), make(chan struct{})
	var why string // read after ended
	go func() {
		defer close(ended)
		for lines := bufio.NewScanner(stdout); lines.Scan(); { // it reports every connection, so go on reading
			if f := strings.Fields(lines.Text()); len(f) > 2 && f[0] == "Forwarding" && strings.HasPrefix(f[2], "127.0.0.1:") {
				select {
				case found <- f[2]:
				default:
				}
			}
		}
		err := wait()
		why = strings.TrimSpace(said.String())
		if why == "" && err != nil {
			why = err.Error()
		}
	}()
	stop := func() { cancel(); <-ended }
	select {
	case address := <-found:
		return &serverTunnel{address, ended, stop}, nil
	case <-ended:
		cancel()
		if refusedKey(why) {
			return nil, errKeyRefused()
		}
		return nil, fmt.Errorf("can't reach the server: %s", why[strings.LastIndex(why, "\n")+1:])
	case <-ctx.Done():
		stop()
		return nil, fmt.Errorf("can't reach the server: %w", ctx.Err())
	case <-time.After(15 * time.Second):
		stop()
		return nil, errors.New("can't reach the server: the port-forward doesn't come up")
	}
}

// refused is what the server answered instead of doing it.
type refused struct {
	status int
	said   string
}

func (r refused) Error() string { return r.said }

// toServer takes no proxy and follows no redirect: a secret goes to the address that was asked and nowhere else. A
// certificate is always checked.
var toServer = &http.Client{
	Timeout:       keyWait,
	Transport:     &http.Transport{DialContext: dialHere},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// post asks the server, and reads its answer into.
func post(ctx context.Context, address, path, session string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return ask(ctx, http.MethodPost, address, path, session, raw, into)
}

func ask(ctx context.Context, method, address, path, session string, raw []byte, into any) error {
	var busy error
	for tries := 0; ; tries++ {
		err := askOnce(ctx, method, address, path, session, raw, into)
		var no refused
		if busy != nil && err != nil && ctx.Err() != nil {
			return busy // the time ran out while it was asked again: what the server said is the reason
		}
		if errors.As(err, &no) && no.status == http.StatusTooManyRequests {
			busy = err
		}
		if !errors.As(err, &no) || no.status != http.StatusTooManyRequests || tries == len(busyWaits) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(busyWaits[tries]):
		}
	}
}

// busyWaits are the waits before the server is asked again, when it has too much of this person already. Nothing was
// done then, so asking again is harmless.
var busyWaits = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

func askOnce(ctx context.Context, method, address, path, session string, raw []byte, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, address+"/api/"+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("X-Ploceus", "1")
	if session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	// What was sent is not for the output, also when whoever answers sends it back.
	sent := map[string]string{}
	_ = json.Unmarshal(raw, &sent)
	secrets := append(slices.Collect(maps.Values(sent)), session)
	res, err := toServer.Do(req)
	if err != nil {
		if veil(err.Error(), secrets...) != err.Error() {
			err = errors.New(veil(err.Error(), secrets...))
		}
		return fmt.Errorf("can't reach the server: %w", err)
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if res.StatusCode != http.StatusOK {
		return refused{res.StatusCode, kube.OneLine(veil(strings.TrimSpace(string(answer)), secrets...), 300)}
	}
	if err == nil {
		err = json.Unmarshal(answer, into)
	}
	if err != nil {
		return errors.New("the answer of the server can't be read") // never with the answer: it holds a secret
	}
	return nil
}

// veil gives nothing of words that hold one of these secrets.
func veil(said string, secrets ...string) string {
	for _, secret := range secrets {
		if len(secret) >= 8 && strings.Contains(said, secret) {
			return "an answer that isn't shown, as it holds what was sent"
		}
	}
	return said
}

// forgetSession drops a session that is over. An address stays, to sign in at again.
func forgetSession(dir string, s signedIn) error {
	if s.Server == "" {
		return os.Remove(filepath.Join(dir, loginFile))
	}
	return writeLogin(dir, signedIn{Login: s.Login, Server: s.Server, more: s.more})
}

// fits refuses a sign-in whose key would go to another cluster than at.
func fits(at kube.Endpoint) func(signedIn) error {
	return func(s signedIn) error {
		if at.Server == "" || len(at.Authority) == 0 || at.Server != s.Cluster || string(at.Authority) != s.Authority {
			return errOtherCluster
		}
		return nil
	}
}

// kubectlCluster is where the key of `ploceus credentials` goes: what kubectl says it talks to, or else, typed by hand
// or asked for with a file that doesn't have kubectl say it, what the kubeconfig in dir names.
func kubectlCluster(dir string) (kube.Endpoint, error) {
	var info struct {
		Spec struct{ Cluster *kube.Endpoint }
	}
	said := os.Getenv("KUBERNETES_EXEC_INFO")
	if said != "" {
		if json.Unmarshal([]byte(said), &info) != nil {
			return kube.Endpoint{}, errOtherCluster
		}
		if info.Spec.Cluster != nil {
			return *info.Spec.Cluster, nil
		}
	}
	// kubectl rewrites it as YAML, for example to keep another namespace.
	var file struct {
		Clusters []struct{ Cluster kube.Endpoint }
		Users    []struct {
			User struct {
				Exec struct{ ProvideClusterInfo bool }
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, loginKubeconfig))
	if err != nil || yaml.Unmarshal(raw, &file) != nil || len(file.Clusters) != 1 || len(file.Users) != 1 {
		return kube.Endpoint{}, errOtherCluster
	}
	// A kubectl that leaves the cluster out, though this file asks for it, has read an older one.
	if said != "" && file.Users[0].User.Exec.ProvideClusterInfo {
		return kube.Endpoint{}, errOtherCluster
	}
	return file.Clusters[0].Cluster, nil
}

// currentKey is the sign-in with a key that is good. The kept one is used as long as it is; with renew, or once it
// isn't, the server is asked, by one program at a time. check, when there is one, refuses the reading that the key
// would come from, before the server is asked.
func currentKey(ctx context.Context, dir string, renew bool, now func() time.Time, check func(signedIn) error) (signedIn, error) {
	if check == nil {
		check = func(signedIn) error { return nil }
	}
	s, err := readLogin(dir)
	if err != nil {
		return s, err
	}
	if !renew && s.good(now()) {
		return s, check(s)
	}
	err = locked(dir, func() error {
		// Another one can have asked, signed in or signed out while this one waited for the lock.
		if s, err = readLogin(dir); err != nil {
			return err
		}
		if err := check(s); err != nil || !renew && s.good(now()) {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, keyWait)
		defer cancel()
		forward, err := reachServer(ctx, s.Server, "")
		if err != nil {
			return err
		}
		defer forward.close()
		var answer struct {
			Key     string
			Seconds int
		}
		asked := now()
		err = post(ctx, forward.address, "key", s.Session, struct{}{}, &answer)
		var no refused
		if errors.As(err, &no) && no.status == http.StatusUnauthorized {
			if err := forgetSession(dir, s); err != nil {
				return err
			}
			return errSessionOver
		}
		if err != nil {
			return err
		}
		s.Key, s.Asked, s.Renew = answer.Key, asked, asked.Add(time.Duration(answer.Seconds)*time.Second-keyMargin)
		return writeLogin(dir, s)
	})
	return s, err
}

// Key is the key of the sign-in for the cluster at, good for five minutes more at least, and when it ends.
func Key(ctx context.Context, at kube.Endpoint, now func() time.Time) (string, time.Time, error) {
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return "", time.Time{}, err
	}
	s, err := currentKey(ctx, dir, false, now, fits(at))
	if err != nil {
		return "", time.Time{}, signInAdvice(err)
	}
	return s.Key, s.Renew.Add(keyMargin), nil
}

// Who is the key of the sign-in and who it is of.
type Who struct {
	Name        string
	GlobalAdmin bool
	Key         string
	Ends        time.Time
}

// Account asks the server who is signed in, and whether as a global admin, and gives the key of that same sign-in, for
// the cluster at.
func Account(ctx context.Context, at kube.Endpoint, now func() time.Time) (who Who, err error) {
	defer func() { err = signInAdvice(err) }()
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return Who{}, err
	}
	s, err := readLogin(dir)
	if err != nil {
		return Who{}, err
	}
	if !now().Before(s.Until) {
		return Who{}, errSessionOver
	}
	if s, err = currentKey(ctx, dir, false, now, fits(at)); err != nil {
		return Who{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	forward, err := reachServer(ctx, s.Server, "")
	if err != nil {
		return Who{}, err
	}
	defer forward.close()
	var answer struct {
		Login, State string
		Admin        bool
	}
	err = ask(ctx, http.MethodGet, forward.address, "me", s.Session, nil, &answer)
	var no refused
	switch {
	case errors.As(err, &no) && no.status == http.StatusUnauthorized:
		return Who{}, errSessionOver
	case err != nil:
		return Who{}, err
	// "admin" is left out of who is none, so an answer that says nothing would read as no.
	case answer.Login == "" || answer.State != "":
		return Who{}, errors.New("the server doesn't say that you are let in")
	}
	// Who was asked about has to be whose key this is.
	if again, err := readLogin(dir); err != nil || again.Session != s.Session {
		return Who{}, errors.New("your sign-in changed meanwhile; try again")
	}
	return Who{answer.Login, answer.Admin, s.Key, s.Renew.Add(keyMargin)}, nil
}

// Credentials is what kubectl runs for a key: an ExecCredential on out, and nothing else there.
func Credentials(out io.Writer, now func() time.Time) error {
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return err
	}
	s, err := currentKey(context.Background(), dir, false, now, func(s signedIn) error {
		at, err := kubectlCluster(dir)
		if err != nil {
			return err
		}
		return fits(at)(s)
	})
	if err != nil {
		return signInAdvice(err)
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"apiVersion": "client.authentication.k8s.io/v1", "kind": "ExecCredential",
		"status": map[string]string{"token": s.Key, "expirationTimestamp": s.Renew.UTC().Format(time.RFC3339)},
	})
}
