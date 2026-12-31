package deploy

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	secret = "cGxvY2V1czpvbmx5LWluLXRlc3Rz" // base64 of a made-up login
	header = `header = "Authorization: Basic ` + secret + `"`
)

// withLogin writes a login file and names it, as local/up.sh and the Job do.
func withLogin(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(file, []byte(`{"auths":{"registry.local:5000":{"auth":"`+secret+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_REGISTRY_LOGIN", file)
	return file
}

// recorded puts a docker before the one of the fake, which writes what each call got: its arguments, the variables that
// hold the login or name a file of it, and what was on stdin.
func recorded(t *testing.T, f fake) (calls func() []string) {
	t.Helper()
	if err := os.Rename(f.path("docker"), f.path("docker-real")); err != nil {
		t.Fatal(err)
	}
	f.script(t, "docker", `{ printf '@call %s\n' "$*" | tr '\n' ' '; echo
env | grep -e `+secret+` -e '^HELM_REGISTRY_CONFIG=' -e '^DOCKER_AUTH_CONFIG=' | sed 's/^/@env /'
case " $* " in *" -i "*) sed 's/^/@stdin /';; esac; } >> "`+f.path("record")+`"
exec "`+f.path("docker-real")+`" "$@"`)
	return func() []string {
		return strings.Split(f.read("record"), "@call ")[1:]
	}
}

// Catches: the login where a command of a repository finds it: a mount, a variable or an argument too many on a laptop.
func TestDeployCommandsNeverGetTheLogin(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	login := withLogin(t)
	t.Chdir(filepath.Dir(login))
	t.Setenv("PLOCEUS_REGISTRY_LOGIN", "config.json") // docker takes a relative path for the name of a volume
	calls := recorded(t, f)
	deployed(t, f, dir, Source{})
	deployed(t, f, dir, Source{}) // the same source: now the commands look for the image first
	builds, helms, asks := 0, 0, 0
	for _, call := range calls() {
		args, got, _ := strings.Cut(call, "\n")
		build := strings.HasPrefix(args, "buildx --builder")
		helm := strings.Contains(args, " helm ")
		asking := strings.Contains(args, "/manifests/")
		if strings.Contains(args, secret) {
			t.Errorf("the login is an argument: %s", args)
		}
		if mounted := strings.Contains(args, login+":/registry.json:ro"); mounted != helm || strings.Contains(args, login) != helm {
			t.Errorf("mounted %t: %s", mounted, args)
		}
		if named := strings.Contains(got, "@env HELM_REGISTRY_CONFIG=/registry.json\n"); named != helm {
			t.Errorf("HELM_REGISTRY_CONFIG %t: %s\n%s", named, args, got)
		}
		if given := strings.Contains(got, "@env DOCKER_AUTH_CONFIG="); given != build || !build && strings.Contains(got, "@env "+secret) {
			t.Errorf("DOCKER_AUTH_CONFIG %t: %s\n%s", given, args, got)
		}
		commands := strings.Contains(args, " bash -c ") && !asking
		if sent := strings.Contains(got, "@stdin "+header); sent != asking || !asking && !commands && strings.Contains(got, "@stdin") {
			t.Errorf("on stdin %t: %s\n%s", sent, args, got)
		}
		switch {
		case build:
			builds++
		case helm:
			helms++
		case asking:
			asks++
		}
	}
	if builds == 0 || helms == 0 || asks == 0 {
		t.Errorf("%d builds, %d calls of Helm, %d questions", builds, helms, asks)
	}
}

// Catches: an installation with a registry without a login that no longer works, or gets a mount of a file that isn't
// there, of which docker makes a folder.
func TestARegistryWithoutLogin(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	t.Setenv("PLOCEUS_REGISTRY_LOGIN", f.path("no-such-file"))
	calls := recorded(t, f)
	deployed(t, f, dir, Source{})
	if n := built(t, f, dir, Source{}); n != 0 {
		t.Errorf("%d builds of the same source", n)
	}
	for _, call := range calls() {
		if strings.Contains(call, "registry.json") || strings.Contains(call, "@env ") || strings.Contains(call, "@stdin "+header) {
			t.Errorf("%s", call)
		}
	}
}

// Catches: a registry that wants another login or shows a certificate that isn't trusted, read as an image that is gone, so that every
// deploy builds again.
func TestARegistryThatSaysNoBuildsNothing(t *testing.T) {
	for exit, said := range map[string]string{"89": "refuses the login", "90": "no authority is named here"} {
		t.Run(said, func(t *testing.T) {
			f := fakeCluster(t)
			dir := running(t, f)
			withLogin(t)
			deployed(t, f, dir, Source{})
			f.script(t, "docker", `case "$*" in *"/manifests/"*) exit `+exit+`;; *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n';; *buildx*) echo "$*" >> "`+f.path("again")+`";; esac`)
			err := Run(Source{Dir: dir}, "alpha")
			if err == nil || !strings.Contains(err.Error(), said) || f.flagged("again") {
				t.Errorf("%v, built:\n%s", err, f.read("again"))
			}
		})
	}
}

// Catches: the script that asks on a laptop: a login in an argument, a 401 that reads as "gone", and an image that is
// asked for without the login or not at all.
func TestTheScriptAsksWithTheLogin(t *testing.T) {
	for name, c := range map[string]struct {
		codes string
		exit  int
	}{
		"both there": {"200 200", 0},
		"one gone":   {"200 404", 88},
		"no answer":  {"", 88},
		"refused":    {"200 401", 89},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			f := fake{dir: dir}
			f.script(t, "curl", `echo "$*" > "`+f.path("args")+`"; cat > "`+f.path("stdin")+`"; [ -z "`+c.codes+`" ] && exit 7; printf '%s\n' `+c.codes)
			cmd := exec.Command("bash", "-c", askScript, "ask", "http://r/v2/a/manifests/x http://r/v2/b/manifests/y")
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
			cmd.Stdin = strings.NewReader(header + "\n")
			var out bytes.Buffer
			cmd.Stdout = &out
			err := cmd.Run()
			code := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			}
			if code != c.exit {
				t.Errorf("%v, want %d", err, c.exit)
			}
			want := header + "\nurl = \"http://r/v2/a/manifests/x\"\noutput = \"/dev/null\"\nurl = \"http://r/v2/b/manifests/y\"\noutput = \"/dev/null\"\n"
			if got := f.read("stdin"); got != want || strings.Contains(f.read("args"), secret) || !strings.Contains(f.read("args"), "-K -") {
				t.Errorf("curl %s\n%s", f.read("args"), got)
			}
			if out.Len() > 0 {
				t.Errorf("printed %q", out.String())
			}
		})
	}
}

