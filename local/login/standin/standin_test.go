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
