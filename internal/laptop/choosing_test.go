package laptop

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	serverElsewhere  = "https://ui.example.test"
	clusterElsewhere = "https://api.example.test"
)

func pemOf(kind, content string) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: []byte(content)}))
}

func sumOf(t *testing.T, authority string) string {
	t.Helper()
	sum, err := kube.Fingerprint([]byte(authority))
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

// leadsTo sends what toServer asks of port 443, under any name, to the TLS server of the test.
func leadsTo(t *testing.T, web *httptest.Server, at string) {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(web.Certificate())
	was := toServer.Transport
	t.Cleanup(func() { toServer.Transport = was })
	transport := web.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.RootCAs, transport.TLSClientConfig.ServerName = roots, "example.com" // in its certificate
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, port, _ := net.SplitHostPort(address); port == "443" {
			address = at
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	toServer.Transport = transport
}

// serverAway is a machine without any file of a cluster, whose server is elsewhere and names a cluster elsewhere.
func serverAway(t *testing.T) (server *stubServer, dir string, noted func(string) string) {
	t.Helper()
	server, dir, noted = loginWorld(t)
	if err := os.Remove(filepath.Join(dir, "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	web := httptest.NewTLSServer(server)
	t.Cleanup(web.Close)
	leadsTo(t, web, web.Listener.Addr().String())
	server.cluster, server.authority = clusterElsewhere, pemOf("CERTIFICATE", "chosen")
	return server, dir, noted
}

func recorded(t *testing.T, how string) kube.Choice {
	t.Helper()
	c := kube.Choice{Server: clusterElsewhere, Certificate: sumOf(t, pemOf("CERTIFICATE", "chosen")), How: how,
		Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	if how == kube.ByLoginAt {
		c.Login = serverElsewhere
	}
	if err := kube.WriteChoice(c); err != nil {
		t.Fatal(err)
	}
	c.Version = 1
	return c
}

func record(t *testing.T) (kube.Choice, bool) {
	t.Helper()
	c, chosen, err := kube.ReadChoice()
	if err != nil {
		t.Fatal(err)
	}
	return c, chosen
}

// signIn is `ploceus login` with a yes in the browser; it gives how it ended and what was said in both places.
func signIn(t *testing.T, server *stubServer, address, addr string) (string, error) {
	t.Helper()
	w := loginAt(t, server, address, addr, true)
	_, body := visit(t, "http://"+w.listener+"/?code=good", "")
	err := ends(t, w)
	return w.out.String() + body, err
}

func absent(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Error(name, "is there", err)
		}
	}
}

// asFile is the kubeconfig of an admin of that cluster.
func asFile(t *testing.T, dir, name, server, authority string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"clusters": []any{map[string]any{"cluster": map[string]any{
		"server": server, "certificate-authority-data": base64.StdEncoding.EncodeToString([]byte(authority))}}}})
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

const notHere = "the server names a cluster that isn't at 127.0.0.1, and only one on this machine can be used; an admin looks at cluster.address in the values of the chart"

// Catches: a key that fails right after signing in, with advice that doesn't name the address.
func TestAKeyThatFailsRightAfterSigningInNamesTheAddress(t *testing.T) {
	server, _, _ := serverAway(t)
	server.status["key"] = 401
	said, err := signIn(t, server, serverElsewhere, "")
	want := "signed in, but there is no key yet: your session is over: run ploceus login " + serverElsewhere
	if err == nil || err.Error() != want {
		t.Error(err, said)
	}
}

// Catches: a typed address that chooses nothing, a record that isn't what the server named, a cluster that isn't
// printed, and a sign-in that the folder then refuses to use.
func TestATypedAddressChoosesTheClusterElsewhere(t *testing.T) {
	server, dir, _ := serverAway(t)
	said, err := signIn(t, server, serverElsewhere, "")
	if err != nil {
		t.Fatal(err, said)
	}
	certificate := sumOf(t, server.authority)
	if !strings.Contains(said, "cluster "+clusterElsewhere+" with certificate "+certificate+"\n") {
		t.Error(said)
	}
	c, _ := record(t)
	if c.Server != clusterElsewhere || c.Certificate != certificate || c.How != kube.ByLoginAt || c.Login != serverElsewhere || time.Since(c.Chosen) > time.Minute {
		t.Errorf("%+v", c)
	}
	if s := kept(t, dir); s.Cluster != clusterElsewhere || s.Server != serverElsewhere {
		t.Errorf("%+v", s)
	}
	k, err := kube.Developer("alpha")
	if err != nil || k.Config != filepath.Join(dir, loginKubeconfig) {
		t.Fatal(k.Config, err)
	}
	// Again at the same one, with the record there: the session gives a new key.
	if err := Login(&lines{}, serverElsewhere, "", true, time.Now); err != nil {
		t.Error(err)
	}
}

// Catches: the scheme and the port that the server tells at a sign-in not kept in the record, a wrong one kept, or a
// login stopped by them; and a server of before that tells none, whose sign-in stays as it was.
func TestTheSignInKeepsWhatTheServerTells(t *testing.T) {
	for name, c := range map[string]struct{ scheme, port, wantScheme, wantPort string }{
		"both":                  {"https", ":8443", "https", ":8443"},
		"a scheme alone":        {"https", "", "https", ""},
		"a port alone":          {"", ":8443", "", ":8443"},
		"a wrong scheme":        {"javascript", ":8443", "", ":8443"},
		"a scheme of nothing":   {"", "", "", ""},
		"a port of nothing":     {"https", ":99999", "https", ""},
		"a port that is a path": {"https", "/x", "https", ""},
	} {
		t.Run(name, func(t *testing.T) {
			server, _, _ := serverAway(t)
			server.set(func() { server.scheme, server.port = c.scheme, c.port })
			if said, err := signIn(t, server, serverElsewhere, ""); err != nil {
				t.Fatal(err, said)
			}
			if rec, _ := record(t); rec.Scheme != c.wantScheme || rec.Port != c.wantPort {
				t.Errorf("%+v", rec)
			}
		})
	}
}

// Catches: a folder that already has a record, of cluster use or of an earlier sign-in whose address isn't typed again,
// keeping nothing of what the server tells now, or losing what else its record says.
func TestEverySignInBringsTheSchemeAndPortUpToDate(t *testing.T) {
	for name, c := range map[string]struct{ how, typed, had, hadPort, scheme, port string }{
		"after cluster use":        {how: kube.ByAdmin, typed: serverElsewhere, scheme: "https", port: ":8443"},
		"a kept address":           {how: kube.ByLoginAt, scheme: "https", port: ":8443"},
		"the server changed":       {how: kube.ByLoginAt, had: "https", hadPort: ":8443", scheme: "http"},
		"the server tells nothing": {how: kube.ByAdmin, typed: serverElsewhere, had: "https", hadPort: ":8443"},
	} {
		t.Run(name, func(t *testing.T) {
			server, dir, _ := serverAway(t)
			want := recorded(t, c.how)
			want.Scheme, want.Port = c.had, c.hadPort
			if err := kube.WriteChoice(want); err != nil {
				t.Fatal(err)
			}
			if c.typed == "" {
				if err := writeLogin(dir, signedIn{Server: serverElsewhere}); err != nil {
					t.Fatal(err)
				}
			}
			server.set(func() { server.scheme, server.port = c.scheme, c.port })
			if said, err := signIn(t, server, c.typed, ""); err != nil {
				t.Fatal(err, said)
			}
			want.Scheme, want.Port = c.scheme, c.port
			if got, _ := record(t); got != want {
				t.Errorf("%+v, want %+v", got, want)
			}
		})
	}
}

// Catches: an address that was kept taken as a choice, or refused without saying how to choose it.
func TestAKeptAddressChoosesNothing(t *testing.T) {
	server, dir, _ := serverAway(t)
	if err := writeLogin(dir, signedIn{Server: serverElsewhere}); err != nil {
		t.Fatal(err)
	}
	want := "this folder has no cluster yet, and the server names one elsewhere: type its address to choose it: ploceus login " + serverElsewhere
	if said, err := signIn(t, server, "", ""); err == nil || err.Error() != want {
		t.Error(err, said)
	}
	absent(t, dir, "cluster.json", loginKubeconfig)
	if s, err := readKept(dir); err != nil || s.Server != serverElsewhere || s.Session != "" || s.Cluster != "" || s.Key != "" {
		t.Error("a sign-in was kept", s, err)
	}
	// With the record it is taken.
	recorded(t, kube.ByLoginAt)
	if said, err := signIn(t, server, "", ""); err != nil {
		t.Error(err, said)
	}
}

// Catches: the default address taken as a choice.
func TestTheDefaultAddressChoosesNothing(t *testing.T) {
	server, dir, address, _ := atAnAddress(t)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(os.Getenv("FAKE_SERVER"), "http://"))
	was := config.HTTPPort
	config.HTTPPort = ":" + port
	t.Cleanup(func() { config.HTTPPort = was })
	server.cluster, server.authority = clusterElsewhere, pemOf("CERTIFICATE", "chosen")
	if said, err := signIn(t, server, "", ""); err == nil || err.Error() != notHere {
		t.Error(address, err, said)
	}
	absent(t, dir, "cluster.json", loginFile, loginKubeconfig)
}

// Catches: a server on this machine, by any of its names, or a port-forward, that names a cluster elsewhere.
func TestAServerOnThisMachineChoosesNothing(t *testing.T) {
	for _, address := range []string{"https://localhost", "https://ui.localhost", "https://localhost.", "https://127.0.0.1", "https://127.0.0.2",
		"https://[::1]", "https://[::ffff:127.0.0.1]", "port-forward"} {
		t.Run(address, func(t *testing.T) {
			server, dir, _ := serverAway(t)
			addr := ""
			if address == "port-forward" {
				address, addr = "", freeAddr(t)
				if err := os.WriteFile(filepath.Join(dir, "admin.yaml"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if said, err := signIn(t, server, address, addr); err == nil || err.Error() != notHere {
				t.Error(err, said)
			}
			if !strings.HasSuffix(server.got(), "signout Bearer SESSION-MARK") {
				t.Error("the session stays:", server.got())
			}
			absent(t, dir, "cluster.json", loginFile, loginKubeconfig)
			// With the record it is taken, and the record stays as it was.
			if addr != "" {
				asFile(t, dir, "admin.yaml", clusterElsewhere, server.authority)
			}
			was := recorded(t, kube.ByLoginAt)
			if said, err := signIn(t, server, address, addr); err != nil {
				t.Error(err, said)
			}
			if c, _ := record(t); c != was {
				t.Errorf("%+v", c)
			}
		})
	}
}

// Catches: localhost and the rest of the loopback addresses taken as a cluster elsewhere.
func TestAClusterOnThisMachineUnderAnotherNameIsRefused(t *testing.T) {
	for _, cluster := range []string{"https://localhost:6443", "https://api.localhost", "https://[::1]:6443", "https://127.0.0.2:6443"} {
		server, dir, _ := serverAway(t)
		server.cluster = cluster
		if said, err := signIn(t, server, serverElsewhere, ""); err == nil || err.Error() != notHere {
			t.Error(cluster, err, said)
		}
		absent(t, dir, "cluster.json", loginFile, loginKubeconfig)
	}
}

// Catches: an address or an authority that holds more than it shows, kept or repeated.
func TestWhatAServerMayName(t *testing.T) {
	ca := pemOf("CERTIFICATE", "chosen")
	for name, c := range map[string]struct{ cluster, authority string }{
		"http":                 {cluster: "http://mark.example.test"},
		"no scheme":            {cluster: "mark.example.test"},
		"no host":              {cluster: "https://:6443"},
		"a user":               {cluster: "https://mark@api.example.test"},
		"a path":               {cluster: "https://api.example.test/mark"},
		"a slash":              {cluster: "https://mark.example.test/"},
		"a query":              {cluster: "https://api.example.test?mark"},
		"a query mark":         {cluster: "https://mark.example.test?"},
		"a fragment":           {cluster: "https://api.example.test#mark"},
		"an empty port":        {cluster: "https://mark.example.test:"},
		"port 0":               {cluster: "https://mark.example.test:0"},
		"a port too high":      {cluster: "https://mark.example.test:65536"},
		"no certificate":       {authority: "mark"},
		"words before":         {authority: "mark\n" + ca},
		"words after":          {authority: ca + "mark"},
		"words between":        {authority: ca + "mark\n" + ca},
		"a key":                {authority: ca + pemOf("PRIVATE KEY", "mark")},
		"a key alone":          {authority: pemOf("PRIVATE KEY", "mark")},
		"a header in a block":  {authority: strings.Replace(ca, "-----\n", "-----\nmark: mark\n\n", 1)},
		"a block that is none": {authority: "-----BEGIN CERTIFICATE-----\nmark\n" + ca},
	} {
		t.Run(name, func(t *testing.T) {
			server, dir, _ := serverAway(t)
			if c.cluster != "" {
				server.cluster = c.cluster
			}
			if c.authority != "" {
				server.authority = c.authority
			}
			said, err := signIn(t, server, serverElsewhere, "")
			if err == nil || !strings.Contains(err.Error(), "names a cluster that can't be taken") {
				t.Fatal(err, said)
			}
			if said += err.Error(); strings.Contains(said, "mark.example") || strings.Contains(said, "@api") || strings.Contains(said, "/mark") ||
				strings.Contains(said, "?mark") || strings.Contains(said, "#mark") || strings.Contains(said, "mark\n") || strings.Contains(said, base64.StdEncoding.EncodeToString([]byte("mark"))) {
				t.Error("repeated", said)
			}
			absent(t, dir, "cluster.json", loginFile, loginKubeconfig)
		})
	}
}

// Catches: a folder with a key of another cluster that is given to this one.
func TestAKeyOfAnotherClusterInTheFolderRefusesTheChoice(t *testing.T) {
	for _, name := range []string{"admin.yaml", "alpha.yaml"} {
		server, dir, _ := serverAway(t)
		asFile(t, dir, name, "https://other.example.test", server.authority)
		said, err := signIn(t, server, serverElsewhere, "")
		if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, name)) || !strings.Contains(err.Error(), "PLOCEUS_HOME") {
			t.Error(name, err, said)
		}
		if !strings.HasSuffix(server.got(), "signout Bearer SESSION-MARK") {
			t.Error("the session stays:", server.got())
		}
		absent(t, dir, "cluster.json", loginFile, loginKubeconfig)
	}
}

// Catches: the kubeconfig that a logout leaves taken as a key of another cluster.
func TestTheKubeconfigOfASignInThatEndedDoesNotCount(t *testing.T) {
	server, dir, _ := serverAway(t)
	asFile(t, dir, loginKubeconfig, "https://other.example.test", server.authority)
	if said, err := signIn(t, server, serverElsewhere, ""); err != nil {
		t.Error(err, said)
	}
}

// Catches: a cluster that takes the place of that of the record, a session that stays at the server, and a way out
// that isn't named.
func TestAnotherClusterThanTheRecordHasIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ cluster, authority string }{
		"another address":     {"https://other.example.test", pemOf("CERTIFICATE", "chosen")},
		"another certificate": {clusterElsewhere, pemOf("CERTIFICATE", "other")},
		"one authority more":  {clusterElsewhere, pemOf("CERTIFICATE", "chosen") + pemOf("CERTIFICATE", "more")},
		"one on this machine": {"https://127.0.0.1:6443", pemOf("CERTIFICATE", "chosen")},
	} {
		for how, undo := range map[string]string{kube.ByLoginAt: "run ploceus logout and sign in again", kube.ByAdmin: "run ploceus cluster forget and sign in again"} {
			t.Run(name+" "+how, func(t *testing.T) {
				server, dir, _ := serverAway(t)
				was := recorded(t, how)
				server.cluster, server.authority = c.cluster, c.authority
				said, err := signIn(t, server, serverElsewhere, "")
				if err == nil {
					t.Fatal(said)
				}
				for _, want := range []string{c.cluster, sumOf(t, c.authority), was.Server, was.Certificate, undo} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("no %q in %v", want, err)
					}
				}
				if !strings.HasSuffix(server.got(), "signout Bearer SESSION-MARK") {
					t.Error("the session stays:", server.got())
				}
				if now, _ := record(t); now != was {
					t.Errorf("%+v", now)
				}
				absent(t, dir, loginFile, loginKubeconfig)
			})
		}
	}
}

