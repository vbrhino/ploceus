package login

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/local/login/standin"
)

const openIDSettings = "clientID: app\naddress: http://127.0.0.1:18091\ninsecure: true\n"

// forget drops what discovery kept: a test server can get the port of one before it.
func forget(t *testing.T) {
	t.Helper()
	discovery.Lock()
	defer discovery.Unlock()
	clear(discovery.kept)
}

func encoded(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// fake is a provider whose answers a test sets.
type fake struct {
	url     string
	asked   atomic.Int32 // for discovery
	status  atomic.Int32 // of discovery
	change  func(doc map[string]any)
	during  func() // while discovery is asked
	token   http.HandlerFunc
	request *http.Request // the last one for a token
}

func newFake(t *testing.T) *fake {
	t.Helper()
	forget(t)
	f := &fake{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			_ = r.ParseForm()
			f.request = r
			f.token(w, r)
			return
		}
		f.asked.Add(1)
		if f.during != nil {
			f.during()
		}
		if status := f.status.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		doc := map[string]any{"issuer": f.url, "authorization_endpoint": f.url + "/authorize", "token_endpoint": f.url + "/token"}
		if f.change != nil {
			f.change(doc)
		}
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(s.Close)
	f.url = s.URL
	return f
}

func (f *fake) settings(t *testing.T, secret string) Settings {
	t.Helper()
	return read(t, openIDSettings+"issuer: "+f.url+"\n", secret)
}

// gives makes the token endpoint answer with this ID token.
func (f *fake) gives(id string) {
	f.token = func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "a", "id_token": id})
	}
}

// claims are those of a token that is accepted.
func (f *fake) claims(key string) map[string]any {
	return map[string]any{"iss": f.url, "aud": "app", "exp": time.Now().Add(time.Hour).Unix(), "nonce": hash("nonce:" + key), "sub": "s-1"}
}

func identify(t *testing.T, s Settings, key string) (Identity, error) {
	t.Helper()
	p, err := s.Provider()
	if err != nil {
		t.Fatal(err)
	}
	return p.Identify(context.Background(), "the-code", hash("state:"+key), key)
}

