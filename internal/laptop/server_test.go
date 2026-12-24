package laptop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

type text struct {
	mu sync.Mutex
	b  strings.Builder
}

func (t *text) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.Write(p)
}

func (t *text) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.String()
}

// invitedTo is a fake kubectl whose port-forward does what script says; it notes the kubeconfig and arguments of each.
func invitedTo(t *testing.T, script string, files ...string) (calls func() string) {
	dir := t.TempDir()
	kubectl := `#!/bin/sh
cd "` + dir + `"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1; exit;;
esac
echo "${KUBECONFIG##*/} $*" >> calls
` + script
	for _, name := range append(files, "kubectl") {
		content := ""
		if name == "kubectl" {
			content = kubectl
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
}

// Catches: a server that restarts takes the page away for good, or an invited person goes by the admin's credentials.
func TestTheServerStaysOpen(t *testing.T) {
	calls := invitedTo(t, `echo "Forwarding from 127.0.0.1:18090 -> 8080"
[ -e again ] && exec sleep 20
touch again; echo "error: lost connection to pod" >&2; exit 1`, "server_key.yaml", "admin.yaml")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errs text
	ended := make(chan error, 1)
	go func() { ended <- OpenServer(ctx, &out, &errs, "127.0.0.1:18090") }()
	want := "server_key.yaml -n ploceus-system port-forward --address 127.0.0.1 pod/server-0 18090:8080\n"
	kubetest.Eventually(t, "second port-forward", func() bool { return calls() == want+want })
	cancel()
	// Catches: a connection that is lost without a word.
	if err := <-ended; err != nil || out.String() != "Ploceus UI: http://127.0.0.1:18090\n" || !strings.Contains(errs.String(), "lost connection to pod") {
		t.Errorf("%v %q %q", err, out.String(), errs.String())
	}
}

// Catches: an expired invitation, or a port that is taken, tried for ever without a word.
func TestAServerThatCannotBeOpenedSaysWhy(t *testing.T) {
	for why, want := range map[string]string{
		"error: You must be logged in to the server (Unauthorized)":                                               "ploceus server invite",
		"error: You must be logged in to the server (the server has asked for the client to provide credentials)": "ploceus server invite",
		"error: the server has asked for the client to provide credentials":                                       "ploceus server invite",
		"unable to listen on port 18090":                                                                          "unable to listen",
	} {
		calls := invitedTo(t, `echo "`+why+`" >&2; exit 1`, "admin.yaml")
		err := OpenServer(context.Background(), &text{}, &text{}, "127.0.0.1:18090")
		if err == nil || !strings.Contains(err.Error(), want) || !strings.HasPrefix(calls(), "admin.yaml ") {
			t.Errorf("%s: %v, calls %s", why, err, calls())
		}
	}
}

// Catches: an invited person who saved the key elsewhere, told about credentials of an admin that they never get.
func TestWithoutAKeyItSaysWhereOneBelongs(t *testing.T) {
	invitedTo(t, "exit 1")
	err := OpenServer(context.Background(), &text{}, &text{}, "127.0.0.1:18090")
	if err == nil || !strings.Contains(err.Error(), "server_key.yaml in "+os.Getenv("PLOCEUS_HOME")) || !strings.Contains(err.Error(), "ploceus server invite") {
		t.Errorf("%v", err)
	}
}
