package laptop

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Catches: a server with too much of this person that fails kubectl at once, one that is asked for ever, a sign-in that
// goes with the refusal, and a wait that outlasts who waits.
func TestABusyServerIsAskedAgain(t *testing.T) {
	server, dir, _ := loginWorld(t)
	was := busyWaits
	t.Cleanup(func() { busyWaits = was })
	busyWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	keep(t, dir, signedIn{Session: "s", Until: time.Now().Add(time.Hour)})

	server.busy = 1000
	var out bytes.Buffer
	err := Credentials(&out, time.Now)
	if err == nil || err.Error() != "MARK said no" || out.Len() != 0 || strings.Count(server.got(), "key") != 4 || kept(t, dir).Session != "s" {
		t.Error(err, out.String(), server.got())
	}
	server.busy = 2
	if err := Credentials(&out, time.Now); err != nil || !strings.Contains(out.String(), "KEY-1") {
		t.Error(err, out.String())
	}

	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "busy", http.StatusTooManyRequests)
	}))
	t.Cleanup(busy.Close)
	busyWaits = []time.Duration{time.Hour}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	var no refused
	if err := post(ctx, strings.TrimPrefix(busy.URL, "http://"), "key", "s", struct{}{}, nil); !errors.As(err, &no) || no.status != http.StatusTooManyRequests {
		t.Error(err)
	}

	// It says it is busy, and the next question never gets an answer.
	asked := 0
	hang := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked == 1 {
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		}
		<-hang
	}))
	t.Cleanup(func() {
		close(hang)
		slow.Close()
	})
	busyWaits = []time.Duration{time.Millisecond}
	ctx, cancel = context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if err := post(ctx, strings.TrimPrefix(slow.URL, "http://"), "key", "s", struct{}{}, nil); err == nil || err.Error() != "busy" {
		t.Error(err)
	}
}
