package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

// hangsUp is a log whose writer hangs up right after what they ask for is written down.
type hangsUp struct {
	*notes
	hangUp context.CancelFunc
}

func (h hangsUp) Begin(e audit.Entry) (string, error) {
	defer h.hangUp()
	return h.notes.Begin(e)
}

// Catches: a stranger who hangs up during a first sign-in and leaves an entry in the log, but no request, every time.
func TestHangingUpDuringAFirstSignInDoesNotFillTheLog(t *testing.T) {
	list := blueList("bea", "approved", "")
	withEve := strings.Replace(list, `{"items":[`, `{"items":[{"metadata":{"name":"person-`+people.Key(issuer, "666")+`","resourceVersion":"1","labels":{"ploceus.dev/people":"person"}},`+
		`"data":{"issuer":"`+issuer+`","subject":"666","login":"eve","state":"waiting","asked":"`+time.Now().UTC().Format(time.RFC3339)+`"}},`, 1)
	cluster(t, `*"create -f -"*) cat >> "$PLOCEUS_HOME/made";;`,
		`*"get -o json configmaps -l ploceus.dev/people"*) if [ -s "$PLOCEUS_HOME/made" ]; then echo '`+withEve+`'; else echo '`+list+`'; fi;;`)
	ctx, hangUp := context.WithCancel(t.Context())
	log := &notes{}
	s := signed(&Service{Audit: hangsUp{log, hangUp}})
	s.People = &people.Cache{}
	who := login.Identity{Issuer: issuer, Subject: "666", Login: "eve"}
	for range 2 {
		if _, err := s.openSession(ctx, who); err != nil {
			t.Error(err)
		}
		ctx = t.Context()
	}
	made, err := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "made"))
	if err != nil || !strings.Contains(string(made), "person-"+people.Key(issuer, "666")) || !strings.Contains(string(made), `"state":"waiting"`) {
		t.Errorf("the person doesn't wait: %v %s", err, made)
	}
	if len(log.entries) != 1 || log.entries[0].Outcome != "done" {
		t.Errorf("the log: %+v", log.entries)
	}
}