// Catches: discovery at another address than that of an issuer with a path, two tenants of one host taken for one, a
// sign-in without PKCE or nonce, and a code that works twice or in somebody else's browser.
func TestSignInWithOpenIDConnect(t *testing.T) {
	forget(t)
	server := httptest.NewUnstartedServer(nil)
	issuer := "http://" + server.Listener.Addr().String() + "/tenant/a"
	server.Config.Handler = http.StripPrefix("/tenant/a", standin.Handler(standin.Config{ClientID: "app", Secret: "stand-in-secret", Back: back, Issuer: issuer}))
	server.Start()
	t.Cleanup(server.Close)
	s := read(t, openIDSettings+"issuer: "+issuer+"\n", "stand-in-secret")
	p, ctx, key := provider(s), context.Background(), NewKey()
	at, err := url.Parse(p.SignInURL(key))
	if err != nil {
		t.Fatal(err)
	}
	q := at.Query()
	if at.Path != "/tenant/a/oidc/authorize" || q.Get("scope") != "openid profile" || q.Get("redirect_uri") != back || q.Get("nonce") != hash("nonce:"+key) ||
		q.Get("state") != hash("state:"+key) || q.Get("code_challenge") != hash(key) || q.Get("code_challenge_method") != "S256" || strings.Contains(at.String(), key) {
		t.Error(at)
	}
	// The stand-in asks for what a provider asks for, and for the secret.
	for _, without := range []string{"scope", "nonce", "response_type"} {
		less := *at
		query := at.Query()
		query.Del(without)
		less.RawQuery = query.Encode()
		res, err := http.Get(less.String())
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Error("without", without, res.Status)
		}
	}
	res, err := http.PostForm(issuer+"/oidc/token", url.Values{"client_id": {"app"}, "client_secret": {"stand-in-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Error("a token without the secret in the header:", res.Status)
	}
	code, state := browser(t, at.String(), "alice:1001")
	var refused Refused
	if _, err := p.Identify(ctx, code, state, NewKey()); !errors.As(err, &refused) || !strings.Contains(err.Error(), "started somewhere else") {
		t.Error("a link of somebody else:", err)
	}
	who, err := p.Identify(ctx, code, state, key)
	if err != nil || who != (Identity{issuer, "u-1001", "alice"}) {
		t.Fatal(who, err)
	}
	if _, err := p.Identify(ctx, code, state, key); !errors.As(err, &refused) || !strings.Contains(err.Error(), "start again, and if it stays") {
		t.Error("a code works twice:", err)
	}
	wrong := s
	wrong.Secret = "another"
	code, state = browser(t, p.SignInURL(key), "alice:1001")
	if _, err := provider(wrong).Identify(ctx, code, state, key); !errors.As(err, &refused) || !strings.Contains(err.Error(), "refused the client") {
		t.Error("another secret:", err)
	}
}

// Catches: a token of another provider, client or sign-in, an old one, or one that isn't signed, that signs somebody in.
func TestATokenThatIsNotForThisSignIn(t *testing.T) {
	f := newFake(t)
	s, key := f.settings(t, "stand-in-s"), NewKey()
	const mark = "MARK-of-the-token"
	signed := map[string]any{"alg": "RS256"}
	token := func(header, claims map[string]any) string {
		return encoded(t, header) + "." + encoded(t, claims) + ".c2ln"
	}
	with := func(changes map[string]any) string {
		claims := f.claims(key)
		for name, value := range changes {
			if value == nil {
				delete(claims, name)
			} else {
				claims[name] = value
			}
		}
		return token(signed, claims)
	}
	for name, id := range map[string]string{
		"as it should be":            with(nil),
		"the client in a list":       with(map[string]any{"aud": []string{"app"}}),
		"the client as azp":          with(map[string]any{"azp": "app"}),
		"expired within the minute":  with(map[string]any{"exp": time.Now().Add(-30 * time.Second).Unix()}),
		"an expiry with a fraction":  with(map[string]any{"exp": float64(time.Now().Unix()) + 100.5}),
		"a claim in another spelled": with(map[string]any{"SUB": mark}),
	} {
		f.gives(id)
		if who, err := identify(t, s, key); err != nil || who.Subject != "s-1" {
			t.Errorf("%s: %v %v", name, who, err)
		}
	}
	good := f.claims(key)
	null := json.RawMessage("null")
	for name, c := range map[string]struct{ id, said string }{
		"another issuer":             {with(map[string]any{"iss": f.url + "/" + mark}), "another issuer"},
		"a slash at the end":         {with(map[string]any{"iss": f.url + "/"}), "another issuer"},
		"no issuer":                  {with(map[string]any{"iss": nil, "Iss": f.url}), "another issuer"},
		"another audience":           {with(map[string]any{"aud": mark}), "another audience"},
		"one more audience":          {with(map[string]any{"aud": []string{"app", mark}}), "another audience"},
		"no audience":                {with(map[string]any{"aud": nil}), "another audience"},
		"an empty audience":          {with(map[string]any{"aud": []string{}}), "another audience"},
		"another client":             {with(map[string]any{"azp": mark}), "another client"},
		"an empty azp":               {with(map[string]any{"azp": null}), "another client"},
		"expired":                    {with(map[string]any{"exp": time.Now().Add(-2 * time.Minute).Unix()}), "expired"},
		"no expiry":                  {with(map[string]any{"exp": nil}), "expired"},
		"an expiry as text":          {with(map[string]any{"exp": "9999999999"}), "expired"},
		"another sign-in":            {with(map[string]any{"nonce": hash("nonce:" + NewKey())}), "nonce"},
		"no nonce":                   {with(map[string]any{"nonce": nil}), "nonce"},
		"no subject":                 {with(map[string]any{"sub": nil, "SUB": "s-1"}), "usable sub"},
		"an empty subject":           {with(map[string]any{"sub": ""}), "usable sub"},
		"a long subject":             {with(map[string]any{"sub": strings.Repeat("a", 256)}), "usable sub"},
		"a space before the subject": {with(map[string]any{"sub": " " + mark}), "usable sub"},
		"a space after the subject":  {with(map[string]any{"sub": mark + " "}), "usable sub"},
		"a subject on lines":         {with(map[string]any{"sub": "a\n" + mark}), "usable sub"},
		"a subject with é":           {with(map[string]any{"sub": "é" + mark}), "usable sub"},
		"not signed":                 {token(map[string]any{"alg": "none"}, good), "isn't signed"},
		"not signed, loudly":         {token(map[string]any{"alg": "NoNe"}, good), "isn't signed"},
		"no algorithm":               {token(map[string]any{"ALG": "RS256"}, good), "isn't signed"},
		"two parts":                  {encoded(t, signed) + "." + encoded(t, good), "can't be read"},
		"five parts":                 {with(nil) + ".c2ln.c2ln", "can't be read"},
		"no signature":               {encoded(t, signed) + "." + encoded(t, good) + ".", "can't be read"},
		"padded":                     {with(nil) + "==", "can't be read"},
		"claims that are none":       {encoded(t, signed) + "." + encoded(t, mark) + ".c2ln", "can't be read"},
		"no token":                   {"", "can't be read"},
	} {
		f.gives(c.id)
		who, err := identify(t, s, key)
		var refused Refused
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), c.said) || strings.Contains(err.Error(), mark) || who != (Identity{}) {
			t.Errorf("%s: %v %v", name, who, err)
		}
	}
}