// Catches: a record of an admin that a sign-in makes its own, which a logout then removes.
func TestARecordOfAnAdminStaysOne(t *testing.T) {
	server, _, _ := serverAway(t)
	was := recorded(t, kube.ByAdmin)
	if said, err := signIn(t, server, serverElsewhere, ""); err != nil {
		t.Fatal(err, said)
	}
	if now, _ := record(t); now != was {
		t.Errorf("%+v", now)
	}
}

// Catches: a session whose record is gone, renewed without a choice into a folder that then refuses it.
func TestAKeptSessionWithoutItsRecordSignsInAnew(t *testing.T) {
	server, dir, _ := serverAway(t)
	keep(t, dir, signedIn{Session: "SESSION-OLD", Until: time.Now().Add(time.Hour), Server: serverElsewhere, Cluster: clusterElsewhere, Authority: server.authority})
	if said, err := signIn(t, server, serverElsewhere, ""); err != nil {
		t.Fatal(err, said)
	}
	if _, chosen := record(t); !chosen || strings.Contains(server.got(), "SESSION-OLD") {
		t.Error(chosen, server.got())
	}
}

// Catches: a sign-in kept before its record, which leaves a session in a folder without the choice.
func TestTheRecordComesBeforeTheSignIn(t *testing.T) {
	server, dir, _ := serverAway(t)
	was := loginWait
	t.Cleanup(func() { loginWait = was })
	loginWait = 3 * time.Second
	w := loginAt(t, server, serverElsewhere, "", true)
	blocked := filepath.Join(dir, loginFile)
	if err := os.MkdirAll(filepath.Join(blocked, "x"), 0o700); err != nil { // a write can't replace it
		t.Fatal(err)
	}
	if res, body := visit(t, "http://"+w.listener+"/?code=good", ""); res.StatusCode != 403 {
		t.Fatal(res.StatusCode, body)
	}
	if err := ends(t, w); err == nil {
		t.Fatal("signed in")
	}
	if _, chosen := record(t); !chosen {
		t.Error("no record")
	}
	if err := os.RemoveAll(blocked); err != nil {
		t.Fatal(err)
	}
	if said, err := signIn(t, server, serverElsewhere, ""); err != nil {
		t.Error(err, said)
	}
}

