// Package standin speaks the calls of GitHub and of an OpenID Connect provider that a sign-in makes, for the local
// cluster and for tests. It checks nobody: whoever reaches it, and has its word when it has one, is who they say they
// are. Nothing of the platform may import it.
package standin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Config is what the app of the stand-in was made with.
type Config struct {
	ClientID string
	Secret   string // empty: any is taken
	Back     string // the callbacks, apart by spaces
	Issuer   string // of OpenID Connect; empty: from the request
	Browser  string // where the browser reaches it for OpenID Connect; empty: at the issuer
	Word     string // asked for before a code is given; empty: none is asked, which is for tests
}

type account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

type grant struct {
	account
	challenge, redirect, nonce string
}

type standin struct {
	Config
	mu     sync.Mutex
	codes  map[string]grant
	tokens map[string]account
}

// Handler serves the stand-in.
func Handler(c Config) http.Handler {
	s := &standin{Config: c, codes: map[string]grant{}, tokens: map[string]account{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login/oauth/authorize", s.authorize)
	mux.HandleFunc("POST /login/oauth/authorize", s.authorize)
	mux.HandleFunc("POST /login/oauth/access_token", s.exchange)
	mux.HandleFunc("GET /user", s.user)
	mux.HandleFunc("GET /users/{name}", accountOf)
	mux.HandleFunc("GET /.well-known/openid-configuration", s.discovery)
	mux.HandleFunc("GET /oidc/authorize", s.openIDAuthorize)
	mux.HandleFunc("POST /oidc/authorize", s.openIDAuthorize)
	mux.HandleFunc("POST /oidc/token", s.openIDToken)
	return mux
}

func random() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // it never fails
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// callback says whether this is one of the callbacks of the app.
func (s *standin) callback(asked string) bool {
	return slices.ContainsFunc(strings.Fields(s.Back), func(back string) bool { return same(asked, back) })
}

// same compares two callbacks as GitHub does: on 127.0.0.1 the port doesn't count.
func same(asked, given string) bool {
	a, errA := url.Parse(asked)
	g, errG := url.Parse(given)
	if errA != nil || errG != nil {
		return false
	}
	if a.Hostname() == "127.0.0.1" && g.Hostname() == "127.0.0.1" {
		a.Host, g.Host = "127.0.0.1", "127.0.0.1"
	}
	return a.String() == g.String()
}

var page = template.Must(template.New("").Parse(`<!DOCTYPE html>
<meta charset="utf-8"><meta name="color-scheme" content="dark"><title>Stand-in for GitHub</title>
<h1>Stand-in for GitHub</h1>
<p style="color:#ff6b9e"><strong>This checks nobody.</strong> Whoever reaches this page and has its word is who they say they are. For a local cluster only.</p>
<form method="post" action="?">
{{range $name, $value := .}}<input type="hidden" name="{{$name}}" value="{{index $value 0}}">
{{end}}<p><label>Word <input name="word" required type="password" autocomplete="off"></label> — it is in <code>.state/stand-in-word</code> of the checkout
<p><label>Name <input name="name" required pattern="[A-Za-z0-9\-]{1,39}"></label>
<p><label>Number <input name="id" required type="number" min="1"></label>
<p><button>Sign in</button>
</form>`))

// asked is what a request for a code says: the form posts it, so that the word is in no address; a link has it in its
// query.
func asked(r *http.Request) url.Values {
	if r.Method != http.MethodPost {
		return r.URL.Query()
	}
	_ = r.ParseForm() // what can't be read is missing
	return r.PostForm
}

// authorize gives a code for the account that was typed, or that "as=name:number" names.
func (s *standin) authorize(w http.ResponseWriter, r *http.Request) {
	q := asked(r)
	redirect := q.Get("redirect_uri")
	switch {
	case q.Get("client_id") != s.ClientID:
		http.Error(w, "unknown client", http.StatusNotFound)
		return
	case !s.callback(redirect):
		http.Error(w, "The redirect_uri is not associated with this application.", http.StatusBadRequest)
		return
	case q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		http.Error(w, "a code_challenge with S256 is needed", http.StatusBadRequest)
		return
	}
	name, number := q.Get("name"), q.Get("id")
	if as := q.Get("as"); as != "" {
		name, number, _ = strings.Cut(as, ":")
	}
	if name == "" && number == "" {
		for _, k := range []string{"as", "name", "id", "word"} {
			q.Del(k)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = page.Execute(w, q)
		return
	}
	if s.Word != "" && subtle.ConstantTimeCompare([]byte(q.Get("word")), []byte(s.Word)) != 1 {
		http.Error(w, "this needs the word of the stand-in, which is in .state/stand-in-word of the checkout", http.StatusForbidden)
		return
	}
	id, err := strconv.ParseInt(number, 10, 64)
	to, bad := url.Parse(redirect)
	if err != nil || id <= 0 || name == "" || bad != nil {
		http.Error(w, "give a name and a number above 0", http.StatusBadRequest)
		return
	}
	code := random()
	s.mu.Lock()
	s.codes[code] = grant{account{id, name}, q.Get("code_challenge"), redirect, q.Get("nonce")}
	s.mu.Unlock()
	back := to.Query()
	back.Set("code", code)
	back.Set("state", q.Get("state"))
	to.RawQuery = back.Encode()
	status := http.StatusFound
	if r.Method == http.MethodPost {
		status = http.StatusSeeOther // the browser asks the callback without what it posted
	}
	http.Redirect(w, r, to.String(), status)
}

// redeem uses up the code of a request, and says whether it came with the verifier and the callback of that code.
func (s *standin) redeem(r *http.Request) (grant, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, known := s.codes[r.PostFormValue("code")]
	delete(s.codes, r.PostFormValue("code")) // a code works once
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	return g, known && base64.RawURLEncoding.EncodeToString(sum[:]) == g.challenge && same(r.PostFormValue("redirect_uri"), g.redirect)
}

func (s *standin) exchange(w http.ResponseWriter, r *http.Request) {
	g, known := s.redeem(r)
	secret := r.PostFormValue("client_secret")
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.PostFormValue("client_id") != s.ClientID || secret == "" || s.Secret != "" && secret != s.Secret:
		fmt.Fprint(w, `{"error":"incorrect_client_credentials"}`)
	case !known:
		fmt.Fprint(w, `{"error":"bad_verification_code"}`)
	default:
		token := random()
		s.mu.Lock()
		s.tokens[token] = g.account
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": token, "token_type": "bearer"})
	}
}

// accountOf answers for whoever never signed in: the stand-in knows nobody, so the number is what the name ends in.
func accountOf(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	id, err := strconv.ParseInt(name[strings.LastIndex(name, "-")+1:], 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "login": name, "created_at": "2011-01-25T18:44:36Z"})
}

func (s *standin) user(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	a, known := s.tokens[token]
	s.mu.Unlock()
	if !known {
		http.Error(w, "Bad credentials", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(a)
}
