package people_test

// Signing in with an OpenID Connect provider: the server, the stand-in and the people in a fake cluster.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/local/login/standin"
)

type openIDInstallation struct {
	*installation
	cluster kube.Cluster
	at      string // the provider, without the tenant
	// use writes the settings for a tenant of the provider.
	use func(tenant string)
}

// installedOpenID is a server whose provider speaks OpenID Connect and has tenants. With subject, its tokens name that.
func installedOpenID(t *testing.T, subject, tenant string) *openIDInstallation {
	t.Helper()
	in := &openIDInstallation{installation: &installation{t: t, out: &bytes.Buffer{}}}
	provider := httptest.NewUnstartedServer(nil)
	in.at = "http://" + provider.Listener.Addr().String()
	mux := http.NewServeMux()
	for _, name := range []string{"/a", "/b"} {
		stand := standin.Handler(standin.Config{ClientID: "app", Secret: "stand-in-s", Back: address + "/", Issuer: in.at + name + "/"})
		mux.Handle(name+"/", http.StripPrefix(name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/oidc/token" || subject == "" {
				stand.ServeHTTP(w, r)
				return
			}
			res := httptest.NewRecorder()
			stand.ServeHTTP(res, r)
			_, _ = w.Write(renamed(t, res.Body.Bytes(), subject))
		})))
	}
	provider.Config.Handler = mux
	provider.Start()
	t.Cleanup(provider.Close)
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("client-secret", "stand-in-s")
	in.use = func(tenant string) {
		write("login.yaml", "clientID: app\ninsecure: true\naddress: "+address+"\nissuer: "+in.at+tenant+"\n")
	}
	in.use(tenant)
	k, state, _ := people.Fake(t, people.FakeCluster{})
	in.cluster, in.state = k, state
	log := &ringed{Log: audit.New(in.out)}
	in.ring = log
	in.service = func() *api.Service {
		return &api.Service{Audit: log, People: &people.Cache{K: k}, Cluster: ownCluster, Login: func() (login.Settings, error) {
			return login.Read(filepath.Join(dir, "login.yaml"), filepath.Join(dir, "client-secret"))
		}}
	}
	in.restart()
	return in
}

// renamed gives the answer of the token endpoint with another sub in its ID token.
func renamed(t *testing.T, answer []byte, subject string) []byte {
	t.Helper()
	var a map[string]string
	var claims map[string]any
	if err := json.Unmarshal(answer, &a); err != nil {
		t.Error(err)
		return nil
	}
	parts := strings.Split(a["id_token"], ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(raw, &claims) != nil {
		t.Error(err)
		return nil
	}
	claims["sub"] = subject
	raw, _ = json.Marshal(claims)
	parts[1] = base64.RawURLEncoding.EncodeToString(raw)
	a["id_token"] = strings.Join(parts, ".")
	answer, _ = json.Marshal(a)
	return answer
}

// add is "ploceus people add <name> --id <id> --issuer <issuer> --admin --yes".
func (in *openIDInstallation) add(name, id, issuer string) {
	in.t.Helper()
	a, err := people.Find("", name, id, issuer)
	if err == nil {
		err = people.Add(io.Discard, in.cluster, a, true, true)
	}
	if err != nil {
		in.t.Fatal(err)
	}
}

// Catches: a first admin who can't be named: the sign-in stopped before the sub is known, a command that a shell reads
// otherwise than meant, somebody let in without an admin, or a slash at the end of the issuer that makes two of them.
func TestTheFirstAdminOfAnOpenIDConnectProvider(t *testing.T) {
	const name, subject = "o'$(id)", "u '; `id` \\"
	in := installedOpenID(t, subject, "/a/")
	status, body, session := in.finish(in.approve(url.QueryEscape(name) + ":5"))
	issuer := in.at + "/a"
	want := "No admin has been named yet: ploceus people add 'o'\\''$(id)' --id 'u '\\''; `id` \\' --issuer '" + issuer + "' --admin\n"
	if status != 503 || body != want || session != "" || in.state().Writes != 0 || len(in.ring.entries) != 0 {
		t.Fatalf("%d %q, %d writes, %v", status, body, in.state().Writes, in.ring.entries)
	}
	// What a shell makes of it.
	_, command, _ := strings.Cut(strings.TrimSpace(body), "ploceus people add ")
	read, err := exec.Command("sh", "-c", `printf '%s\n' `+command).Output()
	if err != nil || string(read) != name+"\n--id\n"+subject+"\n--issuer\n"+issuer+"\n--admin\n" {
		t.Errorf("%v %q", err, read)
	}
	in.add(name, subject, in.at+"/a/")
	session = in.signIn(url.QueryEscape(name) + ":5")
	if status, body := in.me(session); status != 200 || !strings.Contains(body, `"login":"o'$(id)"`) {
		t.Error(status, body)
	}
}

// Catches: admins and sessions of the provider before, or of another tenant of the same host, that still count.
func TestOnlyTheProviderThatIsSetCounts(t *testing.T) {
	in := installedOpenID(t, "", "/a/")
	in.add("alice", "u-1001", in.at+"/a/")
	session := in.signIn("alice:1001")
	in.use("/b/")
	if status, body := in.me(session); status != 401 {
		t.Error("the session of before:", status, body)
	}
	status, body, again := in.finish(in.approve("alice:1001"))
	if status != 503 || again != "" || !strings.Contains(body, "--id 'u-1001' --issuer '"+in.at+"/b' --admin") {
		t.Error("the admin of before:", status, body)
	}
	in.use("/a/")
	if status, body := in.me(session); status != 200 {
		t.Error("with the settings back:", status, body)
	}
}