// Catches: a name or an address of a person kept, a name too long, or one that a command takes for a flag.
func TestTheNameThatIsShown(t *testing.T) {
	f := newFake(t)
	s, key := f.settings(t, "stand-in-s"), NewKey()
	for want, more := range map[string]map[string]any{
		"bea":                         {"preferred_username": "bea@corp.example"},
		"ann":                         {"preferred_username": "--ann"},
		strings.Repeat("a", 57) + "…": {"preferred_username": strings.Repeat("a", 100)},
		"s-1":                         {"preferred_username": "@corp.example", "name": "Ann Smith", "email": "ann@corp.example"},
		"two lines":                   {"preferred_username": "two\nlines"},
		"abc":                         {"sub": "-abc"},
	} {
		claims := f.claims(key)
		for name, value := range more {
			claims[name] = value
		}
		f.gives(encoded(t, map[string]string{"alg": "RS256"}) + "." + encoded(t, claims) + ".c2ln")
		if who, err := identify(t, s, key); err != nil || who.Login != want {
			t.Errorf("%q: %v %v", want, who, err)
		}
	}
}

// Catches: the secret in the form where the provider wants it in the header or the other way around, sent unencoded, or
// shown in an error with what the provider answered.
func TestHowTheClientProvesItself(t *testing.T) {
	const secret = "stand-in-s3 cr:t+%/SECRET"
	for name, c := range map[string]struct {
		methods []string
		post    bool
	}{
		"nothing said": {nil, false},
		"basic":        {[]string{"client_secret_basic"}, false},
		"both":         {[]string{"client_secret_post", "client_secret_basic"}, false},
		"post only":    {[]string{"client_secret_post", "private_key_jwt"}, true},
	} {
		f := newFake(t)
		f.change = func(doc map[string]any) { doc["token_endpoint_auth_methods_supported"] = c.methods }
		for status, said := range map[int]string{400: "start again, and if it stays", 401: "refused the client", 500: "status 500", 200: "can't be read"} {
			f.token = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "not json "+secret)
			}
			_, err := identify(t, f.settings(t, secret), "k")
			if err == nil || !strings.Contains(err.Error(), said) || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("%s, %d: %v", name, status, err)
			}
		}
		id, password, basic := f.request.BasicAuth()
		id, _ = url.QueryUnescape(id)
		password, _ = url.QueryUnescape(password)
		form := f.request.PostForm
		if c.post && (basic || form.Get("client_id") != "app" || form.Get("client_secret") != secret) {
			t.Errorf("%s: %v %v", name, basic, form)
		}
		if !c.post && (id != "app" || password != secret || form.Has("client_id") || form.Has("client_secret")) {
			t.Errorf("%s: %q %q %v", name, id, password, form)
		}
		if form.Get("grant_type") != "authorization_code" || form.Get("code") != "the-code" || form.Get("code_verifier") != "k" || form.Get("redirect_uri") != back {
			t.Errorf("%s: %v", name, form)
		}
	}
}

