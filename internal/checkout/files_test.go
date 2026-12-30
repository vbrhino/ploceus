package checkout

import (
	"cmp"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// alone takes the settings of whoever runs the tests out of the way: their own file of ignores and their git settings
// are no part of a test.
func alone(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
}

// newRepo is a git repository of its own, in a folder of its own.
func newRepo(t *testing.T, in, name string) string {
	t.Helper()
	dir := filepath.Join(in, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	gitAs(t, dir, "init", "-q", "-b", "main")
	return dir
}

// real is a folder as git names it: the folder that holds the test can itself be a link.
func real(t *testing.T, dir string) string {
	t.Helper()
	at, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// put writes a file, with the folders it needs.
func put(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// link is a link under a path, with the target as it stands.
func link(t *testing.T, dir, name, to string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(to, path); err != nil {
		t.Fatal(err)
	}
}

// commitAll is what git add -A and a commit make of a working copy.
func commitAll(t *testing.T, dir string) {
	t.Helper()
	gitAs(t, dir, "add", "-A")
	gitAs(t, dir, "commit", "-qm", "one")
}

// submodule adds a repository of this machine under a path. Only this command may reach one: git refuses a folder of
// the machine as the address of a submodule without the setting, which is given to no other command of a test.
func submodule(t *testing.T, dir, address, at string) {
	t.Helper()
	cmd := exec.Command("git", "-C", dir,
		"-c", "protocol.file.allow=always", "-c", "user.name=t", "-c", "user.email=t@localhost",
		"submodule", "add", "-q", address, at)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git submodule add %s %s: %v\n%s", address, at, err, out)
	}
}

// checkouts is git submodule update --init --recursive: what a person does, and what reaches the folders of the
// machine that the submodules were taken from.
func checkouts(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git submodule update --init --recursive: %v\n%s", err, out)
	}
}

// check looks at what goes along and what stays behind, and that both are sorted with each path once.
func check(t *testing.T, got Listing, paths []string, left map[string]string) {
	t.Helper()
	if !slices.Equal(got.Paths, paths) {
		t.Errorf("goes along: %q, want %q", got.Paths, paths)
	}
	for i := 1; i < len(got.Paths); i++ {
		if got.Paths[i] == got.Paths[i-1] {
			t.Errorf("%q goes along twice", got.Paths[i])
		}
	}
	if !slices.IsSorted(got.Paths) {
		t.Errorf("goes along isn't sorted: %q", got.Paths)
	}
	behind := map[string]string{}
	for _, l := range got.Left {
		behind[l.Path] = l.Reason
	}
	if len(behind) != len(got.Left) {
		t.Errorf("a path stays behind twice: %v", got.Left)
	}
	if !maps.Equal(behind, left) {
		t.Errorf("stays behind: %v, want %v", got.Left, left)
	}
	if !slices.IsSortedFunc(got.Left, func(a, b Left) int { return cmp.Compare(a.Path, b.Path) }) {
		t.Errorf("stays behind isn't sorted: %v", got.Left)
	}
}

// Catches: an ignored file goes along, be it by .gitignore, by one in a subfolder or by .git/info/exclude.
func TestWhatGitIgnoresStaysBehind(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "a.txt", "a")
	commitAll(t, dir)
	put(t, dir, ".gitignore", "*.bak\n")
	put(t, dir, "sub/.gitignore", "keep/\n")
	exclude, err := os.OpenFile(filepath.Join(dir, ".git", "info", "exclude"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exclude.WriteString("hidden.txt\n"); err != nil {
		t.Fatal(err)
	}
	exclude.Close()
	put(t, dir, "old.bak", "x")
	put(t, dir, "sub/keep/a.txt", "x")
	put(t, dir, "hidden.txt", "x")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != real(t, dir) {
		t.Errorf("root %q, want %q", got.Root, real(t, dir))
	}
	check(t, got, []string{".gitignore", "a.txt", "sub/.gitignore"}, nil)
}

// Catches: .env goes along, or config/.ENV.local; and the same for the other names that say a secret is in the file.
func TestANewFileThatLooksLikeASecretIsLeftOut(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "a.txt", "a")
	commitAll(t, dir)
	secrets := []string{
		".env", "config/.ENV.local", "sub/.env.production", "server.pem", "tls/KEY.key",
		"a.p12", "b.PFX", "store.jks", "app.keystore", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519",
		"credentials", "credentials.json", ".npmrc", ".netrc", ".pypirc", "settings.xml",
		"kubeconfig", "prod.kubeconfig",
	}
	want := map[string]string{}
	for _, name := range secrets {
		put(t, dir, name, "x")
		want[name] = whySecret
	}
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"a.txt"}, want)
}

