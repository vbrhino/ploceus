package laptop

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// playForLogin is kubectl and the browser of the tests of signing in: a port-forward leads to the server of the test.
func playForLogin() {
	dir := os.Getenv("PLOCEUS_HOME")
	note := func(name, line string) {
		f, err := os.OpenFile(filepath.Join(os.Getenv("FAKE_DIR"), name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			panic(err)
		}
		fmt.Fprintln(f, line)
		_ = f.Close()
	}
	switch filepath.Base(os.Args[0]) {
	case "open", "xdg-open":
		note("opened", os.Args[1])
		os.Exit(0)
	case "helm", "docker":
		os.Exit(1)
	case "kubectl":
	default:
		if len(os.Args) > 1 && os.Args[1] == "credentials" {
			exit(Credentials(os.Stdout, time.Now))
		}
		if len(os.Args) > 1 && os.Args[1] == "logout" {
			exit(Logout(os.Stdout))
		}
		return
	}
	args := strings.Join(os.Args[1:], " ")
	note("calls", args+" KUBECONFIG="+strings.TrimPrefix(os.Getenv("KUBECONFIG"), dir+"/"))
	switch {
	case strings.Contains(args, "jsonpath={.clusters[0].cluster.server}"):
		// Of a file that names one, that; else that of the machine of the test.
		var file struct {
			Clusters []struct{ Cluster struct{ Server string } }
		}
		raw, _ := os.ReadFile(os.Getenv("KUBECONFIG"))
		if json.Unmarshal(raw, &file) != nil || len(file.Clusters) != 1 {
			fmt.Print("https://127.0.0.1:1")
		} else {
			fmt.Print(file.Clusters[0].Cluster.Server)
		}
	case strings.Contains(args, "get -o json configmap ploceus-login"):
		settings, err := os.ReadFile(filepath.Join(os.Getenv("FAKE_DIR"), "settings"))
		if err != nil {
			settings = []byte(`{"data":{"login.yaml":"address: http://127.0.0.1:18091"}}`)
		}
		fmt.Print(string(settings))
	case strings.Contains(args, "config view --raw --minify --flatten -o json"):
		raw, err := os.ReadFile(os.Getenv("KUBECONFIG"))
		if err != nil {
			os.Exit(1)
		}
		fmt.Print(string(raw))
	case strings.Contains(args, "config view --raw --minify -o json"):
		fmt.Print(`{"clusters":[{"cluster":{"server":"https://127.0.0.1:1","certificate-authority-data":"Q0E="}}]}`)
	case strings.Contains(args, "port-forward --address 127.0.0.1 pod/server-0 "):
		if why, err := os.ReadFile(filepath.Join(os.Getenv("FAKE_DIR"), "no-forward")); err == nil {
			fmt.Fprintln(os.Stderr, string(why))
			os.Exit(1)
		}
		port := strings.TrimSuffix(os.Args[len(os.Args)-1], ":8080")
		l, err := net.Listen("tcp", "127.0.0.1:"+port)
		if err != nil {
			fmt.Fprintln(os.Stderr, "unable to listen:", err)
			os.Exit(1)
		}
		to, err := url.Parse(os.Getenv("FAKE_SERVER"))
		if err != nil {
			panic(err)
		}
		fmt.Printf("Forwarding from %s -> 8080\n", l.Addr())
		fmt.Fprintln(os.Stderr, http.Serve(l, httputil.NewSingleHostReverseProxy(to)))
	default:
		fmt.Fprintln(os.Stderr, "not expected:", args)
		os.Exit(1)
	}
	os.Exit(0)
}

// theCluster is not the one that the fake kubectl names, so a kubeconfig says where it got it from.
const theCluster = "https://127.0.0.1:2"

// here is the cluster of a sign-in that keep wrote.
var here = kube.Endpoint{Server: theCluster, Authority: []byte("CA")}

// stubServer is what the command line asks of the server.
type stubServer struct {
	mu        sync.Mutex
	challenge string // of the sign-in that waits
	asked     []string
	keys      int
	status    map[string]int // by path: answer this instead
	left      []string
	redirect  string        // send every question there
	hold      chan struct{} // a question for a key waits for this
	holdCode  chan struct{} // the trade of a code waits for this
	holdEnd   chan struct{} // the end of a session waits for this
	held      chan struct{}
	busy      int    // so many questions are answered with 429 first
	me        string // what it says of who asks
	cluster   string // of a sign-in, when not the usual one
	echo      bool   // refuse with what was sent
	hosts     []string
	during    func() // while it is asked who asks
	bare      bool   // a sign-in without the authority
	authority string // of a sign-in, when not the usual one
	name      string // of a sign-in, when not the usual one
	scheme    string // of a sign-in, when not the usual one: what the server shows before its hosts
	port      string // of a sign-in, when not the usual one: what the server shows after its hosts
}

func (s *stubServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if r.URL.Path == "/" { // the page itself, which is looked for before a sign-in
		status := s.status["/"]
		s.mu.Unlock()
		if status != 0 {
			http.Error(w, "404 page not found", status)
		}
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/")
	s.asked = append(s.asked, strings.TrimSpace(path+" "+r.Header.Get("Authorization")))
	status, hold, redirect := s.status[path], s.hold, s.redirect
	s.hosts = append(s.hosts, r.Host)
	if s.echo {
		body, _ := io.ReadAll(r.Body)
		s.mu.Unlock()
		http.Error(w, "you sent "+r.Header.Get("Authorization")+" "+string(body), http.StatusForbidden)
		return
	}
	if s.busy > 0 {
		s.busy, status = s.busy-1, http.StatusTooManyRequests
	}
	s.mu.Unlock()
	want := http.MethodPost
	if path == "me" {
		want = http.MethodGet // a POST there picks a team
	}
	if r.Method != want || r.Header.Get("X-Ploceus") != "1" {
		http.Error(w, "missing header", http.StatusForbidden)
		return
	}
	if redirect != "" {
		http.Redirect(w, r, redirect, http.StatusTemporaryRedirect)
		return
	}
	if status != 0 {
		http.Error(w, "MARK said no", status)
		return
	}
	var in struct{ Code, Secret string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch path {
	case "me":
		if s.during != nil {
			s.during()
		}
		fmt.Fprint(w, s.me)
	case "terminal/session":
		if hold := s.holdCode; hold != nil {
			s.mu.Unlock()
			s.held <- struct{}{}
			<-hold
			s.mu.Lock()
		}
		if in.Code != "good" || people.Challenge(in.Secret) != s.challenge {
			http.Error(w, "this code is no longer good", http.StatusForbidden)
			return
		}
		cluster := cmp.Or(s.cluster, theCluster)
		if cluster == "-" {
			cluster = ""
		}
		authority := cmp.Or(s.authority, "CA")
		if s.bare {
			authority = ""
		}
		// A server of before tells no scheme nor port, so it says nothing where the fields are empty.
		extra := ""
		if s.scheme != "" {
			extra += fmt.Sprintf(`,"scheme":%q`, s.scheme)
		}
		if s.port != "" {
			extra += fmt.Sprintf(`,"port":%q`, s.port)
		}
		fmt.Fprintf(w, `{"session":"SESSION-MARK","login":%q,"seconds":43200,"cluster":%q,"authority":%q%s}`, cmp.Or(s.name, "bea"), cluster, authority, extra)
	case "key":
		s.keys++
		if hold != nil {
			s.mu.Unlock()
			s.held <- struct{}{}
			<-hold
			s.mu.Lock()
		}
		fmt.Fprintf(w, `{"key":"KEY-%d","seconds":3600}`, s.keys)
	case "signout":
		if hold := s.holdEnd; hold != nil {
			s.mu.Unlock()
			s.held <- struct{}{}
			<-hold
			s.mu.Lock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"left": s.left})
	}
}

func (s *stubServer) got() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.asked, ",")
}

