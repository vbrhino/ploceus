package api

// Whom an environment is shared with, and what an admin of a team decides about people.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/people"
)

// alphaNow is alpha in blue with a resourceVersion, shared with these.
func alphaNow(person, team, shared string) string {
	return strings.Replace(env("alpha", "1234abcd-0000", person, team, shared), `"uid"`, `"resourceVersion":"7","uid"`, 1)
}

// sharing is a cluster where the lock reads these people, and a patch of alpha changes what it is shared with. With a
// file "meanwhile" the first patch meets a conflict, and alpha is that file from then on.
func sharing(t *testing.T, d people.Directory, shared string) (s *Service, patches func() string) {
	t.Helper()
	world(t, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		// Slow, so that two who don't wait for each other both read what is there before either writes.
		`*"get -o json namespace alpha"*) if [ -e "$PLOCEUS_HOME/slow" ]; then sleep 0.3; fi; cat "$PLOCEUS_HOME/alpha";;`,
		`*"patch namespace alpha"*) for last; do :; done; printf '%s\n' "$last" >> "$PLOCEUS_HOME/patches"
if [ -e "$PLOCEUS_HOME/meanwhile" ]; then mv "$PLOCEUS_HOME/meanwhile" "$PLOCEUS_HOME/alpha"; echo 'Error from server (Conflict): the object has been modified' >&2; exit 1; fi
new=$(printf %s "$last" | sed -n 's/.*"ploceus.dev\/shared-with":"\([^"]*\)".*/\1/p')
sed "s/shared-with\":\"[^\"]*\"/shared-with\":\"$new\"/" "$PLOCEUS_HOME/alpha" > "$PLOCEUS_HOME/alpha.$$" && mv "$PLOCEUS_HOME/alpha.$$" "$PLOCEUS_HOME/alpha";;`)
	put(t, "people", storedAs(t, d))
	put(t, "alpha", alphaNow(keys["owner"], "blue", shared))
	s, _ = populated()
	s.Audit = &notes{}
	return s, func() string {
		raw, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "patches"))
		return string(raw)
	}
}

func shareWith(s *Service, role, action, key, login string) *httptest.ResponseRecorder {
	return as(s, role, "POST", "/api/environments/alpha", `{"action":"`+action+`","person":"`+key+`","login":"`+login+`"}`)
}

func annotation(list string) string {
	return `{"metadata":{"annotations":{"ploceus.dev/shared-with":` + list + `},"resourceVersion":"7"}}` + "\n"
}

// Catches: an environment shared with who can't have it, an answer that tells who is known or blocked, a share of
// another name than shown, one that is written again, and a text that is no key kept.
func TestWhoCanBeGivenAShare(t *testing.T) {
	nobody := strings.Repeat("0", 20)
	there := people.NotThere("blue") + "\n"
	for name, c := range map[string]struct {
		key, login, shared string
		status             int
		said, patch        string
	}{
		"of another team": {keys["elsewhere"], "elsewhere", "", 404, there, ""},
		"blocked":         {keys["blocked"], "blocked", "", 404, there, ""},
		"waiting":         {keys["eve"], "eve", "", 404, there, ""},
		"unknown":         {nobody, "nobody", "", 404, there, ""},
		"left the team":   {keys["left"], "left", "", 404, there, ""},
		"the owner":       {keys["owner"], "owner", "", 400, "environment alpha is theirs already\n", ""},
		"another name":    {keys["member"], "rob", "", 400, "the name of this account is member now, not rob; look at the list again\n", ""},
		"shared already":  {keys["member"], "member", keys["member"], 200, "{}\n", ""},
		"a member": {keys["member"], "member", "x," + keys["shared"], 200, "{}\n",
			annotation(`"` + keys["shared"] + "," + keys["member"] + `"`)},
	} {
		s, patches := sharing(t, everybody(), c.shared)
		res := shareWith(s, "owner", "share", c.key, c.login)
		if res.Code != c.status || res.Body.String() != c.said || patches() != c.patch {
			t.Errorf("%s: %d %s, patches %q", name, res.Code, res.Body, patches())
		}
		_ = os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "patches"))
	}
}

