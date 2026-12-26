package limits

import (
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: a round that waits for ever on the people, as the server gives them to this loop.
func TestARoundEndsWhenThePeopleHang(t *testing.T) {
	kubetest.Hanging(t, "hang")
	w := &Writer{People: &people.Cache{K: kube.Cluster{Limit: time.Second}}}
	if got := strings.Join(w.round(kube.Cluster{}), "; "); !strings.Contains(got, "didn't end within 1s") {
		t.Error(got)
	}
}
