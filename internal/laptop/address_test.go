package laptop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lease"
)

// atAnAddress is a machine without the key of a cluster admin, whose server is at an address with a name that no DNS knows.
func atAnAddress(t *testing.T) (server *stubServer, dir, address string, noted func(string) string) {
	t.Helper()
	server, dir, noted = loginWorld(t)
	if err := os.Remove(filepath.Join(dir, "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(os.Getenv("FAKE_SERVER"), "http://"))
	return server, dir, "http://ploceus.localhost:" + port, noted
}

// yes is the person who types the code on the page.
func yes(t *testing.T, w waiting) error {
	t.Helper()
	visit(t, "http://"+w.listener+"/?code=good", "")
	return ends(t, w)
}

// Catches: an address that a session could go to in the clear or with something else in it, a refusal that repeats a
// password, and an allowed address that is refused.
func TestWhichAddressesOfTheServerAreTaken(t *testing.T) {
	for _, address := range []string{
		"", "ploceus.example", "ftp://ploceus.example", "https://", "http://ploceus.example", "http://10.0.0.1:8080", "http://127.0.0.2",
		"http://[::1]:8080", "http://localhost.example", "https://ploceus.example/page", "https://ploceus.example/%2F", "https://ploceus.example?a=b",
		"https://ploceus.example?", "https://ploceus.example#a", "https://ploceus.example#", "https://bea:MARK@ploceus.example", "https://ploceus.example:",
		"https://ploceus.example:0", "https://ploceus.example:65536", "https://ploceus.example:a", "https://ploceus..example", "://x",
	} {
		if got, err := parseServer(address); err == nil || got != "" || !strings.Contains(err.Error(), "https://host") || strings.Contains(err.Error(), "MARK") {
			t.Errorf("%q: %q %v", address, got, err)
		}
	}
	for address, want := range map[string]string{
		"https://ploceus.example": "https://ploceus.example", "HTTPS://Ploceus.Example:443/": "https://ploceus.example",
		"https://10.0.0.1:8443": "https://10.0.0.1:8443", "http://127.0.0.1:18091": "http://127.0.0.1:18091",
		"http://localhost": "http://localhost", "http://ui.ploceus.localhost:18088": "http://ui.ploceus.localhost:18088",
	} {
		if got, err := parseServer(address); err != nil || got != want {
			t.Errorf("%q: %q %v", address, got, err)
		}
	}
}

// Catches: a command that needs the key of the cluster, a name under .localhost asked of DNS or sent as another host, a
// kubeconfig that isn't made from the answer, a sign-in that forgets its address, and a session kept after a logout.
func TestWithOnlyTheAddress(t *testing.T) {
	server, dir, address, noted := atAnAddress(t)
	w := loginAt(t, server, address, "", true)
	if !strings.HasPrefix(w.page.String(), address+"/#/terminal/") {
		t.Error(w.page)
	}
	if err := yes(t, w); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, loginKubeconfig))
	var k struct {
		Clusters []struct{ Cluster map[string]string }
	}
	if err != nil || json.Unmarshal(raw, &k) != nil || k.Clusters[0].Cluster["server"] != theCluster || k.Clusters[0].Cluster["certificate-authority-data"] != "Q0E=" {
		t.Error(err, string(raw))
	}
	if s := kept(t, dir); s.Server != address || s.Cluster != theCluster || s.Authority != "CA" {
		t.Errorf("%+v", s)
	}
	server.me = `{"login":"bea"}`
	if who, err := Account(context.Background(), here, time.Now); err != nil || who.Name != "bea" {
		t.Error(who, err)
	}
	out := &lines{}
	if err := Login(out, "", "", true, time.Now); err != nil || !strings.Contains(out.String(), "signed in as bea") || kept(t, dir).Key != "KEY-2" {
		t.Error("renewal", err, out.String())
	}
	s := kept(t, dir)
	s.Renew = time.Time{}
	keep(t, dir, s)
	if err := Credentials(io.Discard, time.Now); err != nil || kept(t, dir).Key != "KEY-3" {
		t.Error("credentials", err)
	}
	if err := Logout(io.Discard); err != nil || !strings.HasSuffix(server.got(), "signout Bearer SESSION-MARK") {
		t.Error(err, server.got())
	}
	if noted("calls") != "" {
		t.Error("kubectl was called:", noted("calls"))
	}
	for _, host := range server.hosts {
		if "http://"+host != address {
			t.Error("asked as", host)
		}
	}
}

