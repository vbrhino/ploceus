package checkout

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// catalog makes the catalog of this machine one file with that text, in a folder of its own.
func catalog(t *testing.T, text string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("HOME", dir) // no logins of whoever runs the test
	file := filepath.Join(dir, "catalog.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	saved := config.Current.Catalogs
	t.Cleanup(func() { config.Current.Catalogs = saved })
	config.Current.Catalogs = []string{file}
	return dir
}

// Catches: the folder of a checkout in what the browser gets.
func TestTheCatalogOfTheUIHoldsNoLocalPath(t *testing.T) {
	dir := catalog(t, "repos: [{name: shop, path: shop}]")
	if err := os.Mkdir(filepath.Join(dir, "shop"), 0o700); err != nil {
		t.Fatal(err)
	}
	items, err := NewWorkspace("").Catalog()
	raw, _ := json.Marshal(items)
	if err != nil || len(items) != 1 || items[0].Name != "shop" || strings.Contains(string(raw), dir) {
		t.Errorf("err %v, catalog %s", err, raw)
	}
}

// Catches: the branch that the catalog proposes for a checkout taken from the wrong place: what the remote has as its
// own, else main, else master, else what is checked out, else HEAD; and one that the file names, which wins.
func TestTheBranchThatTheCatalogProposes(t *testing.T) {
	for name, c := range map[string]struct {
		branches      []string
		own, detached string // the branch that the remote has as its own, and what to stand on without a branch
		file, want    string // what the catalog file names for itself
	}{
		"what the remote has as its own": {branches: []string{"trunk", "main"}, own: "trunk", want: "trunk"},
		"main":                           {branches: []string{"main", "feature/x"}, want: "main"},
		"only master":                    {branches: []string{"master"}, want: "master"},
		"neither":                        {branches: []string{"feature/x"}, want: "feature/x"},
		"no branch checked out":          {branches: []string{"feature/x"}, detached: "@", want: "HEAD"},
		"one in the file wins":           {branches: []string{"trunk", "main"}, own: "trunk", file: "chosen", want: "chosen"},
	} {
		t.Run(name, func(t *testing.T) {
			file := "repos: [{name: shop, path: shop}]"
			if c.file != "" {
				file = "repos: [{name: shop, path: shop, branch: " + c.file + "}]"
			}
			dir := catalog(t, file)
			seed := filepath.Join(dir, "seed")
			if err := os.Mkdir(seed, 0o700); err != nil {
				t.Fatal(err)
			}
			gitAs(t, seed, "init", "-q", "-b", c.branches[0])
			if err := os.WriteFile(filepath.Join(seed, "file"), []byte("one"), 0o600); err != nil {
				t.Fatal(err)
			}
			gitAs(t, seed, "add", "-A")
			gitAs(t, seed, "commit", "-qm", "one")
			for _, b := range c.branches[1:] {
				gitAs(t, seed, "branch", b)
			}
			if c.own != "" {
				gitAs(t, seed, "symbolic-ref", "HEAD", "refs/heads/"+c.own)
			}
			gitAs(t, dir, "clone", "-q", "--bare", "seed", "origin.git")
			gitAs(t, dir, "clone", "-q", "origin.git", "shop")
			here := filepath.Join(dir, "shop")
			if c.own == "" { // a remote that was fetched without ever saying which branch is its own
				gitAs(t, here, "remote", "set-head", "origin", "-d")
			}
			if c.detached != "" {
				gitAs(t, here, "checkout", "-q", "--detach", c.detached)
			}
			items, err := Catalog()
			if err != nil || len(items) != 1 || items[0].Branch != c.want {
				t.Errorf("%v %+v", err, items)
			}
		})
	}
}

// Catches: a job that fails before its deploy begins hides behind an older result, or an old job hides a newer one.
func TestJobsSayWhetherADeployBegan(t *testing.T) {
	early, late := &job{}, &job{}
	_, _ = early.Write([]byte("unknown ref feature\n"))
	_, _ = late.Write([]byte("==> 2030-01-01T00:00:00Z Read manifest\n"))
	got := (&Workspace{jobs: []*job{early, late}}).Jobs()
	if len(got) != 2 || got[0].Began || !got[1].Began {
		t.Errorf("%+v", got)
	}
}

// Catches: a deploy job without a time, or not that of the cluster, so no later entry ever replaces it.
func TestADeployJobKeepsWhenItStarted(t *testing.T) {
	for name, clock := range map[string]string{"by the cluster": `printf 2030-01-01T10:00:00Z`, "cluster unreachable": `exit 1`} {
		dir := catalog(t, "repos: [{name: shop, path: shop}]")
		script := `#!/bin/sh
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *ploceus-clock*) ` + clock + `;;
esac`
		for file, text := range map[string]string{"kubectl": script, "alpha.yaml": ""} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Setenv("PLOCEUS_HOME", dir)
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		w := NewWorkspace("true")
		if _, err := w.Start("alpha", "shop", "deploy"); err != nil {
			t.Fatal(err)
		}
		var got []api.Job
		kubetest.Eventually(t, "the job ends", func() bool {
			got = w.Jobs()
			return len(got) == 1 && !got[0].Running
		})
		at, err := time.Parse(time.RFC3339, got[0].Started)
		if name == "by the cluster" && got[0].Started != "2030-01-01T09:59:55Z" || name != "by the cluster" && (err != nil || time.Since(at).Abs() > time.Minute) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Catches: a deploy that doesn't get the folder of its checkout, the namespace or the branch.
func TestAJobRunsTheCommandForItsRepository(t *testing.T) {
	dir := catalog(t, "repos: [{name: shop, path: shop}]")
	w := NewWorkspace("echo")
	for kind, want := range map[string]string{"deploy": "deploy " + filepath.Join(dir, "shop") + " -n alpha --until-eof --ref main\n", "destroy": "destroy gone -n alpha --until-eof --ref main\n"} {
		repo := map[string]string{"deploy": "shop", "destroy": "gone"}[kind]
		id, err := w.Start("alpha", repo, kind, "--ref", "main")
		if err != nil {
			t.Fatal(err)
		}
		var got api.JobLog
		kubetest.Eventually(t, "the job ends", func() bool { got, err = w.JobLog(id, 0); return err == nil && !got.Running })
		if got.Text != want || got.Failed {
			t.Errorf("%s: %+v", kind, got)
		}
	}
}

// Catches: two deploys of one repository into one environment at a time, or one that keeps a neighbour out.
func TestOneJobOfARepositoryAtATime(t *testing.T) {
	dir := t.TempDir()
	exe, release := filepath.Join(dir, "waits"), filepath.Join(dir, "release")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nwhile [ ! -e "+release+" ]; do sleep 0.05; done\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	w := NewWorkspace(exe)
	ended := func() bool { return !slices.ContainsFunc(w.Jobs(), func(j api.Job) bool { return j.Running }) }
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0o600)
		kubetest.Eventually(t, "the jobs end", ended)
	})
	var p api.Problem
	for i, c := range []struct {
		ns, repo string
		status   int
	}{{"alpha", "shop", 0}, {"alpha", "shop", 409}, {"beta", "shop", 0}, {"alpha", "web", 0}} {
		_, err := w.Start(c.ns, c.repo, "destroy")
		if c.status == 0 && err != nil || c.status != 0 && (!errors.As(err, &p) || p.Status != c.status) {
			t.Errorf("start %d: %v", i, err)
		}
	}
}