// Catches: a tracked settings.xml is left out; CredentialsService.java, monkey.go or .env.example is left out.
func TestANameThatOnlyLooksLikeASecretGoesAlong(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "settings.xml", "<settings/>")
	commitAll(t, dir)
	for _, name := range []string{
		"CredentialsService.java", "monkey.go", ".env.example", ".env.SAMPLE", ".env.Template",
		"id_rsa.pub", "credentials.yml", "key.pem.txt", "kubeconfig.example", ".envrc", "env.go",
	} {
		put(t, dir, name, "x")
	}
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{
		".env.SAMPLE", ".env.Template", ".env.example", ".envrc", "CredentialsService.java",
		"credentials.yml", "env.go", "id_rsa.pub", "key.pem.txt", "kubeconfig.example",
		"monkey.go", "settings.xml",
	}, nil)
}

// Catches: a link to /etc/passwd, to ../.. or ok -> .env goes along; a link that stays in the repository is left out;
// a path with a link as one of its folders goes along.
func TestALinkThatLeavesTheRepositoryIsLeftOut(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "a.txt", "a")
	put(t, dir, "sub/b.txt", "b")
	put(t, dir, "under/c.txt", "c") // a tracked path under a folder that is a link now
	commitAll(t, dir)
	link(t, dir, "pass", "/etc/passwd")
	link(t, dir, "up", "../..")
	link(t, dir, "sub/up", "../../a.txt")
	link(t, dir, "sub/away", "../../sub/b.txt")
	link(t, dir, "ok", ".env")
	put(t, dir, ".env", "x")
	link(t, dir, "in", "a.txt")
	link(t, dir, "deep", "sub/b.txt")
	link(t, dir, "sub/back", "../a.txt")
	if err := os.RemoveAll(filepath.Join(dir, "under")); err != nil {
		t.Fatal(err)
	}
	link(t, dir, "under", "sub")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"a.txt", "deep", "in", "sub/b.txt", "sub/back", "under"}, map[string]string{
		".env":        whySecret,
		"ok":          whySecret,
		"pass":        whyOutside,
		"sub/away":    whyOutside,
		"sub/up":      whyOutside,
		"under/c.txt": whyLink,
		"up":          whyOutside,
	})
}

// Catches: a pipe, a socket or a device goes along. A socket is refused in every sandbox that runs the tests, so the
// pipe stands for it: git and Lstat see the same kind of file.
func TestASpecialFileIsLeftOut(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "data", "x")
	put(t, dir, "keep.txt", "k")
	commitAll(t, dir)
	if err := os.Remove(filepath.Join(dir, "data")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "data"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"keep.txt"}, map[string]string{"data": whyKind})
}

// Catches: a deleted file breaks the list; a tracked path that is a folder now is named; a folder goes along as a file.
func TestAPathThatIsNoFileAnymoreIsLeftOutWithoutAWord(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "gone.txt", "x")
	put(t, dir, "b.txt", "x")
	put(t, dir, "keep.txt", "x")
	commitAll(t, dir)
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "b.txt")); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "b.txt/inner", "x")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"b.txt/inner", "keep.txt"}, nil)
}

