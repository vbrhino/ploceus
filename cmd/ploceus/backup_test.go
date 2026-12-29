package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// backupCluster is an installation with one admin. team is the name of an object that is added, and policy what the
// read of the policy does.
func backupCluster(t *testing.T, team, policy string) {
	t.Helper()
	kubetest.Kubectl(t, "false")
	items := `{"metadata":{"name":"person-x","labels":{"ploceus.dev/people":"person"}}}`
	if team != "" {
		items = `{"metadata":{"name":"` + team + `","labels":{"ploceus.dev/people":"team"}}}`
	}
	if team == "none" {
		items = ""
	}
	dir := os.Getenv("PLOCEUS_HOME")
	script := "#!/bin/sh\ncase \"$*\" in *jsonpath=*server*) printf https://127.0.0.1:1;;\n" +
		"*ploceus-clock*) printf 2026-12-29T10:00:00Z;;\n" +
		"*'create -f -'*) cat >/dev/null;;\n" +
		"*'json namespaces '*) echo '{\"items\":[]}';;\n" +
		"*'namespace ploceus-people'*) echo '{\"metadata\":{\"uid\":\"6f0c\"}}';;\n" +
		"*metadata.name=ploceus-repos*) echo '{\"items\":[]}';;\n" +
		"*'json configmaps '*) cat \"" + dir + "/list\";;\n" +
		"*ploceus-policy*) " + policy + ";;\n" +
		"*) echo 'Error from server (NotFound)' >&2; exit 1;; esac\n"
	for name, text := range map[string]string{"list": `{"items":[` + items + `]}`, "kubectl": script} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

const noPolicy = "echo 'Error from server (NotFound)' >&2; exit 1"

// Catches: the command not wired; a complete backup that ends with an error.
func TestBackup(t *testing.T) {
	backupCluster(t, "none", noPolicy)
	var out strings.Builder
	if err := dispatch([]string{"backup"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"# What people decided", "  list: 6f0c\n", "  made: \"2026-12-29T10:00:00Z\"\n", "  ploceus: " + buildVersion() + "\n", "\n# end of the backup\n"} {
		if !strings.Contains(out.String(), part) {
			t.Error(part, out.String())
		}
	}
}

// Catches: a backup that misses something and ends well, or says nothing of it on stderr; a name of the cluster that
// colours the terminal; a file that isn't written then.
func TestAnIncompleteBackup(t *testing.T) {
	backupCluster(t, `team-\u001b[31mred`, noPolicy)
	var out, problems strings.Builder
	err := runBackup(&out, &problems)
	if err == nil || err.Error() != "the backup is not complete" {
		t.Error(err)
	}
	if said := problems.String(); !strings.Contains(said, "team-[31mred in ploceus-people is passed over") || strings.Contains(said, "\x1b") {
		t.Errorf("%q", said)
	}
	if !strings.Contains(out.String(), "  missing:\n") || !strings.HasSuffix(out.String(), "\n# end of the backup\n") {
		t.Error(out.String())
	}
}

// Catches: half a file when a read fails.
func TestNoBackupWhenTheReadFails(t *testing.T) {
	backupCluster(t, "none", "echo 'Error from server (Forbidden)' >&2; exit 1")
	var out strings.Builder
	if err := dispatch([]string{"backup"}, &out); err == nil || out.Len() > 0 {
		t.Errorf("%v %q", err, out.String())
	}
}

// Catches: somebody who is no cluster admin and isn't told that this is why.
func TestBackupIsForClusterAdmins(t *testing.T) {
	backupCluster(t, "none", noPolicy)
	if err := os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := dispatch([]string{"backup"}, &out); err == nil || !strings.Contains(err.Error(), "a backup is for cluster admins") || out.Len() > 0 {
		t.Errorf("%v %q", err, out.String())
	}
}

// Catches: the command not wired, --give not passed on, or a restore without a file or without the rights.
func TestRestore(t *testing.T) {
	backupCluster(t, "none", noPolicy)
	file := filepath.Join(t.TempDir(), "backup.yaml")
	text := "backup: {list: 6f0c, made: \"2026-12-29T10:00:00Z\", version: 1}\n" +
		"people: [{name: alice, number: \"1\", provider: https://github.com, state: approved}]\n# end of the backup\n"
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := dispatch([]string{"restore", file, "--give", "nobody"}, &out); err == nil || !strings.Contains(err.Error(), `--give "nobody"`) {
		t.Error(err)
	}
	for _, row := range []struct {
		says string
		args []string
	}{{"needs the file", nil}, {"no such file", []string{file + "x"}}} {
		if err := dispatch(append([]string{"restore"}, row.args...), &out); err == nil || !strings.Contains(err.Error(), row.says) {
			t.Error(row.says, err)
		}
	}
	if err := os.Remove(filepath.Join(os.Getenv("PLOCEUS_HOME"), "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := dispatch([]string{"restore", file}, &out); err == nil || !strings.Contains(err.Error(), "a restore is for cluster admins") {
		t.Error(err)
	}
}

// Catches: --take or --yes that isn't passed on.
func TestRestoreTakes(t *testing.T) {
	backupCluster(t, "none", `echo '{"data":{"sleep-after":"1h"}}'`)
	file := filepath.Join(t.TempDir(), "backup.yaml")
	text := "backup: {list: 6f0c, version: 1}\ntimes: {sleep-after: 4h}\n# end of the backup\n"
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		args          []string
		says, refused string
	}{
		{[]string{"--yes"}, "needs --take\n", ""},
		{[]string{"--take", "time/sleep-after"}, "goes back:", "repeat with --yes"},
		{[]string{"--take", "time/sleep-after", "--yes"}, "put back\n", ""},
	} {
		var out strings.Builder
		err := dispatch(append([]string{"restore", file}, row.args...), &out)
		if !strings.Contains(out.String(), row.says) || (err == nil) != (row.refused == "") || err != nil && !strings.Contains(err.Error(), row.refused) {
			t.Error(row.args, err, out.String())
		}
	}
}
