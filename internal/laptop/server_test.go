package laptop

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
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

// forwardsTo is a fake kubectl whose port-forward does what script says; it notes the kubeconfig and arguments of each.
func forwardsTo(t *testing.T, script string, files ...string) (calls func() string) {
	dir := t.TempDir()
	kubectl := `#!/bin/sh
trap 'case "$*" in *"patch configmap ploceus-activity "*"-o json"*) echo "{}";; esac' EXIT
cd "` + dir + `"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1; exit;;
  *"get -o json configmap ploceus-login"*)
    if [ -f unreadable ]; then cat unreadable >&2; exit 1; fi
    if [ -f settings ]; then cat settings; else echo '{"data":{"login.yaml":"address: http://127.0.0.1:18091"}}'; fi; exit;;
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

// Catches: a server that restarts takes the page away for good.
func TestTheServerStaysOpen(t *testing.T) {
	calls := forwardsTo(t, `echo "Forwarding from 127.0.0.1:18090 -> 8080"
[ -e again ] && exec sleep 20
touch again; echo "error: lost connection to pod" >&2; exit 1`, "admin.yaml")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errs text
	ended := make(chan error, 1)
	go func() { ended <- OpenServer(ctx, &out, &errs, "127.0.0.1:18090") }()
	want := "admin.yaml -n ploceus-system port-forward --address 127.0.0.1 pod/server-0 18090:8080\n"
	kubetest.Eventually(t, "second port-forward", func() bool { return calls() == want+want })
	cancel()
	// Catches: a connection that is lost without a word.
	if err := <-ended; err != nil || out.String() != "Ploceus UI: http://127.0.0.1:18090\n" || !strings.Contains(errs.String(), "lost connection to pod") {
		t.Errorf("%v %q %q", err, out.String(), errs.String())
	}
}

// Catches: an expired key, or a port that is taken, tried for ever without a word.
func TestAServerThatCannotBeOpenedSaysWhy(t *testing.T) {
	for why, want := range map[string]string{
		"error: You must be logged in to the server (Unauthorized)":                                               "ploceus login http://ui.ploceus.localhost:18088",
		"error: You must be logged in to the server (the server has asked for the client to provide credentials)": "ploceus login http://ui.ploceus.localhost:18088",
		"error: the server has asked for the client to provide credentials":                                       "ploceus login http://ui.ploceus.localhost:18088",
		"unable to listen on port 18090":                                                                          "unable to listen",
	} {
		calls := forwardsTo(t, `echo "`+why+`" >&2; exit 1`, "admin.yaml")
		err := OpenServer(context.Background(), &text{}, &text{}, "127.0.0.1:18090")
		if err == nil || !strings.Contains(err.Error(), want) || !strings.HasPrefix(calls(), "admin.yaml ") {
			t.Errorf("%s: %v, calls %s", why, err, calls())
		}
	}
}

// Catches: a person without the key of a cluster admin told about a file that they never get.
func TestWithoutAKeyItNamesTheAddress(t *testing.T) {
	forwardsTo(t, "exit 1")
	err := OpenServer(context.Background(), &text{}, &text{}, "127.0.0.1:18090")
	if err == nil || !strings.Contains(err.Error(), "no admin.yaml in "+os.Getenv("PLOCEUS_HOME")) || !strings.Contains(err.Error(), "ploceus login http://ui.ploceus.localhost:18088") {
		t.Errorf("%v", err)
	}
}

// Catches: a port-forward to a server that answers only at its name, so that the page gives "unknown host" without a
// word of where it is; and one made although the settings can't be read.
func TestWithANamedAddressNothingIsForwarded(t *testing.T) {
	const there = "http://ui.ploceus.localhost:18088"
	calls := forwardsTo(t, `echo "Forwarding from 127.0.0.1:18090 -> 8080"; exec sleep 20`, "admin.yaml")
	dir := os.Getenv("PLOCEUS_HOME")
	if err := os.WriteFile(filepath.Join(dir, "settings"), []byte(`{"data":{"login.yaml":"address: `+there+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	forward := func() (ui, login error) {
		out := &text{}
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second) // one that forwards would never end
		defer stop()
		ui = OpenServer(ctx, out, out, "127.0.0.1:18090")
		_, login = openTunnel(context.Background(), "")
		if said := out.String(); said != "" {
			t.Errorf("said %q", said)
		}
		return ui, login
	}
	ui, login := forward()
	if ui == nil || !strings.Contains(ui.Error(), "the page of the server is at "+there) {
		t.Errorf("ui: %v", ui)
	}
	if login == nil || !strings.Contains(login.Error(), "the page of the server is at "+there) || !strings.HasSuffix(login.Error(), "ploceus login "+there) {
		t.Errorf("login: %v", login)
	}
	if err := os.WriteFile(filepath.Join(dir, "unreadable"), []byte("MARK is down"), 0o600); err != nil {
		t.Fatal(err)
	}
	ui, login = forward()
	for _, err := range []error{ui, login} {
		if err == nil || !strings.Contains(err.Error(), "can't reach the server") || !strings.Contains(err.Error(), "MARK is down") {
			t.Errorf("unreadable: %v", err)
		}
	}
	// A key that the cluster no longer knows is named already when the settings are read.
	if err := os.WriteFile(filepath.Join(dir, "unreadable"), []byte("error: You must be logged in to the server (Unauthorized)"), 0o600); err != nil {
		t.Fatal(err)
	}
	ui, login = forward()
	for _, err := range []error{ui, login} {
		if err == nil || !strings.Contains(err.Error(), "no longer knows the key in admin.yaml") || !strings.Contains(err.Error(), "ploceus login "+there) {
			t.Errorf("refused key: %v", err)
		}
	}
	if strings.Contains(calls(), "port-forward") {
		t.Errorf("forwards:\n%s", calls())
	}
}