// Catches: a sign-in kept before its kubeconfig. Cut off between the two, the one that a logout left counts as a key of
// another cluster, and every repeat is refused.
func TestTheKubeconfigComesBeforeTheSignIn(t *testing.T) {
	server, dir, _ := serverAway(t)
	was := loginWait
	t.Cleanup(func() { loginWait = was })
	loginWait = 3 * time.Second
	w := loginAt(t, server, serverElsewhere, "", true)
	blocked := filepath.Join(dir, loginKubeconfig)
	if err := os.MkdirAll(filepath.Join(blocked, "x"), 0o700); err != nil { // a write can't replace it
		t.Fatal(err)
	}
	if res, body := visit(t, "http://"+w.listener+"/?code=good", ""); res.StatusCode != 403 {
		t.Error(res.StatusCode, body)
	}
	if err := ends(t, w); err == nil {
		t.Error("signed in")
	}
	absent(t, dir, loginFile)
	if err := os.RemoveAll(blocked); err != nil {
		t.Fatal(err)
	}
	asFile(t, dir, loginKubeconfig, "https://other.example.test", server.authority) // as it was left
	if said, err := signIn(t, server, serverElsewhere, ""); err != nil {
		t.Error(err, said)
	}
}

// Catches: a logout that leaves the record of a sign-in on one of its paths, or takes that of an admin.
func TestALogoutRemovesTheRecordOfASignIn(t *testing.T) {
	session := func(t *testing.T, dir string, server *stubServer) {
		keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour), Server: serverElsewhere, Cluster: clusterElsewhere, Authority: server.authority})
	}
	for name, prepare := range map[string]func(t *testing.T, dir string, server *stubServer){
		"with a session": session,
		"one that is over": func(t *testing.T, dir string, server *stubServer) {
			session(t, dir, server)
			server.status["signout"] = 401
		},
		"one that the server can't end": func(t *testing.T, dir string, server *stubServer) {
			session(t, dir, server)
			server.status["signout"] = 503
		},
		"an address alone": func(t *testing.T, dir string, _ *stubServer) {
			if err := writeLogin(dir, signedIn{Server: serverElsewhere}); err != nil {
				t.Fatal(err)
			}
		},
		"without a login.json": func(*testing.T, string, *stubServer) {},
	} {
		for how, stays := range map[string]bool{kube.ByLoginAt: false, kube.ByAdmin: true} {
			t.Run(name+" "+how, func(t *testing.T) {
				server, dir, _ := serverAway(t)
				recorded(t, how)
				prepare(t, dir, server)
				_ = Logout(io.Discard)
				if _, chosen := record(t); chosen != stays {
					t.Error("chosen", chosen)
				}
				absent(t, dir, loginFile)
			})
		}
	}
}

