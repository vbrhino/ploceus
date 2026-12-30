package fetch

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

const token = "s3cret-token-of-shop"

// TestMain answers git as "ploceus credential" does, for the script that stands in for the program.
func TestMain(m *testing.M) {
	if os.Getenv("PLOCEUS_AS_CREDENTIAL") != "" {
		kubetest.EndsWithin(2 * time.Minute)
		if err := Credential(os.Stdout, os.Args[2], os.Args[3]); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// folders are those of a pod that is new, with a log of Kubernetes that is there.
func folders(t *testing.T) Folders {
	dir := t.TempDir()
	f := Folders{Git: dir + "/git", Source: dir + "/source", Credential: dir + "/credential", Log: dir + "/termination-log", slow: Pod.slow}
	for _, d := range []string{f.Git, f.Source, f.Credential} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, f.Log, "", 0o600)
	return f
}

func write(t *testing.T, file, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func read(file string) string {
	raw, _ := os.ReadFile(file)
	return string(raw)
}

// run is git in dir, with stdin, without any setting of this machine.
func run(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Stdin = strings.NewReader(stdin)
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, said.String())
	}
	return strings.TrimSpace(string(out))
}

// repository makes one with a commit per text on main, each in the file version; it gives its folder and the commits.
func repository(t *testing.T, texts ...string) (dir string, commits []string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "shop.git")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "", "init", "--quiet", "--initial-branch=main")
	run(t, dir, "", "config", "uploadpack.allowAnySHA1InWant", "true")
	for _, text := range texts {
		write(t, dir+"/version", text, 0o644)
		run(t, dir, "", "add", "-A")
		run(t, dir, "", "commit", "--quiet", "--message", text)
		commits = append(commits, run(t, dir, "", "rev-parse", "HEAD"))
	}
	return dir, commits
}

func files(t *testing.T) {
	was := protocols
	t.Cleanup(func() { protocols = was })
	protocols = []string{"https", "file"}
}

// web serves the repository over HTTP to git with the token. Any other visitor is sent to a page to log in.
func web(t *testing.T, repo string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(backend(t, repo))
	t.Cleanup(server.Close)
	return server
}

func backend(t *testing.T, repo string) http.Handler {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	served := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(repo), "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.UserAgent(), "git/") {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if _, given, _ := r.BasicAuth(); given != token {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		served.ServeHTTP(w, r)
	})
}

// program puts a script "ploceus" on the PATH that answers as this program does.
func program(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir+"/ploceus", "#!/bin/sh\nPLOCEUS_AS_CREDENTIAL=1 exec '"+self+"' \"$@\"\n", 0o700)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

// Catches: the newest commit in place of the one asked, a tag in place of the branch of its name, a branch that git
// allows refused, or a file of an earlier run that stays when the container starts again.
func TestFetchGetsTheRightCommit(t *testing.T) {
	files(t)
	repo, commits := repository(t, "one", "two")
	run(t, repo, "", "tag", "main", commits[0])
	run(t, repo, "", "branch", "bump/@types+node#12", commits[0])
	f := folders(t)
	for _, c := range []struct{ ref, want, text string }{{"main", commits[1], "two"}, {commits[0], commits[0], "one"}, {"bump/@types+node#12", commits[0], "one"}} {
		var out strings.Builder
		write(t, f.Source+"/tree/left-behind", "x", 0o644)
		err := f.Run(context.Background(), &out, Request{Name: "shop", Address: "file://" + repo, Ref: c.ref})
		if got := read(f.Source + "/commit"); err != nil || got != c.want+"\n" || read(f.Source+"/tree/version") != c.text || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: err %v, commit %q, file %q\n%s", c.ref, err, got, read(f.Source+"/tree/version"), out.String())
		}
		if _, err := os.Stat(f.Source + "/tree/left-behind"); err == nil {
			t.Errorf("%s: a file of an earlier run stayed", c.ref)
		}
	}
}

