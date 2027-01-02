package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/compare"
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
		"test.records": strings.Replace(records("123456789", "1.1.0"), `{"items":[`, `{"items":[{"metadata":{"name":"ploceus-deploys"},"data":{"shop":"{\"ended\":\"x\",\"reason\":\"s3cr3t-in-reason\"}"}},`, 1), "other.records": records("abcdef012", "1.0.0"),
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
		if strings.Contains(out.String(), "s3cr3t-in-reason") {
			t.Errorf("%s: a reason reached the output: %q", c.args, out.String())
		}
	}
}

// Catches: an applied deploy that failed sent after a cause that isn't there, a half removed one passed over, and a
// value of the last deploy printed raw.
func TestWhatOfRepoSaysOfTheLastDeploy(t *testing.T) {
	const inBoth = "commit abcdef0 (main) in both"
	for _, c := range []struct {
		why  string
		repo compare.Repo
		want string
	}{
		{"failed after it was applied",
			compare.Repo{A: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main", Last: "not ready"},
				B: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main"}},
			inBoth + "; the last deploy was applied in demo but failed after that"},
		{"half removed",
			compare.Repo{A: compare.Side{Last: "half removed"},
				B: compare.Side{Deployed: true, Commit: "c2", Ref: "main"}},
			"only in test; not fully removed in demo"},
		{"failed before it applied",
			compare.Repo{A: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main", Last: "failed"},
				B: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main"}},
			inBoth + "; the last deploy failed in demo, so the commit doesn't say what runs there"},
		{"failed before it applied, nothing on record",
			compare.Repo{A: compare.Side{Last: "failed"},
				B: compare.Side{Deployed: true, Commit: "c2", Ref: "main"}},
			"only in test; the last deploy failed in demo, and nothing of it is on record there"},
		{"never ended",
			compare.Repo{A: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main", Last: "unfinished"},
				B: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main"}},
			inBoth + "; the last deploy never ended in demo, so the commit doesn't say what runs there"},
		{"never ended, nothing on record",
			compare.Repo{A: compare.Side{Last: "unfinished"},
				B: compare.Side{Deployed: true, Commit: "c2", Ref: "main"}},
			"only in test; the last deploy never ended in demo, and nothing of it is on record there"},
		{"goes on",
			compare.Repo{A: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main", Last: "running"},
				B: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main"}},
			inBoth + "; a deploy goes on in demo, so the commit doesn't say what runs there"},
		{"unreadable",
			compare.Repo{A: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main", Last: "unreadable"},
				B: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main"}},
			inBoth + "; the record of its last deploy can't be read in demo"},
		{"ended well",
			compare.Repo{A: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main"},
				B: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main"}},
			inBoth},
		{"a value it doesn't know",
			compare.Repo{A: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main", Last: "odd\nvalue"},
				B: compare.Side{Deployed: true, Commit: "abcdef012", Ref: "main"}},
			inBoth + "; the last deploy odd value in demo, so the commit doesn't say what runs there"},
	} {
		r := compare.Result{A: "demo", B: "test"}
		if got := ofRepo(r, c.repo); got != c.want {
			t.Errorf("%s: %q, want %q", c.why, got, c.want)
		}
	}
}

// Catches: what can't be read named as if it were its content, or said without what it is that can't be read.
func TestWhatCantBeReadNamesTheRecord(t *testing.T) {
	for _, c := range []struct {
		why      string
		unread   []string
		wantRows []string
	}{
		{"one of the two", []string{"demo"}, []string{
			"  the record of the repositories can't be read in demo",
			"  the record of the infra can't be read in demo",
		}},
		{"both", []string{"demo", "test"}, []string{
			"  the record of the repositories can't be read in demo",
			"  the record of the repositories can't be read in test",
			"  the record of the infra can't be read in demo",
			"  the record of the infra can't be read in test",
		}},
	} {
		r := compare.Result{A: "demo", B: "test", ReposUnread: c.unread}
		r.Infra.Unread = c.unread
		var out strings.Builder
		printCompared(&out, r)
		for _, row := range c.wantRows {
			if !strings.Contains(out.String(), row+"\n") {
				t.Errorf("%s: %q is not in %q", c.why, row, out.String())
			}
		}
		if strings.Contains(out.String(), "  can't be read in ") {
			t.Errorf("%s: what can't be read is unnamed: %q", c.why, out.String())
		}
	}
}
