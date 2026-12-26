package clean

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: a sweep that waits for ever on the people, before the lock of the people or with it taken.
func TestTheCloserGoesOnAfterPeopleThatHang(t *testing.T) {
	dir := kubetest.Hanging(t, `case "$*" in
*"configmaps -l ploceus.dev/people"*) [ -e answers ] || hang; echo '{"items":[]}';;
*"get -o json namespace alpha"*) echo '{"metadata":{"name":"alpha"}}';;
*) exit 1;;
esac`)
	k := kube.Cluster{Limit: 2 * time.Second}
	c := &Closer{People: &people.Cache{K: k}, Issuer: func() (string, error) { return provider, nil }}
	var n kube.Namespace
	n.Metadata.Name, n.Metadata.Labels = "alpha", map[string]string{kube.PersonLabel: "somebody"}
	if err := c.left([]kube.Namespace{n}, map[string]bool{}); !kube.TimedOut(err) {
		t.Error("before the lock:", err)
	}
	if _, err := c.Close(k, "alpha", people.Itself); !kube.TimedOut(err) {
		t.Error("under the lock:", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "answers"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Close(k, "alpha", people.Itself); err != nil {
		t.Error("the next one:", err)
	}
}

// Catches: a closing that waits for ever on the audit log with the people locked, or that starts without its entry.
func TestTheCloserGoesOnAfterAnAuditLogThatHangs(t *testing.T) {
	for stuck, want := range map[string]struct{ closed, started bool }{
		"read":  {}, // of the ring, before the first entry
		"asked": {},
		"done":  {closed: true, started: true}, // only the outcome is lost
	} {
		t.Run(stuck, func(t *testing.T) {
			dir := kubetest.Hanging(t, `stuck() { [ "$(cat stuck)" = "$1" ] && hang; }
case "$*" in
*"config view"*) printf https://127.0.0.1:1;;
*"configmaps -l ploceus.dev/people"*) cat people;;
*"get -o json namespace alpha"*) cat namespace;;
*"patch namespace alpha"*) echo x >> started;;
*"--ignore-not-found configmap"*) stuck read; echo '{"items":[]}';;
*"patch configmap"*asked*) stuck asked; exit 0;;
*"patch configmap"*done*) stuck done; exit 0;;
*) echo "unknown command: $*" >&2; exit 1;;
esac`)
			t.Setenv("PLOCEUS_HOME", dir)
			put := func(name string, content []byte) {
				if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := bobs(folk(people.Blocked, true))
			who, err := json.Marshal(map[string]any{"items": s.People})
			if err != nil {
				t.Fatal(err)
			}
			alpha, err := json.Marshal(s.Namespace)
			if err != nil {
				t.Fatal(err)
			}
			put("admin.yaml", nil)
			put("people", who)
			put("namespace", alpha)
			put("stuck", []byte(stuck))

			log := audit.New(io.Discard)
			log.Limit = 2 * time.Second
			k := kube.Cluster{Limit: 2 * time.Second}
			c := &Closer{People: &people.Cache{K: k}, Issuer: func() (string, error) { return provider, nil }, Log: log}
			begun := time.Now()
			closed, err := c.Close(k, "alpha", people.Itself)
			if took := time.Since(begun); took > 15*time.Second {
				t.Error("it took", took)
			}
			_, missing := os.Stat(filepath.Join(dir, "started"))
			if closed != want.closed || (missing == nil) != want.started || kube.TimedOut(err) == want.closed {
				t.Error(closed, missing, err)
			}
			put("stuck", nil)
			if closed, err := c.Close(k, "alpha", people.Itself); err != nil || !closed {
				t.Error("the next one:", closed, err)
			}
		})
	}
}