// Catches: a reason that sends the user the wrong way, one that Kubernetes doesn't get, or a commit number left behind
// after a fetch that failed.
func TestFetchSaysWhy(t *testing.T) {
	files(t)
	repo, commits := repository(t, "one")
	f := folders(t)
	for ref, want := range map[string]string{
		"gone":                  "branch gone doesn't exist",
		commits[0][:8]:          "branch " + commits[0][:8] + " doesn't exist; for a commit, use the whole commit number",
		strings.Repeat("0", 40): "commit not found, or the server doesn't give single commits",
	} {
		write(t, f.Source+"/commit", "of an earlier run", 0o644)
		err := f.Run(context.Background(), io.Discard, Request{Name: "shop", Address: "file://" + repo, Ref: ref})
		if err == nil || err.Error() != want || read(f.Log) != want {
			t.Errorf("%s: err %v, log %q", ref, err, read(f.Log))
		}
		if _, err := os.Stat(f.Source + "/commit"); err == nil {
			t.Errorf("%s: a commit number stayed", ref)
		}
	}
}

// Catches: a pod that is deleted and reads as a fetch that took too long.
func TestAStoppedFetchSaysSo(t *testing.T) {
	f := folders(t)
	ctx, stop := context.WithCancel(context.Background())
	stop()
	err := f.Run(ctx, io.Discard, Request{Name: "shop", Address: "https://git.example/team/shop", Ref: "main"})
	if errorText(err) != "stopped before the end" || read(f.Log) != "stopped before the end" {
		t.Errorf("err %v, log %q", err, read(f.Log))
	}
}

// tree stores a tree made by hand, so that it can hold what git itself would never add.
func tree(t *testing.T, repo string, entries ...[3]string) string {
	t.Helper()
	var raw strings.Builder
	for _, e := range entries { // mode, name, object
		raw.WriteString(e[0] + " " + e[1] + "\x00")
		for i := 0; i < len(e[2]); i += 2 {
			var b byte
			for _, c := range []byte(e[2][i : i+2]) {
				b = b<<4 | byte(strings.IndexByte("0123456789abcdef", c))
			}
			raw.WriteByte(b)
		}
	}
	return run(t, repo, raw.String(), "hash-object", "--literally", "-t", "tree", "-w", "--stdin")
}

// Catches: a repository that writes outside its folder.
func TestHostileTreesStayInside(t *testing.T) {
	files(t)
	repo, commits := repository(t, "one")
	blob := run(t, repo, "evil", "hash-object", "-w", "--stdin")
	outside := t.TempDir()
	link := run(t, repo, outside, "hash-object", "-w", "--stdin")
	inner := tree(t, repo, [3]string{"100644", "evil", blob})
	for name, c := range map[string]struct {
		root  string
		fails bool
	}{
		"dots":                {tree(t, repo, [3]string{"40000", "..", inner}), true},
		"the folder of git":   {tree(t, repo, [3]string{"40000", ".git", inner}), true},
		"a link and a folder": {tree(t, repo, [3]string{"120000", "a", link}, [3]string{"40000", "a", inner}), false},
	} {
		run(t, repo, "", "update-ref", "refs/heads/hostile", run(t, repo, "", "commit-tree", "-p", commits[0], "-m", "x", c.root))
		f := folders(t)
		err := f.Run(context.Background(), io.Discard, Request{Name: "shop", Address: "file://" + repo, Ref: "hostile"})
		if c.fails && err == nil {
			t.Errorf("%s: fetched", name)
		}
		for _, escaped := range []string{f.Source + "/evil", f.Source + "/tree/.git/evil", outside + "/evil"} {
			if _, err := os.Stat(escaped); err == nil {
				t.Errorf("%s: wrote %s", name, escaped)
			}
		}
	}
}

