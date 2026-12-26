package api

// Who reads which entry of the audit log on the page.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/people"
)

// logOf is a server of everybody, where "shared" leads blue and green, and a team without a name is led by "admin". Its
// log holds these entries, the first is the newest, and one that can't be read.
func logOf(t *testing.T, entries ...audit.Entry) (s *Service, calls func() string) {
	t.Helper()
	calls = cluster(t, `*"configmap ploceus-audit-0"*) sleep 0.2; cat "$PLOCEUS_HOME/log";;`)
	data := map[string]string{"20000101T000000.000Z-bad": "{"}
	for i, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		data[time.Now().Add(-time.Duration(i)*time.Second).UTC().Format("20060102T150405.000Z")+fmt.Sprintf("-%04d", i)] = string(line)
	}
	raw, err := json.Marshal(map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": audit.Name(0)}, "data": data}}})
	if err != nil {
		t.Fatal(err)
	}
	put(t, "log", string(raw))
	d := everybody()
	d.Teams["blue"].Roles[keys["shared"]] = people.TeamAdmin
	d.Teams["green"].Roles[keys["shared"]] = people.TeamAdmin
	d.Teams[""] = people.Team{Roles: map[string]string{keys["admin"]: people.TeamAdmin}}
	s, _ = populated()
	s.People = &people.Cache{Load: func() (people.Directory, error) { return d, nil }}
	return s, calls
}

// entry is one of team, which what names in the answer.
func entry(what, team, env, who string, age time.Duration) audit.Entry {
	return audit.Entry{At: time.Now().Add(-age).UTC().Format(time.RFC3339), Who: who, ID: "the-key", Checked: true, Action: "sleep",
		Env: env, Team: team, What: what, Outcome: "done"}
}

func someEntries() []audit.Entry {
	hand := entry("by-hand", "blue\n", "alpha", "bea\x1b[31m\nroot", 3*24*time.Hour)
	hand.Checked = false
	return []audit.Entry{entry("of-blue", "blue", "alpha", "Owner", time.Hour), entry("of-green", "green", "beta", "carl", 2*time.Hour),
		entry("of-nobody", "", "alpha", "owner", 3*time.Hour), entry("of-gone", "red", "alpha-2", "dan", 48*time.Hour), hand}
}

// readLog asks for the log as one of them.
func readLog(t *testing.T, s *Service, role, query string) (int, AuditLog, string) {
	t.Helper()
	res := as(s, role, "GET", "/api/audit"+query, "")
	var answer AuditLog
	if res.Code == 200 {
		if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
	}
	return res.Code, answer, res.Body.String()
}

func whats(a AuditLog) string {
	var all []string
	for _, e := range a.Entries {
		all = append(all, e.What)
	}
	return strings.Join(all, " ")
}

// Catches: an entry of another team or without a team given to a team admin, also when a team has an empty name or a
// hand-written team only looks like theirs; a member or a blocked one who reads; another order than newest first; or the
// number of unreadable entries told to who doesn't see them all.
func TestWhoReadsWhichEntryOfTheAuditLog(t *testing.T) {
	s, _ := logOf(t, someEntries()...)
	for role, want := range map[string]struct {
		status, unreadable int
		sees               string
	}{
		"global": {200, 1, "of-blue of-green of-nobody of-gone by-hand"},
		"admin":  {200, 0, "of-blue"}, "elsewhere": {200, 0, "of-green"}, "shared": {200, 0, "of-blue of-green"},
		"member": {403, 0, ""}, "blocked": {403, 0, ""},
	} {
		status, answer, body := readLog(t, s, role, "")
		if status != want.status || whats(answer) != want.sees || answer.Unreadable != want.unreadable || answer.More {
			t.Errorf("%s: %d %s", role, status, body)
		}
	}
}

// Catches: a filter without effect or that matches a part, a person whose case decides, a wrong one taken as none, an
// entry without a time dropped by a period, or
// text of the cluster that isn't one line, a name shown as checked, or the key of a person in the answer.
func TestTheAuditLogIsNarrowed(t *testing.T) {
	long := strings.Repeat("n", 50)
	timeless := entry("timeless", "blue", "delta", "eve", 0)
	timeless.At = "once"
	s, _ := logOf(t, append(someEntries(), entry("of-long", "blue", "gamma", long[:37]+"…", time.Hour), timeless,
		entry("by-hand-long", "blue", "delta", long, time.Hour))...)
	for query, want := range map[string]string{
		"?environment=alpha": "of-blue of-nobody by-hand", "?person=OWNER": "of-blue of-nobody", "?person=own": "",
		"?since=1d": "of-blue of-green of-nobody of-long timeless by-hand-long", "?environment=alpha&person=owner&since=150m": "of-blue",
		"?person=" + long: "of-long by-hand-long", "?environment=&person=&since=": "of-blue of-green of-nobody of-gone by-hand of-long timeless by-hand-long",
	} {
		if status, answer, body := readLog(t, s, "global", query); status != 200 || whats(answer) != want {
			t.Errorf("%s: %d %s", query, status, body)
		}
	}
	const period, name = "period is such as 8h or 7d", "environment is the name of one"
	for query, want := range map[string]string{
		"?since=soon": period, "?since=never": period, "?since=0h": period, "?since=-1h": period, "?environment=Alpha": name,
		"?person=a%0Ab": "person is a name as the log shows it", "?person=" + strings.Repeat("n", 101): "person is a name as the log shows it",
	} {
		if status, _, body := readLog(t, s, "admin", query); status != 400 || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s", query, status, body)
		}
	}
	_, answer, body := readLog(t, s, "global", "?environment=alpha")
	if len(answer.Entries) != 3 || answer.Entries[2].Who != "bea[31m root" || answer.Entries[2].Team != "blue" ||
		!strings.Contains(body, `"checked":false`) || strings.Contains(body, "the-key") {
		t.Error(body)
	}
}

