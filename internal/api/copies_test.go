package api

// How the copies of the backup stand, as a global admin of the server is told.

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Catches: another sentence than the one that fits, half an hour called too late or too soon, a time ahead of the clock
// of the server called too old, a note without a time passed off as a new copy, and a note that speaks in several lines.
func TestWhatTheNoteOfTheCopiesSays(t *testing.T) {
	at := time.Date(2026, 12, 30, 7, 10, 0, 0, time.UTC)
	stamp := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
	for name, c := range map[string]struct {
		note map[string]string
		want string
	}{
		"a new copy":                       {map[string]string{"checked": stamp(-time.Minute), "last": "2026-12-30T07-09-00Z.yaml"}, ""},
		"half an hour old":                 {map[string]string{"checked": stamp(-30 * time.Minute)}, ""},
		"a second more":                    {map[string]string{"checked": stamp(-30*time.Minute - time.Second)}, "No copy of the backup was made since 2026-12-30 06:39 UTC"},
		"a day old":                        {map[string]string{"checked": stamp(-24 * time.Hour)}, "No copy of the backup was made since 2026-12-29 07:10 UTC"},
		"ahead of the clock of the server": {map[string]string{"checked": stamp(6 * time.Hour)}, ""},
		"a new installation":               {map[string]string{"last": ""}, "No copy of the backup was made yet"},
		"an empty note":                    {map[string]string{}, "No copy of the backup was made yet"},
		"no time in it":                    {map[string]string{"checked": "the day before"}, "How the copies of the backup stand can't be read"},
		"a time of another form":           {map[string]string{"checked": "2026-12-30 07:10"}, "How the copies of the backup stand can't be read"},
		"the words of the pod":             {map[string]string{"problem": "no copy can be made: the folder of the copies can't be read", "checked": stamp(-24 * time.Hour)}, "Copies of the backup: no copy can be made: the folder of the copies can't be read"},
		"an empty problem":                 {map[string]string{"problem": "", "checked": stamp(0)}, ""},
		"several lines":                    {map[string]string{"problem": "a copy\n\rcan\u0000't be written,   those before stay"}, "Copies of the backup: a copy can't be written, those before stay"},
	} {
		if got := copiesTrouble(c.note, at); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	// Catches: a line of the pod that is longer than what the page may carry.
	said := copiesTrouble(map[string]string{"problem": strings.Repeat("x", 400)}, at)
	if len(said) > 300 || !strings.HasSuffix(said, "…") {
		t.Errorf("%d bytes: %s", len(said), said)
	}
}

// copiesServer is a server that reads the note of the copies, which the file "copies" holds; without it there is none.
func copiesServer(t *testing.T, on bool) (*Service, func() string) {
	t.Helper()
	calls := world(t, `*"get -o json configmap ploceus-copies"*) cat "$PLOCEUS_HOME/copies" 2>/dev/null || { echo 'Error from server (NotFound): configmaps "ploceus-copies" not found' >&2; exit 1; };;`)
	s, _ := populated()
	s.Copies = on
	return s, calls
}

// Catches: the note read where the pod of the copies doesn't run, a laptop asking the cluster, a note that isn't there
// answered as a failure of the call, and one that can't be read answered as all is well.
func TestTheNoteOfTheCopiesIsReadWhereThePodRuns(t *testing.T) {
	checked := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	for name, c := range map[string]struct {
		laptop, on   bool
		text, want   string
		code, wanted int
	}{
		"all is well": {on: true, text: `{"data":{"checked":"` + checked + `"}}`, want: `{"trouble":""}`, code: 200, wanted: 1},
		"a problem":   {on: true, text: `{"data":{"problem":"a copy can't be written, those before stay: no space left on device"}}`, want: `{"trouble":"Copies of the backup: a copy can't be written, those before stay: no space left on device"}`, code: 200, wanted: 1},
		"no copy yet": {on: true, text: `{"data":{}}`, want: `{"trouble":"No copy of the backup was made yet"}`, code: 200, wanted: 1},
		"missing":     {on: true, want: `{"trouble":"How the copies of the backup stand isn't known: the ConfigMap ploceus-copies is missing"}`, code: 200, wanted: 1},
		"unreadable":  {on: true, text: `no JSON`, want: "", code: 502, wanted: 1},
		"off":         {on: false, text: `{"data":{"problem":"x"}}`, want: `{"trouble":""}`, code: 200, wanted: 0},
		"a laptop":    {laptop: true, text: `{"data":{"problem":"x"}}`, want: `{"trouble":""}`, code: 200, wanted: 0},
	} {
		s, calls := copiesServer(t, c.on)
		if c.text != "" {
			put(t, "copies", c.text)
		}
		if c.laptop {
			s.Laptop = &laptop{}
			s.Copies = true // the chart says the pod is here; on your own machine nothing is asked all the same
		}
		res := as(s, "global", http.MethodGet, "/api/copies", "")
		made := calls()
		reads := strings.Count(made, "get -o json configmap ploceus-copies")
		if res.Code != c.code || c.want != "" && strings.TrimSpace(res.Body.String()) != c.want || reads != c.wanted {
			t.Errorf("%s: %d %s, %d reads, calls %s", name, res.Code, res.Body, reads, made)
		}
	}
}
