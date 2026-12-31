package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: a log without a pod answered like a cluster that can't be reached, so the page asks for it for ever.
func TestALogWithoutAPodIsNotFound(t *testing.T) {
	for status, reason := range map[int]error{http.StatusNotFound: kube.NoPod{Why: "the pod is gone"}, http.StatusBadGateway: errors.New("connection refused")} {
		out, err := output(func(io.Writer) error { return reason })
		got := httptest.NewRecorder()
		reply(got, out, err)
		if got.Code != status {
			t.Errorf("%v: status %d, not %d", reason, got.Code, status)
		}
	}
}
