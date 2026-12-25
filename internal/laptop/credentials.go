package laptop

// What `ploceus login` keeps, and the key for Kubernetes that kubectl asks `ploceus credentials` for.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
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
)

// signedIn is what is kept of a sign-in. The times are of the clock of this machine.
type signedIn struct {
	Session string    `json:"session"`
	Login   string    `json:"login"`
	Until   time.Time `json:"until"`
	Key     string    `json:"key,omitempty"`
	Asked   time.Time `json:"asked,omitzero"` // before the question for the key
	Renew   time.Time `json:"renew,omitzero"`
}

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

// readLogin gives errNotSignedIn when there is no sign-in to read.
func readLogin(dir string) (signedIn, error) {
	var s signedIn
	raw, err := os.ReadFile(filepath.Join(dir, loginFile))
	if errors.Is(err, os.ErrNotExist) {
		return s, errNotSignedIn
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal(raw, &s) != nil || s.Session == "" {
		return signedIn{}, errNotSignedIn // nothing to use, and signing in writes it anew
	}
	return s, nil
}

func writeLogin(dir string, s signedIn) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFile(dir, loginFile, raw)
}

// serverTunnel is a port-forward to the server, made by a kubectl of our own: only its port gets a secret.
type serverTunnel struct {
	address string
	ended   chan struct{}
	close   func()
}

// openTunnel forwards a port of 127.0.0.1, any free one when port is empty. It ends with ctx, and with this program.
// It goes with the invitation, never with login_key.yaml: that would ask this program for a key, for ever.
func openTunnel(ctx context.Context, port string) (*serverTunnel, error) {
	k, err := kube.Invited()
	if err != nil {
		return nil, err
	}
	k.NS = "ploceus-system"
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
		if strings.Contains(why, "You must be logged in to the server") || strings.Contains(why, "provide credentials") {
			return nil, errors.New("the cluster no longer knows you; ask an admin for a new invitation: ploceus server invite <name>")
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

// toServer takes no proxy and follows no redirect: a secret goes to the port that was forwarded and nowhere else.
var toServer = &http.Client{
	Timeout:       keyWait,
	Transport:     &http.Transport{},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// post asks the server at a forwarded address, and reads its answer into.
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
	req, err := http.NewRequestWithContext(ctx, method, "http://"+address+"/api/"+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("X-Ploceus", "1")
	if session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	res, err := toServer.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach the server: %w", err)
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if res.StatusCode != http.StatusOK {
		return refused{res.StatusCode, kube.OneLine(strings.TrimSpace(string(answer)), 300)}
	}
	if err == nil {
		err = json.Unmarshal(answer, into)
	}
	if err != nil {
		return errors.New("the answer of the server can't be read") // never with the answer: it holds a secret
	}
	return nil
}

// currentKey is the sign-in with a key that is good. The kept one is used as long as it is; with renew, or once it
// isn't, the server is asked, by one program at a time.
func currentKey(ctx context.Context, dir string, renew bool, now func() time.Time) (signedIn, error) {
	s, err := readLogin(dir)
	if err != nil || !renew && s.good(now()) {
		return s, err
	}
	err = locked(dir, func() error {
		// Another one can have asked, or signed out, while this one waited for the lock.
		if s, err = readLogin(dir); err != nil || !renew && s.good(now()) {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, keyWait)
		defer cancel()
		forward, err := openTunnel(ctx, "")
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
			if err := os.Remove(filepath.Join(dir, loginFile)); err != nil {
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

// Key is the key of the sign-in, good for five minutes more at least, and when it ends.
func Key(ctx context.Context, now func() time.Time) (string, time.Time, error) {
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return "", time.Time{}, err
	}
	s, err := currentKey(ctx, dir, false, now)
	if err != nil {
		return "", time.Time{}, err
	}
	return s.Key, s.Renew.Add(keyMargin), nil
}

// Account asks the server who is signed in, and whether as a global admin.
func Account(ctx context.Context, now func() time.Time) (name string, globalAdmin bool, err error) {
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return "", false, err
	}
	s, err := readLogin(dir)
	if err != nil {
		return "", false, err
	}
	if !now().Before(s.Until) {
		return "", false, errSessionOver
	}
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	forward, err := openTunnel(ctx, "")
	if err != nil {
		return "", false, err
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
		return "", false, errSessionOver
	case err != nil:
		return "", false, err
	// "admin" is left out of who is none, so an answer that says nothing would read as no.
	case answer.Login == "" || answer.State != "":
		return "", false, errors.New("the server doesn't say that you are let in")
	}
	return answer.Login, answer.Admin, nil
}

// Credentials is what kubectl runs for a key: an ExecCredential on out, and nothing else there.
func Credentials(out io.Writer, now func() time.Time) error {
	dir, err := filepath.Abs(config.Home())
	if err != nil {
		return err
	}
	s, err := currentKey(context.Background(), dir, false, now)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"apiVersion": "client.authentication.k8s.io/v1", "kind": "ExecCredential",
		"status": map[string]string{"token": s.Key, "expirationTimestamp": s.Renew.UTC().Format(time.RFC3339)},
	})
}