// Catches: a new file in a submodule, or in one in it, is missed; its secret goes along; a submodule that isn't
// checked out goes along, or ends the list; and another repository is taken for the one the person stands in.
func TestSubmodulesGoAlongWithTheirOwn(t *testing.T) {
	alone(t)
	top := t.TempDir()
	small := newRepo(t, top, "small")
	put(t, small, "s.txt", "s")
	commitAll(t, small)
	nested := newRepo(t, top, "nested")
	put(t, nested, "n.txt", "n")
	submodule(t, nested, filepath.Join(top, "small"), "inner")
	commitAll(t, nested)
	dir := newRepo(t, top, "shop")
	put(t, dir, "a.txt", "a")
	submodule(t, dir, filepath.Join(top, "nested"), "mod")
	submodule(t, dir, filepath.Join(top, "small"), "gone")
	commitAll(t, dir)
	checkouts(t, dir)
	gitAs(t, dir, "submodule", "deinit", "-q", "gone")
	put(t, dir, "mod/inner/new.txt", "x")
	put(t, dir, "mod/inner/.env", "x")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{
		".gitmodules", "a.txt",
		"mod/.gitmodules", "mod/inner/new.txt", "mod/inner/s.txt", "mod/n.txt",
	}, map[string]string{
		"gone":           whySubmodule,
		"mod/inner/.env": whySecret,
	})

	// The person may stand in the submodule: then it is the repository, and its own .git file stays behind.
	got, err = Files(filepath.Join(dir, "mod"), []string{"inner/.env"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != real(t, filepath.Join(dir, "mod")) {
		t.Errorf("root %q, want %q", got.Root, real(t, filepath.Join(dir, "mod")))
	}
	check(t, got, []string{".gitmodules", "inner/.env", "inner/new.txt", "inner/s.txt", "n.txt"}, nil)
}

// Catches: submodules are followed for ever, or only one folder deep.
func TestSubmodulesAreFollowedTenDeep(t *testing.T) {
	alone(t)
	at := newRepo(t, t.TempDir(), "deepest")
	put(t, at, "f.txt", "x")
	commitAll(t, at)
	for range 12 {
		next := newRepo(t, t.TempDir(), "outer")
		put(t, next, "f.txt", "x")
		submodule(t, next, at, "in")
		commitAll(t, next)
		at = next
	}
	checkouts(t, at)
	got, err := Files(at, nil)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for depth := range maxSubmodules + 1 {
		paths = append(paths, strings.Repeat("in/", depth)+"f.txt", strings.Repeat("in/", depth)+".gitmodules")
	}
	slices.Sort(paths)
	check(t, got, paths, map[string]string{strings.Repeat("in/", maxSubmodules) + "in": whyDeep})
}

// Catches: a clone inside goes along, or ends the list.
func TestAnotherRepositoryInsideIsLeftOut(t *testing.T) {
	alone(t)
	top := t.TempDir()
	other := newRepo(t, top, "other")
	put(t, other, "o.txt", "o")
	commitAll(t, other)
	dir := newRepo(t, top, "shop")
	put(t, dir, "a.txt", "a")
	commitAll(t, dir)
	clone := exec.Command("git", "-c", "user.name=t", "-c", "user.email=t@localhost", "clone", "-q", other, filepath.Join(dir, "clone"))
	if out, err := clone.CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	fresh := exec.Command("git", "init", "-q", filepath.Join(dir, "sub", "fresh"))
	if out, err := fresh.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"a.txt"}, map[string]string{"clone": whyRepo, "sub/fresh": whyRepo})
}

// Catches: a name with a newline is cut in two; a name with a quote is quoted.
func TestANameWithANewlineGoesAlongWhole(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	name := "two\nlines \"and' a tab\t.txt"
	put(t, dir, name, "x")
	put(t, dir, "a.txt", "a")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"a.txt", name}, nil)
}

// Catches: a name that isn't UTF-8 goes into a manifest that is JSON; the same for the target of a link.
func TestANameThatIsNoUTF8IsLeftOut(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "a.txt", "a")
	commitAll(t, dir)
	// git can hold a name that the folder of the machine can't: the name of a file that was never checked out.
	gitAs(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+gitAs(t, dir, "hash-object", "-w", "a.txt")+",bad\xffname")
	link(t, dir, "away", "\xff\xfe")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"a.txt"}, map[string]string{"away": whyName, "bad\xffname": whyName})
}

// Catches: a worktree is taken for the repository it was made from, and its .git file goes along; a repository
// without a commit finds nothing; a path in the middle of a merge is listed twice, or not at all.
func TestAWorktreeAFirstCommitAndAMerge(t *testing.T) {
	alone(t)
	top := t.TempDir()
	dir := newRepo(t, top, "shop")
	put(t, dir, "f.txt", "main")
	put(t, dir, "k.txt", "k")
	commitAll(t, dir)

	wt := filepath.Join(top, "wt")
	gitAs(t, dir, "worktree", "add", "-q", wt, "-b", "second")
	got, err := Files(wt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != real(t, wt) {
		t.Errorf("root %q, want %q", got.Root, real(t, wt))
	}
	check(t, got, []string{"f.txt", "k.txt"}, nil)

	fresh := newRepo(t, top, "fresh")
	put(t, fresh, "new.txt", "x")
	gitAs(t, fresh, "add", "-A")
	got, err = Files(fresh, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"new.txt"}, nil)

	gitAs(t, dir, "checkout", "-qb", "other")
	put(t, dir, "f.txt", "other")
	commitAll(t, dir)
	gitAs(t, dir, "checkout", "-q", "main")
	put(t, dir, "f.txt", "main again")
	commitAll(t, dir)
	if out, err := exec.Command("git", "-C", dir, "merge", "other").CombinedOutput(); err == nil {
		t.Fatalf("the merge went well: %s", out)
	}
	got, err = Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"f.txt", "k.txt"}, nil)
}