// Catches: a session that is over and takes the record with it, and a record that can't be read that keeps a session
// from being ended.
func TestWhatARecordDoesAtAnEndedSession(t *testing.T) {
	server, dir, _ := serverAway(t)
	recorded(t, kube.ByLoginAt)
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour), Server: serverElsewhere, Cluster: clusterElsewhere, Authority: server.authority})
	server.status["key"] = 401
	_ = Credentials(io.Discard, time.Now)
	if _, chosen := record(t); !chosen {
		t.Error("the record went with the session")
	}
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour), Server: serverElsewhere, Cluster: clusterElsewhere, Authority: server.authority})
	if err := os.WriteFile(kube.ChoiceFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := &lines{}
	if err := Logout(out); err == nil || !strings.Contains(err.Error(), kube.ChoiceFile()) || out.String() != "signed out\n" ||
		!strings.HasSuffix(server.got(), "signout Bearer s") {
		t.Error(err, out.String(), server.got())
	}
	absent(t, dir, loginFile)
}

// Catches: a command after a logout that says "non-local" and nothing about signing in.
func TestAfterALogoutItSaysToSignIn(t *testing.T) {
	server, dir, _ := serverAway(t)
	if said, err := signIn(t, server, serverElsewhere, ""); err != nil {
		t.Fatal(err, said)
	}
	if err := Logout(io.Discard); err != nil {
		t.Fatal(err)
	}
	const want = "you aren't signed in: run ploceus login <address>"
	if _, err := kube.Developer("alpha"); err == nil || err.Error() != want {
		t.Error(err)
	}
	// Nor with a session, once somebody removed a damaged record.
	if err := writeLogin(dir, signedIn{Server: serverElsewhere}); err != nil {
		t.Fatal(err)
	}
	if _, err := kube.Developer("alpha"); err == nil || err.Error() != want {
		t.Error("with a login.json:", err)
	}
}