// set changes the server while it can be asked.
func (s *stubServer) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// lines is output that is read while it is written.
type lines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// loginWorld is a machine with the key of a cluster admin, a server, and every other program faked. It gives the server, the folder
// of the state and what was noted there of a kind.
func loginWorld(t *testing.T) (*stubServer, string, func(string) string) {
	t.Helper()
	server := &stubServer{status: map[string]int{}}
	web := httptest.NewServer(server)
	t.Cleanup(web.Close)
	bin, dir := t.TempDir(), t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kubectl", "helm", "docker", "open", "xdg-open"} {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "admin.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("FAKE_DIR", bin)
	t.Setenv("FAKE_SERVER", web.URL)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_EXEC_INFO", "") // back after the test, and gone during it
	if err := os.Unsetenv("KUBERNETES_EXEC_INFO"); err != nil {
		t.Fatal(err)
	}
	return server, dir, func(name string) string {
		raw, _ := os.ReadFile(filepath.Join(bin, name))
		return string(raw)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// keep writes a sign-in as `ploceus login` leaves it.
func keep(t *testing.T, dir string, s signedIn) {
	t.Helper()
	s.Cluster, s.Authority = cmp.Or(s.Cluster, theCluster), cmp.Or(s.Authority, "CA")
	if err := writeLogin(dir, s); err != nil {
		t.Fatal(err)
	}
	if _, err := writeKubeconfig(dir, s); err != nil {
		t.Fatal(err)
	}
}

func kept(t *testing.T, dir string) signedIn {
	t.Helper()
	s, err := readLogin(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// waiting starts `ploceus login` and gives the address that it prints, its listener and how it ends.
type waiting struct {
	out      *lines
	page     *url.URL
	listener string
	code     string // the one that is shown
	ended    chan error
}

func login(t *testing.T, server *stubServer, addr string, noBrowser bool) waiting {
	t.Helper()
	return loginAt(t, server, "", addr, noBrowser)
}

func loginAt(t *testing.T, server *stubServer, address, addr string, noBrowser bool) waiting {
	t.Helper()
	w := waiting{out: &lines{}, ended: make(chan error, 1)}
	go func() { w.ended <- Login(w.out, address, addr, noBrowser, time.Now) }()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		said := w.out.String()
		if i := strings.Index(said, "http"); i >= 0 && strings.Contains(said[i:], "\n") {
			page, err := url.Parse(strings.Fields(said[i:])[0])
			if err != nil {
				t.Fatal(err)
			}
			parts := strings.Split(page.Fragment, "/") // "", terminal, challenge, port, machine
			if len(parts) != 5 || parts[1] != "terminal" {
				t.Fatal(page)
			}
			w.page, w.listener = page, "127.0.0.1:"+parts[3]
			server.mu.Lock()
			server.challenge = parts[2]
			server.mu.Unlock()
			w.code = parts[2][:4] + "-" + parts[2][4:8]
			return w
		}
		select {
		case err := <-w.ended:
			t.Fatal("ended without an address: ", err, said)
		default:
		}
		if time.Now().After(end) {
			t.Fatal("no address: " + said)
		}
	}
}

// visit is the browser at the listener.
func visit(t *testing.T, to, host string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest("GET", to, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(body)
}

func ends(t *testing.T, w waiting) error {
	t.Helper()
	select {
	case err := <-w.ended:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("goes on: " + w.out.String())
		return nil
	}
}

// Catches: a page elsewhere that ends or takes the sign-in, a refused code that ends the wait, another short code than
// that of the challenge, a kubeconfig that holds a secret or runs another command, and a port-forward that asks for a
// key with the kubeconfig that asks this program.
func TestTheTerminalWaitsForItsOwnCode(t *testing.T) {
	server, dir, noted := loginWorld(t)
	addr := freeAddr(t)
	w := login(t, server, addr, false)
	if w.page.Host != addr || !strings.Contains(w.out.String(), "Type this code in the browser: "+w.code+"\n") {
		t.Error(w.out.String())
	}
	for name, c := range map[string]struct{ url, host string }{
		"another host": {"http://" + w.listener + "/?code=good", "evil.test"},
		"another path": {"http://" + w.listener + "/x?code=good", ""},
		"no code":      {"http://" + w.listener + "/", ""},
	} {
		if res, body := visit(t, c.url, c.host); res.StatusCode != 404 {
			t.Error(name, res.StatusCode, body)
		}
	}
	if res, err := http.Post("http://"+w.listener+"/?code=good", "text/plain", nil); err != nil || res.StatusCode != 404 {
		t.Error("another method", err)
	} else {
		_ = res.Body.Close()
	}
	if res, body := visit(t, "http://"+w.listener+"/?code=theirs", ""); res.StatusCode != 403 || !strings.Contains(body, "no longer good") {
		t.Error("another code", res.StatusCode, body)
	}
	res, body := visit(t, "http://"+w.listener+"/?code=good", "")
	if res.StatusCode != 200 || body != "Signed in as bea. Go back to your terminal.\n" {
		t.Fatal(res.StatusCode, body)
	}
	if h := res.Header; h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Error(h)
	}
	if err := ends(t, w); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, loginKubeconfig)
	if said := w.out.String(); !strings.Contains(said, "signed in as bea until ") || !strings.HasSuffix(said, "export KUBECONFIG="+config+"\n") {
		t.Error(said)
	}
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var k struct {
		Users []struct {
			User struct {
				Token string
				Exec  struct {
					APIVersion, Command, InteractiveMode string
					Args                                 []string
					Env                                  []struct{ Name, Value string }
					ProvideClusterInfo                   bool
				}
			}
		}
		Clusters []struct{ Cluster map[string]string }
	}
	if err := json.Unmarshal(raw, &k); err != nil || len(k.Users) != 1 || len(k.Clusters) != 1 {
		t.Fatal(err, string(raw))
	}
	self, _ := os.Executable()
	run := k.Users[0].User.Exec
	if run.APIVersion != "client.authentication.k8s.io/v1" || run.Command != self || fmt.Sprint(run.Args, run.Env) != "[credentials] [{PLOCEUS_HOME "+dir+"}]" ||
		run.InteractiveMode != "Never" || !run.ProvideClusterInfo || k.Users[0].User.Token != "" || k.Clusters[0].Cluster["certificate-authority-data"] != "Q0E=" || k.Clusters[0].Cluster["server"] != theCluster || strings.Contains(string(raw), "MARK") {
		t.Error(string(raw))
	}
	if s := kept(t, dir); s.Session != "SESSION-MARK" || s.Key != "KEY-1" || s.Renew.Sub(s.Asked) != 55*time.Minute || strings.Contains(w.out.String(), "MARK") {
		t.Errorf("%+v %s", s, w.out.String())
	}
	if calls := noted("calls"); strings.Contains(calls, loginKubeconfig) || !strings.Contains(calls, "-n ploceus-system port-forward --address 127.0.0.1 pod/server-0 ") {
		t.Error(calls)
	}
	if opened := noted("opened"); opened != w.page.String()+"\n" {
		t.Error("opened", opened)
	}

	// A session that still works gives a new key, without a browser.
	out := &lines{}
	if err := Login(out, "", addr, true, time.Now); err != nil || !strings.Contains(out.String(), "signed in as bea until ") || kept(t, dir).Key != "KEY-2" {
		t.Error(err, out.String())
	}
	// Not one that the server can't be asked about: that is no reason to sign in again.
	server.status["key"] = 503
	if err := Login(out, "", addr, true, time.Now); err == nil || err.Error() != "MARK said no" || kept(t, dir).Session != "SESSION-MARK" {
		t.Error(err, out.String())
	}
}

// Catches: a line to paste that the shell splits, or runs a part of.
func TestTheExportLineIsQuoted(t *testing.T) {
	_, dir, _ := loginWorld(t)
	odd := filepath.Join(dir, "my state's")
	if err := os.Mkdir(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(odd, "admin.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_HOME", odd)
	keep(t, odd, signedIn{Session: "s", Login: "bea", Until: time.Now().Add(time.Hour)})
	out := &lines{}
	want := "export KUBECONFIG='" + dir + `/my state'\''s/login_key.yaml'` + "\n"
	if err := Login(out, "", freeAddr(t), true, time.Now); err != nil || !strings.HasSuffix(out.String(), want) {
		t.Error(err, out.String())
	}
}

// Catches: a secret or a code sent to whoever listens on the port of the page, and a browser opened against the flag.
func TestATakenPortGetsNoSecret(t *testing.T) {
	server, _, noted := loginWorld(t)
	var heard []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { heard = append(heard, r.URL.Path) }))
	t.Cleanup(other.Close)
	addr := other.Listener.Addr().String()
	w := login(t, server, addr, true)
	if w.page.Host != addr || !strings.Contains(w.out.String(), addr+" is taken: the page there has to be the one of ploceus ui --cluster\n") {
		t.Error(w.out.String())
	}
	if res, body := visit(t, "http://"+w.listener+"/?code=good", ""); res.StatusCode != 200 {
		t.Fatal(body)
	}
	if err := ends(t, w); err != nil || len(heard) != 0 || noted("opened") != "" {
		t.Error(err, heard, noted("opened"))
	}
}

// Catches: a key per kubectl, or a key that is dead by another clock: used before it was asked for, or to its end.
func TestAKeyIsRenewed(t *testing.T) {
	server, dir, noted := loginWorld(t)
	asked := time.Date(2030, 5, 6, 7, 0, 0, 0, time.UTC)
	s := signedIn{Session: "s", Login: "bea", Until: asked.Add(12 * time.Hour), Key: "OLD", Asked: asked, Renew: asked.Add(55 * time.Minute)}
	for _, c := range []struct {
		name string
		at   time.Duration
		want string
	}{
		{"within", 54 * time.Minute, "OLD"},
		{"at the start", 0, "OLD"},
		{"before it was asked", -time.Second, "KEY-1"},
		{"at the end", 55 * time.Minute, "KEY-2"},
	} {
		keep(t, dir, s)
		var out bytes.Buffer
		now := asked.Add(c.at)
		if err := Credentials(&out, func() time.Time { return now }); err != nil {
			t.Fatal(c.name, err)
		}
		renew := s.Renew
		if c.want != "OLD" {
			renew = now.Add(55 * time.Minute)
		}
		want := `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"expirationTimestamp":"` + renew.Format(time.RFC3339) + `","token":"` + c.want + `"}}` + "\n"
		if out.String() != want || kept(t, dir).Key != c.want {
			t.Errorf("%s: %s", c.name, out.String())
		}
	}
	if got := server.got(); got != "key Bearer s,key Bearer s" || strings.Count(noted("calls"), "port-forward") != 2 {
		t.Error(got, noted("calls"))
	}
}

// Catches: a key per process, for kubectl starts many at once.
func TestOneOfManyAsks(t *testing.T) {
	server, dir, _ := loginWorld(t)
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour)})
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var all sync.WaitGroup
	got := make(chan string, 5)
	for range 5 {
		all.Go(func() {
			out, err := exec.Command(self, "credentials").CombinedOutput()
			if err != nil {
				t.Error(err, string(out))
			}
			got <- string(out)
		})
	}
	all.Wait()
	close(got)
	for out := range got {
		if !strings.Contains(out, `"token":"KEY-1"`) {
			t.Error(out)
		}
	}
	if asked := server.got(); asked != "key Bearer s" {
		t.Error(asked)
	}
}