// Catches: the browser, the code or the secret sent where a provider that isn't the one of the setting says.
func TestDiscoveryThatCantBeTrusted(t *testing.T) {
	f := newFake(t)
	s := f.settings(t, "stand-in-s")
	other := newFake(t)
	refused := func(name, said string) {
		t.Helper()
		forget(t)
		if _, err := s.Provider(); err == nil || !strings.Contains(err.Error(), said) || strings.Contains(err.Error(), "MARK") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		field, value, said string
	}{
		"another issuer":           {"issuer", f.url + "/MARK", "another issuer"},
		"a slash at the end":       {"issuer", f.url + "/", "another issuer"},
		"no sign-in address":       {"authorization_endpoint", "", "no address to sign in"},
		"no token address":         {"token_endpoint", "", "no address to sign in"},
		"a relative address":       {"token_endpoint", "/MARK", "no address to sign in"},
		"an address without host":  {"token_endpoint", "http:///MARK", "no address to sign in"},
		"a user in an address":     {"token_endpoint", "http://MARK@example.org/t", "no address to sign in"},
		"a fragment":               {"authorization_endpoint", "http://example.org/a#MARK", "no address to sign in"},
		"a query for the token":    {"token_endpoint", "http://example.org/t?MARK", "no address to sign in"},
		"something else than http": {"authorization_endpoint", "javascript://MARK/a", "no address to sign in"},
	} {
		f.change = func(doc map[string]any) { doc[c.field] = c.value }
		refused(name, c.said)
	}
	f.change = nil
	for status, said := range map[int32]string{404: "status 404 to discovery; an admin checks issuer", 302: "status 302"} {
		f.status.Store(status)
		refused("an answer of "+said, said)
	}
	f.status.Store(0)
	// A redirect that would lead to a good answer is not followed.
	moved := httptest.NewServer(http.RedirectHandler(other.url+"/.well-known/openid-configuration", http.StatusFound))
	t.Cleanup(moved.Close)
	s = read(t, openIDSettings+"issuer: "+moved.URL+"\n", "stand-in-s")
	other.change = func(doc map[string]any) { doc["issuer"] = moved.URL }
	refused("moved", "status 302")

	// The query of the sign-in address is the provider's and stays.
	f.change = func(doc map[string]any) { doc["authorization_endpoint"] = f.url + "/a?policy=one" }
	forget(t)
	if at := provider(f.settings(t, "stand-in-s")).SignInURL("k"); !strings.Contains(at, "/a?") || !strings.Contains(at, "policy=one") || !strings.Contains(at, "client_id=app") {
		t.Error(at)
	}
}

// Catches: a provider over https that sends the browser or the secret over http, also with insecure.
func TestNoHTTPEndpointUnderHTTPS(t *testing.T) {
	forget(t)
	var issuer, field string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		doc := map[string]string{"issuer": issuer, "authorization_endpoint": issuer + "/a", "token_endpoint": issuer + "/t"}
		if field != "" {
			doc[field] = "http://example.org/x"
		}
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(server.Close)
	was := client.Transport
	client.Transport = server.Client().Transport
	t.Cleanup(func() { client.Transport = was })
	issuer = server.URL
	s := Settings{ClientID: "app", Insecure: true, OpenID: issuer, Issuer: issuer}
	if _, err := s.Provider(); err != nil {
		t.Fatal(err)
	}
	for _, field = range []string{"authorization_endpoint", "token_endpoint"} {
		forget(t)
		if _, err := s.Provider(); err == nil || !strings.Contains(err.Error(), "with https") {
			t.Errorf("%s: %v", field, err)
		}
	}
}