// Catches: something of the repository, or a setting of the machine, running in the container that has the key: a filter,
// a hook or the address of a submodule.
func TestNothingOfTheRepositoryRuns(t *testing.T) {
	files(t)
	repo, _ := repository(t, "one")
	dir := t.TempDir()
	ran := dir + "/ran"
	write(t, dir+"/hooks/post-checkout", "#!/bin/sh\ntouch "+ran+"\n", 0o700)
	write(t, dir+"/config", "[filter \"x\"]\n\tsmudge = touch "+ran+"; cat\n[core]\n\thooksPath = "+dir+"/hooks\n[submodule]\n\trecurse = true\n[protocol]\n\tallow = always\n", 0o600)
	t.Setenv("GIT_CONFIG_GLOBAL", dir+"/config")
	write(t, repo+"/.gitattributes", "* filter=x\n", 0o644)
	write(t, repo+"/.gitmodules", "[submodule \"lib\"]\n\tpath = lib\n\turl = ext::touch "+ran+"\n", 0o644)
	run(t, repo, "", "add", "-A")
	run(t, repo, "", "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",lib")
	run(t, repo, "", "commit", "--quiet", "--message", "x")
	f := folders(t)
	var out strings.Builder
	err := f.Run(context.Background(), &out, Request{Name: "shop", Address: "file://" + repo, Ref: "main"})
	inside, _ := os.ReadDir(f.Source + "/tree/lib")
	if err != nil || len(inside) > 0 || !strings.Contains(out.String(), `submodules are not fetched: "lib"`) {
		t.Errorf("err %v, in the submodule %v\n%s", err, inside, out.String())
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("something ran")
	}
}

// Catches: the token in the log, in a file that the next container gets, or in the arguments of git.
func TestTheTokenIsNowhere(t *testing.T) {
	repo, _ := repository(t, "one")
	server := web(t, repo)
	program(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir+"/git", "#!/bin/sh\necho \"$*\" >> '"+dir+"/calls'\nexec '"+git+"' \"$@\"\n", 0o700)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for _, c := range []struct{ token, want string }{
		{token + "\n", ""},
		{"another", "the key of shop doesn't open it; check the Secret that the catalog names"},
		{"", "it is private or gone; a private one needs an entry in ploceus-catalog with a credential"},
	} {
		f := folders(t)
		if c.token != "" {
			write(t, f.Credential+"/token", c.token, 0o400)
		}
		var out strings.Builder
		err := f.Run(context.Background(), &out, Request{Name: "shop", Address: server.URL + "/shop.git", Ref: "main", Insecure: true})
		if got := errorText(err); (c.want == "") != (err == nil) || !strings.Contains(got, c.want) {
			t.Errorf("%q: %v\n%s", c.token, err, out.String())
		}
		seen := map[string]string{"the output": out.String(), "the error": errorText(err), "the log of Kubernetes": read(f.Log), "the arguments of git": read(dir + "/calls")}
		for _, folder := range []string{f.Git, f.Source} {
			_ = filepath.WalkDir(folder, func(file string, _ os.DirEntry, _ error) error { seen[file] = read(file); return nil })
		}
		for where, text := range seen {
			if strings.Contains(text, token) {
				t.Errorf("%q: the token is in %s", c.token, where)
			}
		}
		if !strings.Contains(seen["the arguments of git"], "fetch --quiet") {
			t.Errorf("%q: the fake git was not asked: %s", c.token, seen["the arguments of git"])
		}
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Catches: a repository of an organisation, which has no key, sent to a Secret that no entry of its own names.
func TestWithoutAKeyWhatIsGoneMayBePrivate(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	program(t)
	address := server.URL + "/other.git"
	want := "there is no repository at " + address + ": it is private or gone; a private one needs an entry in ploceus-catalog with a credential"
	if err := folders(t).Run(context.Background(), io.Discard, Request{Name: "shop", Address: address, Ref: "main", Insecure: true}); errorText(err) != want {
		t.Error(err)
	}
}

// Catches: a right address called moved, because the server sends who isn't git to a page to log in, or a server that
// hides private repositories read as one that can't be reached.
func TestFetchReadsTheAnswerOfAServer(t *testing.T) {
	repo, _ := repository(t, "one")
	server := web(t, repo)
	program(t)
	f := folders(t)
	write(t, f.Credential+"/token", token, 0o400)
	for name, c := range map[string]struct{ address, ref, want string }{
		"no such branch":     {server.URL + "/shop.git", "gone", "branch gone doesn't exist"},
		"no such repository": {server.URL + "/other.git", "main", "there is no repository at " + server.URL + "/other.git, or the key of shop doesn't open it"},
	} {
		err := f.Run(context.Background(), io.Discard, Request{Name: "shop", Address: c.address, Ref: c.ref, Insecure: true})
		if errorText(err) != c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Catches: the token sent to where an address has moved to, or a move that reads as a wrong key.
func TestARedirectGetsNoToken(t *testing.T) {
	var asked atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked.Add(1); w.WriteHeader(http.StatusNotFound) }))
	defer elsewhere.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/new.git"+strings.TrimPrefix(r.URL.Path, "/shop.git")+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
	}))
	defer server.Close()
	program(t)
	f := folders(t)
	write(t, f.Credential+"/token", token, 0o400)
	err := f.Run(context.Background(), io.Discard, Request{Name: "shop", Address: server.URL + "/shop.git", Ref: "main", Insecure: true})
	if want := server.URL + "/shop.git moved to " + elsewhere.URL + "/new.git: correct its entry, or wait until its organisation is read again"; errorText(err) != want || asked.Load() != 0 {
		t.Errorf("err %v, the other server was asked %d times", err, asked.Load())
	}
}