// Catches: a cancel that leaves the job going, one of another environment or of a job that ended, and a success that
// reads as cancelled.
func TestACancelClosesTheStdinOfAJob(t *testing.T) {
	for name, c := range map[string]struct {
		end       string
		cancelled bool
	}{"ends with an error": {"exit 1", true}, "had just succeeded": {"exit 0", false}} {
		t.Run(name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "waits")
			if err := os.WriteFile(exe, []byte("#!/bin/sh\ncat >/dev/null\n"+c.end+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			w := NewWorkspace(exe)
			id, err := w.Start("alpha", "shop", "destroy")
			if err != nil {
				t.Fatal(err)
			}
			var p api.Problem
			if err := w.Cancel("beta", id); !errors.As(err, &p) || p.Status != 404 || !w.Jobs()[0].Running {
				t.Errorf("of another environment: %v", err)
			}
			if err := w.Cancel("alpha", id); err != nil {
				t.Fatal(err)
			}
			kubetest.Eventually(t, "the job ends", func() bool { return !w.Jobs()[0].Running })
			if got := w.Jobs()[0].Cancelled; got != c.cancelled {
				t.Errorf("cancelled %t", got)
			}
			if err := w.Cancel("alpha", id); !errors.As(err, &p) || p.Status != 409 {
				t.Errorf("once more: %v", err)
			}
		})
	}
}

// Catches: a position that is ignored, so the page repeats the whole log at every poll, or an unknown id that is not a
// 404.
func TestAJobLogStartsWhereItIsAsked(t *testing.T) {
	j := &job{ID: 1}
	_, _ = j.Write([]byte("abc"))
	w := &Workspace{jobs: []*job{j}}
	got, err := w.JobLog("1", 1)
	if err != nil || got != (api.JobLog{Next: 3, Text: "bc"}) {
		t.Errorf("%+v %v", got, err)
	}
	var p api.Problem
	if _, err := w.JobLog("one", 0); !errors.As(err, &p) || p.Status != 404 {
		t.Error(err)
	}
}

// Catches: a job that couldn't be started and stays listed as running, which refuses the next one and can't be cancelled.
func TestAJobThatCantStartIsNotListed(t *testing.T) {
	w := NewWorkspace("/bin/true")
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &was); err != nil {
		t.Fatal(err)
	}
	none := was
	none.Cur = 0 // no pipe can be made
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &none); err != nil {
		t.Fatal(err)
	}
	_, err := w.Start("alpha", "shop", "destroy")
	if back := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &was); back != nil {
		t.Fatal(back)
	}
	if err == nil || len(w.Jobs()) != 0 {
		t.Errorf("%v: %+v", err, w.Jobs())
	}
}
