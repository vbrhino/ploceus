package standin

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Catches: the word asked on the page only, so that the link with "as=", or that of OpenID Connect, still signs in anybody;
// and a page that sends a wrong word along again.
func TestNoCodeWithoutTheWord(t *testing.T) {
	const word = "0123456789abcdef0123456789abcdef"
	handler := Handler(Config{ClientID: "app", Back: "http://ui.example/", Word: word})
	ask := func(path, more string) *httptest.ResponseRecorder {
		query := url.Values{"client_id": {"app"}, "redirect_uri": {"http://ui.example/"}, "code_challenge": {"c"},
			"code_challenge_method": {"S256"}, "response_type": {"code"}, "scope": {"openid"}, "nonce": {"n"}}.Encode()
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest("GET", path+"?"+query+more, nil))
		return res
	}
	for _, path := range []string{"/login/oauth/authorize", "/oidc/authorize"} {
		for _, who := range []string{"&as=alice:1001", "&name=alice&id=1001"} {
			for _, wrong := range []string{"", "&word=", "&word=" + word[1:], "&word=" + word + "0"} {
				res := ask(path, who+wrong)
				if res.Code != http.StatusForbidden || res.Header().Get("Location") != "" || !strings.Contains(res.Body.String(), ".state/stand-in-word") {
					t.Errorf("%s%s%s: %d %s", path, who, wrong, res.Code, res.Body)
				}
			}
			res := ask(path, who+"&word="+word)
			if res.Code != http.StatusFound || !strings.Contains(res.Header().Get("Location"), "code=") || strings.Contains(res.Header().Get("Location"), word) {
				t.Errorf("%s%s with the word: %d %s", path, who, res.Code, res.Header().Get("Location"))
			}
		}
		page := ask(path, "&word=WRONG-word").Body.String()
		if !strings.Contains(page, `name="word"`) || !strings.Contains(page, ".state/stand-in-word") || strings.Contains(page, "WRONG-word") || strings.Contains(page, word) {
			t.Error(page)
		}
	}
}

// Catches: a form that puts the word in the address, the history of the browser and an access log, and a POST that sends
// the word on to the callback.
func TestTheFormPostsTheWord(t *testing.T) {
	const word = "0123456789abcdef0123456789abcdef"
	handler := Handler(Config{ClientID: "app", Back: "http://ui.example/", Word: word})
	query := url.Values{"client_id": {"app"}, "redirect_uri": {"http://ui.example/"}, "code_challenge": {"c"},
		"code_challenge_method": {"S256"}, "response_type": {"code"}, "scope": {"openid"}, "nonce": {"n"}, "state": {"s"}}
	for _, path := range []string{"/login/oauth/authorize", "/oidc/authorize"} {
		page := httptest.NewRecorder()
		handler.ServeHTTP(page, httptest.NewRequest("GET", path+"?"+query.Encode(), nil))
		if !strings.Contains(page.Body.String(), `<form method="post" action="?">`) {
			t.Error(path, page.Body)
		}
		// As the form sends it: the hidden fields and what was typed, to the path alone.
		for typed, status := range map[string]int{word: http.StatusSeeOther, "wrong": http.StatusForbidden} {
			form := url.Values{"name": {"alice"}, "id": {"1001"}, "word": {typed}}
			for name, values := range query {
				form[name] = values
			}
			req := httptest.NewRequest("POST", path+"?", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			to := res.Header().Get("Location")
			if res.Code != status || strings.Contains(to, word) || strings.Contains(to, "word=") ||
				status == http.StatusSeeOther && (!strings.HasPrefix(to, "http://ui.example/?") || !strings.Contains(to, "code=") || !strings.Contains(to, "state=s")) {
				t.Error(path, typed, res.Code, to)
			}
		}
	}
}

// Catches: a stand-in that takes only one of the addresses that the server can have, or any other.
func TestBothCallbacksAreTaken(t *testing.T) {
	handler := Handler(Config{ClientID: "app", Back: "http://127.0.0.1:18091/ http://ui.ploceus.localhost:18088/"})
	for back, status := range map[string]int{
		"http://127.0.0.1:18091/": 302, "http://ui.ploceus.localhost:18088/": 302,
		"http://ui.ploceus.localhost:18089/": 400, "http://ui.ploceus.localhost:18088/a": 400, "http://other.localhost:18088/": 400, "": 400,
	} {
		query := url.Values{"client_id": {"app"}, "redirect_uri": {back}, "code_challenge": {"c"}, "code_challenge_method": {"S256"}, "as": {"alice:1001"}}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest("GET", "/login/oauth/authorize?"+query.Encode(), nil))
		if res.Code != status {
			t.Errorf("%s: %d", back, res.Code)
		}
	}
}