// Catches: a session that is over and stays, a sign-in that goes with a server that fails, a call to the cluster for
// who isn't signed in, and words on stdout, which kubectl reads.
func TestCredentialsWithoutASession(t *testing.T) {
	server, dir, noted := loginWorld(t)
	var out bytes.Buffer
	says := func(want string) {
		t.Helper()
		if err := Credentials(&out, time.Now); err == nil || err.Error() != want || out.Len() != 0 {
			t.Error(err, out.String())
		}
	}
	says("not signed in: run ploceus login")
	if calls := noted("calls"); calls != "" {
		t.Error(calls)
	}
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour)})
	server.status["key"] = 503
	says("MARK said no")
	if kept(t, dir).Session != "s" {
		t.Error("the sign-in went")
	}
	server.status["key"] = 200 // an answer that is none, with what may be a secret in it
	says("the answer of the server can't be read")
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		elsewhere = append(elsewhere, r.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)
	delete(server.status, "key")
	server.redirect = other.URL
	if err := Credentials(&out, time.Now); err == nil || len(elsewhere) != 0 || out.Len() != 0 {
		t.Error("a session follows a redirect", err, elsewhere)
	}
	server.redirect = ""
	// A server that can't be reached says why, and is no reason to sign in again.
	forward := filepath.Join(os.Getenv("FAKE_DIR"), "no-forward")
	if err := os.WriteFile(forward, []byte("error: something first\nMARK is down\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	says("can't reach the server: MARK is down")
	login := &lines{}
	if err := Login(login, "", freeAddr(t), true, time.Now); err == nil || err.Error() != "can't reach the server: MARK is down" || login.String() != "" {
		t.Error("login", err, login.String())
	}
	if err := os.Remove(forward); err != nil {
		t.Fatal(err)
	}
	server.status["key"] = 401
	says("your session is over: run ploceus login")
	if _, err := os.Stat(filepath.Join(dir, loginFile)); !os.IsNotExist(err) {
		t.Error("the sign-in stays", err)
	}
	// The key of the cluster admin no longer counts.
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour)})
	if err := os.WriteFile(filepath.Join(os.Getenv("FAKE_DIR"), "no-forward"), []byte("error: You must be logged in to the server (Unauthorized)"), 0o600); err != nil {
		t.Fatal(err)
	}
	says("the cluster no longer knows the key in admin.yaml; sign in at the address of the server: ploceus login http://ui.ploceus.localhost:18088")
}

