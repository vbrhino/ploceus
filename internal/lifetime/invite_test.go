package lifetime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Catches: an invitation that carries the credentials of the admin, or other output that breaks the file it is saved to.
func TestAnInvitationHoldsOnlyItsOwnToken(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"apply -f -"*) cat >> applied; echo "serviceaccount/bea created";;
  *"create token bea"*) echo token-of-bea;;
  *"config view --raw"*) echo '{"clusters":[{"cluster":{"server":"https://127.0.0.1:1"}}],"users":[{"user":{"client-key-data":"key-of-admin"}}]}';;
esac`
	for name, content := range map[string]string{"kubectl": script, "admin.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	var out strings.Builder
	if err := Invite(&out, "bea"); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Users []struct{ User struct{ Token string } }
	}
	if err := json.Unmarshal([]byte(out.String()), &cfg); err != nil || len(cfg.Users) != 1 || cfg.Users[0].User.Token != "token-of-bea" || strings.Contains(out.String(), "key-of-admin") {
		t.Errorf("%v %s", err, out.String())
	}
	applied, _ := os.ReadFile(filepath.Join(dir, "applied"))
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if !strings.Contains(string(applied), `"namespace":"ploceus-people"`) || !strings.Contains(string(calls), "-n ploceus-people create token bea") {
		t.Errorf("applied %s, calls %s", applied, calls)
	}
}

// Catches: an invitation that is the account of a person who signed in, so its file is a key of theirs.
func TestNoInvitationTakesTheNameOfAPerson(t *testing.T) {
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	var out strings.Builder
	if err := Invite(&out, "person-0123456789abcdef0123"); err == nil || !strings.Contains(err.Error(), `"person-"`) || out.Len() != 0 {
		t.Error(err, out.String())
	}
}