// Catches: a share or a take back by a right that ended since the door looked, and one of an environment of nobody.
func TestASharingIsDecidedUnderTheLock(t *testing.T) {
	out := everybody()
	delete(out.Teams["blue"].Roles, keys["owner"])
	for _, action := range []string{"share", "unshare"} {
		s, patches := sharing(t, out, keys["shared"])
		res := shareWith(s, "owner", action, keys["member"], "member")
		if res.Code != 404 || res.Body.String() != noEnvironment("alpha").Error()+"\n" || patches() != "" {
			t.Errorf("%s: %d %s, patches %q", action, res.Code, res.Body, patches())
		}
	}
	s, patches := sharing(t, everybody(), "")
	put(t, "alpha", alphaNow("", "", ""))
	res := shareWith(s, "global", "share", keys["member"], "member")
	if res.Code != 409 || !strings.Contains(res.Body.String(), "belongs to nobody") || patches() != "" {
		t.Errorf("of nobody: %d %s, patches %q", res.Code, res.Body, patches())
	}
	s, patches = sharing(t, everybody(), "")
	put(t, "people", "")
	res = shareWith(s, "owner", "share", keys["member"], "member")
	if res.Code != 503 || res.Body.String() != "who may sign in can't be read; try again\n" || patches() != "" {
		t.Errorf("unreadable: %d %s", res.Code, res.Body)
	}
}

// Catches: a write that loses what somebody else wrote since it was read.
func TestAShareMeetsAConflictAndReadsAgain(t *testing.T) {
	s, patches := sharing(t, everybody(), "")
	put(t, "meanwhile", alphaNow(keys["owner"], "blue", keys["shared"]))
	res := shareWith(s, "owner", "share", keys["member"], "member")
	lines := strings.Split(strings.TrimSpace(patches()), "\n")
	if res.Code != 200 || len(lines) != 2 || lines[1]+"\n" != annotation(`"`+keys["shared"]+","+keys["member"]+`"`) {
		t.Errorf("%d %s, patches %q", res.Code, res.Body, lines)
	}
}

// Catches: of two shares at once one lost.
func TestTwoSharesAtOnceAreBothKept(t *testing.T) {
	s, _ := sharing(t, everybody(), "")
	put(t, "slow", "yes")
	mux := Mux(s.Routes())
	var wg sync.WaitGroup
	for _, role := range []string{"member", "shared"} {
		wg.Go(func() {
			res := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/api/environments/alpha", strings.NewReader(`{"action":"share","person":"`+keys[role]+`","login":"`+role+`"}`))
			req.Header.Set("Authorization", "Bearer "+keys["owner"]+".t")
			mux.ServeHTTP(res, req)
			if res.Code != 200 {
				t.Errorf("%d %s", res.Code, res.Body)
			}
		})
	}
	wg.Wait()
	now, err := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "alpha"))
	if err != nil || !strings.Contains(string(now), keys["member"]) || !strings.Contains(string(now), keys["shared"]) {
		t.Error(err, string(now))
	}
}

