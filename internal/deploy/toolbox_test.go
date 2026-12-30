package deploy

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// signer stands in for the sign-in and the server that answers about it.
type signer struct {
	mu          sync.Mutex
	key         string
	ends        time.Time
	admin       bool
	noAnswer    error
	over        error
	asked, gave int
	at          []string // the cluster of every question
}

const firstKey, nextKey = "key-one-Zr7mQ0cVt2", "key-two-Lp4sX9bNh6"

func (s *signer) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// asksFor checks that every question named the cluster as this machine reaches it, not as the toolbox does.
func (s *signer) asksFor(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.at) < 2 || slices.ContainsFunc(s.at, func(at string) bool { return at != "https://127.0.0.1:1 CA" }) {
		t.Errorf("asked for %q", s.at)
	}
}

// signedIn makes of the environment of running one without a file, reached with the key of a sign-in.
func signedIn(t *testing.T, f fake) (*signer, string) {
	t.Helper()
	dir := running(t, f)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	f.write(t, kube.LoginFile+".yaml", "")
	s := &signer{key: firstKey, ends: time.Now().Add(time.Hour)}
	was := SignedIn
	t.Cleanup(func() { SignedIn = was })
	SignedIn = Signer{
		Account: func(_ context.Context, at kube.Endpoint) (Account, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.asked++
			s.at = append(s.at, at.Server+" "+string(at.Authority))
			return Account{"bea", s.admin, s.key, s.ends}, s.noAnswer
		},
		Key: func(_ context.Context, at kube.Endpoint) (string, time.Time, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.gave++
			s.at = append(s.at, at.Server+" "+string(at.Authority))
			return s.key, s.ends, s.over
		},
	}
	toolbox(t, f, "")
	return s, dir
}