// Catches: a Job that builds, asks or runs Helm without the login, one that hands it to the commands of a repository,
// and a pod that takes a wrong login for an image that is gone.
func TestAPodGivesTheLoginToBuildsAndHelmOnly(t *testing.T) {
	f := fakeCluster(t)
	dir := inAPod(t, f)
	login := withLogin(t)
	f.write(t, "shop/ploceus.yaml", "name: shop\ninfra: {needs: [redis]}\nbuild: {service: .}\ndeploy: [echo]\n")
	note := func(of string) string { return `echo "${` + of + `-none}" >> "` + f.path(of) + `"` }
	f.script(t, "helm", note("HELM_REGISTRY_CONFIG")+`; case "$*" in *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n';; esac`)
	f.script(t, "buildctl", note("DOCKER_CONFIG")+`
while [ "$1" != --metadata-file ]; do shift; done; echo '{"containerimage.digest":"sha256:`+strings.Repeat("a", 64)+`"}' > "$2"`)
	f.script(t, "curl", `cat > "`+f.path("curl-stdin")+`"; if [ -e "`+f.path("wrong")+`" ]; then printf 401; else printf 200; fi`)
	p := prepared(t, f, dir)
	if err := ApplyJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p); err != nil {
		t.Fatal(err)
	}
	if got := f.read("DOCKER_CONFIG"); got != filepath.Dir(login)+"\n" {
		t.Errorf("buildctl: %q", got)
	}
	if got := f.read("HELM_REGISTRY_CONFIG"); got == "" || strings.ReplaceAll(got, login+"\n", "") != "" {
		t.Errorf("helm: %q", got)
	}
	if env := f.read("pod-env"); env == "" || strings.Contains(env, login) || strings.Contains(env, "REGISTRY_CONFIG") || strings.Contains(env, "DOCKER") {
		t.Errorf("the commands:\n%s", env)
	}

	f.set("shop", "") // the deploy above ended
	prepared(t, f, dir)
	if got := f.read("curl-stdin"); got != header+"\n" {
		t.Errorf("curl reads %q", got)
	}
	f.flag("wrong")
	claim(f)
	_, err := PrepareJob(io.Discard, Source{Dir: dir, Commit: "abc", Ref: "main", Name: "shop"}, jobCluster, jobPod)
	if err == nil || !strings.Contains(err.Error(), "refuses the login") || strings.Count(f.read("DOCKER_CONFIG"), "\n") != 1 {
		t.Errorf("%v, builds: %q", err, f.read("DOCKER_CONFIG"))
	}
}

