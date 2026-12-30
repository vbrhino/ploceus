package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/stop"
)

func TestEveryActivityCallsTheDeletionOff(t *testing.T) {
	for name, act := range map[string]func() error{
		"extend":    func() error { return lifetime.Extend(io.Discard, "alpha") },
		"persist":   func() error { return lifetime.Persist(io.Discard, "alpha", true) },
		"unpersist": func() error { return lifetime.Persist(io.Discard, "alpha", false) },
		"create":    func() error { return lifetime.Create(io.Discard, "alpha", "alice", nil) },
		"wake":      func() error { return sleepWake(io.Discard, "alpha", "wake", "", false) },
	} {
		calls := kubetest.Kubectl(t, kubetest.Environment("alice"))
		if err := act(); err != nil || !strings.Contains(calls(), `"delete-at":null`) {
			t.Errorf("%s: err %v\n%s", name, err, calls())
		}
	}
}

// Catches: a removal that goes on although who started it closed its stdin, as the page does to cancel it.
func TestARemovalStopsWhenItsStdinCloses(t *testing.T) {
	if os.Getenv("REMOVES") != "" { // the flag that asks to stop can't be reset, so this runs in its own process
		kubetest.EndsWithin(2 * time.Minute)
		err := dispatch([]string{"destroy", "shop", "-n", "alpha", "--until-eof"}, io.Discard)
		if !errors.Is(err, stop.ErrStopped) {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	script := `#!/bin/sh
echo "$*" >> "$PLOCEUS_HOME/calls"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"get -o json configmap ploceus-repos"*) sleep 0.5; echo '{"data":{"shop":"{\\"resources\\":[\\"deployment/shop\\"]}"}}';;
  *) echo '{}';;
esac`
	for name, text := range map[string]string{"kubectl": script, "admin.yaml": "", "alpha.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	cmd := exec.Command(os.Args[0], "-test.run=^TestARemovalStopsWhenItsStdinCloses$")
	cmd.Env, cmd.Stdin = append(os.Environ(), "REMOVES=1"), strings.NewReader("")
	out, err := cmd.CombinedOutput()
	calls, read := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || read != nil || strings.Contains(string(calls), "delete ") {
		t.Errorf("%v %v: %s\n%s", err, read, out, calls)
	}
}

// A broken config stops the command that says which build this is.
func TestVersionNeedsNoConfig(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(broken, []byte("repos: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_CONFIG", broken)
	var out strings.Builder
	if err := dispatch([]string{"version"}, &out); err != nil || !strings.HasPrefix(out.String(), "ploceus ") {
		t.Errorf("err %v, out %q", err, out.String())
	}
}

// Catches: kubectl left without a key by broken settings, or stopped by a line of text beside it.
func TestCredentialsAnswersKubectl(t *testing.T) {
	dir := t.TempDir()
	asked := time.Now().UTC().Add(-time.Minute)
	sign := `{"session":"s","login":"bea","cluster":"https://127.0.0.1:1","authority":"CA","until":"` + asked.Add(time.Hour).Format(time.RFC3339) + `","key":"a-key","asked":"` + asked.Format(time.RFC3339) +
		`","renew":"` + asked.Add(time.Hour).Format(time.RFC3339) + `"}`
	kubeconfig := `{"clusters":[{"cluster":{"server":"https://127.0.0.1:1","certificate-authority-data":"Q0E="}}],"users":[{"user":{}}]}`
	for name, text := range map[string]string{"login.json": sign, "login_key.yaml": kubeconfig, "config.yaml": "repos: ["} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
	t.Setenv("KUBERNETES_EXEC_INFO", "")
	var out strings.Builder
	var answer struct {
		Kind   string
		Status struct{ Token string }
	}
	if err := dispatch([]string{"credentials"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out.String()), &answer); err != nil || answer.Kind != "ExecCredential" || answer.Status.Token != "a-key" {
		t.Error(err, out.String())
	}
}

// Catches: git asking the pod that fetches for the key and getting none: the command not wired, or one that wants
// settings first, or the user name of a server that wants one ignored.
func TestCredentialAnswersGit(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"token": "s3cret\n", "config.yaml": "repos: ["} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
	ask := func(action, want string) {
		var out strings.Builder
		if err := dispatch([]string{"credential", dir, action}, &out); err != nil || out.String() != want {
			t.Errorf("%s: err %v, out %q", action, err, out.String())
		}
	}
	ask("get", "username=x-access-token\npassword=s3cret\n")
	ask("store", "")
	if err := os.WriteFile(filepath.Join(dir, "username"), []byte("bea\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ask("get", "username=bea\npassword=s3cret\n")
}

// Catches: the page of the server served where the local cluster doesn't sign anybody in.
func TestThePageOfTheServerIsWhereItSignsIn(t *testing.T) {
	raw, err := os.ReadFile("../../local/stand-in.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "address: http://"+uiAddr("", true)+"\n") || uiAddr("", false) == uiAddr("", true) || uiAddr("x:1", true) != "x:1" {
		t.Errorf("the server's page is at %s", uiAddr("", true))
	}
}

// Catches: a command that is gone taken for "server", which would start one.
func TestInvitingIsUnknown(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if err := dispatch([]string{"server", "invite", "bea"}, io.Discard); err == nil || !strings.HasPrefix(err.Error(), "unknown command") {
		t.Error(err)
	}
}