// Catches: a session that is over and takes the address with it, so that the next login goes somewhere else.
func TestASessionThatIsOverKeepsTheAddress(t *testing.T) {
	server, dir, address, noted := atAnAddress(t)
	keep(t, dir, signedIn{Session: "SESSION-OLD", Login: "bea", Until: time.Now().Add(time.Hour), Server: address})
	server.status["key"] = 401
	if err := Credentials(io.Discard, time.Now); !errors.Is(err, errSessionOver) {
		t.Fatal(err)
	}
	if s, err := readKept(dir); err != nil || s.Session != "" || s.Key != "" || s.Server != address {
		t.Errorf("%+v %v", s, err)
	}
	if err := Credentials(io.Discard, time.Now); !errors.Is(err, errNotSignedIn) {
		t.Error(err)
	}
	delete(server.status, "key")
	w := loginAt(t, server, "", "", true)
	if !strings.HasPrefix(w.page.String(), address+"/") {
		t.Error(w.page)
	}
	if err := yes(t, w); err != nil || noted("calls") != "" {
		t.Error(err, noted("calls"))
	}
}

// Catches: an address that is given while another session still works, and only renews that one.
func TestAnotherAddressSignsInAnew(t *testing.T) {
	server, dir, address, noted := atAnAddress(t)
	keep(t, dir, signedIn{Session: "SESSION-OLD", Login: "bea", Until: time.Now().Add(time.Hour)})
	if err := yes(t, loginAt(t, server, address, "", true)); err != nil {
		t.Fatal(err)
	}
	if s := kept(t, dir); s.Server != address || s.Session != "SESSION-MARK" || strings.Contains(server.got(), "SESSION-OLD") || noted("calls") != "" {
		t.Error(s.Server, server.got(), noted("calls"))
	}
}

// Catches: a session of an address tried through a port-forward, or a later sign-in that still goes to that address.
func TestWithoutAnAddressAnEarlierOneGetsNothing(t *testing.T) {
	server, dir, noted := loginWorld(t)
	var heard []string
	earlier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		heard = append(heard, r.URL.Path)
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(earlier.Close)
	keep(t, dir, signedIn{Session: "SESSION-OLD", Until: time.Now().Add(time.Hour), Server: earlier.URL})
	if err := Logout(io.Discard); err != nil || len(heard) != 1 || noted("calls") != "" {
		t.Fatal(err, heard, noted("calls"))
	}
	heard = nil
	if err := yes(t, login(t, server, freeAddr(t), true)); err != nil {
		t.Fatal(err)
	}
	if s := kept(t, dir); s.Server != "" || len(heard) != 0 || !strings.Contains(noted("calls"), "port-forward") {
		t.Error(s.Server, heard, noted("calls"))
	}
}

// Catches: --addr, which is of the port-forward, taken along with an address and quietly left out.
func TestAddrDoesNotGoWithAnAddress(t *testing.T) {
	_, dir, address, noted := atAnAddress(t)
	was := loginWait
	t.Cleanup(func() { loginWait = was })
	loginWait = time.Second // what isn't refused at once ends too
	refused := func(given string) {
		t.Helper()
		out := &lines{}
		if err := Login(out, given, "127.0.0.1:18091", true, time.Now); err == nil || !strings.Contains(err.Error(), "--addr") || out.String() != "" {
			t.Error(given, err, out.String())
		}
	}
	refused(address)
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour), Server: address})
	refused("")
	if noted("calls") != "" {
		t.Error(noted("calls"))
	}
}

// Catches: a kubeconfig that takes keys to another machine, or a sign-in that is kept without a cluster; and the answer
// of the server, which can hold anything, in the error.
func TestAClusterElsewhereIsRefused(t *testing.T) {
	const elsewhere = "isn't at 127.0.0.1, and only one on this machine can be used; an admin looks at cluster.address in the values of the chart"
	const none = "doesn't say where the cluster is: it is older than this command; an admin updates it"
	for name, c := range map[string]struct{ cluster, says string }{
		"elsewhere":    {"https://10.0.0.1:6443/MARK", elsewhere},
		"a name":       {"https://localhost.MARK:6443", elsewhere},
		"none":         {"-", none},
		"no authority": {theCluster, none},
	} {
		t.Run(name, func(t *testing.T) {
			server, dir, address, _ := atAnAddress(t)
			server.cluster, server.bare = c.cluster, name == "no authority"
			w := loginAt(t, server, address, "", true)
			err := yes(t, w)
			if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error()+w.out.String(), "MARK") {
				t.Error(err, w.out.String())
			}
			for _, file := range []string{loginFile, loginKubeconfig} {
				if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
					t.Error(file, "is kept")
				}
			}
		})
	}
}

