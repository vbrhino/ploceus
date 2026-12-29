package deploy

// The key of "ploceus login" in the container of the toolbox, for a deploy that has no file of its environment.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

// Signer is what gives a deploy the key of a sign-in.
type Signer struct {
	// Account asks the server who is signed in, and gives the key of that same sign-in.
	Account func(context.Context, kube.Endpoint) (Account, error)
	// Key gives a key that is good for five minutes more at least, and when it ends.
	Key func(context.Context, kube.Endpoint) (key string, ends time.Time, err error)
	// Both refuse a sign-in at another cluster than the one that the key is for.
}

// Account is a key with who it is of.
type Account struct {
	Name        string
	GlobalAdmin bool
	Key         string
	Ends        time.Time
}

// SignedIn is set by the program: signing in is not this package's.
var SignedIn Signer

// keyEvery is how often the key in the folder is looked at while a command runs.
var keyEvery = 15 * time.Second

// toolboxKey keeps a kubeconfig with a good key in a folder of its own. The container gets the folder, not the file: a
// file that is mounted alone stays the old one after a rename.
type toolboxKey struct {
	ns, dir, name string
	cluster       map[string]any
	at            kube.Endpoint // of the cluster, as this machine reaches it: a key is only for that one
	ofRepository  bool          // the commands of a repository get it
	done          chan struct{}
	watching      sync.WaitGroup
	closed        chan os.Signal // the terminal
	broken        chan os.Signal // a write to who reads the output

	mu     sync.Mutex
	key    string
	ends   time.Time
	given  time.Time // the end of the key that the last command began with; zero when it had none
	failed error     // why there is no newer one
	issued []string
	show   func(string)
}

// refusedAdmin is why the commands of a repository never get the key of a global admin.
func refusedAdmin(name string) error {
	return fmt.Errorf(`%s is a global admin, whose key opens every environment, so the commands of a repository never get it: use "Workspace" on the page of the server`, name)
}

// askAccount gives the key for the commands of a repository, which is never that of a global admin.
func askAccount(at kube.Endpoint) (Account, error) {
	a, err := SignedIn.Account(context.Background(), at)
	if err != nil {
		return Account{}, fmt.Errorf("can't ask the server whether you are a global admin, so no command gets your key: %w", err)
	}
	if a.GlobalAdmin {
		return Account{}, refusedAdmin(a.Name)
	}
	return a, nil
}

// withToolboxKey gives k the key for the toolbox when it is the one of a sign-in, and nil else. source is the folder of
// the repository when its commands get the key, and empty when only Helm does.
func withToolboxKey(k kube.Cluster, source string) (kube.Cluster, *toolboxKey, error) {
	if !k.ByLogin() {
		return k, nil, nil
	}
	if SignedIn.Key == nil {
		return k, nil, errors.New("this program can't give the key of ploceus login to the toolbox")
	}
	t := &toolboxKey{ns: k.NS, ofRepository: source != "", done: make(chan struct{})}
	if t.ofRepository {
		if holds(source, config.Home()) {
			return k, nil, fmt.Errorf("%s holds the folder of your credentials, so the commands would get your session: move that folder with PLOCEUS_HOME", source)
		}
	}
	cluster, err := kube.OwnCluster(k)
	if err != nil {
		return k, nil, err
	}
	raw, err := json.Marshal(cluster)
	if err == nil {
		err = json.Unmarshal(raw, &t.at)
	}
	if err != nil {
		return k, nil, err
	}
	t.cluster = maps.Clone(cluster)
	t.cluster["server"] = config.Env("PLOCEUS_TOOLBOX_SERVER", "https://ploceus-k3s:6443")
	home, err := filepath.Abs(config.Home()) // docker mounts no other
	if err != nil {
		return k, nil, err
	}
	// Before the folder is there. With SIGPIPE taken, a write to a stdout that nobody reads any more is an error and not
	// the end of the program, so the folder goes.
	t.closed, t.broken = make(chan os.Signal, 1), make(chan os.Signal, 1)
	signal.Notify(t.broken, syscall.SIGPIPE)
	if !signal.Ignored(syscall.SIGHUP) {
		signal.Notify(t.closed, syscall.SIGHUP)
	}
	if t.dir, err = os.MkdirTemp(home, "deploy-key-"); err != nil {
		t.release()
		return k, nil, err
	}
	if err := t.renew(); err != nil {
		defer t.release()
		return k, nil, errors.Join(err, os.RemoveAll(t.dir))
	}
	t.watching.Go(t.watch)
	k.Toolbox = t
	return k, t, nil
}