// Catches: a session that stays or comes back after a logout without a network, a kubeconfig that goes with it, a
// refusal of the server that reads as a lost network, a key that isn't ended without a word, and a failure for who is
// signed out already.
func TestLogoutWithoutANetwork(t *testing.T) {
	server, dir, _ := loginWorld(t)
	until := time.Date(2030, 5, 6, 7, 8, 0, 0, time.Local)
	in := func() {
		keep(t, dir, signedIn{Session: "s", Until: until})
	}
	if err := os.WriteFile(filepath.Join(dir, loginKubeconfig), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	logout := func(want, said string) {
		t.Helper()
		var out bytes.Buffer
		err := Logout(&out)
		if got := fmt.Sprint(err); !strings.HasPrefix(got, want) || out.String() != said {
			t.Errorf("%q %q", got, out.String())
		}
		for name, there := range map[string]bool{loginFile: false, loginKubeconfig: true} {
			if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != there {
				t.Error(name, err)
			}
		}
	}
	logout("<nil>", "not signed in\n")
	t.Setenv("PLOCEUS_HOME", filepath.Join(dir, "never-made"))
	var out bytes.Buffer
	if err := Logout(&out); err != nil || out.String() != "not signed in\n" {
		t.Error("without a folder", err, out.String())
	}
	t.Setenv("PLOCEUS_HOME", dir)
	in()
	blocked := filepath.Join(os.Getenv("FAKE_DIR"), "no-forward")
	if err := os.WriteFile(blocked, []byte("no route to host"), 0o600); err != nil {
		t.Fatal(err)
	}
	logout("signed out here; the server couldn't be reached, so the session ends there by itself at 6 May 07:08 (can't reach the server: no route to host)", "")
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	in()
	server.status["signout"] = 503
	logout(`signed out here; the server said "MARK said no", so the session ends there by itself at 6 May 07:08`, "")
	in()
	server.status["signout"] = 401
	logout("<nil>", "signed out\n")
	in()
	delete(server.status, "signout")
	logout("<nil>", "signed out\n")
	in()
	server.left = []string{"Your key works on"}
	logout("signed out, but your key for Kubernetes isn't ended", "Your key works on\n")
	if got := server.got(); !strings.HasSuffix(got, "signout Bearer s") {
		t.Error(got)
	}
}

// Catches: a renewal that writes the session back after a logout that came while it asked, and a question for a key or
// for the end of the session that is asked without the lock.
func TestALogoutDuringARenewal(t *testing.T) {
	server, dir, _ := loginWorld(t)
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour)})
	server.hold, server.holdEnd, server.held = make(chan struct{}), make(chan struct{}), make(chan struct{})
	lockedByAnother := func(during string) {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(dir, "login.lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Error("not locked during", during, err)
		}
	}
	renewed, out := make(chan error, 1), make(chan error, 1)
	go func() { renewed <- Credentials(io.Discard, time.Now) }()
	<-server.held
	lockedByAnother("the question for a key")
	go func() { out <- Logout(io.Discard) }()
	close(server.hold)
	if err := <-renewed; err != nil {
		t.Error(err)
	}
	<-server.held
	lockedByAnother("the logout")
	if _, err := readLogin(dir); !errors.Is(err, errNotSignedIn) {
		t.Error("the sign-in counts while the server is asked", err)
	}
	close(server.holdEnd)
	if err := <-out; err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, loginFile)); !os.IsNotExist(err) {
		t.Error("the sign-in is back", err)
	}
}