// Catches: text of a request that becomes an option of git, or an address that reads a file or runs a program.
func TestARefIsNoOption(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/git", "#!/bin/sh\necho \"$*\" >> '"+dir+"/calls'\nexit 1\n", 0o700)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	good := Request{Name: "shop", Address: "https://git.example/team/shop", Ref: "main"}
	requests := []Request{}
	for _, ref := range []string{"", "-x", "--upload-pack=x", "a..b", "refs/../x", "a//b", "a.lock", "a b", strings.Repeat("a", 201)} {
		r := good
		r.Ref = ref
		requests = append(requests, r)
	}
	for _, address := range []string{"-x", "file:///etc", "ssh://git.example/shop", "ext::sh", "http://git.example/shop", "https://bea:secret@git.example/shop", "https://git.example/shop?x=1", "https:///shop"} {
		r := good
		r.Address = address
		requests = append(requests, r)
	}
	for _, r := range requests {
		err := folders(t).Run(context.Background(), io.Discard, r)
		if err == nil || strings.Contains(err.Error(), "secret@") {
			t.Errorf("%+v: %v", r, err)
		}
	}
	if calls := read(dir + "/calls"); calls != "" {
		t.Errorf("git was started: %s", calls)
	}
	// Catches: a check that refuses everything.
	if err := folders(t).Run(context.Background(), io.Discard, good); err == nil || !slices.Contains(strings.Fields(read(dir+"/calls")), "init") {
		t.Errorf("a good request: %v", err)
	}
}

// calls puts a git on the PATH that notes its arguments and then does what script says, or else is git.
func calls(t *testing.T, script string) (fetches func() int) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir+"/git", "#!/bin/sh\necho \"$*\" >> '"+dir+"/calls'\n"+script+"\nexec '"+git+"' \"$@\"\n", 0o700)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() int { return strings.Count(read(dir+"/calls"), "fetch --quiet") }
}

// onRetry is the log of a fetch, and does then at the first line that says it tries again.
type onRetry struct {
	strings.Builder
	then func()
}

func (o *onRetry) Write(p []byte) (int, error) {
	if o.then != nil && strings.Contains(string(p), "trying again") {
		o.then()
		o.then = nil
	}
	return o.Builder.Write(p)
}

// nobody is an address on which nothing listens.
func nobody(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return l.Addr().String()
}

// Catches: a deploy that fails because the Service of the Git server came a moment after the pod.
func TestFetchWaitsForAServer(t *testing.T) {
	repo, commits := repository(t, "one")
	server := httptest.NewUnstartedServer(backend(t, repo))
	t.Cleanup(server.Close)
	address := nobody(t)
	program(t)
	f := folders(t)
	f.waits = []time.Duration{time.Millisecond}
	write(t, f.Credential+"/token", token, 0o400)
	out := &onRetry{then: func() {
		l, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		_ = server.Listener.Close()
		server.Listener = l
		server.Start()
	}}
	err := f.Run(context.Background(), out, Request{Name: "shop", Address: "http://" + address + "/shop.git", Ref: "main", Insecure: true})
	if got := read(f.Source + "/commit"); err != nil || got != commits[0]+"\n" {
		t.Errorf("err %v, commit %q\n%s", err, got, out.String())
	}
}

// Catches: a fetch that tries for ever or too short, says nothing while it does, or ends with "see the log".
func TestFetchGivesUpOnAServerThatIsNotThere(t *testing.T) {
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}; !slices.Equal(Pod.waits, want) {
		t.Errorf("a pod waits %v", Pod.waits)
	}
	if Pod.slow != 5*time.Second {
		t.Errorf("a try in a pod is slow after %v", Pod.slow)
	}
	fetches := calls(t, "")
	f := folders(t)
	f.waits = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond}
	address := "http://" + nobody(t) + "/shop.git"
	var out strings.Builder
	err := f.Run(context.Background(), &out, Request{Name: "shop", Address: address, Ref: "main", Insecure: true})
	want := "can't reach " + address + ": the Git server doesn't answer; check the address in the catalog, and whether pods in ploceus-builds may reach it"
	if errorText(err) != want || read(f.Log) != want || fetches() != 5 {
		t.Errorf("%d tries, err %v, log %q", fetches(), err, read(f.Log))
	}
	var lines []string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "no connection yet") {
			lines = append(lines, strings.TrimPrefix(line, "no connection yet; trying again in "))
		}
	}
	if !slices.Equal(lines, []string{"0.01 s", "0.02 s", "0.04 s", "0.08 s"}) {
		t.Errorf("waits in the log: %q\n%s", lines, out.String())
	}
}

