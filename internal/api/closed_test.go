package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

// shutAlpha is alpha of the world, closed.
func shutAlpha() string {
	return strings.Replace(env("alpha", "1234abcd-0000", keys["owner"], "blue", keys["shared"]), `"labels":{`, `"labels":{"`+kube.ClosedLabel+`":"",`, 1)
}

// Catches: a row that changes a closed environment, or starts what would; one that goes on there although it has to; a
// refusal that says "closed" to who may not change it; and a laptop that doesn't look, or takes what it can't read for
// closed.
func TestAClosedEnvironmentTakesNoWork(t *testing.T) {
	const said = "environment alpha is closed; its owner or an admin of the team has to open it"
	needOpen := []string{"deploy", "destroy", "restart", "sleep", "wake"}
	calls := world(t)
	put(t, "alpha", shutAlpha())
	server, _ := populated()
	machine := &Service{Laptop: &laptop{}}
	var refused []string
	for _, r := range server.Routes() {
		if !r.Changes || !strings.Contains(r.Path, "{ns}") || r.Action == "create" {
			continue
		}
		served := as(server, "owner", r.Method, address(r), bodyOf(r))
		made := calls()
		if closed := served.Code == http.StatusConflict && strings.Contains(served.Body.String(), said); closed != slices.Contains(needOpen, r.Action) {
			t.Errorf("server %s: %d %s", r.Action, served.Code, served.Body)
		} else if closed {
			refused = append(refused, r.Action)
			if slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
				t.Errorf("server %s: calls %s", r.Action, made)
			}
			// Who may not change it hears that, and not that it is closed.
			if res := as(server, "member", r.Method, address(r), bodyOf(r)); res.Code != http.StatusForbidden || strings.Contains(res.Body.String(), "closed") {
				t.Errorf("member %s: %d %s", r.Action, res.Code, res.Body)
			}
		}
		calls()
		if r.Laptop {
			continue
		}
		local := ask(machine, r.Method, address(r), bodyOf(r))
		if closed := local.Code == http.StatusConflict && strings.Contains(local.Body.String(), said); closed != slices.Contains(needOpen, r.Action) {
			t.Errorf("laptop %s: %d %s", r.Action, local.Code, local.Body)
		}
		calls()
	}
	if slices.Sort(refused); !slices.Equal(refused, needOpen) {
		t.Errorf("refused %v", refused)
	}
	// The Namespace can't be read: the action goes to the API server, which says what holds.
	put(t, "alpha", "")
	put(t, "alpha.yaml", " ") // the delete above took the credentials of the laptop
	if res := ask(machine, "POST", "/api/environments/alpha", `{"action":"sleep"}`); res.Code != http.StatusOK {
		t.Errorf("unreadable: %d %s", res.Code, res.Body)
	}
}

// Catches: a list or an environment that doesn't say that it is closed, so that the page offers what is refused.
func TestAClosedEnvironmentSaysSo(t *testing.T) {
	world(t)
	server, _ := populated()
	server.Audit = nil
	machine := &Service{Laptop: &laptop{}}
	for name, c := range map[string]struct {
		alpha string
		want  string
	}{"closed": {shutAlpha(), `"closed":true`}, "open": {env("alpha", "1234abcd-0000", keys["owner"], "blue", keys["shared"]), `"closed":false`}} {
		put(t, "alpha", c.alpha)
		server.recent.drop()
		for where, res := range map[string]string{
			"list":           as(server, "owner", "GET", "/api/environments", "").Body.String(),
			"one":            as(server, "owner", "GET", "/api/environments/alpha", "").Body.String(),
			"one, on laptop": ask(machine, "GET", "/api/environments/alpha", "").Body.String(),
		} {
			// alpha stands first in a list, and beta is open.
			if i := strings.Index(res, `"closed":`); i < 0 || !strings.HasPrefix(res[i:], c.want) {
				t.Errorf("%s, %s: %s", name, where, res)
			}
		}
	}
}
