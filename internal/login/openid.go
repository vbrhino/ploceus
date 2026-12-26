package login

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// openID signs in with an OpenID Connect provider, with the code flow. Who somebody is comes from the ID token of the
// token endpoint. Its signature isn't checked: it comes straight from the provider, and TLS proves that.
type openID struct {
	Settings
	endpoints
}

// endpoints is what discovery says about a provider.
type endpoints struct {
	authorize, token string
	post             bool // the secret goes in the form, not in the Authorization header
}

// How long an answer of discovery counts. A failure counts for a while too: anybody can start a sign-in, which may not
// turn into a request to the provider each time.
const (
	keptFor       = 5 * time.Minute
	failedKeptFor = 10 * time.Second
)

// discovery is what was asked last, by the issuer as written: the settings can name another one without a restart.
var discovery = struct {
	sync.Mutex // held while asking, so that many sign-ins at once ask once
	kept       map[string]kept
}{kept: map[string]kept{}}

type kept struct {
	endpoints
	err   error
	until time.Time
}

var clock = time.Now

func discovered(s Settings) (Provider, error) {
	discovery.Lock()
	defer discovery.Unlock()
	k, there := discovery.kept[s.OpenID]
	if !there || !clock().Before(k.until) {
		k.endpoints, k.err = discover(s.OpenID)
		life := keptFor
		if k.err != nil {
			life = failedKeptFor
		}
		k.until = clock().Add(life) // from the answer: a provider that is silent takes as long as its failure is kept
		discovery.kept[s.OpenID] = k
	}
	if k.err != nil {
		return nil, k.err
	}
	return openID{s, k.endpoints}, nil
}

// discover asks a provider for its addresses (OpenID Connect Discovery 1.0).
func discover(issuer string) (endpoints, error) {
	req, err := http.NewRequestWithContext(context.Background(), "GET", strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return endpoints{}, failed(0, err)
	}
	var d struct {
		Issuer    string   `json:"issuer"`
		Authorize string   `json:"authorization_endpoint"`
		Token     string   `json:"token_endpoint"`
		Methods   []string `json:"token_endpoint_auth_methods_supported"`
	}
	status, err := do(req, &d)
	if status == http.StatusNotFound {
		return endpoints{}, errors.New("the provider answers with status 404 to discovery; an admin checks issuer, which is written as the provider does")
	}
	if err != nil || status != http.StatusOK {
		return endpoints{}, failed(status, err)
	}
	if d.Issuer != issuer {
		return endpoints{}, errors.New("the provider names another issuer than the setting; an admin writes issuer exactly as the provider does")
	}
	https := strings.HasPrefix(strings.ToLower(issuer), "https:")
	if !usable(d.Authorize, https, true) || !usable(d.Token, https, false) {
		return endpoints{}, errors.New("the provider gives no address to sign in at that can be used: authorization_endpoint and token_endpoint, with https; an admin checks issuer")
	}
	return endpoints{d.Authorize, d.Token, slices.Contains(d.Methods, "client_secret_post") && !slices.Contains(d.Methods, "client_secret_basic")}, nil
}

// usable says whether the browser, or the secret, may go to an address that a provider gave.
func usable(address string, https, query bool) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || strings.Contains(address, "#") || !query && (u.RawQuery != "" || u.ForceQuery) {
		return false
	}
	return u.Scheme == "https" || !https && u.Scheme == "http"
}