// Catches: a wrong key sent again, or an answer that comes late because a mistake in the catalog is tried again.
func TestFetchAsksOnceForAnAnswer(t *testing.T) {
	repo, _ := repository(t, "one")
	server := web(t, repo)
	program(t)
	for name, c := range map[string]struct{ token, ref, says string }{
		"a refused key":       {"another", "main", ""},
		"a missing branch":    {token, "gone", ""},
		"an unknown host":     {token, "main", "fatal: unable to access 'x': Could not resolve host: git.example"},
		"a time-out":          {token, "main", "fatal: unable to access 'x': Failed to connect to git.example port 443 after 75000 ms: Timeout was reached"},
		"words of the server": {token, "main", "remote: Connection refused\nfatal: unable to access 'x': The requested URL returned error: 403"},
	} {
		t.Run(name, func(t *testing.T) {
			script := ""
			if c.says != "" {
				script = "case \"$*\" in *'fetch --quiet'*) printf '%b\\n' \"" + c.says + "\" >&2; exit 128;; esac"
			}
			fetches := calls(t, script)
			f := folders(t)
			f.waits = []time.Duration{time.Millisecond}
			write(t, f.Credential+"/token", c.token, 0o400)
			var out strings.Builder
			err := f.Run(context.Background(), &out, Request{Name: "shop", Address: server.URL + "/shop.git", Ref: c.ref, Insecure: true})
			if err == nil || fetches() != 1 {
				t.Errorf("%d tries, err %v\n%s", fetches(), err, out.String())
			}
		})
	}
}

// Catches: a pod that is deleted and stays until the wait is over.
func TestAFetchStopsWhileItWaits(t *testing.T) {
	f := folders(t)
	f.waits = []time.Duration{time.Minute}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	began := time.Now()
	err := f.Run(ctx, &onRetry{then: stop}, Request{Name: "shop", Address: "http://" + nobody(t) + "/shop.git", Ref: "main", Insecure: true})
	if errorText(err) != "stopped before the end" || read(f.Log) != "stopped before the end" || time.Since(began) > 30*time.Second {
		t.Errorf("after %v: err %v, log %q", time.Since(began), err, read(f.Log))
	}
}

// Catches: an address whose packets are dropped, tried again and again for minutes because git words it as a refusal.
func TestFetchDoesNotRepeatASlowTry(t *testing.T) {
	said := "fatal: unable to access 'x': Failed to connect to git.example port 443 after 7156 ms: Could not connect to server"
	fetches := calls(t, "case \"$*\" in *'fetch --quiet'*) sleep 1; echo \""+said+"\" >&2; exit 128;; esac")
	f := folders(t)
	f.waits = []time.Duration{time.Millisecond}
	f.slow = 500 * time.Millisecond
	err := f.Run(context.Background(), io.Discard, Request{Name: "shop", Address: "https://git.example/team/shop", Ref: "main"})
	want := "can't reach https://git.example/team/shop: the Git server doesn't answer; check the address in the catalog, and whether pods in ploceus-builds may reach it"
	if errorText(err) != want || fetches() != 1 {
		t.Errorf("%d tries, err %v", fetches(), err)
	}
}