// toolbox is a docker of which the container of the deploy commands keeps what it got, prints the key as a careless
// command would, and then does what then says.
func toolbox(t *testing.T, f fake, then string) {
	t.Helper()
	script := `#!/bin/sh
printf '%s\n' "$@" >> "` + f.path("laptop-args") + `"
env >> "` + f.path("laptop-env") + `"
for a in "$@"; do case $a in *:/kube:ro) d=${a%:/kube:ro};; esac; done
case "$*" in
  *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n'; exit;;
  *metadata-file*) while [ "$1" != --metadata-file ]; do shift; done; echo '{"containerimage.digest":"sha256:` + strings.Repeat("a", 64) + `"}' > "$2"; exit;;
  *buildx*) exit;;
esac
[ -z "$d" ] || { echo "$d" >> "` + f.path("folders") + `"; cp "$d/config" "` + f.path("got") + `"; ls -l "$d/config" | cut -c1-10 > "` + f.path("mode") + `"; cat "$d/config"; echo; }
` + then + `
echo "==> 2030-01-01T00:00:00Z Apply"; echo "deployment.apps/shop unchanged"
`
	if err := os.WriteFile(f.path("docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

// left are the folders with a key that are still there.
func left(f fake) []string {
	found, _ := filepath.Glob(f.path("deploy-key-*"))
	return found
}

// readable is everything of a deploy that somebody can read, apart from the file for the toolbox.
func readable(f fake, err error) string {
	log, _ := os.ReadFile(LogFile("alpha", "shop"))
	all := string(log) + f.read("laptop-args") + f.read("laptop-env") + f.calls() + f.entry("shop")
	if err != nil {
		all += err.Error()
	}
	return all
}

// Catches: commands that get a file that isn't there, a key without its namespace or readable by others, no word about
// it before they run, a folder that stays, and a key in the output, the log, an argument or a variable.
func TestADeployGivesTheCommandsTheKeyOfTheSignIn(t *testing.T) {
	f := fakeCluster(t)
	_, dir := signedIn(t, f)
	calls, said := deployed(t, f, dir, Source{})
	notice := strings.Index(said, "get the key of bea for at most an hour; it opens every environment that you may change")
	if notice < 0 || notice > strings.Index(said, "Start the deploy commands") || notice > strings.Index(said, "Build service") {
		t.Errorf("the line comes before the first command:\n%s", said)
	}
	got := f.read("got")
	for _, want := range []string{`"token":"` + firstKey + `"`, `"namespace":"alpha"`, `"server":"https://ploceus-k3s:6443"`, `"certificate-authority-data":"Q0E="`} {
		if !strings.Contains(got, want) {
			t.Errorf("the file of the toolbox lacks %s: %s", want, got)
		}
	}
	if f.read("mode") != "-rw-------\n" || !strings.Contains(f.read("laptop-args"), "KUBECONFIG=/kube/config\n") {
		t.Errorf("mode %q, arguments:\n%s", f.read("mode"), f.read("laptop-args"))
	}
	if len(left(f)) > 0 {
		t.Errorf("stays behind: %v", left(f))
	}
	if all := readable(f, nil) + strings.Join(calls, "\n"); strings.Contains(all, firstKey) || !strings.Contains(said, "***") {
		t.Errorf("the key can be read:\n%s", all)
	}
}

// Catches: the commands given the key of a sign-in that isn't the one of which the server said who it is.
func TestTheCommandsGetTheKeyThatCameWithTheName(t *testing.T) {
	f := fakeCluster(t)
	_, dir := signedIn(t, f)
	SignedIn.Key = func(context.Context, kube.Endpoint) (string, time.Time, error) {
		return nextKey, time.Now().Add(time.Hour), nil
	}
	was := keyEvery
	keyEvery = time.Hour
	t.Cleanup(func() { keyEvery = was })
	deployed(t, f, dir, Source{})
	if got := f.read("got"); !strings.Contains(got, firstKey) || strings.Contains(got, nextKey) {
		t.Error(got)
	}
}

// Catches: the key of a global admin, or of somebody of whom nothing is known, in the hands of a repository; or a
// refusal after something was built or written.
func TestAGlobalAdminAndAnUnansweredQuestionGetNoDeploy(t *testing.T) {
	for name, c := range map[string]struct {
		admin bool
		err   error
		want  string
	}{
		"global admin": {true, nil, `bea is a global admin, whose key opens every environment, so the commands of a repository never get it: use "Workspace"`},
		"no answer":    {false, errors.New("can't reach the server"), "can't ask the server whether you are a global admin, so no command gets your key: can't reach the server"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			s, dir := signedIn(t, f)
			s.admin, s.noAnswer = c.admin, c.err
			before := f.entry("shop")
			err := Run(Source{Dir: dir}, "alpha")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("refused with %v", err)
			}
			if _, logged := os.Stat(LogFile("alpha", "shop")); logged == nil || f.entry("shop") != before || f.read("laptop-args") != "" || strings.Contains(f.calls(), "patch") || len(left(f)) > 0 || s.gave > 0 {
				t.Errorf("something was done first:\n%s\n%s", f.calls(), f.read("laptop-args"))
			}
		})
	}
}

// Catches: a file of the environment passed over for the sign-in, and a deploy with a file that now asks the server.
func TestADeployWithAFileAsksNothing(t *testing.T) {
	f := fakeCluster(t)
	s, dir := signedIn(t, f)
	f.write(t, "alpha.yaml", "")
	_, said := deployed(t, f, dir, Source{})
	args := f.read("laptop-args")
	if s.asked+s.gave > 0 || !strings.Contains(args, f.path("alpha.toolbox.yaml")+":/kubeconfig:ro\n") || strings.Contains(args, "/kube/") || strings.Contains(said, "get the key of") {
		t.Errorf("asked %d, gave %d\n%s\n%s", s.asked, s.gave, args, said)
	}
}

// Catches: commands that go on with a key that ran out, as they are all in one container; a key that only the first
// printer masks; and the key of who signed in meanwhile as a global admin.
func TestADeployGetsANewKeyBetweenCommands(t *testing.T) {
	for name, admin := range map[string]bool{"the same person": false, "a global admin meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			s, dir := signedIn(t, f)
			was := keyEvery
			keyEvery = 5 * time.Millisecond
			t.Cleanup(func() { keyEvery = was })
			toolbox(t, f, `case "$*" in *" bash -c "*) touch "`+f.path("running")+`"; n=0
until grep -q `+nextKey+` "$d/config" || [ $n -ge 30 ]; do sleep 0.02; n=$((n+1)); done; cat "$d/config"; echo; cp "$d/config" "`+f.path("later")+`";; esac`)
			go func() {
				for !f.flagged("running") {
					time.Sleep(5 * time.Millisecond)
				}
				s.set(func() { s.key, s.admin = nextKey, admin })
			}()
			_, said := deployed(t, f, dir, Source{})
			if got := strings.Contains(f.read("later"), nextKey); got == admin {
				t.Errorf("the second command has the new key: %v\n%s", got, f.read("later"))
			}
			s.asksFor(t)
			if strings.Contains(readable(f, nil)+said, nextKey) {
				t.Errorf("the new key can be read:\n%s", said)
			}
		})
	}
}

