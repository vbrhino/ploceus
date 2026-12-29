package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: -n, --person or --since without effect, a name shown as if somebody had checked it, text of the cluster that colours or
// splits a line in the terminal of an admin, damaged entries left out without a word, or the team of an entry not shown.
func TestAuditShowsWhatWasAskedFor(t *testing.T) {
	kubetest.Kubectl(t, kubetest.Environment("alice"))
	entry := func(at time.Time, env, who string) string {
		return `"` + at.Format("20060102T150405.000Z") + `-` + env + `":"{\"at\":\"` + kubetest.Stamp(at) + `\",\"who\":\"` + who + `\",\"action\":\"sleep\",\"env\":\"` + env + `\",\"team\":\"team-` + env + `\",\"outcome\":\"done\"}"`
	}
	// The fake cluster says that it is 2001.
	now := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	list := `{"items":[{"metadata":{"name":"ploceus-audit-0"},"data":{` + entry(now.Add(-time.Hour), "alpha", `bea\\u001b[31m\\nroot`) + `,` +
		entry(now.Add(-time.Hour), "beta", "carl") + `,` + entry(now.Add(-3*kubetest.Day), "alpha", "dan") + `,"20000101T000000.000Z-bad":"{"}}]}`
	dir := os.Getenv("PLOCEUS_HOME")
	script := "#!/bin/sh\ncase \"$*\" in\n*ploceus-clock*) printf 2001-01-01T00:00:00Z;;\n*jsonpath=*) printf https://127.0.0.1:1;;\n*ploceus-audit-15*) cat '" + filepath.Join(dir, "list") + "';;\n*) exit 1;;\nesac\n"
	for name, text := range map[string]string{"kubectl": script, "list": list} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	problems, err := os.Create(filepath.Join(dir, "problems"))
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	t.Cleanup(func() { os.Stderr = was })
	os.Stderr = problems
	var out strings.Builder
	err = dispatch([]string{"audit", "-n", "alpha", "--since", "2d"}, &out)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	said, _ := os.ReadFile(problems.Name())
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "bea[31m root (not checked)") || strings.Contains(lines[0], "\x1b") ||
		!strings.HasSuffix(lines[0], "done") || !strings.Contains(lines[0], "alpha  team-alpha  ") || string(said) != "1 entry can't be read\n" {
		t.Errorf("err %v, out %q, problems %q", err, out.String(), said)
	}
	out.Reset()
	err = dispatch([]string{"audit", "--person", "CARL"}, &out)
	if err != nil || strings.Count(out.String(), "\n") != 1 || !strings.Contains(out.String(), "carl") {
		t.Errorf("err %v, out %q", err, out.String())
	}
}

// Catches: a long choice of repositories that is cut, or that pads every other line of the log to its width.
func TestAuditShowsALongChoiceWhole(t *testing.T) {
	kubetest.Kubectl(t, kubetest.Environment("alice"))
	what := strings.Repeat("example/repository, ", 20) + "stranger/tool"
	list := `{"items":[{"metadata":{"name":"ploceus-audit-0"},"data":{` +
		`"20010101T000000.000Z-a":"{\"action\":\"catalog\",\"team\":\"blue\",\"what\":\"` + what + `\",\"outcome\":\"done\"}",` +
		`"20000101T000000.000Z-b":"{\"action\":\"sleep\",\"outcome\":\"done\"}"}}]}`
	dir := os.Getenv("PLOCEUS_HOME")
	script := "#!/bin/sh\ncase \"$*\" in\n*ploceus-clock*) printf 2001-01-01T00:00:00Z;;\n*jsonpath=*) printf https://127.0.0.1:1;;\n*ploceus-audit-15*) cat '" + filepath.Join(dir, "list") + "';;\n*) exit 1;;\nesac\n"
	for name, text := range map[string]string{"kubectl": script, "list": list} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	err := dispatch([]string{"audit"}, &out)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if err != nil || len(lines) != 2 || !strings.HasSuffix(lines[0], "  "+what) || len(lines[1]) > 150 {
		t.Errorf("err %v, out %q", err, out.String())
	}
}