// Catches: a logout that gives up before the server answers, or that the cluster didn't answer, and leaves a key good
// without saying how to end it, and one that prints the session.
func TestALogoutWithoutAnAnswerSaysHowToEndTheKey(t *testing.T) {
	server, dir, _ := loginWorld(t)
	person := strings.Repeat("ab", 10)
	renew := time.Now().Add(time.Hour)
	says := func(wait time.Duration, begin string) {
		t.Helper()
		keep(t, dir, signedIn{Session: person + ".SECRET-MARK", Until: renew, Renew: renew})
		want := "it can work until " + clock(renew.Add(keyMargin)) + ", and an admin can end it: kubectl -n ploceus-people delete serviceaccount person-" + person
		got := fmt.Sprint(logout(io.Discard, wait))
		if !strings.HasPrefix(got, "signed out here; "+begin) || !strings.Contains(got, want) || strings.Contains(got, "SECRET-MARK") {
			t.Error(got)
		}
		if _, err := os.Stat(filepath.Join(dir, loginFile)); !os.IsNotExist(err) {
			t.Error("the sign-in stays", err)
		}
	}
	server.status["signout"] = http.StatusGatewayTimeout
	says(keyWait, "the server didn't answer in time")
	delete(server.status, "signout")
	server.holdEnd, server.held = make(chan struct{}), make(chan struct{}, 1)
	says(3*time.Second, "the server didn't answer in time") // enough to get to the server
	select {
	case <-server.held:
	default:
		t.Error("the server wasn't asked")
	}
	close(server.holdEnd)
	if err := os.WriteFile(filepath.Join(os.Getenv("FAKE_DIR"), "no-forward"), []byte("no route to host"), 0o600); err != nil {
		t.Fatal(err)
	}
	says(keyWait, "the server couldn't be reached")
}