// Catches: a sign-in from before the cluster was kept, taken as one, and its session sent somewhere.
func TestASignInWithoutAClusterCountsAsNone(t *testing.T) {
	server, dir, noted := loginWorld(t)
	if err := writeLogin(dir, signedIn{Session: "SESSION-OLD", Until: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := Credentials(io.Discard, time.Now); !errors.Is(err, errNotSignedIn) {
		t.Error(err)
	}
	out := &lines{}
	if err := Logout(out); err != nil || out.String() != "not signed in\n" || server.got() != "" || noted("calls") != "" {
		t.Error(err, out.String(), server.got())
	}
	if _, err := os.Stat(filepath.Join(dir, loginFile)); !os.IsNotExist(err) {
		t.Error("the session stays on disk", err)
	}
}

// Catches: a name under .localhost that a resolver is asked for, which could give the address of another machine.
func TestANameUnderLocalhostIsNotAskedOfDNS(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	was := net.DefaultResolver
	t.Cleanup(func() { net.DefaultResolver = was })
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no DNS here")
	}}
	c, err := dialHere(context.Background(), "tcp", net.JoinHostPort("ploceus.localhost", port))
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
}

// Catches: a session that follows a redirect or goes through a proxy of the environment, or to a server whose
// certificate nobody vouches for.
func TestASessionGoesNowhereElse(t *testing.T) {
	server, dir, address, _ := atAnAddress(t)
	var heard []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		heard = append(heard, r.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)
	in := func(at string) {
		keep(t, dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour), Server: at})
	}
	in(address)
	server.set(func() { server.redirect = other.URL })
	if err := Credentials(io.Discard, time.Now); err == nil || len(heard) != 0 {
		t.Error("redirect", err, heard)
	}
	server.set(func() { server.redirect = "" })

	// In a process of its own: the settings of a proxy are read once.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "credentials")
	cmd.Env = append(os.Environ(), "HTTP_PROXY="+other.URL, "http_proxy="+other.URL, "NO_PROXY=", "no_proxy=", "REQUEST_METHOD=")
	if out, err := cmd.CombinedOutput(); err != nil || len(heard) != 0 || !strings.Contains(string(out), "KEY-1") {
		t.Error("proxy", err, string(out), heard)
	}

	var asked []string
	unknown := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { asked = append(asked, r.URL.Path) }))
	unknown.Config.ErrorLog = log.New(io.Discard, "", 0) // of the handshake that has to fail
	unknown.StartTLS()
	t.Cleanup(unknown.Close)
	in(unknown.URL)
	if err := Credentials(io.Discard, time.Now); err == nil || !strings.Contains(err.Error(), "certificate") || len(asked) != 0 {
		t.Error("certificate", err, asked)
	}
}

// Catches: the session, the secret or the code in the output, of a server that sends back what it got.
func TestWhatIsSentBackIsNotShown(t *testing.T) {
	server, dir, address, _ := atAnAddress(t)
	server.echo = true
	keep(t, dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour), Server: address})
	if err := Credentials(io.Discard, time.Now); err == nil || strings.Contains(err.Error(), "MARK") {
		t.Error("session", err)
	}
	if err := Logout(io.Discard); err == nil || strings.Contains(err.Error(), "MARK") {
		t.Error("logout", err)
	}
	w := loginAt(t, server, address, "", true)
	_, body := visit(t, "http://"+w.listener+"/?code=CODE-MARK", "")
	for _, mark := range []string{"CODE-MARK", `"secret"`} {
		if said := body + w.out.String(); strings.Contains(said, mark) {
			t.Error(mark, said)
		}
	}
	server.set(func() { server.echo = false })
	if err := yes(t, w); err != nil {
		t.Fatal(err)
	}
	// An answer that is no HTTP, with what was sent in the words of the error.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Read(make([]byte, 4096))
			_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nAuthorization Bearer SESSION-MARK\r\n\r\n"))
			_ = c.Close()
		}
	}()
	keep(t, dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour), Server: "http://" + l.Addr().String()})
	if err := Credentials(io.Discard, time.Now); err == nil || strings.Contains(err.Error(), "MARK") {
		t.Error("transport", err)
	}
	// And in what a logout lists.
	server.left = []string{"you are SESSION-MARK"}
	keep(t, dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour), Server: address})
	var out bytes.Buffer
	if err := Logout(&out); err == nil || strings.Contains(out.String(), "MARK") {
		t.Error("left", err, out.String())
	}
}