// Catches: a stranger who makes the server ask the provider at each sign-in, an answer or a failure kept for ever, and
// one of an issuer given for another.
func TestDiscoveryIsKept(t *testing.T) {
	a, b := newFake(t), newFake(t)
	now := time.Now()
	clock = func() time.Time { return now }
	t.Cleanup(func() { clock = time.Now })
	first, second := a.settings(t, "stand-in-s"), b.settings(t, "stand-in-s")
	ask := func(s Settings) string {
		p, err := s.Provider()
		if err != nil {
			return "failed"
		}
		return p.SignInURL("k")
	}
	var all sync.WaitGroup
	for range 20 {
		all.Go(func() { ask(first) })
	}
	all.Wait()
	now = now.Add(5*time.Minute - time.Second)
	if got := ask(first); !strings.HasPrefix(got, a.url+"/authorize?") || a.asked.Load() != 1 {
		t.Error("asked again within 5 minutes:", a.asked.Load(), got)
	}
	now = now.Add(time.Second)
	a.status.Store(500)
	if got := ask(first); got != "failed" || a.asked.Load() != 2 {
		t.Error("kept longer than 5 minutes:", a.asked.Load(), got)
	}
	if got := ask(second); !strings.HasPrefix(got, b.url+"/authorize?") {
		t.Error("the failure or the answer of another issuer:", got)
	}
	a.status.Store(0)
	now = now.Add(10*time.Second - time.Nanosecond)
	if got := ask(first); got != "failed" || a.asked.Load() != 2 {
		t.Error("a failure isn't kept:", a.asked.Load(), got)
	}
	now = now.Add(time.Nanosecond)
	if got := ask(first); !strings.HasPrefix(got, a.url+"/authorize?") {
		t.Error("a failure is kept too long:", got)
	}
	// A provider that is silent takes as long to fail as its failure is kept.
	forget(t)
	b.status.Store(500)
	b.during = func() { now = now.Add(failedKeptFor) }
	asked := b.asked.Load()
	ask(second)
	ask(second)
	if b.asked.Load() != asked+1 {
		t.Error("a failure that took long isn't kept:", b.asked.Load()-asked)
	}
}

// Catches: settings for OpenID Connect that open more than meant: an ignored restriction, a provider without https, or
// codes sent to any program of the machine.
func TestWrongSettingsForOpenIDConnectKeepSignInOff(t *testing.T) {
	const good = "clientID: app\naddress: https://ploceus.example\n"
	for name, c := range map[string]struct{ settings, said string }{
		"authorize":            {"issuer: https://idp.example\nauthorize: https://idp.example/a\n", "leave authorize out"},
		"token":                {"issuer: https://idp.example\ntoken: https://idp.example/t\n", "leave token out"},
		"api":                  {"issuer: https://idp.example\napi: https://idp.example\n", "leave api out"},
		"organisations":        {"issuer: https://idp.example\norganisations: [acme]\n", "leave organisations out"},
		"github":               {"issuer: https://github.com\n", "leave issuer out"},
		"github in other case": {"issuer: https://GitHub.com.:443/x\n", "leave issuer out"},
		"github without https": {"insecure: true\nissuer: http://github.com\n", "leave issuer out"},
		"no https":             {"issuer: http://idp.example\n", "insecure: true"},
		"a query":              {"issuer: https://idp.example/?tenant=a\n", "issuer is not an address"},
		"a fragment":           {"issuer: 'https://idp.example/#a'\n", "issuer is not an address"},
		"no host":              {"issuer: idp.example\n", "issuer is not an address"},
	} {
		if _, err := Read(files(t, good+c.settings, "s")); err == nil || !strings.HasPrefix(err.Error(), "sign-in is off: ") || !strings.Contains(err.Error(), c.said) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, insecure := range []string{"", "insecure: true\n"} {
		_, err := Read(files(t, "clientID: app\naddress: https://127.0.0.1:18091\nissuer: https://idp.example\n"+insecure, "s"))
		if err == nil || !strings.Contains(err.Error(), "any port of this machine") {
			t.Error("a loopback address with a real provider:", err)
		}
	}
	// The stored form has no slash at the end; what is compared with the provider is what was written.
	s := read(t, good+"issuer: https://IDP.example/tenant/\n", "s")
	if s.Issuer != "https://idp.example/tenant" || s.OpenID != "https://IDP.example/tenant/" {
		t.Error(s.Issuer, s.OpenID)
	}
}
