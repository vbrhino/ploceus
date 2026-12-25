package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Catches: other arguments than two environments taken, another message than that of status without credentials, a
// part that isn't printed, a value on the screen, and "nothing differs" said otherwise.
func TestCompare(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
cd "` + dir + `"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *" configmaps/"*) cat "$2.records";;
  *" deployments,statefulsets") cat "$2.workloads";;
esac`
	records := func(commit, version string) string {
		return `{"items":[{"metadata":{"name":"ploceus-repos"},"data":{"shop":"{\"commit\":\"` + commit + `\",\"ref\":\"main\"}"}},
 {"metadata":{"name":"ploceus-infra"},"data":{"_applied":"{\"version\":\"` + version + `\",\"components\":[\"redis\"]}"}}]}`
	}
	workloads := func(value string) string {
		return `{"items":[{"kind":"Deployment","metadata":{"name":"web"},"spec":{"template":{"spec":{"containers":[{"name":"c","env":[{"name":"LEVEL","value":"` + value + `"}]}]}}}}]}`
	}
	files := map[string]string{"kubectl": script, "demo.yaml": "", "test.yaml": "", "other.yaml": "", "dirty.yaml": "", "more.yaml": "",
		"more.records":   records("abcdef012", "1.0.0"),
		"more.workloads": strings.Replace(workloads("s3cr3t-a"), `]}}}}]}`, `,{"name":"proxy"}]}}}},{"kind":"StatefulSet","metadata":{"name":"db"}}]}`, 1),
		"dirty.records":  strings.Replace(records("abcdef012", "1.0.0"), `,\"ref\":\"main\"`, "", 1), "dirty.workloads": workloads("s3cr3t-a"),
		"demo.records": records("abcdef012", "1.0.0"),
		"test.records": strings.Replace(records("123456789", "1.1.0"), `{"items":[`, `{"items":[{"metadata":{"name":"ploceus-deploys"},"data":{"shop":"{\"ended\":\"x\",\"reason\":\"r\"}"}},`, 1), "other.records": records("abcdef012", "1.0.0"),
		"demo.workloads": workloads("s3cr3t-a"), "test.workloads": workloads("s3cr3t-b"), "other.workloads": workloads("s3cr3t-a")}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for _, c := range []struct{ args, want, wrong string }{
		{"demo test", `repositories
  shop: commit abcdef0 (main) in demo, commit 1234567 (main) in test; the last deploy failed in test, so the commit doesn't say what runs there
  0 repositories are the same
infra
  version 1.0.0 in demo, version 1.1.0 in test
variables
  deployment/web, container c: LEVEL differs
  0 variables are the same
`, ""},
		{"demo other", "demo and other don't differ: the infra, 1 repository and 1 variable are the same\n", ""},
		{"demo dirty", `repositories
  shop: commit abcdef0 (main) in both; a working copy in dirty, so the commit doesn't say what runs there
  0 repositories are the same
infra
  the same
variables
  1 variable is the same
`, ""},
		{"demo more", `repositories
  1 repository is the same
infra
  the same
variables
  deployment/web, container proxy: only in more
  statefulset/db: only in more
  1 variable is the same
`, ""},
		{"demo", "", "use: ploceus compare <a> <b>"},
		{"demo test other", "", "use: ploceus compare <a> <b>"},
		{"demo demo", "", "demo is named twice; give two environments"},
		{"demo nowhere", "", `no credentials for "nowhere"`},
		{"demo Bad_Name", "", `"Bad_Name" is no environment`},
	} {
		var out strings.Builder
		err := dispatch(append([]string{"compare"}, strings.Fields(c.args)...), &out)
		wrong := ""
		if err != nil {
			wrong = err.Error()
		}
		if out.String() != c.want || !strings.HasPrefix(wrong, c.wrong) || (wrong == "") != (c.wrong == "") {
			t.Errorf("%s: %q, %v", c.args, out.String(), err)
		}
	}
}