// Catches: a name in the answer that shows the session, or writes lines of its own in the terminal.
func TestTheNameOfASignInIsOneLineWithoutWhatWasSent(t *testing.T) {
	for name, given := range map[string]string{"the session": "you are SESSION-MARK", "lines": "bea\nexport MARK=1"} {
		t.Run(name, func(t *testing.T) {
			server, dir, address, _ := atAnAddress(t)
			server.name = given
			w := loginAt(t, server, address, "", true)
			_, body := visit(t, "http://"+w.listener+"/?code=good", "")
			if err := ends(t, w); err != nil {
				t.Fatal(err)
			}
			said := w.out.String() + body
			if strings.Contains(said, "SESSION-MARK") || strings.Contains(said, "\nexport MARK") || strings.Contains(kept(t, dir).Login, "\n") {
				t.Error(said)
			}
		})
	}
}

// Catches: a logout that was stopped while it asked, and leaves a sign-in that works, a key, or nothing to end the
// session with; and a field of a newer version that goes at a change.
func TestALogoutThatIsCutOff(t *testing.T) {
	server, dir, address, _ := atAnAddress(t)
	now := time.Now()
	keep(t, dir, signedIn{Session: "SESSION-MARK", Until: now.Add(time.Hour), Key: "KEY-MARK", Asked: now, Renew: now.Add(time.Hour), Server: address,
		more: map[string]json.RawMessage{"newer": json.RawMessage(`"kept"`)}})
	release, held := make(chan struct{}), make(chan struct{}, 2)
	server.set(func() { server.holdEnd, server.held = release, held })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "logout")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	<-held
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	close(release)
	raw, err := os.ReadFile(filepath.Join(dir, loginFile))
	if err != nil || strings.Contains(string(raw), "KEY-MARK") || !strings.Contains(string(raw), `"newer":"kept"`) {
		t.Error(err, string(raw))
	}
	if err := Credentials(io.Discard, time.Now); !errors.Is(err, errNotSignedIn) {
		t.Error(err)
	}
	before := server.got()
	out := &lines{}
	if err := Logout(out); err != nil || out.String() != "signed out\n" || server.got() != before+",signout Bearer SESSION-MARK" {
		t.Error(err, out.String(), server.got())
	}
	if _, err := os.Stat(filepath.Join(dir, loginFile)); !os.IsNotExist(err) {
		t.Error("the file stays", err)
	}
}

// Catches: a renewal that drops a field of a newer version.
func TestANewerFieldStaysAtARenewal(t *testing.T) {
	_, dir, _ := loginWorld(t)
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour), more: map[string]json.RawMessage{"newer": json.RawMessage(`{"a":1}`)}})
	if err := Credentials(io.Discard, time.Now); err != nil {
		t.Fatal(err)
	}
	if s := kept(t, dir); s.Key != "KEY-1" || string(s.more["newer"]) != `{"a":1}` {
		t.Errorf("%+v", s)
	}
}

// Catches: a logout that says it is done while a key of a session that was over already can still work, or warns of a
// key that is dead.
func TestASessionThatWasOverAlready(t *testing.T) {
	server, dir, _ := loginWorld(t)
	server.status["signout"] = 401
	renew := time.Now().Add(time.Hour).Truncate(time.Second)
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour), Key: "K", Renew: renew})
	if err := Logout(io.Discard); err == nil || !strings.Contains(err.Error(), "it can work until "+clock(renew.Add(keyMargin))) {
		t.Error(err)
	}
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour), Key: "K", Renew: time.Now().Add(-time.Hour)})
	out := &lines{}
	if err := Logout(out); err != nil || out.String() != "signed out\n" {
		t.Error(err, out.String())
	}
}