// Catches: a logout whose time was up told as a server that couldn't be reached, because the forward broke first.
func TestWhatBreaksWhenTheTimeIsUpIsNoAnswerInTime(t *testing.T) {
	s := signedIn{Until: time.Now().Add(time.Hour)}
	over, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for want, ctx := range map[string]context.Context{"didn't answer in time": over, "couldn't be reached": t.Context()} {
		if got := fmt.Sprint(serverSaid(io.Discard, s, "x", nil, late(ctx, io.EOF))); !strings.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	if err := late(over, nil); err != nil {
		t.Error("an answer that came is no answer", err)
	}
}

// Catches: a session that others can read, also in a file or folder that was there with more.
func TestTheFilesAreForTheirOwner(t *testing.T) {
	server, dir, _ := loginWorld(t)
	for _, name := range []string{loginFile, loginKubeconfig} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	w := login(t, server, freeAddr(t), true)
	visit(t, "http://"+w.listener+"/?code=good", "")
	if err := ends(t, w); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{loginFile: 0o600, loginKubeconfig: 0o600, "": 0o700} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != want {
			t.Error(name, info.Mode().Perm(), err)
		}
	}
}

// Catches: a command that waits for ever for a browser that never comes.
func TestNobodySaysYes(t *testing.T) {
	loginWorld(t)
	was := loginWait
	t.Cleanup(func() { loginWait = was })
	loginWait = time.Millisecond
	if err := Login(&lines{}, "", freeAddr(t), true, time.Now); err == nil || err.Error() != "nobody said yes in the browser; run ploceus login again" {
		t.Error(err)
	}
}

