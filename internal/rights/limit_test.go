package rights

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: a repair that goes on, under the lock of the people, with call after call that each take as long as allowed.
func TestACallOverItsLimitTimedOut(t *testing.T) {
	kubetest.Hanging(t, "hang")
	if _, err := (kube.Cluster{Limit: 100 * time.Millisecond}).Run(nil, "patch"); !timedOut(err) {
		t.Error(err)
	}
}

// Catches: a part of the loop that waits for ever on the people, before their lock or with it taken.
func TestTheRepairGoesOnAfterPeopleThatHang(t *testing.T) {
	dir := kubetest.Hanging(t, `case "$*" in
*"configmaps -l ploceus.dev/people"*) [ -e answers ] || hang; echo '{"items":[]}';;
*serviceaccounts*) echo '{"items":[{"metadata":{"name":"person-0123456789abcdef0123"}}]}';;
*rolebindings*) echo '{"items":[{"metadata":{"name":"developer","namespace":"alpha"}}]}';;
*) echo '{"items":[]}';;
esac`)
	k := kube.Cluster{Limit: 2 * time.Second}
	w := &Writer{People: &people.Cache{K: k}, Issuer: func() (string, error) { return "https://git.example", nil }}
	var n kube.Namespace
	n.Metadata.Name, n.Metadata.Labels = "alpha", map[string]string{kube.PersonLabel: "somebody"}
	for name, run := range map[string]func() string{
		"the look without the lock": func() string {
			return strings.Join(w.keep(k, nil, "https://git.example", time.Now()), "; ")
		},
		"the accounts": func() string {
			_, err := w.accounts(k, people.Directory{}, "https://git.example")
			return said(err)
		},
		"the bindings": func() string {
			_, _, err := w.repair(k)
			return said(err)
		},
	} {
		if got := run(); !strings.Contains(got, "didn't end within") {
			t.Error(name, got)
		}
	}
	// Without the people it goes on without their lock, as at any failure to read them.
	begun := time.Now()
	_, _ = w.retire(k, []kube.Namespace{n})
	if took := time.Since(begun); took > 15*time.Second {
		t.Error("the accounts developer took", took)
	}
	if err := os.WriteFile(filepath.Join(dir, "answers"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.repair(k); err != nil && strings.Contains(err.Error(), "kubectl") {
		t.Error("the next round:", err)
	}
}

func said(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