// Catches: a service of an environment on a port of the address of the page, where it could read the session from the
// browser, also by an earlier choice, one that appears later, or a program that takes the place of a service.
func TestNoServiceGetsThePortOfThePage(t *testing.T) {
	later := filepath.Join(t.TempDir(), "later")
	settings, keptAt := portNumber(t), portNumber(t)
	svc := func(name string, port int) string {
		return `{"metadata":{"name":"` + name + `"},"spec":{"selector":{"a":"b"},"ports":[{"port":` + strconv.Itoa(port) + `}]}}`
	}
	first := svc("web", settings)
	forwardsTo(t, `case "$*" in
  *"get -o json services"*) if [ -e "`+later+`" ]; then echo '{"items":[`+first+`,`+svc("api", keptAt)+`]}'; else echo '{"items":[`+first+`]}'; fi;;
  *"get -o json pods"*) echo '{"items":[]}';;
  *) cat >/dev/null;;
esac`, "login_key.yaml")
	was, port := pollEvery, config.HTTPPort
	pollEvery, config.HTTPPort = 10*time.Millisecond, ":"+strconv.Itoa(settings)
	t.Cleanup(func() { pollEvery, config.HTTPPort = was, port })
	keep(t, config.Home(), signedIn{Session: "s", Server: "http://ploceus.localhost:" + strconv.Itoa(keptAt)})
	k := kube.Cluster{Config: filepath.Join(config.Home(), "login_key.yaml"), NS: "alpha"}
	if err := (Connection{Ports: map[string]int{portKey("web", settings): settings}}).write("alpha"); err != nil {
		t.Fatal(err)
	}
	c, closeAll, err := Open(k, context.Background(), io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Ports[portKey("web", settings)]; got == settings || got == 0 {
		t.Error("the port of the settings", got)
	}
	if err := os.WriteFile(later, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	kubetest.Eventually(t, "the second service", func() bool { return ReadConnection("alpha").Ports[portKey("api", keptAt)] > 0 })
	closeAll()
	if got := ReadConnection("alpha").Ports[portKey("api", keptAt)]; got == keptAt {
		t.Error("the kept port", got)
	}

	r := &replacement{Holder: lease.Holder{Name: "shop"}, listen: []containerPort{{ContainerPort: keptAt}}, page: pagePorts()}
	if err := r.assignPorts(nil, nil, func(int) bool { return true }); err == nil || !strings.Contains(err.Error(), "address of the server; use --port") {
		t.Error(err)
	}
	// Elsewhere the port of a kept address is as good as any.
	keep(t, config.Home(), signedIn{Session: "s", Server: "https://ploceus.example:" + strconv.Itoa(keptAt)})
	if got := pagePorts(); !slices.Equal(slices.Sorted(maps.Keys(got)), []int{settings}) {
		t.Error(got)
	}
}

func portNumber(t *testing.T) int {
	t.Helper()
	_, port, _ := net.SplitHostPort(freeAddr(t))
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Catches: a session sent to the wrong place: the address of the local cluster not taken without one, or taken over one
// that is kept; a port-forward without --addr, or one of the two standing in for the other.
func TestTheDefaultAddressAndThePortForward(t *testing.T) {
	server, dir, address, noted := atAnAddress(t)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(os.Getenv("FAKE_SERVER"), "http://"))
	was := config.HTTPPort
	config.HTTPPort = ":" + port
	t.Cleanup(func() { config.HTTPPort = was })
	const nobody = "http://ui.ploceus.localhost:"

	w := loginAt(t, server, "", "", true)
	if w.page.Host != "ui.ploceus.localhost:"+port {
		t.Error("the page is at", w.page.Host)
	}
	if err := yes(t, w); err != nil || kept(t, dir).Server != nobody+port {
		t.Error(err, kept(t, dir).Server)
	}
	// A kept one goes before that of the local cluster.
	keep(t, dir, signedIn{Server: address})
	if w = loginAt(t, server, "", "", true); w.page.Host != strings.TrimPrefix(address, "http://") {
		t.Error("the kept one isn't taken:", w.page.Host)
	}
	if err := yes(t, w); err != nil {
		t.Error(err)
	}
	// With a port-forward, an address that is kept doesn't stand in.
	if err := Login(&lines{}, "", freeAddr(t), true, time.Now); err == nil || !strings.Contains(err.Error(), "--addr goes with a port-forward") {
		t.Error(err)
	}
	if calls := noted("calls"); strings.Contains(calls, "port-forward") {
		t.Errorf("forwards without --addr:\n%s", calls)
	}
	// Nor does the address stand in for a port-forward that can't be made.
	if err := Logout(io.Discard); err != nil {
		t.Fatal(err)
	}
	asked := len(server.hosts)
	out := &lines{}
	if err := Login(out, "", freeAddr(t), true, time.Now); err == nil || !strings.Contains(err.Error(), "no admin.yaml") || out.String() != "" || len(server.hosts) != asked {
		t.Error(err, out.String())
	}
}

// Catches: a browser sent to an address that nothing answers at, and a wait of ten minutes for it.
func TestAnAddressThatDoesntAnswer(t *testing.T) {
	server, _, address, noted := atAnAddress(t)
	server.status["/"] = http.StatusNotFound // as Traefik says of a host that no Ingress has
	gone := httptest.NewServer(nil)
	gone.Close()
	for _, at := range []string{address, gone.URL} {
		out := &lines{}
		ended := make(chan error, 1)
		go func() { ended <- Login(out, at, "", false, time.Now) }()
		var err error
		select {
		case err = <-ended:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: waits for a browser", at)
		}
		if err == nil || !strings.Contains(err.Error(), "doesn't answer at "+at+": look whether local/up.sh opened that address") || out.String() != "" || noted("opened") != "" {
			t.Error(err, out.String())
		}
	}
}