// Catches: a second code, as a reload of the browser sends it, that is traded too.
func TestOneCodeAtATime(t *testing.T) {
	server, _, _ := loginWorld(t)
	server.holdCode, server.held = make(chan struct{}), make(chan struct{}, 2)
	w := login(t, server, freeAddr(t), true)
	send := func() net.Conn {
		c, err := net.Dial("tcp", w.listener)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if _, err := fmt.Fprintf(c, "GET /?code=good HTTP/1.1\r\nHost: %s\r\n\r\n", w.listener); err != nil {
			t.Fatal(err)
		}
		return c
	}
	status := func(c net.Conn) int {
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			return 0 // the listener went before it answered
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	first := send()
	<-server.held
	second := send()
	close(server.holdCode)
	if a, b := status(first), status(second); a != 200 || b != 404 && b != 0 {
		t.Error(a, b)
	}
	if err := ends(t, w); err != nil {
		t.Fatal(err)
	}
	if got := server.got(); strings.Count(got, "terminal/session") != 1 {
		t.Error(got)
	}
}

// Catches: a page that isn't on this machine, which would get the challenge and name the port to send the code to.
func TestThePageIsOnThisMachine(t *testing.T) {
	_, _, noted := loginWorld(t)
	was := loginWait
	t.Cleanup(func() { loginWait = was })
	loginWait = time.Second // what isn't refused at once ends too
	for _, addr := range []string{"10.0.0.1:18091", "localhost:18091", "127.0.0.1"} {
		out := &lines{}
		if err := Login(out, "", addr, false, time.Now); err == nil || !strings.Contains(err.Error(), "127.0.0.1") || out.String() != "" {
			t.Error(addr, err, out.String())
		}
	}
	if noted("opened") != "" {
		t.Error(noted("opened"))
	}
}

// Catches: a Ctrl-C that leaves the command and its port-forward, and a sign-in without a key that is lost, or that
// leaves kubectl without the file to ask for one with.
func TestASignInThatStopsHalfway(t *testing.T) {
	server, dir, _ := loginWorld(t)
	w := login(t, server, freeAddr(t), true)
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil { // Login catches it by now
		t.Fatal(err)
	}
	if err := ends(t, w); err == nil || err.Error() != "stopped before the browser said yes" {
		t.Error(err)
	}
	server.status["key"] = 503
	w = login(t, server, freeAddr(t), true)
	visit(t, "http://"+w.listener+"/?code=good", "")
	if err := ends(t, w); err == nil || err.Error() != "signed in, but there is no key yet: MARK said no" || kept(t, dir).Session != "SESSION-MARK" {
		t.Error(err)
	}
	config := filepath.Join(dir, loginKubeconfig)
	if _, err := os.Stat(config); err != nil || !strings.HasSuffix(w.out.String(), "export KUBECONFIG="+config+"\n") {
		t.Error(err, w.out.String())
	}
}

// Catches: an address that can't be listened on, taken for a page that is there already, and waited at for ten minutes.
func TestAnAddressThatCantBeOpened(t *testing.T) {
	_, _, noted := loginWorld(t)
	was := loginWait
	t.Cleanup(func() { loginWait = was })
	loginWait = time.Second // what isn't refused at once ends too
	out := &lines{}
	if err := Login(out, "", "127.0.0.1:180910", false, time.Now); err == nil || !strings.Contains(err.Error(), "invalid port") || out.String() != "" || noted("opened") != "" {
		t.Error(err, out.String(), noted("opened"))
	}
}

// Catches: ten minutes of waiting for a server that can't tell the cluster, and a fault that passes that ends a sign-in.
func TestAServerThatCantTellTheClusterEndsTheSignIn(t *testing.T) {
	server, _, _ := loginWorld(t)
	server.set(func() { server.status["terminal/session"] = http.StatusServiceUnavailable })
	w := login(t, server, freeAddr(t), true)
	visit(t, "http://"+w.listener+"/?code=good", "")
	server.set(func() { delete(server.status, "terminal/session") })
	visit(t, "http://"+w.listener+"/?code=good", "")
	if err := ends(t, w); err != nil {
		t.Fatal("after a fault that passed:", err)
	}
	server, _, _ = loginWorld(t)
	server.set(func() { server.status["terminal/session"] = http.StatusNotImplemented })
	w = login(t, server, freeAddr(t), true)
	visit(t, "http://"+w.listener+"/?code=good", "")
	if err := ends(t, w); err == nil || !strings.Contains(err.Error(), "an admin sets cluster.address in the values of the chart") || strings.Contains(err.Error(), "MARK") {
		t.Error(err, w.out.String())
	}
}