// Catches: GIT_DIR or GIT_INDEX_FILE of a hook leads to another repository; so does a setting of the caller that
// ignores a file, or a pager, or another locale.
func TestWhatTheCallerHasAroundTheCommandHasNoSay(t *testing.T) {
	alone(t)
	top := t.TempDir()
	dir := newRepo(t, top, "shop")
	put(t, dir, "a.txt", "a")
	commitAll(t, dir)
	other := newRepo(t, top, "other")
	put(t, other, "b.txt", "b")
	commitAll(t, other)
	put(t, top, "config", "[core]\n\texcludesFile = "+filepath.Join(top, "ignore")+"\n")
	put(t, top, "ignore", "a.txt\n")
	// what a hook or a script of the machine leaves behind in the environment
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(top, "config"))
	t.Setenv("GIT_PAGER", "fold")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != real(t, dir) {
		t.Errorf("root %q, want %q", got.Root, real(t, dir))
	}
	check(t, got, []string{"a.txt"}, nil)
}

// Catches: include doesn't help, or helps for an ignored file; and from a subfolder, for a path that isn't there.
func TestIncludeOnlyTakesAwayTheReasonOfASecret(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "a.txt", "a")
	put(t, dir, "sub/keep.txt", "k")
	commitAll(t, dir)
	put(t, dir, ".gitignore", "hidden.txt\n")
	put(t, dir, "hidden.txt", "x")
	put(t, dir, ".env", "x")
	put(t, dir, "sub/.env.local", "x")
	got, err := Files(dir, []string{".env", "sub/.env.local"})
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{".env", ".gitignore", "a.txt", "sub/.env.local", "sub/keep.txt"}, nil)

	t.Chdir(filepath.Join(dir, "sub"))
	got, err = Files(".", []string{".env.local"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != real(t, dir) {
		t.Errorf("root %q, want %q", got.Root, real(t, dir))
	}
	check(t, got, []string{".gitignore", "a.txt", "sub/.env.local", "sub/keep.txt"}, map[string]string{".env": whySecret})

	for _, c := range []struct{ names, said string }{
		{"hidden.txt", `include "hidden.txt": git ignores it`},
		{"nope.txt", `include "nope.txt": there is no such file`},
		{"sub", `include "sub": it is a folder, not a file`},
		{"../outside.txt", `include "../outside.txt": it isn't a file of this repository`},
		{"/etc/passwd", `include "/etc/passwd": it isn't a file of this repository`},
		{"a.txt", `include "a.txt" goes along already`},
	} {
		if _, err := Files(dir, []string{c.names}); err == nil || err.Error() != c.said {
			t.Errorf("include %q: %v, want %q", c.names, err, c.said)
		}
	}
	if _, err := Files(dir, []string{".env", ".env"}); err == nil || err.Error() != `include ".env" goes along already` {
		t.Error(err)
	}
}

// Catches: a path that stays behind for another reason goes along because it was named.
func TestIncludeDoesNotHelpForAnotherReason(t *testing.T) {
	alone(t)
	dir := newRepo(t, t.TempDir(), "shop")
	put(t, dir, "data", "x")
	commitAll(t, dir)
	if err := os.Remove(filepath.Join(dir, "data")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "data"), 0o600); err != nil {
		t.Fatal(err)
	}
	link(t, dir, "pass", "/etc/passwd")
	for _, c := range []struct{ name, said string }{
		{"data", `include "data" stays behind: not a file`},
		{"pass", `include "pass" stays behind: link to outside`},
	} {
		if _, err := Files(dir, []string{c.name}); err == nil || err.Error() != c.said {
			t.Errorf("include %q: %v, want %q", c.name, err, c.said)
		}
	}
}