func (o openID) SignInURL(key string) string {
	u, err := url.Parse(o.authorize)
	if err != nil { // usable has parsed it
		return ""
	}
	q := u.Query()
	for name, value := range map[string]string{"response_type": "code", "client_id": o.ClientID, "redirect_uri": o.redirect(), "scope": "openid profile",
		"state": hash("state:" + key), "nonce": hash("nonce:" + key), "code_challenge": hash(key), "code_challenge_method": "S256"} {
		q.Set(name, value)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Identify swaps the code for an ID token and reads who that is. The access token that comes along is dropped.
func (o openID) Identify(ctx context.Context, code, state, key string) (Identity, error) {
	if err := started(state, key); err != nil {
		return Identity{}, err
	}
	token, err := o.exchange(ctx, code, key)
	if err != nil {
		return Identity{}, err
	}
	return o.who(token, key, clock())
}

func (o openID) exchange(ctx context.Context, code, key string) (string, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {o.redirect()}, "code_verifier": {key}}
	if o.post {
		form.Set("client_id", o.ClientID)
		form.Set("client_secret", o.Secret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", o.token, strings.NewReader(form.Encode()))
	if err != nil {
		return "", failed(0, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !o.post {
		req.SetBasicAuth(url.QueryEscape(o.ClientID), url.QueryEscape(o.Secret)) // RFC 6749, 2.3.1
	}
	var t struct {
		ID string `json:"id_token"`
	}
	switch status, err := do(req, &t); {
	case status == http.StatusBadRequest: // also what a wrong secret in the form can get
		return "", Refused("the provider refused this sign-in; start again, and if it stays an admin checks the client secret")
	case status == http.StatusUnauthorized:
		return "", Refused("the provider refused the client; an admin checks the client secret")
	case err != nil || status != http.StatusOK:
		return "", failed(status, err)
	}
	return t.ID, nil
}

// who checks an ID token (OpenID Connect Core 1.0, 3.1.3.7) and gives the account in it. A refusal holds nothing of it.
func (o openID) who(token, key string, now time.Time) (Identity, error) {
	claims, err := parts(token)
	if err != nil {
		return Identity{}, err
	}
	if err := o.meant(claims, key, now); err != nil {
		return Identity{}, err
	}
	sub, ok := claim[string](claims, "sub")
	if _, usable := people.Subject(false, sub); !ok || sub == "" || !usable { // as "people add" takes it
		return Identity{}, Refused("the ID token has no usable sub; an admin checks the provider")
	}
	preferred, _ := claim[string](claims, "preferred_username")
	name, _, _ := strings.Cut(preferred, "@")
	if name = shownName(name); name == "" {
		name = shownName(sub)
	}
	return Identity{o.Issuer, sub, name}, nil
}

// shownName is a name on one line, that no command takes for a flag.
func shownName(s string) string { return strings.TrimLeft(kube.OneLine(s, 60), "- ") }

// parts gives the claims of a signed token. Claims are a map, so that only their exact names count.
func parts(token string) (map[string]json.RawMessage, error) {
	broken := Refused("the ID token of the provider can't be read; an admin checks the provider")
	encoded := strings.Split(token, ".")
	if len(encoded) != 3 {
		return nil, broken
	}
	var raw [3][]byte
	for i, part := range encoded {
		var err error
		if raw[i], err = base64.RawURLEncoding.DecodeString(part); err != nil || part == "" {
			return nil, broken
		}
	}
	var header, claims map[string]json.RawMessage
	if json.Unmarshal(raw[0], &header) != nil || json.Unmarshal(raw[1], &claims) != nil {
		return nil, broken
	}
	if alg, ok := claim[string](header, "alg"); !ok || alg == "" || strings.EqualFold(alg, "none") {
		return nil, Refused("the ID token isn't signed; an admin turns on signing of ID tokens at the provider")
	}
	return claims, nil
}

// meant says whether a token is of this provider, for this client and for this sign-in, and still counts.
func (o openID) meant(claims map[string]json.RawMessage, key string, now time.Time) error {
	if iss, ok := claim[string](claims, "iss"); !ok || iss != o.OpenID {
		return Refused("the ID token has another issuer than the setting; an admin writes issuer exactly as the provider does")
	}
	audience, ok := claim[[]string](claims, "aud")
	if one, single := claim[string](claims, "aud"); single {
		audience, ok = []string{one}, true
	}
	if !ok || len(audience) == 0 || slices.ContainsFunc(audience, func(a string) bool { return a != o.ClientID }) {
		return Refused("the ID token is for another audience; an admin takes other audiences off the client at the provider, and checks clientID")
	}
	if _, there := claims["azp"]; there {
		if azp, ok := claim[string](claims, "azp"); !ok || azp != o.ClientID {
			return Refused("the ID token was asked for by another client (azp); an admin checks clientID")
		}
	}
	// A minute for clocks that differ.
	if exp, ok := claim[float64](claims, "exp"); !ok || exp <= float64(now.Add(-time.Minute).Unix()) {
		return Refused("the ID token has expired or has no expiry; start again, and if it stays an admin checks the clocks")
	}
	if nonce, _ := claim[string](claims, "nonce"); subtle.ConstantTimeCompare([]byte(nonce), []byte(hash("nonce:"+key))) != 1 {
		return Refused("the ID token is not of this sign-in (nonce); start again")
	}
	return nil
}

func claim[T any](claims map[string]json.RawMessage, name string) (T, bool) {
	var v T
	raw, there := claims[name]
	return v, there && json.Unmarshal(raw, &v) == nil
}