// Catches: a sign-in advised in a folder that belongs elsewhere, where login refuses the cluster, and a record that
// can't be read taken for none.
func TestElsewhereOnlyClusterUseIsAdvised(t *testing.T) {
	forwardsTo(t, "exit 1")
	if err := kube.WriteChoice(kube.Choice{Server: kubetest.ThereServer, Certificate: "sha256:" + strings.Repeat("a", 64), How: kube.ByAdmin,
		Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	want := ": choose the cluster again with ploceus cluster use"
	err := OpenServer(context.Background(), &text{}, &text{}, "127.0.0.1:18090")
	if err == nil || !strings.HasSuffix(err.Error(), "which a port-forward needs"+want) {
		t.Errorf("without a key: %v", err)
	}
	if err := errKeyRefused(); !strings.HasSuffix(err.Error(), "key in admin.yaml;"+strings.TrimPrefix(want, ":")) {
		t.Errorf("a refused key: %v", err)
	}
	if err := os.WriteFile(kube.ChoiceFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errKeyRefused(); !strings.Contains(err.Error(), kube.ChoiceFile()) {
		t.Errorf("a record that can't be read: %v", err)
	}
}

// Catches: "ui --cluster" refused like the page without a login in a folder of a cluster elsewhere.
func TestThePageOfTheServerElsewhereOpens(t *testing.T) {
	forwardsTo(t, `echo "Forwarding from 127.0.0.1:18090 -> 8080"; exec sleep 20`, "admin.yaml")
	authority := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("chosen")})
	certificate, err := kube.Fingerprint(authority)
	if err != nil {
		t.Fatal(err)
	}
	if err := kube.WriteChoice(kube.Choice{Server: kubetest.ThereServer, Certificate: certificate, How: kube.ByAdmin,
		Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	// The fake answers the question about the file from the file.
	dir := os.Getenv("PLOCEUS_HOME")
	script, err := os.ReadFile(filepath.Join(dir, "kubectl"))
	if err != nil {
		t.Fatal(err)
	}
	view := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in \"config view --raw \"*) cat \"$KUBECONFIG\"; exit;; esac\n%s", script)
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(view), 0o700); err != nil {
		t.Fatal(err)
	}
	file := fmt.Sprintf(`{"clusters":[{"cluster":{"server":%q,"certificate-authority-data":%q}}]}`,
		kubetest.ThereServer, base64.StdEncoding.EncodeToString(authority))
	if err := os.WriteFile(filepath.Join(dir, "admin.yaml"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out text
	ended := make(chan error, 1)
	go func() { ended <- OpenServer(ctx, &out, &text{}, "127.0.0.1:18090") }()
	kubetest.Eventually(t, "the page", func() bool { return out.String() == "Ploceus UI: http://127.0.0.1:18090\n" || len(ended) > 0 })
	cancel()
	if err := <-ended; err != nil || out.String() == "" {
		t.Errorf("%v %q", err, out.String())
	}
}