// holds tells whether dir is inner or lies around it.
func holds(dir, inner string) bool {
	real := func(path string) string {
		if at, err := filepath.EvalSymlinks(path); err == nil {
			path = at
		}
		at, err := filepath.Abs(path)
		if err != nil {
			return path
		}
		return at
	}
	rel, err := filepath.Rel(real(dir), real(inner))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// watch renews the key while a command runs, which can be every command of the repository in one container. A closed
// terminal stops the deploy like Ctrl-C does, so that the folder goes.
func (t *toolboxKey) watch() {
	tick := time.NewTicker(keyEvery)
	defer tick.Stop()
	for {
		select {
		case <-t.done:
			return
		case <-t.closed:
			stop.Ask()
		case <-tick.C:
			_ = t.renew() // kept for the command that needs it
		}
	}
}

// next is the key of now. For the commands of a repository a new one comes with who it is of, from one reading of the
// sign-in: somebody can have signed in as somebody else since the first.
func (t *toolboxKey) next() (string, time.Time, error) {
	if !t.ofRepository {
		return SignedIn.Key(context.Background(), t.at)
	}
	if t.key != "" {
		if key, ends, err := SignedIn.Key(context.Background(), t.at); err != nil || key == t.key {
			return key, ends, err
		}
	}
	a, err := askAccount(t.at)
	if t.name == "" { // the one that is announced
		t.name = a.Name
	}
	return a.Key, a.Ends, err
}

// renew writes the key of now, when it isn't the one in the folder.
func (t *toolboxKey) renew() (err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	defer func() { t.failed = err }()
	key, ends, err := t.next()
	if err != nil || key == t.key {
		return err
	}
	raw, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": "ploceus",
		"clusters": []any{map[string]any{"name": "ploceus", "cluster": t.cluster}},
		"users":    []any{map[string]any{"name": "ploceus", "user": map[string]string{"token": key}}},
		"contexts": []any{map[string]any{"name": "ploceus", "context": map[string]string{"cluster": "ploceus", "user": "ploceus", "namespace": t.ns}}},
	})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(t.dir, "new-") // made with 0600
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	// Masked before a command can read it.
	t.issued = append(t.issued, key)
	if t.show != nil {
		t.show(key)
	}
	if err := os.Rename(f.Name(), filepath.Join(t.dir, "config")); err != nil {
		return err
	}
	t.key, t.ends = key, ends
	return nil
}

func (t *toolboxKey) Folder() (string, error) {
	err := t.renew()
	t.mu.Lock()
	defer t.mu.Unlock()
	// The one in the folder still does while it is good.
	if err != nil && !time.Now().Before(t.ends) {
		t.given = time.Time{} // the command never starts
		return t.dir, fmt.Errorf("there is no new key for the deploy commands: %w", err)
	}
	t.given = t.ends
	return t.dir, nil
}

// Step notes the key that a command in the container begins with: the one in the folder now.
func (t *toolboxKey) Step() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.given = t.ends
}

func (t *toolboxKey) CutOff(err error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return cutOff(err, time.Now(), t.given, t.failed)
}

// cutOff says of an error of a command that ended after its key did what that can mean. failed is why no newer key came.
func cutOff(err error, now, ends time.Time, failed error) error {
	if err == nil || ends.IsZero() || now.Before(ends) {
		return err
	}
	why := ""
	if failed != nil {
		why = "; there is no new one: " + failed.Error()
	}
	return fmt.Errorf("%w\nthis ran past the end of the key that it began with: the API server cuts off what a command still has open then%s", err, why)
}

// shows has every key, also those still to come, told to show: it is masked in what is printed.
func (t *toolboxKey) shows(show func(string)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.show = show
	for _, key := range t.issued {
		show(key)
	}
}

// announce says, before the first command, what the commands of the repository are given.
func (t *toolboxKey) announce(out io.Writer) {
	if t != nil {
		fmt.Fprintf(out, "the commands of this repository get the key of %s for at most an hour; it opens every environment that you may change\n", t.name)
	}
}

// close removes the folder with the key.
func (t *toolboxKey) close() {
	if t == nil {
		return
	}
	close(t.done)
	t.watching.Wait()
	_ = os.RemoveAll(t.dir)
	t.release()
}

// release gives the signals their own effect again.
func (t *toolboxKey) release() {
	signal.Stop(t.closed)
	signal.Stop(t.broken)
}
