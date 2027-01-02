package login

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/local/login/standin"
)

const back = "http://127.0.0.1:18091/"

// against gives settings for a provider that answers at all three addresses.
func against(t *testing.T, provider http.Handler, more string) Settings {
	t.Helper()
	s := httptest.NewServer(provider)
	t.Cleanup(s.Close)
	return read(t, "clientID: app\naddress: http://127.0.0.1:18091\ninsecure: true\nauthorize: "+s.URL+
		"/login/oauth/authorize\ntoken: "+s.URL+"/login/oauth/access_token\napi: "+s.URL+"\n"+more, "stand-in-secret")
}

func files(t *testing.T, settings, secret string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "login.yaml"), filepath.Join(dir, "client-secret")
	for file, text := range map[string]string{a: settings, b: secret} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return a, b
}

func read(t *testing.T, settings, secret string) Settings {
	t.Helper()
	s, err := Read(files(t, settings, secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func provider(s Settings) Provider {
	p, err := s.Provider()
	if err != nil {
		panic(err)
	}
	return p
}

var stand = standin.Config{ClientID: "app", Secret: "stand-in-secret", Back: back}

// browser opens an address of the stand-in as that account, and gives what comes back to the page.
func browser(t *testing.T, address, as string) (code, state string) {
	t.Helper()
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(address + "&as=" + as)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	to, err := res.Location()
	if err != nil {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("%s %s", res.Status, body)
	}
	return to.Query().Get("code"), to.Query().Get("state")
}

// Catches: a login as somebody else: a code that works twice, a link that somebody else made, a code of another attempt.
func TestSignIn(t *testing.T) {
	s := against(t, standin.Handler(stand), "")
	p, ctx := provider(s), context.Background()
	key := NewKey()
	code, state := browser(t, p.SignInURL(key), "alice:1001")
	who, err := p.Identify(ctx, code, state, key)
	if err != nil || who != (Identity{s.Issuer, "1001", "alice"}) {
		t.Fatal(who, err)
	}
	if _, err := p.Identify(ctx, code, state, key); err == nil {
		t.Error("a code works twice")
	}
	code, state = browser(t, p.SignInURL(key), "eve:666")
	mine := NewKey()
	if _, err := p.Identify(ctx, code, state, mine); err == nil {
		t.Error("signed in by a link of somebody else")
	}
	// Refused before anything is sent: the code still works for who started.
	if _, err := p.Identify(ctx, code, state, key); err != nil {
		t.Error("the link of somebody else used up the code", err)
	}
	if _, err := p.Identify(ctx, code, hash("state:"+mine), mine); err == nil {
		t.Error("a code of another attempt is taken")
	}
	wrong := s
	wrong.Secret = "another"
	code, state = browser(t, p.SignInURL(key), "alice:1001")
	var refused Refused
	if _, err := provider(wrong).Identify(ctx, code, state, key); !errors.As(err, &refused) {
		t.Errorf("with another secret: %v", err)
	}
	if !strings.HasPrefix(s.Issuer, "http://127.0.0.1:") || strings.Contains(s.Issuer, "github") {
		t.Errorf("issuer %q", s.Issuer)
	}
}

// Catches: a stand-in that is stricter than GitHub, so that everything seems safe on 127.0.0.1.
func TestAPortOfThisMachineGetsTheCode(t *testing.T) {
	p, key := provider(against(t, standin.Handler(stand), "")), NewKey()
	attack := func(p Provider, to string) string {
		u, err := url.Parse(p.SignInURL(key))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("redirect_uri", to)
		u.RawQuery = q.Encode()
		return u.String()
	}
	code, state := browser(t, attack(p, "http://127.0.0.1:8080/"), "alice:1001")
	if who, err := p.Identify(context.Background(), code, state, key); err != nil || who.Login != "alice" {
		t.Error("another port gets no code, or no session with it:", who, err)
	}
	const named = "http://ui.ploceus.localhost:18088"
	s := against(t, standin.Handler(standin.Config{ClientID: "app", Back: named + "/"}), "")
	s.Address = named
	p = provider(s)
	for _, to := range []string{"http://ui.ploceus.localhost:8080/", "http://x.ploceus.localhost:18088/", back} {
		res, err := http.Get(attack(p, to) + "&as=alice:1001")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %s", to, res.Status)
		}
	}
}

// Catches: a secret or a code that goes on to another address, because an answer of the provider points there.
func TestNoRedirectIsFollowed(t *testing.T) {
	went := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { went = true }))
	defer elsewhere.Close()
	p := provider(against(t, http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect), ""))
	key := NewKey()
	if _, err := p.Identify(context.Background(), "c", hash("state:"+key), key); err == nil || went {
		t.Errorf("%v, followed: %v", err, went)
	}
}

// answers is the stand-in with the answers of GitHub about organisations, or others for what it is given.
func answers(replies map[string]string) http.Handler {
	stand := standin.Handler(stand)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply, is := replies[r.URL.Path]
		if !is {
			stand.ServeHTTP(w, r)
			return
		}
		status, body, _ := strings.Cut(reply, " ")
		switch status {
		case "403":
			w.WriteHeader(http.StatusForbidden)
		case "404":
			w.WriteHeader(http.StatusNotFound)
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = io.WriteString(w, body)
	})
}

