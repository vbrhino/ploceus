package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: the page without a login, with the key of the admin, of a cluster elsewhere.
func TestThePageWithoutLoginNeedsAClusterOnThisMachine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // a page that is served ends at once
	kubetest.OnlyHere(t, "ui", func() error { return Serve(ctx, "127.0.0.1:0", &api.Service{}) })
}

// Catches: a page that runs going on with the key of a cluster elsewhere that was chosen meanwhile.
func TestARunningPageStopsWhenTheFolderIsGivenElsewhere(t *testing.T) {
	calls, _ := kubetest.Recorded(t, "")
	pages, err := handler("127.0.0.1:1", &api.Service{Laptop: nothing{}})
	if err != nil {
		t.Fatal(err)
	}
	get := func() (int, string) {
		w := httptest.NewRecorder()
		pages.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/api/environments", nil))
		return w.Code, w.Body.String()
	}
	if status, body := get(); status == http.StatusConflict || calls() == "" {
		t.Fatal("the page didn't ask", status, body, calls())
	}
	before := calls()
	if err := kube.WriteChoice(kube.Choice{Server: kubetest.ThereServer, Certificate: "sha256:" + strings.Repeat("a", 64), How: kube.ByAdmin,
		Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	want := "ui works with a cluster on this machine only; this folder belongs to " + kubetest.ThereServer + ": use ploceus ui --cluster\n"
	if status, body := get(); status != http.StatusConflict || body != want || calls() != before {
		t.Errorf("%d %q, called %q", status, body, calls()[len(before):])
	}
}

type nothing struct{ api.Laptop }

func (nothing) Jobs() []api.Job { return nil }
