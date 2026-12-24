package standin

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The same stand-in as an OpenID Connect provider: discovery, and the two calls of the code flow.

// at is the issuer, and where the browser is sent: each from the settings, else from the request.
func (s *standin) at(r *http.Request) (issuer, browser string) {
	issuer, browser = s.Issuer, s.Browser
	if issuer == "" {
		issuer = "http://" + r.Host
	}
	if browser == "" {
		browser = issuer
	}
	return issuer, browser
}

func (s *standin) discovery(w http.ResponseWriter, r *http.Request) {
	issuer, browser := s.at(r)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": strings.TrimSuffix(browser, "/") + "/oidc/authorize",
		"token_endpoint": strings.TrimSuffix(issuer, "/") + "/oidc/token", "token_endpoint_auth_methods_supported": []string{"client_secret_basic"}})
}

func (s *standin) openIDAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_type") != "code" || !slices.Contains(strings.Fields(q.Get("scope")), "openid") || q.Get("nonce") == "" {
		http.Error(w, "response_type code, the scope openid and a nonce are needed", http.StatusBadRequest)
		return
	}
	s.authorize(w, r)
}

func (s *standin) openIDToken(w http.ResponseWriter, r *http.Request) {
	id, secret, basic := r.BasicAuth()
	id, _ = url.QueryUnescape(id)
	secret, _ = url.QueryUnescape(secret)
	w.Header().Set("Content-Type", "application/json")
	if !basic || id != s.ClientID || secret == "" || s.Secret != "" && secret != s.Secret {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"invalid_client"}`)
		return
	}
	g, known := s.redeem(r)
	if !known || r.PostFormValue("grant_type") != "authorization_code" {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
		return
	}
	issuer, _ := s.at(r)
	now := time.Now()
	signed := part(map[string]string{"alg": "HS256", "typ": "JWT"}) + "." + part(map[string]any{"iss": issuer, "aud": s.ClientID,
		"sub": "u-" + strconv.FormatInt(g.ID, 10), "preferred_username": g.Login, "nonce": g.nonce, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix()})
	sum := hmac.New(sha256.New, []byte(secret))
	_, _ = sum.Write([]byte(signed))
	_ = json.NewEncoder(w).Encode(map[string]string{"access_token": random(), "token_type": "Bearer",
		"id_token": signed + "." + base64.RawURLEncoding.EncodeToString(sum.Sum(nil))})
}

func part(v any) string {
	raw, _ := json.Marshal(v) // strings and numbers only
	return base64.RawURLEncoding.EncodeToString(raw)
}
