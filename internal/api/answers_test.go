package api

import (
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: "is being cleaned up" said of what is clean, a second start of one that runs, and a laptop that answers as if
// it could.
func TestCleanUpSaysWhatIsTrue(t *testing.T) {
	for value, said := range map[string]string{"cleaning": "is being cleaned up", "settling": "in a moment", "clean": "is clean already"} {
		s, written := cleaning(t, everybody(), closedAs(value, keys["owner"]))
		res := cleanUp(s, "owner")
		if res.Code != 200 || !strings.Contains(res.Body.String(), said) || strings.Contains(written(), "patch namespace") {
			t.Errorf("%s: %d %s", value, res.Code, res.Body)
		}
	}
	nothing(t)
	for _, body := range []string{`{"action":"clean","confirm":"alpha"}`, `{"action":"open"}`} {
		res := ask(&Service{Laptop: &laptop{}}, "POST", "/api/environments/alpha", body)
		if res.Code != 409 || !strings.Contains(res.Body.String(), "page of the server") {
			t.Errorf("%s: %d %s", body, res.Code, res.Body)
		}
	}
}

// Catches: a change of an environment made on what was kept of who asks, who lost the right meanwhile.
func TestTheRightIsAskedAgainUnderTheLock(t *testing.T) {
	s, written := cleaning(t, everybody(), closedAs("", keys["owner"]))
	d := everybody()
	delete(d.Teams["blue"].Roles, keys["owner"])
	put(t, "people", storedAs(t, d))
	s.People = &people.Cache{Load: func() (people.Directory, error) { return everybody(), nil }}
	res := cleanUp(s, "owner")
	if made := written(); res.Code != 404 || strings.Contains(made, "patch namespace") {
		t.Errorf("%d %s %s", res.Code, res.Body, made)
	}
}

// Catches: a list that doesn't say who cleaned an environment up, so that its owner doesn't learn that nobody did.
func TestTheListSaysWhoCleanedUp(t *testing.T) {
	for _, by := range []string{"alice", kube.ByItself} {
		noted := `"annotations":{"` + kube.CleanByNote + `":"` + by + `",`
		s, _ := cleaning(t, everybody(), strings.Replace(closedAs("clean", keys["owner"]), `"annotations":{`, noted, 1))
		if body := as(s, "owner", "GET", "/api/environments", "").Body.String(); !strings.Contains(body, `"cleanedBy":"`+by+`"`) {
			t.Errorf("%s: %s", by, body)
		}
	}
}