// upgrading makes the next deploy upgrade the infra.
func upgrading(f fake) {
	f.put(kube.InfraState, kube.InfraKey, `{"chart":"oci://x/infra","version":"0.9.0","components":["redis"],"workloads":{"redis":[]}}`)
}

// failing are the two places where a command of the toolbox fails a deploy. Helm says what it printed, the key too.
var failing = map[string]struct{ when, want string }{
	"a deploy command": {`*" bash -c "*`, "deploy command"},
	"helm":             {`*" upgrade "*`, "cannot read"},
}

// Catches: a key that stays on the disk after a command that failed, one in the error, and a word on the end of a key
// that is still good.
func TestAFailedDeployLeavesNoKey(t *testing.T) {
	for name, c := range failing {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			_, dir := signedIn(t, f)
			upgrading(f)
			toolbox(t, f, `case "$*" in `+c.when+`) echo "cannot read $(cat "$d/config")" >&2; exit 1;; esac`)
			err := Run(Source{Dir: dir}, "alpha")
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "end of the key") {
				t.Fatalf("failed with %v", err)
			}
			if all := readable(f, err); strings.Contains(all, firstKey) || len(left(f)) > 0 {
				t.Errorf("left %v, readable:\n%s", left(f), all)
			}
		})
	}
}

// Catches: a command that was cut off without a word about its key.
func TestACommandThatOutlivesItsKeySaysSo(t *testing.T) {
	for name, c := range failing {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			s, dir := signedIn(t, f)
			upgrading(f)
			s.ends = time.Now().Add(time.Second)
			toolbox(t, f, `case "$*" in `+c.when+`) sleep 1.2; exit 1;; esac`)
			err := Run(Source{Dir: dir}, "alpha")
			if err == nil || !strings.Contains(err.Error(), "ran past the end of the key") {
				t.Errorf("failed with %v", err)
			}
		})
	}
}

// Catches: Ctrl-C or a closed terminal that ends the program before the folder with the key is removed. In a program of
// its own: a signal stops this one for good.
func TestAnInterruptedDeployLeavesNoKey(t *testing.T) {
	if signal, what := os.Getenv("INTERRUPT_WITH"), os.Getenv("INTERRUPTED"); signal != "" {
		kubetest.EndsWithin(2 * time.Minute)
		f := fakeCluster(t)
		_, dir := signedIn(t, f)
		if what == "destroy" { // while kubectl removes, where nothing else listens for it
			f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
			f.flag("interrupt")
			if err := Destroy(os.Stdout, "shop", "alpha"); !f.flagged("interrupted") || len(left(f)) > 0 {
				t.Errorf("%v, left %v", err, left(f))
			}
			return
		}
		toolbox(t, f, `case "$d" in "") ;; *) kill -`+signal+` $PPID; sleep 0.3; exit 130;; esac`)
		if err := Run(Source{Dir: dir}, "alpha"); err == nil || f.read("folders") == "" || len(left(f)) > 0 {
			t.Errorf("%v, the folder was %q, left %v", err, f.read("folders"), left(f))
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{"INT", "deploy"}, {"HUP", "deploy"}, {"INT", "destroy"}} {
		cmd := exec.Command(self, "-test.run=^TestAnInterruptedDeployLeavesNoKey$", "-test.v")
		cmd.Env = append(os.Environ(), "INTERRUPT_WITH="+c[0], "INTERRUPTED="+c[1])
		if said, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%v: %v\n%s", c, err, said)
		}
	}
}