// Catches: more than 500 entries in an answer, a cut that nobody hears of, or one that counts or cuts before the rights
// are asked, so a team admin loses their entries behind those of others or learns how many they don't see.
func TestALongAuditLogIsCutAfterFiltering(t *testing.T) {
	entries := func(n int, team string) []audit.Entry {
		return slices.Repeat([]audit.Entry{entry(team, team, "alpha", "bea", time.Hour)}, n)
	}
	s, _ := logOf(t, append(append(entries(600, "green"), entries(500, "blue")...), entry("old", "red", "alpha", "bea", time.Hour))...)
	for role, want := range map[string]struct {
		entries int
		more    bool
	}{"global": {500, true}, "elsewhere": {500, true}, "admin": {500, false}} {
		if status, answer, _ := readLog(t, s, role, ""); status != 200 || len(answer.Entries) != want.entries || answer.More != want.more {
			t.Errorf("%s: %d entries, more %t", role, len(answer.Entries), answer.More)
		}
	}
}

// Catches: a log that is cut before it is filtered by environment or person, so that an older entry that fits is missing.
func TestALongAuditLogIsCutAfterItIsNarrowed(t *testing.T) {
	entries := func(n int, env, who string) []audit.Entry {
		return slices.Repeat([]audit.Entry{entry(env, "blue", env, who, time.Hour)}, n)
	}
	s, _ := logOf(t, append(entries(600, "beta", "carl"), entries(400, "alpha", "bea")...)...)
	for query, want := range map[string]struct {
		entries int
		more    bool
	}{"?environment=alpha": {400, false}, "?person=bea": {400, false}, "?person=carl": {500, true}} {
		if status, answer, _ := readLog(t, s, "global", query); status != 200 || len(answer.Entries) != want.entries || answer.More != want.more {
			t.Errorf("%s: %d entries, more %t", query, len(answer.Entries), answer.More)
		}
	}
}

// Catches: each reading the ring for themselves, or what was filtered for one kept and given to the next.
func TestTheRingIsReadOnceForWhoAskAtOnce(t *testing.T) {
	s, calls := logOf(t, someEntries()...)
	s.recent.kept = time.Hour
	calls()
	var wg sync.WaitGroup
	sees := map[string]string{"global": "of-blue of-green of-nobody of-gone by-hand", "admin": "of-blue", "elsewhere": "of-green"}
	for range 2 { // the second time from what is kept
		for role, want := range sees {
			wg.Go(func() {
				if status, answer, body := readLog(t, s, role, ""); status != 200 || whats(answer) != want {
					t.Errorf("%s: %d %s", role, status, body)
				}
			})
		}
		wg.Wait()
	}
	if made := calls(); strings.Count(made, "ploceus-audit-0") != 1 {
		t.Error(made)
	}
}

// Catches: a log that can't be read, or has nothing for who asks, answered as the other of the two, or with entries
// that are null, which the page can't count.
func TestAnEmptyAuditLogIsNoUnreadableOne(t *testing.T) {
	s, _ := logOf(t)
	if status, _, body := readLog(t, s, "admin", ""); status != 200 || !strings.Contains(body, `"entries":[]`) {
		t.Errorf("%d %s", status, body)
	}
	cluster(t, `*"configmap ploceus-audit-0"*) echo 'MARK: gone' >&2; exit 1;;`)
	s.recent.drop()
	if status, _, body := readLog(t, s, "admin", ""); status != 502 || !strings.Contains(body, "MARK: gone") {
		t.Errorf("%d %s", status, body)
	}
}

// Catches: a page on a laptop, which has no log, that is told something else than about what only the server has.
func TestALaptopHasNoAuditLogToRead(t *testing.T) {
	res := ask(&Service{Laptop: &laptop{}}, "GET", "/api/audit", "")
	if res.Code != 409 || !strings.Contains(res.Body.String(), onlyOnTheServer.Error()) {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}