// Catches: no git, no repository or a bare one ends in words nobody understands.
func TestWithoutAWorkingCopyOfGitThereIsNoList(t *testing.T) {
	alone(t)
	top := t.TempDir()
	not := filepath.Join(top, "not")
	if err := os.Mkdir(not, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Files(not, nil); err == nil || !strings.Contains(err.Error(), "isn't a git repository") {
		t.Errorf("no repository: %v", err)
	}
	bare := filepath.Join(top, "bare.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	if _, err := Files(bare, nil); err == nil || !strings.Contains(err.Error(), "without a working copy") {
		t.Errorf("bare repository: %v", err)
	}
	if _, err := Files("", nil); err == nil || err.Error() != "missing project directory" {
		t.Errorf("no folder: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := Files(top, nil); err == nil || !strings.Contains(err.Error(), "git can't be run") {
		t.Errorf("no git: %v", err)
	}
}

// Catches: a new secret that is only staged, or only marked to be added, goes along; so it does in a repository without
// a commit.
func TestASecretThatIsOnlyStagedIsLeftOut(t *testing.T) {
	alone(t)
	top := t.TempDir()
	dir := newRepo(t, top, "shop")
	put(t, dir, "a.txt", "a")
	commitAll(t, dir)
	put(t, dir, ".env", "x")
	gitAs(t, dir, "add", ".env")
	put(t, dir, "k.pem", "x")
	gitAs(t, dir, "add", "-N", "k.pem")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"a.txt"}, map[string]string{".env": whySecret, "k.pem": whySecret})
	got, err = Files(dir, []string{".env"})
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{".env", "a.txt"}, map[string]string{"k.pem": whySecret})

	fresh := newRepo(t, top, "fresh")
	put(t, fresh, "new.txt", "x")
	put(t, fresh, ".env", "x")
	gitAs(t, fresh, "add", "-A")
	got, err = Files(fresh, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{"new.txt"}, map[string]string{".env": whySecret})
}

// Catches: a secret that the person took out of git goes along because the last commit still holds its name; the same
// for a link to one, and in a submodule.
func TestASecretThatWasTakenOutOfGitIsLeftOut(t *testing.T) {
	alone(t)
	top := t.TempDir()
	small := newRepo(t, top, "small")
	put(t, small, ".env", "placeholder")
	commitAll(t, small)
	dir := newRepo(t, top, "shop")
	put(t, dir, ".env", "placeholder")
	put(t, dir, "settings.xml", "<settings/>")
	link(t, dir, "ok", ".env")
	submodule(t, dir, small, "mod")
	commitAll(t, dir)
	gitAs(t, dir, "rm", "-q", "--cached", ".env", "ok")
	gitAs(t, filepath.Join(dir, "mod"), "rm", "-q", "--cached", ".env")
	put(t, dir, ".env", "x")
	put(t, dir, "mod/.env", "x")
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{".gitmodules", "settings.xml"}, map[string]string{".env": whySecret, "ok": whySecret, "mod/.env": whySecret})
}

// Catches: what a submodule committed is taken for new; a secret that is only staged in it goes along; and a submodule
// whose folder is deleted stays behind without a word.
func TestASubmoduleGoesByItsOwnCommit(t *testing.T) {
	alone(t)
	top := t.TempDir()
	small := newRepo(t, top, "small")
	put(t, small, "settings.xml", "<settings/>")
	commitAll(t, small)
	dir := newRepo(t, top, "shop")
	submodule(t, dir, small, "mod")
	submodule(t, dir, small, "gone")
	commitAll(t, dir)
	put(t, dir, "mod/.env", "x")
	gitAs(t, filepath.Join(dir, "mod"), "add", ".env")
	if err := os.RemoveAll(filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{".gitmodules", "mod/settings.xml"}, map[string]string{"gone": whySubmodule, "mod/.env": whySecret})
}

// Catches: a submodule whose path, or a folder before it, is a link now is followed out of the repository.
func TestASubmoduleBehindALinkIsNotFollowed(t *testing.T) {
	alone(t)
	top := t.TempDir()
	small := newRepo(t, top, "small")
	put(t, small, "s.txt", "s")
	commitAll(t, small)
	dir := newRepo(t, top, "shop")
	submodule(t, dir, small, "mod")
	submodule(t, dir, small, "deps/lib")
	commitAll(t, dir)

	elsewhere := newRepo(t, top, "elsewhere")
	put(t, elsewhere, "private.txt", "x")
	commitAll(t, elsewhere)
	far := filepath.Join(top, "far")
	if err := os.Mkdir(far, 0o700); err != nil {
		t.Fatal(err)
	}
	other := newRepo(t, far, "lib")
	put(t, other, "private.txt", "x")
	commitAll(t, other)

	for name, to := range map[string]string{"mod": elsewhere, "deps": far} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		link(t, dir, name, to)
	}
	got, err := Files(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []string{".gitmodules"}, map[string]string{"mod": whyOutside, "deps": whyOutside, "deps/lib": whyLink})
}