// Catches: a login without an address that goes to the local cluster from a folder of another.
func TestWithoutAnAddressAFolderElsewhereGoesNowhere(t *testing.T) {
	for how, want := range map[string]string{kube.ByLoginAt: "ploceus login " + serverElsewhere, kube.ByAdmin: "ploceus login <address>"} {
		server, _, _ := serverAway(t)
		recorded(t, how)
		was := loginWait
		loginWait = time.Second // what isn't refused at once ends too
		out := &lines{}
		err := Login(out, "", "", true, time.Now)
		loginWait = was
		if err == nil || !strings.Contains(err.Error(), "name the address of its server") || !strings.HasSuffix(err.Error(), want) ||
			out.String() != "" || len(server.hosts) != 0 {
			t.Error(how, err, out.String())
		}
	}
}

// Catches: a server elsewhere that doesn't answer, with advice about the local cluster.
func TestAServerElsewhereThatDoesntAnswer(t *testing.T) {
	_, _, _ = serverAway(t)
	gone := httptest.NewTLSServer(http.NotFoundHandler())
	leadsTo(t, gone, gone.Listener.Addr().String())
	gone.Close()
	err := Login(&lines{}, serverElsewhere, "", true, time.Now)
	if err == nil || !strings.Contains(err.Error(), "the server doesn't answer at "+serverElsewhere+" (") || strings.Contains(err.Error(), "local/up.sh") {
		t.Error(fmt.Sprint(err))
	}
}
