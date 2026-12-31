package main

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const adminServer = "https://api.example.test"

func authority(name string) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(name)})
}

type object = map[string]any

// seen is what kubectl says of a file: one cluster with the authority of that name, and one user.
func seen(server, ca string, cluster, user object) string {
	c := object{"server": server, "certificate-authority-data": authority(ca)}
	maps.Copy(c, cluster)
	raw, _ := json.Marshal(object{"apiVersion": "v1", "kind": "Config", "current-context": "work",
		"clusters": []any{object{"name": "c", "cluster": c}}, "users": []any{object{"name": "u", "user": user}}})
	return string(raw)
}

func adminFile(token string) string { return seen(adminServer, "chosen", nil, object{"token": token}) }

// shows puts a kubectl on the PATH that prints the file that KUBECONFIG names, else that of the home folder. It gives
// every call with that variable.
func shows(t *testing.T) (calls func() string) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
echo "$KUBECONFIG|$*" >> "` + bin + `/calls"
file="${KUBECONFIG:-$HOME/.kube/config}"
case "$*" in
  *"--context nope"*) cat "$file" >&2; exit 1;;
  "config view "*) if grep -q '^fails' "$file"; then cat "$file" >&2; exit 1; fi; cat "$file";;
  *) exit 1;;
esac`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return func() string { b, _ := os.ReadFile(filepath.Join(bin, "calls")); return string(b) }
}

func put(t *testing.T, dir, name, text string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func record(t *testing.T, how, ca string) {
	t.Helper()
	certificate, err := kube.Fingerprint(authority(ca))
	if err != nil {
		t.Fatal(err)
	}
	c := kube.Choice{Server: adminServer, Certificate: certificate, How: how, Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	if how == kube.ByLoginAt {
		c.Login = "https://ui.example.test"
	}
	if err := kube.WriteChoice(c); err != nil {
		t.Fatal(err)
	}
}

// kept is a folder with files of others, the file of an admin, and a record chosen this way; no record without one.
// asked says whether kubectl was called for more than reading a file.
func kept(t *testing.T, how string) (dir string, asked func() bool) {
	t.Helper()
	dir = t.TempDir()
	calls := shows(t)
	for name, text := range map[string]string{"admin.yaml": adminFile("t"), "alpha.yaml": "", "push.json": ""} {
		put(t, dir, name, text)
	}
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
	if how != "" {
		record(t, how, "chosen")
	}
	return dir, func() bool {
		for _, call := range strings.Split(strings.TrimSpace(calls()), "\n") {
			if call != "" && !strings.Contains(call, "|config view ") {
				return true
			}
		}
		return false
	}
}

func files(t *testing.T, dir string) (names []string) {
	t.Helper()
	all, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range all {
		names = append(names, f.Name())
	}
	return names
}

func ploceus(args ...string) (string, error) {
	var out strings.Builder
	err := dispatch(args, &out)
	return out.String(), err
}

// Catches: a record not shown in full, and a folder without one said to have one.
func TestClusterSaysWhichClusterTheFolderTakes(t *testing.T) {
	full, err := kube.Fingerprint(authority("chosen"))
	if err != nil {
		t.Fatal(err)
	}
	for how, want := range map[string][]string{
		"":             {"this folder takes a cluster on this machine only"},
		kube.ByAdmin:   {"https://api.example.test", full, "by an admin, 2026-01-02T03:04:05Z"},
		kube.ByLoginAt: {"https://api.example.test", full, "by signing in at https://ui.example.test, 2026-01-02T03:04:05Z"},
	} {
		_, asked := kept(t, how)
		said, err := ploceus("cluster")
		for _, w := range want {
			if err != nil || !strings.Contains(said, w) {
				t.Errorf("%q: %q %v", how, said, err)
			}
		}
		if asked() {
			t.Errorf("%q: a cluster was asked", how)
		}
	}
}

// Catches: forget leaving the file of the admin, taking other files, or saying it removed what it didn't.
func TestClusterForgetRemovesTheRecordAndTheFileOfItsAdmin(t *testing.T) {
	dir, asked := kept(t, kube.ByAdmin)
	said, err := ploceus("cluster", "forget")
	want := "removed " + filepath.Join(dir, "admin.yaml") + "\nremoved " + filepath.Join(dir, "cluster.json") + "\n"
	if err != nil || said != want || asked() {
		t.Errorf("%q %v, asked %v", said, err, asked())
	}
	if left := files(t, dir); !slices.Equal(left, []string{"alpha.yaml", "push.json"}) {
		t.Errorf("left %v", left)
	}

	// Without the file of the admin, as after a run that was cut off.
	dir, _ = kept(t, kube.ByAdmin)
	if err := os.Remove(filepath.Join(dir, "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	if said, err := ploceus("cluster", "forget"); err != nil || said != "removed "+filepath.Join(dir, "cluster.json")+"\n" {
		t.Errorf("%q %v", said, err)
	}
}

// Catches: forget leaving the copies that a write beside admin.yaml leaves, or not naming each one.
func TestClusterForgetRemovesCopiesOfTheAdmin(t *testing.T) {
	dir, asked := kept(t, kube.ByAdmin)
	for _, name := range []string{"admin.yaml.1", "admin.yaml.42"} {
		put(t, dir, name, adminFile("t"))
	}
	said, err := ploceus("cluster", "forget")
	want := "removed " + filepath.Join(dir, "admin.yaml") + "\n" +
		"removed " + filepath.Join(dir, "admin.yaml.1") + "\n" +
		"removed " + filepath.Join(dir, "admin.yaml.42") + "\n" +
		"removed " + filepath.Join(dir, "cluster.json") + "\n"
	if err != nil || said != want || asked() {
		t.Errorf("%q %v, asked %v, want %q", said, err, asked(), want)
	}
	if left := files(t, dir); !slices.Equal(left, []string{"alpha.yaml", "push.json"}) {
		t.Errorf("left %v", left)
	}

	// Without admin.yaml, as after a run that was cut off.
	dir, _ = kept(t, kube.ByAdmin)
	if err := os.Remove(filepath.Join(dir, "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "admin.yaml.7", adminFile("t"))
	said, err = ploceus("cluster", "forget")
	want = "removed " + filepath.Join(dir, "admin.yaml.7") + "\nremoved " + filepath.Join(dir, "cluster.json") + "\n"
	if err != nil || said != want {
		t.Errorf("%q %v, want %q", said, err, want)
	}
	if left := files(t, dir); !slices.Equal(left, []string{"alpha.yaml", "push.json"}) {
		t.Errorf("left %v", left)
	}
}

// Catches: forget taking a file that only looks like a copy of admin.yaml.
func TestClusterForgetLeavesWhatIsNoCopy(t *testing.T) {
	dir, _ := kept(t, kube.ByAdmin)
	for _, name := range []string{"admin.yaml.bak", "admin.yaml.1.old", "admin.yaml.", "admin.yaml.01", "admin.yaml.202612301200"} {
		put(t, dir, name, adminFile("t"))
	}
	put(t, dir, "admin.yaml.4", adminFile("t"))
	if err := os.Symlink(filepath.Join(dir, "admin.yaml.bak"), filepath.Join(dir, "admin.yaml.2")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "admin.yaml.3"), 0o700); err != nil {
		t.Fatal(err)
	}
	said, err := ploceus("cluster", "forget")
	want := "removed " + filepath.Join(dir, "admin.yaml") + "\n" +
		"removed " + filepath.Join(dir, "admin.yaml.4") + "\n" +
		"removed " + filepath.Join(dir, "cluster.json") + "\n"
	if err != nil || said != want {
		t.Errorf("%q %v, want %q", said, err, want)
	}
	left := files(t, dir)
	wantLeft := []string{"admin.yaml.", "admin.yaml.01", "admin.yaml.1.old", "admin.yaml.2", "admin.yaml.202612301200", "admin.yaml.3", "admin.yaml.bak", "alpha.yaml", "push.json"}
	if !slices.Equal(left, wantLeft) {
		t.Errorf("left %v, want %v", left, wantLeft)
	}
	for name, mode := range map[string]os.FileMode{"admin.yaml.2": os.ModeSymlink, "admin.yaml.3": os.ModeDir} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || info.Mode()&mode == 0 {
			t.Errorf("%s: %v %v, want %v", name, info, err, mode)
		}
	}
}

// Catches: a copy that can't be removed described without its path, or the record removed anyway.
func TestClusterForgetKeepsTheRecordWhenACopyStays(t *testing.T) {
	dir, _ := kept(t, kube.ByAdmin)
	if err := os.Remove(filepath.Join(dir, "admin.yaml")); err != nil {
		t.Fatal(err)
	}
	copy := put(t, dir, "admin.yaml.8", adminFile("t"))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	said, err := ploceus("cluster", "forget")
	if err == nil || !strings.Contains(err.Error(), copy) {
		t.Errorf("%q %v, want an error naming %s", said, err, copy)
	}
	if _, err := os.Stat(filepath.Join(dir, "cluster.json")); err != nil {
		t.Errorf("the record went: %v", err)
	}
}

// Catches: forget removing something without a record of an admin.
func TestClusterForgetRemovesNothingElse(t *testing.T) {
	for how, c := range map[string]struct{ said, fails string }{
		"":             {said: "nothing removed"},
		kube.ByLoginAt: {fails: "ploceus logout"},
		"damaged":      {fails: "cluster.json"},
	} {
		record := how
		if how == "damaged" {
			record = ""
		}
		dir, asked := kept(t, record)
		if how == "damaged" {
			if err := os.WriteFile(filepath.Join(dir, "cluster.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		before := files(t, dir)
		said, err := ploceus("cluster", "forget")
		if c.fails == "" && (err != nil || !strings.Contains(said, c.said)) || c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)) {
			t.Errorf("%q: %q %v", how, said, err)
		}
		if after := files(t, dir); !slices.Equal(before, after) || asked() {
			t.Errorf("%q: %v became %v, asked %v", how, before, after, asked())
		}
	}
}

// admins is a folder that isn't made yet, and the file of an admin elsewhere. The home folder and KUBECONFIG name
// another cluster.
func admins(t *testing.T, text string) (dir, file string, calls func() string) {
	t.Helper()
	dir, home := filepath.Join(t.TempDir(), "state"), t.TempDir()
	calls = shows(t)
	if err := os.MkdirAll(filepath.Join(home, ".kube"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := put(t, home, ".kube/config", seen("https://other.example.test", "other", nil, object{"token": "t"}))
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", other)
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(home, "none.yaml"))
	return dir, put(t, t.TempDir(), "admin.conf", text), calls
}

func use(file string, more ...string) (string, error) {
	return ploceus(append([]string{"cluster", "use", "--kubeconfig", file, "--context", "work"}, more...)...)
}

// Catches: a default for a flag that is left out, and kubectl called before both are given.
func TestClusterUseNeedsBothFlags(t *testing.T) {
	dir, file, calls := admins(t, adminFile("t"))
	for _, args := range [][]string{{}, {"--kubeconfig", file}, {"--context", "work"}} {
		_, err := ploceus(append([]string{"cluster", "use", "--yes"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "needs --kubeconfig <file> and --context <name>") || calls() != "" {
			t.Errorf("%v: %v, called %q", args, err, calls())
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the folder was made", err)
	}
}

// Catches: KUBECONFIG, the file of the home folder or the current context deciding, the cluster asked, and a file that
// kubectl would join with others.
func TestClusterUseReadsOnlyTheFileThatIsNamed(t *testing.T) {
	_, file, calls := admins(t, adminFile("t"))
	t.Chdir(filepath.Dir(file))
	said, err := use(filepath.Base(file))
	if err != nil || !strings.Contains(said, `"https://api.example.test"`) || strings.Contains(said, "other.example.test") {
		t.Errorf("%q %v", said, err)
	}
	here, err := filepath.Abs(filepath.Base(file))
	if err != nil {
		t.Fatal(err)
	}
	if want := here + "|config view --raw --minify --flatten --context work -o json\n"; calls() != want {
		t.Errorf("called %q, want %q", calls(), want)
	}
	before := calls()
	if _, err := use(file + string(os.PathListSeparator) + os.Getenv("KUBECONFIG")); err == nil || !strings.Contains(err.Error(), "takes one file") || calls() != before {
		t.Errorf("a list of files: %v, called %q", err, calls())
	}
}

// Catches: a file that can't be trusted, or that this folder can't use, taken.
func TestClusterUseRefuses(t *testing.T) {
	token := object{"token": "t"}
	with := func(cluster object) string { return seen(adminServer, "chosen", cluster, token) }
	as := func(user object) string { return seen(adminServer, "chosen", nil, user) }
	both := func(more object) string {
		u := object{"token": "t"}
		maps.Copy(u, more)
		return as(u)
	}
	for name, c := range map[string]struct{ file, says string }{
		"insecure":             {with(object{"insecure-skip-tls-verify": true}), "insecure-skip-tls-verify"},
		"a proxy":              {with(object{"proxy-url": "http://proxy.example.test"}), "a proxy-url"},
		"http":                 {seen("http://api.example.test", "chosen", nil, token), "not an https address"},
		"a user in it":         {seen("https://u@api.example.test", "chosen", nil, token), "not an https address"},
		"a query in it":        {seen(adminServer+"?a=b", "chosen", nil, token), "not an https address"},
		"no authority":         {with(object{"certificate-authority-data": nil}), "no certificate authority"},
		"this machine":         {seen("https://127.0.0.1:6443", "chosen", nil, token), "needs no choice"},
		"a relative program":   {as(object{"exec": object{"command": "./bin/sign-in"}}), "is a relative path"},
		"a relative tokenFile": {both(object{"tokenFile": "token"}), "tokenFile is a relative path"},
		"auth-provider":        {both(object{"auth-provider": object{"name": "old"}}), "auth-provider"},
		"as":                   {both(object{"as": "somebody"}), "acts as somebody else"},
		"as-uid":               {both(object{"as-uid": "7"}), "acts as somebody else"},
		"as-groups":            {both(object{"as-groups": []string{"g"}}), "acts as somebody else"},
		"as-user-extra":        {both(object{"as-user-extra": object{"a": []string{"b"}}}), "acts as somebody else"},
		"no way to sign in":    {as(object{}), "no way to sign in"},
		"a certificate only":   {as(object{"client-certificate-data": "Yw=="}), "no way to sign in"},
		"a name only":          {as(object{"username": "u"}), "no way to sign in"},
		"no cluster":           {`{"users":[]}`, "kubectl can't read it"},
		"no JSON":              {"nonsense", "kubectl can't read it"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, file, _ := admins(t, c.file)
			said, err := use(file, "--yes")
			if err == nil || !strings.Contains(err.Error(), c.says) || said != "" {
				t.Errorf("%q %v", said, err)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Error("the folder was made", err)
			}
		})
	}
}

// Catches: a way to sign in that isn't taken, or isn't said.
func TestClusterUseSaysHowTheFileSignsIn(t *testing.T) {
	full, err := kube.Fingerprint(authority("chosen"))
	if err != nil {
		t.Fatal(err)
	}
	for want, user := range map[string]object{
		"with a client certificate":               {"client-certificate-data": "Yw==", "client-key-data": "aw=="},
		"with a token\n":                          {"token": "t"},
		`with a token from the file "/run/token"`: {"tokenFile": "/run/token"},
		"with a user name with a password":        {"username": "u", "password": "p"},
		`with the program "cloud" with 2 arguments and the variables "PROFILE"`: {"exec": object{"command": "cloud", "args": []string{"a", "b"},
			"env": []any{object{"name": "PROFILE", "value": "v"}}}},
		`with the program "/opt/sign-in" with 0 arguments`: {"exec": object{"command": "/opt/sign-in"}},
	} {
		_, file, _ := admins(t, seen(adminServer, "chosen", object{"tls-server-name": "kube\x1b[2J"}, user))
		said, err := use(file)
		if err != nil || !strings.Contains(said, want) || !strings.Contains(said, `tls-server-name  "kube\x1b[2J"`) || !strings.Contains(said, "certificate      "+full+"\n") {
			t.Errorf("%s: %q %v", want, said, err)
		}
	}
}

// Catches: a value, a token, an argument or what kubectl said in the output or an error.
func TestClusterUseShowsNoSecret(t *testing.T) {
	const secret = "s3cret-of-the-file"
	user := object{"token": secret, "username": "u", "password": secret, "client-certificate-data": []byte(secret), "client-key-data": []byte(secret),
		"exec": object{"command": "cloud", "args": []string{secret}, "env": []any{object{"name": "A", "value": secret}}}}
	_, file, _ := admins(t, seen(adminServer, "chosen", nil, user))
	for _, more := range [][]string{nil, {"--yes"}} {
		if said, err := use(file, more...); err != nil || strings.Contains(said, secret) {
			t.Errorf("%q %v", said, err)
		}
	}
	for name, text := range map[string]string{"kubectl fails": "fails " + secret, "no JSON": secret,
		"refused": seen("https://u:"+secret+"@api.example.test", "chosen", nil, user)} {
		_, file, _ := admins(t, text)
		if said, err := use(file, "--yes"); err == nil || strings.Contains(said+err.Error(), secret) {
			t.Errorf("%s: %q %v", name, said, err)
		}
	}
	_, file, _ = admins(t, secret)
	if said, err := ploceus("cluster", "use", "--kubeconfig", file, "--context", "nope"); err == nil || strings.Contains(said+err.Error(), secret) ||
		!strings.Contains(err.Error(), `no context "nope"`) {
		t.Errorf("%q %v", said, err)
	}
}

// Catches: something written, or the folder made, without --yes, and a command to repeat that a shell reads otherwise.
func TestClusterUseWritesOnlyWithYes(t *testing.T) {
	dir, _, _ := admins(t, "")
	if err := os.Unsetenv("PLOCEUS_HOME"); err != nil {
		t.Fatal(err)
	}
	file := put(t, t.TempDir(), "it's $HOME.conf", adminFile("t"))
	said, err := use(file)
	want := "\n  ploceus cluster use --kubeconfig '" + strings.ReplaceAll(file, "'", `'\''`) + "' --context work --yes\n"
	if err != nil || !strings.Contains(said, "nothing is written") || !strings.HasSuffix(said, want) {
		t.Errorf("%q %v, want %q", said, err, want)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the folder was made", err)
	}
}

// Catches: the command that cluster use prints without --yes choosing another folder when pasted elsewhere.
func TestClusterUseNamesTheFolderInTheCommandToRepeat(t *testing.T) {
	_, _, _ = admins(t, "")
	folder := filepath.Join(t.TempDir(), "my folder")
	t.Setenv("PLOCEUS_HOME", folder)
	file := put(t, t.TempDir(), "admin.conf", adminFile("t"))
	said, err := use(file)
	want := "PLOCEUS_HOME=" + kube.ShellWord(folder) + " ploceus cluster use --kubeconfig " + kube.ShellWord(file) + " --context work --yes\n"
	if err != nil || !strings.HasSuffix(said, want) {
		t.Errorf("%q %v, want suffix %q", said, err, want)
	}
}

// Catches: a relative PLOCEUS_HOME printed as it is, which would choose another folder depending on where it is pasted.
func TestClusterUseNamesTheFolderAsAnAbsolutePath(t *testing.T) {
	_, _, _ = admins(t, "")
	where := t.TempDir()
	t.Chdir(where)
	t.Setenv("PLOCEUS_HOME", "my folder")
	file := put(t, where, "admin.conf", adminFile("t"))
	said, err := use(file)
	want := "PLOCEUS_HOME=" + kube.ShellWord(filepath.Join(where, "my folder")) + " ploceus cluster use --kubeconfig " + kube.ShellWord(file) + " --context work --yes\n"
	if err != nil || !strings.HasSuffix(said, want) {
		t.Errorf("%q %v, want suffix %q", said, err, want)
	}
}

// Catches: the record or the key not written, not what was read, readable by others, or refused afterwards.
func TestClusterUseWritesWhatOpenTakes(t *testing.T) {
	dir, file, calls := admins(t, adminFile("t"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"admin.yaml", "cluster.json"} {
		text := adminFile("before")
		if name == "cluster.json" {
			record(t, kube.ByAdmin, "chosen")
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			text = string(raw)
		}
		if err := os.Chmod(put(t, dir, name, text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	said, err := use(file, "--yes")
	if err != nil || !strings.HasSuffix(said, "wrote "+filepath.Join(dir, "cluster.json")+"\nwrote "+filepath.Join(dir, "admin.yaml")+"\n") {
		t.Fatalf("%q %v", said, err)
	}
	for _, name := range []string{"admin.yaml", "cluster.json"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Error(name, info.Mode(), err)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "admin.yaml")); err != nil || string(raw) != adminFile("t") {
		t.Errorf("admin.yaml %q %v", raw, err)
	}
	c, _, err := kube.ReadChoice()
	if err != nil || c.How != kube.ByAdmin || c.Server != adminServer || time.Since(c.Chosen) > time.Minute {
		t.Errorf("%+v %v", c, err)
	}
	k, err := kube.Admin()
	if err != nil || k.Config != filepath.Join(dir, "admin.yaml") {
		t.Errorf("%v after %q", err, calls())
	}
}

// Catches: the same command unable to finish a run that was cut off, to put in a new key, or to take over a record
// that was made by signing in at that cluster.
func TestClusterUseGoesThroughAgainForTheSameCluster(t *testing.T) {
	for name, c := range map[string]struct{ how, key string }{
		"cut off after the record": {how: kube.ByAdmin},
		"a new key":                {how: kube.ByAdmin, key: adminFile("before")},
		"chosen by signing in":     {how: kube.ByLoginAt},
	} {
		dir, file, _ := admins(t, adminFile("now"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		record(t, c.how, "chosen")
		if c.key != "" {
			put(t, dir, "admin.yaml", c.key)
		}
		_, err := use(file, "--yes")
		raw, _ := os.ReadFile(filepath.Join(dir, "admin.yaml"))
		chosen, _, _ := kube.ReadChoice()
		if err != nil || string(raw) != adminFile("now") || chosen.How != kube.ByAdmin {
			t.Errorf("%s: %v %q %+v", name, err, raw, chosen)
		}
	}
}

func snapshot(t *testing.T, dir string) (all []string) {
	t.Helper()
	for _, name := range files(t, dir) {
		raw, _ := os.ReadFile(filepath.Join(dir, name))
		all = append(all, name+": "+string(raw))
	}
	return all
}

// Catches: a key of another cluster, or a file that can't be told, in a folder that is then given to this one.
func TestClusterUseKeepsOneClusterToAFolder(t *testing.T) {
	other := seen("https://other.example.test", "other", nil, object{"token": "t"})
	for name, c := range map[string]struct{ file, text, says string }{
		"a record":                    {file: "cluster.json", says: "belongs to"},
		"a record that can't be read": {file: "cluster.json", text: "{", says: "can't read which cluster"},
		"the admin":                   {"admin.yaml", other, "is of another cluster"},
		"an empty admin":              {"admin.yaml", "", "can't be read"},
		"the sign-in":                 {"login_key.yaml", other, "is of another cluster"},
		"an environment":              {"alpha.yaml", other, "is of another cluster"},
		"the toolbox of the admin":    {"admin.toolbox.yaml", seen("https://ploceus-k3s:6443", "chosen", nil, nil), "is of another cluster"},
		"its toolbox":                 {"alpha.toolbox.yaml", seen("https://ploceus-k3s:6443", "chosen", nil, nil), "is of another cluster"},
		"another certificate":         {"alpha.yaml", seen(adminServer, "other", nil, nil), "is of another cluster"},
		"insecure":                    {"alpha.yaml", seen(adminServer, "chosen", object{"insecure-skip-tls-verify": true}, nil), "insecure-skip-tls-verify"},
		"no YAML":                     {"alpha.yaml", "{", "can't be read"},
		"kubectl can't read it":       {"alpha.yaml", "fails: 1\nkind: Config", "can't be read"},
		"a link to nothing":           {file: "alpha.yaml", says: "can't be read"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, file, _ := admins(t, adminFile("t"))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "a record":
				record(t, kube.ByAdmin, "other")
			case "a link to nothing":
				if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, c.file)); err != nil {
					t.Fatal(err)
				}
			case "the sign-in":
				put(t, dir, "login.json", "{}")
				fallthrough
			default:
				put(t, dir, c.file, c.text)
			}
			before := snapshot(t, dir)
			said, err := use(file, "--yes")
			if err == nil || said != "" {
				t.Fatalf("%q %v", said, err)
			}
			for _, w := range []string{filepath.Join(dir, c.file), "PLOCEUS_HOME", c.says} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("no %q in %v", w, err)
				}
			}
			if after := snapshot(t, dir); !slices.Equal(before, after) {
				t.Errorf("%v became %v", before, after)
			}
		})
	}
}

// Catches: a sign-in of which only the session is left, under the key of an admin.
func TestClusterUseAsksToSignOutFirst(t *testing.T) {
	dir, file, _ := admins(t, adminFile("t"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "login.json", "{}")
	if _, err := use(file, "--yes"); err == nil || !strings.Contains(err.Error(), "ploceus logout") || !slices.Equal(files(t, dir), []string{"login.json"}) {
		t.Errorf("%v %v", err, files(t, dir))
	}
}

// Catches: a file that is no kubeconfig refused, or one of the chosen cluster.
func TestClusterUseLeavesOtherFilesAlone(t *testing.T) {
	dir, file, _ := admins(t, adminFile("t"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"config.yaml": "repos: /srv/repos\n", "speed.yaml": "{}\n", "empty.yaml": "", "speed.log": "x",
		"registry.json": "{}", "list.yaml": "- a\n", "word.yaml": "a\n", "alpha.yaml": adminFile("alpha"), "login_key.yaml": adminFile("signed"), "My.Values.yaml": "{"} {
		put(t, dir, name, text)
	}
	if err := os.MkdirAll(filepath.Join(dir, "builder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := use(file, "--yes"); err != nil {
		t.Error(err)
	}
}

// Catches: forget removing a key that isn't of the cluster of its record, or going on beside a sign-in.
func TestClusterForgetKeepsWhatItCantAnswerFor(t *testing.T) {
	for name, c := range map[string]struct{ file, text, says string }{
		"another cluster":     {"admin.yaml", seen("https://other.example.test", "other", nil, nil), "remove it by hand"},
		"another certificate": {"admin.yaml", seen(adminServer, "other", nil, nil), "remove it by hand"},
		"can't be read":       {"admin.yaml", "nonsense", "remove it by hand"},
		"a session":           {"login.json", "{}", "ploceus logout first"},
	} {
		dir, asked := kept(t, kube.ByAdmin)
		put(t, dir, c.file, c.text)
		put(t, dir, "admin.yaml.9", adminFile("t"))
		before := snapshot(t, dir)
		said, err := ploceus("cluster", "forget")
		if err == nil || !strings.Contains(err.Error(), c.says) || said != "" || asked() {
			t.Errorf("%s: %q %v", name, said, err)
		}
		if after := snapshot(t, dir); !slices.Equal(before, after) {
			t.Errorf("%s: %v became %v", name, before, after)
		}
	}
}

// Catches: the kubeconfig that a logout leaves, which holds no key, keeping a person from forgetting the cluster or
// choosing another.
func TestWhatALogoutLeavesBlocksNoChoice(t *testing.T) {
	dir, _ := kept(t, kube.ByAdmin)
	put(t, dir, "login_key.yaml", adminFile("t"))
	if said, err := ploceus("cluster", "forget"); err != nil {
		t.Errorf("forget: %q %v", said, err)
	}
	dir, file, _ := admins(t, adminFile("t"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "login_key.yaml", seen("https://other.example.test", "other", nil, object{"token": "t"}))
	if said, err := use(file, "--yes"); err != nil {
		t.Errorf("use: %q %v", said, err)
	}
}

// Catches: localhost and the other loopback addresses chosen as a cluster elsewhere.
func TestClusterUseTakesNoNameOfThisMachine(t *testing.T) {
	for _, server := range []string{"https://localhost:6443", "https://api.localhost", "https://[::1]:6443", "https://127.0.0.2:6443"} {
		dir, file, _ := admins(t, seen(server, "chosen", nil, object{"token": "t"}))
		said, err := use(file, "--yes")
		if err == nil || !strings.Contains(err.Error(), "on this machine") || said != "" {
			t.Errorf("%s: %q %v", server, said, err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Error(server, "the folder was made", err)
		}
	}
}

// Catches: a command that acts on the cluster of the folder while another one is named with these flags.
func TestOnlyClusterUseNamesACluster(t *testing.T) {
	_, asked := kept(t, "")
	for _, args := range [][]string{{"env", "delete", "alpha", "--yes", "--context", "other"}, {"status", "-n", "alpha", "--kubeconfig="},
		{"cluster", "forget", "--kubeconfig", "admin.conf"}, {"version", "--context", "other"}} {
		if said, err := ploceus(args...); err == nil || !strings.Contains(err.Error(), "only ploceus cluster use takes --") || said != "" || asked() {
			t.Errorf("%v: %q %v", args, said, err)
		}
	}
}

// Catches: the values of another command taken, or "cluster check" without them or with more words asking a cluster.
func TestOnlyClusterCheckTakesValues(t *testing.T) {
	_, asked := kept(t, "")
	for args, want := range map[string]string{
		"status -n alpha -f values.yaml":            "only ploceus cluster check takes -f",
		"cluster use -f=":                           "only ploceus cluster check takes -f",
		"server check -f values.yaml":               "only ploceus cluster check takes -f",
		"cluster check":                             "cluster check needs -f <values.yaml>",
		"cluster check more -f values.yaml":         "cluster check needs -f <values.yaml>",
		"cluster check -f v.yaml --context another": "only ploceus cluster use takes --context",
	} {
		if said, err := ploceus(strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), want) || said != "" || asked() {
			t.Errorf("%s: %q %v", args, said, err)
		}
	}
}

// Catches: a sign-in without the address, which such a folder doesn't take, advised for an environment without a key.
func TestWithoutAKeyElsewhereASignInNamesAnAddress(t *testing.T) {
	_, file, _ := admins(t, adminFile("t"))
	if _, err := use(file, "--yes"); err != nil {
		t.Fatal(err)
	}
	_, err := ploceus("status", "-n", "alpha")
	if err == nil || !strings.Contains(err.Error(), "run ploceus login <address of its server>, or put alpha.yaml of this cluster into ") ||
		!errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
}