// Catches: a branch of three letters read as a commit number cut short, a commit number of the longer kind read as a
// branch, a name that is none, an address that is not one address.
func TestARequestIsReadRight(t *testing.T) {
	files(t)
	repo, _ := repository(t, "one")
	f := folders(t)
	for ref, want := range map[string]string{
		"abc":                   "branch abc doesn't exist",
		strings.Repeat("0", 64): "commit not found, or the server doesn't give single commits",
	} {
		if err := f.Run(context.Background(), io.Discard, Request{Name: "shop", Address: "file://" + repo, Ref: ref}); errorText(err) != want {
			t.Errorf("%s: %v", ref, err)
		}
	}
	if err := f.Run(context.Background(), io.Discard, Request{Name: "Shop/x", Address: "file://" + repo, Ref: "main"}); errorText(err) != "that is no name of a repository" {
		t.Errorf("a name that is none: %v", err)
	}
	for _, address := range []string{"https://-shop.example/x", "https://shop.example/a\u0080b", "https://shop.example/a b"} {
		if err := CheckAddress(address, true); err == nil {
			t.Errorf("%q: nothing against it", address)
		}
	}
	if err := CheckAddress("https://shop.example/x", false); err != nil {
		t.Errorf("a right address: %v", err)
	}
}

// Catches: a guard of the command of git that goes away quietly: the whole history, a tag, a hook, a submodule, a
// repository of the wrong shape, an address that reads as an option, a helper of the machine, another protocol, or a
// server that stalls.
func TestGitIsAskedWithItsGuards(t *testing.T) {
	files(t)
	repo, _ := repository(t, "one")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir+"/git", "#!/bin/sh\necho \"$*\" >> '"+dir+"/calls'\nexec '"+git+"' \"$@\"\n", 0o700)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := folders(t).Run(context.Background(), io.Discard, Request{Name: "shop", Address: "file://" + repo, Ref: "main"}); err != nil {
		t.Fatal(err)
	}
	asked := read(dir + "/calls")
	for _, want := range []string{"--template=", "--depth 1", "--no-tags", "--no-recurse-submodules", "core.hooksPath=/dev/null", "FETCH_HEAD^{commit}", "--verify", "--force", "-- file://" + repo, "-- .",
		"credential.helper= -c", "protocol.allow=never", "http.lowSpeedLimit=1000", "http.lowSpeedTime=60", "ls-tree -r -z --full-tree "} {
		if !strings.Contains(asked, want) {
			t.Errorf("git was never asked %q:\n%s", want, asked)
		}
	}
}

// Catches: a setting of the machine or of the pod that reaches git: a global configuration, a system one, a question
// git would ask on the terminal.
func TestGitReadsNoSettingOfTheMachine(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/git", "#!/bin/sh\nenv | grep -E '^(GIT_|HOME=)' >> '"+dir+"/env'\nexit 1\n", 0o700)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("GIT_CONFIG_GLOBAL", dir+"/hostile")
	t.Setenv("GIT_SSH_COMMAND", "hostile") // one that the code doesn't set over
	if err := folders(t).Run(context.Background(), io.Discard, Request{Name: "shop", Address: "https://git.example/team/shop", Ref: "main"}); err == nil {
		t.Fatal("nothing against a git that fails")
	}
	env := read(dir + "/env")
	for _, want := range []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "HOME=/tmp"} {
		if !strings.Contains(env, want) {
			t.Errorf("git was started without %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "hostile") {
		t.Errorf("the setting of the machine came through:\n%s", env)
	}
}

// Catches: a key of more than one line, a key given when git asked something else, a key of nothing, a line ending
// left in the key.
func TestTheCredentialHelperAnswersGit(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/token", "s3cret\r\n", 0o600)
	var out strings.Builder
	if err := Credential(&out, dir, "get"); err != nil || out.String() != "username=x-access-token\npassword=s3cret\n" {
		t.Errorf("err %v, answer %q", err, out.String())
	}
	write(t, dir+"/username", "bot\n", 0o600)
	out.Reset()
	if err := Credential(&out, dir, "get"); err != nil || out.String() != "username=bot\npassword=s3cret\n" {
		t.Errorf("with a name: err %v, answer %q", err, out.String())
	}
	write(t, dir+"/token", "one\ntwo\n", 0o600)
	out.Reset()
	if err := Credential(&out, dir, "get"); err == nil || out.Len() > 0 {
		t.Errorf("a key of two lines: err %v, answer %q", err, out.String())
	}
	for _, action := range []string{"store", "erase"} {
		out.Reset()
		if err := Credential(&out, dir, action); err != nil || out.Len() > 0 {
			t.Errorf("%s: err %v, answer %q", action, err, out.String())
		}
	}
	out.Reset()
	if err := Credential(&out, t.TempDir(), "get"); err != nil || out.Len() > 0 {
		t.Errorf("without a key: err %v, answer %q", err, out.String())
	}
}