func signIn(t *testing.T, s Settings) (Identity, error) {
	t.Helper()
	p, key := provider(s), NewKey()
	code, state := browser(t, p.SignInURL(key), "alice:1001")
	return p.Identify(context.Background(), code, state, key)
}

// Catches: somebody let in who is only invited to the organisation, or in none; or a member who is kept out because the
// first organisation says no; or a 403 read as no membership, so nobody learns that the app may not look; or the words
// of the provider in the error.
func TestOnlyActiveMembersOfAnOrganisation(t *testing.T) {
	const first, second = "/user/memberships/orgs/acme", "/user/memberships/orgs/other"
	const none = "your account is in none of the organisations that may sign in here"
	const hidden = "the provider doesn't let this server see the members of every organisation that may sign in here; an admin installs the GitHub App there, with the permission to read members"
	const marked = "MARK-member"
	both := "organisations: [acme, other]\n"
	for name, c := range map[string]struct {
		orgs    string
		replies map[string]string
		in      bool
		said    string
	}{
		"invited":             {both, map[string]string{first: `200 {"state":"pending"}`, second: "404 "}, false, none},
		"in none":             {both, map[string]string{first: "404 ", second: "404 "}, false, none},
		"404 alone":           {"organisations: [acme]\n", map[string]string{first: "404 "}, false, none},
		"403 alone":           {"organisations: [acme]\n", map[string]string{first: `403 {"message":"` + marked + `"}`}, false, hidden},
		"403 then 404":        {both, map[string]string{first: "403 ", second: "404 "}, false, hidden},
		"404 then 403":        {both, map[string]string{first: "404 ", second: "403 "}, false, hidden},
		"403 then active":     {both, map[string]string{first: "403 ", second: `200 {"state":"active"}`}, true, ""},
		"active then 403":     {both, map[string]string{first: `200 {"state":"active"}`, second: "403 "}, true, ""},
		"active then failing": {both, map[string]string{first: `200 {"state":"active"}`, second: "500 "}, true, ""},
	} {
		_, err := signIn(t, against(t, answers(c.replies), c.orgs))
		var refused Refused
		if c.in {
			if err != nil {
				t.Errorf("%s: kept out: %v", name, err)
			}
			continue
		}
		if err == nil || !errors.As(err, &refused) || err.Error() != c.said {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "MARK") {
			t.Errorf("%s: the words of the provider: %v", name, err)
		}
	}
}

// Catches: a provider that fails, read as "no", or a sign-in that goes on without knowing who it is.
func TestAProviderThatCantSayIsAnError(t *testing.T) {
	const org = "/user/memberships/orgs/acme"
	for name, c := range map[string]struct {
		path, reply, said string
	}{
		"organisations":        {org, "500 ", "status 500"},
		"an unreadable answer": {org, "200 <html>", "can't be read"},
		"too long an answer":   {org, "200 " + strings.Repeat(" ", 1<<20) + `{"state":"active"}`, "can't be read"},
		"no user":              {"/user", "500 ", "status 500"},
		"no number":            {"/user", `200 {"login":"alice"}`, "no account number"},
		"no token":             {"/login/oauth/access_token", "500 ", "status 500"},
	} {
		_, err := signIn(t, against(t, answers(map[string]string{c.path: c.reply}), "organisations: [acme]\n"))
		var refused Refused
		if err == nil || errors.As(err, &refused) || !strings.Contains(err.Error(), c.said) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Catches: a secret, a code, a key or a token of the provider in an error, which goes to a log or a page.
func TestNoSecretInAnError(t *testing.T) {
	const marked = `{"error":"MARK","access_token":"MARK-token","message":"MARK"}`
	for path, reply := range map[string]string{
		"/login/oauth/access_token": `200 {"error":"MARK-secret"}`,
		"/user":                     "500 " + marked,
		"/user/memberships/orgs/a":  "500 " + marked,
	} {
		s := against(t, answers(map[string]string{path: reply}), "organisations: [a]\n")
		p, key := provider(s), "MARK-key"
		code, state := browser(t, p.SignInURL(key), "alice:1001")
		_, err := p.Identify(context.Background(), code, state, key)
		if err == nil || strings.Contains(err.Error(), "MARK") || strings.Contains(err.Error(), code) || strings.Contains(err.Error(), s.Secret) {
			t.Errorf("%s: %v", path, err)
		}
	}
	gone := read(t, "clientID: app\naddress: http://127.0.0.1:18091\ninsecure: true\nauthorize: http://127.0.0.1:1/a\ntoken: http://127.0.0.1:1/MARK\napi: http://127.0.0.1:1\n", "stand-in-MARK")
	key := NewKey()
	if _, err := provider(gone).Identify(context.Background(), "MARK", hash("state:"+key), key); err == nil || strings.Contains(err.Error(), "MARK") {
		t.Error(err)
	}
}

// Catches: a login that checks nobody, in a release.
func TestTheStandInStaysOutside(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "./cmd/...", "./internal/...", "./platform/...")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), "github.com/vbrhino/ploceus/internal/login\n") {
		t.Fatal(err, string(out))
	}
	if strings.Contains(string(out), "github.com/vbrhino/ploceus/local/") {
		t.Error("the program or the platform imports the stand-in")
	}
}