// Catches: a log that names whomever the request says, and a share that is given up without saying what to do.
func TestASharingIsWrittenDownAsKnownAndGivenUpByName(t *testing.T) {
	s, _ := sharing(t, everybody(), keys["member"])
	log := &notes{}
	s.Audit = log
	if res := shareWith(s, "owner", "unshare", keys["member"], "somebody else"); res.Code != 200 {
		t.Fatal(res.Code, res.Body)
	}
	if len(log.entries) != 1 || log.entries[0].What != "member" || log.entries[0].Detail != keys["member"] {
		t.Errorf("%+v", log.entries)
	}
	s, _ = sharing(t, everybody(), "")
	world(t, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"patch namespace alpha"*) echo 'Error from server (Conflict): the object has been modified' >&2; exit 1;;`)
	put(t, "people", storedAs(t, everybody()))
	put(t, "alpha", alphaNow(keys["owner"], "blue", ""))
	res := shareWith(s, "owner", "share", keys["member"], "member")
	if res.Code != 409 || res.Body.String() != "environment alpha kept changing while it was shared; try again\n" {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a share of who left the team that can't be taken back, an empty annotation left behind, a write where nothing
// changes, and an answer that doesn't say what goes on.
func TestTakingAShareBack(t *testing.T) {
	for name, c := range map[string]struct{ shared, patch string }{
		"the last one, of who left": {keys["left"], annotation("null")},
		"one of two":                {keys["left"] + "," + keys["member"], annotation(`"` + keys["member"] + `"`)},
		"one that isn't there":      {keys["member"], ""},
	} {
		s, patches := sharing(t, everybody(), c.shared)
		res := shareWith(s, "owner", "unshare", keys["left"], "")
		want := `{"left":["What they started in this environment goes on, and so do the keys of its pods, which they may have copied: cleaning it up ends both"]`
		want += "}\n"
		if res.Code != 200 || res.Body.String() != want || patches() != c.patch {
			t.Errorf("%s: %d %s, patches %q", name, res.Code, res.Body, patches())
		}
		_ = os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "patches"))
	}
}

// Catches: a laptop that shares, where nobody signs in and nothing is checked.
func TestALaptopSharesNothing(t *testing.T) {
	calls := world(t)
	s := &Service{Laptop: &laptop{}}
	for _, action := range []string{"share", "unshare"} {
		res := ask(s, "POST", "/api/environments/alpha", `{"action":"`+action+`","person":"`+keys["member"]+`","login":"member"}`)
		if res.Code != http.StatusConflict || res.Body.String() != "there is no sign-in on your own machine\n" {
			t.Errorf("%s: %d %s", action, res.Code, res.Body)
		}
	}
	if made := calls(); slices.ContainsFunc(strings.Split(made, "\n"), changing.MatchString) {
		t.Errorf("calls %s", made)
	}
}

// Catches: an admin of a team shown who waits for another, or who has no role in theirs: who was refused asked for it.
func TestAnAdminOfATeamListsTheirPeople(t *testing.T) {
	world(t)
	d := everybody()
	now := time.Now().UTC().Format(time.RFC3339)
	d.People["gina"] = people.Person{Key: "gina", Issuer: issuer, Login: "gina", State: people.Waiting, Team: "green", Asked: now}
	d.People["rita"] = people.Person{Key: "rita", Issuer: issuer, Login: "rita", State: people.Refused, Team: "blue", Decided: now}
	s, _ := populated()
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	names := func(path string) []string {
		res := as(s, "admin", "GET", path, "")
		var found []string
		for _, name := range append([]string{"eve", "gina", "rita"}, roles...) {
			if strings.Contains(res.Body.String(), `"name":"`+name+`"`) {
				found = append(found, name)
			}
		}
		return found
	}
	if got := names("/api/people"); !slices.Equal(got, []string{"eve"}) {
		t.Error("waiting", got)
	}
	// Those with a role in blue, the blocked one too.
	if got := names("/api/people/decided"); !slices.Equal(got, []string{"member", "shared", "owner", "admin", "blocked"}) {
		t.Error("decided", got)
	}
	// Catches: a global admin shown only who has a role in a team.
	all := as(s, "global", "GET", "/api/people/decided", "").Body.String()
	if !strings.Contains(all, `"name":"rita"`) || !strings.Contains(all, `"name":"outsider"`) {
		t.Error("global", all)
	}
}

// Catches: a refusal under the lock that is answered as a mistake of the input or as a failure of the server.
func TestAnAdminOfATeamWhoLostThatBeforeTheWrite(t *testing.T) {
	stored := func(change func(*people.Directory)) people.Directory {
		d := everybody()
		change(&d)
		return d
	}
	member := func(d *people.Directory) { d.Teams["blue"].Roles[keys["admin"]] = people.Member }
	for name, c := range map[string]struct {
		stored     people.Directory
		path, body string
		status     int
		said       string
	}{
		"a decision": {stored(member), "/api/people/" + keys["eve"], `{"action":"refuse","login":"eve"}`, 403, people.OnlyAdminsOrTeam},
		"asks for another team meanwhile": {stored(func(d *people.Directory) {
			p := d.People[keys["eve"]]
			p.Team = "green"
			d.People[keys["eve"]] = p
		}), "/api/people/" + keys["eve"], `{"action":"approve","login":"eve","team":"blue"}`, 404, people.NoSuchPerson},
		"a change": {stored(member), "/api/teams/blue", `{"action":"drop","person":"` + keys["member"] + `","login":"member"}`, 403, people.OnlyAdminsOrTeam},
		"a change of who is gone": {stored(func(d *people.Directory) { delete(d.Teams["blue"].Roles, keys["member"]) }),
			"/api/teams/blue", `{"action":"drop","person":"` + keys["member"] + `","login":"member"}`, 404, people.NotThere("blue")},
	} {
		world(t, `*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`)
		put(t, "people", storedAs(t, c.stored))
		s, _ := populated()
		s.Audit = &notes{}
		res := as(s, "admin", "POST", c.path, c.body)
		if res.Code != c.status || res.Body.String() != c.said+"\n" {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: a share decided while the people are being changed, on who was in the team before.
func TestAShareWaitsForAChangeOfThePeople(t *testing.T) {
	s, patches := sharing(t, everybody(), "")
	out := everybody()
	delete(out.Teams["blue"].Roles, keys["member"])
	without := storedAs(t, out)
	done := make(chan *httptest.ResponseRecorder, 1)
	err := s.People.Hold(t.Context(), people.Itself, func(people.Directory) error {
		go func() { done <- shareWith(s, "owner", "share", keys["member"], "member") }()
		select {
		case res := <-done:
			done <- res
		case <-time.After(2 * time.Second): // long enough for one that doesn't wait
		}
		put(t, "people", without)
		return nil
	})
	if res := <-done; err != nil || res.Code != 404 || patches() != "" {
		t.Errorf("%v %d %s, patches %q", err, res.Code, res.Body, patches())
	}
}
