package api

// A change that ends by the limit on a call to the cluster.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

const notKnown = "the cluster didn't answer in time; the change may have arrived, so look before you ask again\n"

// hangsAt makes the calls of the cluster that match pattern hang from here on, until answers is called. asked counts those
// that did.
func hangsAt(t *testing.T, pattern string) (answers func(), asked func() int) {
	t.Helper()
	fake, err := exec.LookPath("kubectl")
	if err != nil {
		t.Fatal(err)
	}
	dir := kubetest.Hanging(t, `case "$*" in `+pattern+`) if [ ! -e answers ]; then echo x >> asked; hang; fi;; esac
exec '`+fake+`' "$@"`)
	answers = func() {
		if err := os.WriteFile(filepath.Join(dir, "answers"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return answers, func() int {
		raw, _ := os.ReadFile(filepath.Join(dir, "asked"))
		return strings.Count(string(raw), "x")
	}
}

// hanged is a server as sharing gives it, whose calls end after a second.
func hanged(t *testing.T) (*Service, *notes, func() string) {
	t.Helper()
	s, patches := sharing(t, everybody(), "")
	log := &notes{}
	s.Audit, s.Limit, s.People.K.Limit = log, time.Second, time.Second
	return s, log, patches
}

// Catches: a change that hangs with the lock of the people taken and holds every other one, one that is said to be done or
// not to have happened, and one that tells what kubectl said.
func TestAChangeThatHangsFreesTheLockAndIsNotKnown(t *testing.T) {
	s, log, _ := hanged(t)
	answers, _ := hangsAt(t, `*"patch namespace alpha"*`)
	begun := time.Now()
	res := shareWith(s, "owner", "share", keys["member"], "member")
	if res.Code != 504 || res.Body.String() != notKnown || time.Since(begun) > 10*time.Second {
		t.Error(res.Code, res.Body, time.Since(begun))
	}
	if len(log.entries) != 1 || log.entries[0].Outcome != "asked" {
		t.Error(log.entries)
	}
	answers()
	if res := shareWith(s, "owner", "share", keys["member"], "member"); res.Code != 200 {
		t.Error("the next one:", res.Code, res.Body)
	}
}

// Catches: a sign-out that says it worked, or that the session stays, after a write that got no answer.
func TestASignOutThatGetsNoAnswerIsNotSaidToHaveWorked(t *testing.T) {
	s, _, _ := hanged(t)
	hangsAt(t, `*"patch configmap person-"*`)
	res := as(s, "member", "POST", "/api/signout", `{}`)
	if res.Code != 504 || res.Body.String() != notKnown {
		t.Error(res.Code, res.Body)
	}
}

// removeBy is the answer when the account of member isn't known to be removed.
func removeBy(say string) string {
	return notKnown + say + ": kubectl -n ploceus-people delete serviceaccount person-" + keys["member"] + "\n"
}

// Catches: a logout of a command line that leaves a key good and doesn't say how to end it, as asked again it doesn't get
// to the account.
func TestASignOutOfATerminalWhoseKeysGetNoAnswer(t *testing.T) {
	s, _, _ := hanged(t)
	hangsAt(t, `*"delete --raw /api/v1/namespaces/ploceus-people/serviceaccounts/"*`)
	res := bare(s, "POST", "/api/signout", `{}`, "Bearer "+keys["member"]+".c")
	if res.Code != 504 || res.Body.String() != removeBy("Your key for Kubernetes works for an hour at most; an admin can end it") {
		t.Error(res.Code, res.Body)
	}
}

// Catches: a block that says it worked while the keys of the person may still be good, one that is left halfway, and a
// removal that is asked twice, with the lock taken for twice the limit.
func TestABlockWhoseKeysGetNoAnswer(t *testing.T) {
	s, log, _ := hanged(t)
	calls := filepath.Join(os.Getenv("PLOCEUS_HOME"), "calls")
	_, hung := hangsAt(t, `*"delete --raw /api/v1/namespaces/ploceus-people/serviceaccounts/"*`)
	res := as(s, "global", "POST", "/api/people/"+keys["member"], `{"action":"block","login":"member","confirm":"member"}`)
	if res.Code != 504 || res.Body.String() != removeBy("Their key for Kubernetes works for an hour at most") {
		t.Error(res.Code, res.Body)
	}
	if len(log.entries) != 1 || log.entries[0].Outcome != "asked" {
		t.Error(log.entries)
	}
	made, err := os.ReadFile(calls)
	if err != nil || !strings.Contains(string(made), "patch configmap person-"+keys["member"]) {
		t.Error("the block isn't written:", err, string(made))
	}
	if n := hung(); n != 1 {
		t.Error("asked to remove", n, "times")
	}
}

// Catches: a change of the server without a limit, and a limit on the page of a laptop.
func TestWhichChangesHaveALimit(t *testing.T) {
	cluster(t)
	for _, c := range []struct {
		s    *Service
		want time.Duration
	}{{&Service{Limit: time.Second}, time.Second}, {&Service{Limit: time.Second, Laptop: &laptop{}}, 0}} {
		keeper, err := c.s.keeper()
		if err != nil {
			t.Fatal(err)
		}
		changer, err := c.s.changer("alpha")
		if err != nil || keeper.Limit != c.want || changer.Limit != c.want {
			t.Error(keeper.Limit, changer.Limit, err)
		}
	}
}

// Catches: a route that turns the errors of the people into its own text, and so says to try again after a write that may
// have arrived.
func TestAWriteOfThePeopleThatGetsNoAnswerIsNotKnown(t *testing.T) {
	for name, c := range map[string]struct{ hangs, role, path, body string }{
		"out of a team": {`*"patch configmap team-"*`, "admin", "/api/teams/blue", `{"action":"drop","person":"` + keys["member"] + `","login":"member"}`},
		"a code":        {`*"patch configmap person-"*`, "member", "/api/terminal", terminalBodies["/api/terminal"]},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := hanged(t)
			hangsAt(t, c.hangs)
			res := as(s, c.role, "POST", c.path, c.body)
			if res.Code != 504 || res.Body.String() != notKnown {
				t.Error(res.Code, res.Body)
			}
		})
	}
}