// Catches: two deploys that write the same file, so that one gets the key for the namespace of the other or loses it
// when the other ends.
func TestEachDeployHasItsOwnKeyFile(t *testing.T) {
	f := fakeCluster(t)
	signedIn(t, f)
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	_, first, err := withToolboxKey(k, "")
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := withToolboxKey(k, "")
	if err != nil {
		t.Fatal(err)
	}
	defer second.close()
	first.close()
	if _, err := os.Stat(filepath.Join(second.dir, "config")); err != nil || !slices.Equal(left(f), []string{second.dir}) {
		t.Errorf("left %v: %v", left(f), err)
	}
}

// Catches: a command that starts with a key that is over, or a session that ended without the way back.
func TestNoCommandStartsWithoutAKey(t *testing.T) {
	f := fakeCluster(t)
	s, dir := signedIn(t, f)
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	k, key, err := withToolboxKey(k, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer key.close()
	s.set(func() { s.over = errors.New("your session is over: run ploceus login") })
	if err := (docker{}).Command(k, nil, "", "true").Err; err != nil {
		t.Errorf("the key in the folder is still good: %v", err)
	}
	key.ends = time.Now()
	if err := (docker{}).Command(k, nil, "", "true").Run(); err == nil || !strings.Contains(err.Error(), "run ploceus login") || f.read("laptop-args") != "" {
		t.Errorf("started with %v: %s", err, f.read("laptop-args"))
	}
	// Catches: a command that never started blamed on the key of the one before.
	key.Step()
	never := (docker{}).Command(k, nil, "", "true").Run()
	if got := k.CutOff(never); got.Error() != never.Error() {
		t.Errorf("blamed: %v", got)
	}
	// Catches: a rollout of which Helm never started, without a word about why.
	if err := rollOut(k, chart{}, nil, nil); err == nil || !strings.Contains(err.Error(), "run ploceus login") || strings.Contains(err.Error(), "end of the key") {
		t.Errorf("Helm: %v", err)
	}
	// Catches: a caller that forgets the key, for which docker would make a folder where the file should be.
	k.Toolbox = nil
	if cmd := (docker{}).Command(k, nil, "", "true"); cmd.Err == nil {
		t.Errorf("started without any key: %v", cmd.Args)
	}
}

// Catches: a repository around the state folder, whose commands would read the session.
func TestARepositoryAroundTheCredentialsIsRefused(t *testing.T) {
	f := fakeCluster(t)
	_, dir := signedIn(t, f)
	state := filepath.Join(dir, ".state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, kube.LoginFile+".yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_HOME", state)
	config.Current.InfraChart = ""
	if err := Run(Source{Dir: dir}, "alpha"); err == nil || !strings.Contains(err.Error(), "holds the folder of your credentials") || f.read("laptop-args") != "" {
		t.Errorf("deployed with %v", err)
	}
}

// Catches: a destroy that removes the workloads and then fails at Helm for want of the file, one that is refused to a
// global admin although no command of a repository runs, and a key that stays after it.
func TestDestroyGivesHelmTheKey(t *testing.T) {
	f := fakeCluster(t)
	s, _ := signedIn(t, f)
	s.admin = true
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	var said strings.Builder
	if err := Destroy(&said, "shop", "alpha"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.read("laptop-args"), ":/kube:ro\n") || s.asked > 0 || len(left(f)) > 0 || strings.Contains(said.String(), "get the key of") {
		t.Errorf("asked %d, left %v\n%s\n%s", s.asked, left(f), f.read("laptop-args"), said.String())
	}
}

// Catches: a destroy of which Helm was cut off without a word about its key.
func TestADestroyThatOutlivesItsKeySaysSo(t *testing.T) {
	f := fakeCluster(t)
	s, _ := signedIn(t, f)
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	s.ends = time.Now().Add(time.Second)
	toolbox(t, f, `case "$*" in *uninstall*|*" upgrade "*) sleep 1.2; exit 1;; esac`)
	if err := Destroy(io.Discard, "shop", "alpha"); err == nil || !strings.Contains(err.Error(), "ran past the end of the key") {
		t.Errorf("failed with %v\n%s", err, f.read("laptop-args"))
	}
}

// Catches: every failure after the first key of a deploy ended blamed on the key, although the command that failed
// began with a newer one.
func TestAFailureWithANewerKeyIsNotBlamedOnTheKey(t *testing.T) {
	f := fakeCluster(t)
	s, dir := signedIn(t, f)
	was := keyEvery
	keyEvery = 5 * time.Millisecond
	t.Cleanup(func() { keyEvery = was })
	s.ends = time.Now().Add(time.Second)
	toolbox(t, f, `case "$*" in *" bash -c "*) touch "`+f.path("running")+`"; n=0
until grep -q `+nextKey+` "$d/config" || [ $n -ge 100 ]; do sleep 0.02; n=$((n+1)); done; sleep 1.2
echo "==> 2030-01-01T00:00:00Z Next"; exit 1;; esac`)
	go func() {
		for !f.flagged("running") {
			time.Sleep(5 * time.Millisecond)
		}
		s.set(func() { s.key, s.ends = nextKey, time.Now().Add(time.Hour) })
	}()
	if err := Run(Source{Dir: dir}, "alpha"); err == nil || !strings.Contains(err.Error(), "deploy command") || strings.Contains(err.Error(), "end of the key") {
		t.Errorf("failed with %v", err)
	}
}

// Catches: a new key that a command can print before it is masked.
func TestAKeyIsMaskedBeforeACommandCanReadIt(t *testing.T) {
	f := fakeCluster(t)
	s, _ := signedIn(t, f)
	k, err := kube.Developer("alpha")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := withToolboxKey(k, "")
	if err != nil {
		t.Fatal(err)
	}
	defer key.close()
	var masked []string
	key.shows(func(value string) {
		if in, err := os.ReadFile(filepath.Join(key.dir, "config")); err != nil || value == nextKey && strings.Contains(string(in), value) {
			t.Errorf("%s was in the file first: %v", value, err)
		}
		masked = append(masked, value)
	})
	s.set(func() { s.key = nextKey })
	if _, err := key.Folder(); err != nil || !slices.Equal(masked, []string{firstKey, nextKey}) {
		t.Errorf("masked %v: %v", masked, err)
	}
	s.asksFor(t)
}

// Catches: a failure of kubectl around Helm blamed on the key, although no command of the toolbox failed.
func TestAFailureOfKubectlIsNotBlamedOnTheKey(t *testing.T) {
	f := fakeCluster(t)
	s, dir := signedIn(t, f)
	upgrading(f)
	s.ends = time.Now()
	toolbox(t, f, `case "$*" in *" upgrade "*) touch "`+f.path("down")+`";; esac`)
	err := Run(Source{Dir: dir}, "alpha")
	if err == nil || !strings.Contains(err.Error(), "Unable to connect") || strings.Contains(err.Error(), "end of the key") {
		t.Errorf("failed with %v", err)
	}
}

// Catches: a reader of the output that goes, such as "deploy | head", which ends the program before the folder with the
// key is removed. In a program of its own, whose stdout is closed.
func TestADeployWhoseOutputIsNotReadLeavesNoKey(t *testing.T) {
	if what := os.Getenv("UNREAD"); what != "" {
		kubetest.EndsWithin(2 * time.Minute)
		f := fakeCluster(t)
		_, dir := signedIn(t, f)
		if what == "destroy" {
			f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
			_ = Destroy(os.Stdout, "shop", "alpha")
		} else {
			_ = Run(Source{Dir: dir}, "alpha")
		}
		if err := os.WriteFile(os.Getenv("RESULT"), []byte(strings.Join(left(f), " ")), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"deploy", "destroy"} {
		result := filepath.Join(t.TempDir(), "left")
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := read.Close(); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(self, "-test.run=^TestADeployWhoseOutputIsNotReadLeavesNoKey$")
		cmd.Env, cmd.Stdout = append(os.Environ(), "UNREAD="+what, "RESULT="+result), write
		ended := cmd.Run() // the testing package ends on that stdout, after the deploy
		_ = write.Close()
		if found, err := os.ReadFile(result); err != nil || len(found) > 0 {
			t.Errorf("%s: %v, %v, left %q", what, ended, err, found)
		}
	}
}