// Catches: a wrong or a missing login that shows as a bare "401 Unauthorized", or a base image of another registry that
// is blamed on the login of this one.
func TestABuildSaysWhenTheRegistryRefusesTheLogin(t *testing.T) {
	const ours = "ERROR: failed to solve: failed to push registry.local:5000/alpha/app:dev: unexpected status: 401 Unauthorized\n"
	const theirs = "ERROR: failed to solve: registry.example/base:1: unexpected status: 401 Unauthorized\n"
	failed := errors.New("exit status 1")
	for name, c := range map[string]struct {
		printed string
		sent    bool
		want    string
	}{
		"a wrong one":      {ours, true, "update Docker"},
		"none":             {ours, false, "asks for a login and there is none here"},
		"another registry": {theirs, true, ""},
	} {
		got := whyNotBuilt(c.printed, c.sent, failed)
		if !errors.Is(got, failed) || c.want == "" && got.Error() != failed.Error() || !strings.Contains(got.Error(), c.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Catches: a login file whose content becomes settings of curl, or one for another registry that is sent as none.
func TestALoginFileThatHoldsNoLoginIsSaid(t *testing.T) {
	for name, text := range map[string]string{
		"another registry": `{"auths":{"other:5000":{"auth":"` + secret + `"}}}`,
		"more settings":    `{"auths":{"registry.local:5000":{"auth":"x\"\nurl = \"http://elsewhere"}}}`,
		"no JSON":          "ploceus",
	} {
		file := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PLOCEUS_REGISTRY_LOGIN", file)
		if got, err := curlLogin(); got != "" || err == nil || !strings.Contains(err.Error(), "holds no login for registry.local:5000") {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

// Catches: an address that anything takes apart at the colon or writes back with a port, so that the login and the
// image name go to an address the registry doesn't answer under.
func TestAnAddressWithoutAPort(t *testing.T) {
	was := registry
	registry = "registry.example"
	t.Cleanup(func() { registry = was })
	file := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(file, []byte(`{"auths":{"registry.example":{"auth":"`+secret+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_REGISTRY_LOGIN", file)
	if got, err := curlLogin(); err != nil || got != header+"\n" {
		t.Errorf("%q %v", got, err)
	}
	if err := os.WriteFile(file, []byte(`{"auths":{"registry.example:443":{"auth":"`+secret+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := curlLogin(); got != "" || err == nil || !strings.Contains(err.Error(), "holds no login for registry.example") {
		t.Errorf("%q %v", got, err)
	}

	f := fakeCluster(t)
	dir := running(t, f)
	deployed(t, f, dir, Source{})
	if built := f.read("buildx"); !strings.Contains(built, "name=registry.example/") || strings.Contains(built, "registry.example:") {
		t.Errorf("the builder pushes %s", built)
	}
	if said := f.read("laptop-stdin"); !strings.Contains(said, "PLOCEUS_BUILD_SERVICE_IMAGE=registry.example/") || strings.Contains(said, "registry.example:") {
		t.Errorf("the commands read %q", said)
	}
}

// Catches: a record that a developer wrote, which makes a removal print a file of its container, such as the login.
func TestARemovalDeletesNamesOfResourcesOnly(t *testing.T) {
	f := fakeCluster(t)
	err := remove(f.k, io.Discard, []string{"deployment.apps/shop", "-f=/registry-login/config.json"})
	if err == nil || !strings.Contains(err.Error(), "names no resource") || strings.Contains(f.calls(), "delete") {
		t.Errorf("%v\n%s", err, f.calls())
	}
}
