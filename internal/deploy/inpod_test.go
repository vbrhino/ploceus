package deploy

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

var jobCluster = kube.Cluster{NS: "alpha", Config: "/tmp/the-kubeconfig"}

var jobPod = Pod{Job: "d1-1", Name: "d1-1-abcde"}

// claim writes the entry that the server makes for a Job.
func claim(f fake) {
	f.set("shop", `{"id":"one","job":"d1-1","commit":"abc","ref":"main","started":"2030-01-01T00:00:00Z","seen":"2030-01-01T00:00:00Z"}`)
}

// script puts a program on the PATH of the fake. Every program that a pod would start has to be one.
func (f fake) script(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(f.path(name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// inAPod is running() as a Job finds it: the entry is claimed and the programs themselves are there, not docker.
func inAPod(t *testing.T, f fake) (dir string) {
	t.Helper()
	dir = running(t, f)
	f.asPod(t)
	return dir
}

// asPod puts what a pod has in place of docker.
func (f fake) asPod(t *testing.T) {
	t.Helper()
	claim(f)
	f.script(t, "docker", `echo docker >> "`+f.path("docker-ran")+`"; exit 1`)
	f.script(t, "helm", `case "$*" in *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n';; esac`)
	f.script(t, "buildctl", `echo "$*" >> "`+f.path("buildctl-ran")+`"
while [ "$1" != --metadata-file ]; do shift; done; echo '{"containerimage.digest":"sha256:`+strings.Repeat("a", 64)+`"}' > "$2"`)
	f.script(t, "bash", `env > "`+f.path("pod-env")+`"; cat > "`+f.path("pod-stdin")+`"; echo "$4" > "`+f.path("pod-source")+`"
echo "==> 2030-01-01T00:00:00Z Apply"; echo "deployment.apps/shop unchanged"`)
	f.script(t, "curl", `if [ -e "`+f.path("gone")+`" ]; then printf 404; else printf 200; fi`)
}

func prepared(t *testing.T, f fake, dir string) Prepared {
	t.Helper()
	claim(f)
	p, err := PrepareJob(io.Discard, Source{Dir: dir, Commit: "abc", Ref: "main", Name: "shop"}, jobCluster, jobPod)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func environment(text, end string) map[string]string {
	all := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(text, end), end) {
		name, value, _ := strings.Cut(line, "=")
		all[name] = value
	}
	return all
}

// Catches: a variable that one kind of tools leaves out, a pod that hands its own environment to the commands of a
// repository, and a Job whose entry is closed between its halves or never.
func TestBothKindsOfToolsGiveTheCommandsTheSameVariables(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	config.Current.Variables = map[string]string{"TOKEN": "token"}
	f.write(t, "secret", `{"data":{"TOKEN":"`+base64.StdEncoding.EncodeToString([]byte("one-value"))+`"}}`)
	deployed(t, f, dir, Source{Commit: "abc"})
	laptop := environment(f.read("laptop-stdin"), "\x00")

	f.asPod(t)
	p := prepared(t, f, dir)
	if got := kube.ParseAttempt(f.entry("shop")); got.Ended != "" || got.Job != "d1-1" || got.ID != "one" {
		t.Errorf("after prepare: %+v", got)
	}
	if err := ApplyJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p); err != nil {
		t.Fatal(err)
	}
	pod := environment(f.read("pod-env"), "\n")
	if pod["KUBECONFIG"] != jobCluster.Config {
		t.Errorf("KUBECONFIG=%s", pod["KUBECONFIG"])
	}
	for _, own := range []string{"PATH", "HOME", "KUBECONFIG", "PWD", "OLDPWD", "SHLVL", "_"} {
		delete(pod, own)
	}
	if len(pod) > 0 {
		t.Errorf("the program of the commands starts with %v", slices.Sorted(maps.Keys(pod)))
	}
	pod = environment(f.read("pod-stdin"), "\x00")
	if !maps.Equal(pod, laptop) || laptop["TOKEN"] != "one-value" || laptop["PLOCEUS_BUILD_SERVICE_IMAGE"] == "" {
		t.Errorf("pod:    %v\nlaptop: %v", slices.Sorted(maps.Keys(pod)), slices.Sorted(maps.Keys(laptop)))
	}
	if source := strings.TrimSpace(f.read("pod-source")); source != dir {
		t.Errorf("the commands copy %q", source)
	}
	repos, err := f.k.Repos()
	if got := kube.ParseAttempt(f.entry("shop")); got.Ended == "" || got.Reason != "" || err != nil || repos["shop"].Commit != "abc" || repos["shop"].Ref != "main" || f.flagged("docker-ran") {
		t.Errorf("after apply: %+v %+v %v", got, repos["shop"], err)
	}
	times, err := f.k.Times("shop")
	if err != nil || len(times) == 0 || !slices.ContainsFunc(times[0].Steps, func(s kube.Step) bool { return s.Name == "Build service" }) {
		t.Errorf("the times leave out what prepare did: %+v %v", times, err)
	}
}

// Catches: a pod that asks the builder without its certificate or with shared cache folders, that gives a build an
// argument from its own environment, and one that reuses an image that the registry lost or leaves that for the commands.
func TestAPodBuildsAndLooksUpImagesItself(t *testing.T) {
	f := fakeCluster(t)
	dir := inAPod(t, f)
	f.write(t, "shop/ploceus.yaml", "name: shop\nbuild: {service: {target: run, args: [FROM_ENV, A=1]}}\ndeploy: [echo]\n")
	t.Setenv("FROM_ENV", "of-the-pod")
	p := prepared(t, f, dir)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	asked := f.read("buildctl-ran")
	before, after, _ := strings.Cut(asked, " --metadata-file ")
	_, after, _ = strings.Cut(after, " ")
	wantBefore := "--addr tcp://127.0.0.1:18034 --tlscacert /builder/ca.pem --tlscert /builder/cert.pem --tlskey /builder/key.pem build --frontend dockerfile.v0" +
		" --local context=" + real + " --local dockerfile=" + real + " --opt filename=Dockerfile --output type=image,name=registry.local:5000/alpha/shop-service:dev,push=true"
	wantAfter := "--progress plain --opt target=run --opt build-arg:A=1 --opt build-arg:BUILDKIT_CACHE_MOUNT_NS=alpha\n"
	if before != wantBefore || after != wantAfter {
		t.Errorf("asked: %s", asked)
	}
	if err := ApplyJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		gone   bool
		builds int
	}{{false, 1}, {true, 2}} {
		if c.gone {
			f.flag("gone")
		}
		p := prepared(t, f, dir)
		if got := strings.Count(f.read("buildctl-ran"), "\n"); got != c.builds || len(p.Unchecked) != 0 {
			t.Errorf("gone %t: %d builds, left to the commands: %v", c.gone, got, p.Unchecked)
		}
	}
}

// Catches: a file of the pod, such as the key of the builder, that a repository gets into an image or into a message.
func TestAPodReadsNothingOutsideTheSource(t *testing.T) {
	const key = "the-key-of-the-builder"
	link := func(t *testing.T, to, from string) {
		t.Helper()
		_ = os.Remove(from)
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		build  string
		change func(t *testing.T, f fake)
	}{
		"a context above it":              {build: "{context: ..}"},
		"a context through a link":        {"{context: out}", func(t *testing.T, f fake) { link(t, "../outside", f.path("shop/out")) }},
		"a context through a full link":   {"{context: out}", func(t *testing.T, f fake) { link(t, f.path("outside"), f.path("shop/out")) }},
		"a Dockerfile above it":           {build: "{dockerfile: ../outside/Dockerfile}"},
		"a Dockerfile that is a link":     {"{}", func(t *testing.T, f fake) { link(t, "../outside/Dockerfile", f.path("shop/Dockerfile")) }},
		"a ploceus.yaml that is a link":   {"", func(t *testing.T, f fake) { link(t, "../outside/ploceus.yaml", f.path("shop/ploceus.yaml")) }},
		"a folder link on the way to one": {"{dockerfile: out/Dockerfile}", func(t *testing.T, f fake) { link(t, "../outside", f.path("shop/out")) }},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			dir := inAPod(t, f)
			if err := os.Mkdir(f.path("outside"), 0o700); err != nil {
				t.Fatal(err)
			}
			f.write(t, "outside/Dockerfile", key+"\n")
			f.write(t, "outside/ploceus.yaml", "name: shop\ndeploy: [echo "+key+"]\n") // one that would be taken
			if c.build != "" {
				f.write(t, "shop/ploceus.yaml", "name: shop\nbuild: {service: "+c.build+"}\ndeploy: [echo]\n")
			}
			if c.change != nil {
				c.change(t, f)
			}
			var said bytes.Buffer
			_, err := PrepareJob(&said, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod)
			if got := kube.ParseAttempt(f.entry("shop")); got.Ended == "" || got.Reason == "" {
				t.Errorf("the entry: %+v", got)
			}
			if err == nil || f.flagged("buildctl-ran") || strings.Contains(err.Error()+said.String()+f.entry("shop"), key) {
				t.Errorf("%v\n%s\nbuilt: %s", err, said.String(), f.read("buildctl-ran"))
			}
		})
	}
}

// Catches: a link that stays inside the source and is refused or handed to the builder as it is.
func TestAPodFollowsALinkInsideTheSource(t *testing.T) {
	f := fakeCluster(t)
	dir := inAPod(t, f)
	if err := errors.Join(os.Mkdir(f.path("shop/app"), 0o700), os.Symlink("app", f.path("shop/current"))); err != nil {
		t.Fatal(err)
	}
	f.write(t, "shop/app/Dockerfile", "FROM scratch\n")
	f.write(t, "shop/ploceus.yaml", "name: shop\nbuild: {service: current}\ndeploy: [echo]\n")
	prepared(t, f, dir)
	real, err := filepath.EvalSymlinks(f.path("shop/app"))
	if err != nil {
		t.Fatal(err)
	}
	if asked := f.read("buildctl-ran"); !strings.Contains(asked, " context="+real+" ") {
		t.Errorf("asked: %s", asked)
	}
}

// Catches: a source that a laptop can't compare any more because it goes above the repository, so it builds every time.
func TestALaptopBuildsFromAFolderAboveTheRepository(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	if err := os.Mkdir(f.path("shop/app"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.write(t, "shop/app/ploceus.yaml", "name: shop\nbuild: {service: {context: .., dockerfile: Dockerfile}}\ndeploy: [echo]\n")
	app := filepath.Join(dir, "app")
	if first, second := built(t, f, app, Source{}), built(t, f, app, Source{}); first != 1 || second != 0 {
		t.Errorf("%d builds, then %d", first, second)
	}
}

// Catches: a repository that takes the record and the lock of another by its name, or one without a name that goes by
// that of the folder in the pod.
func TestAJobGoesByTheNameInTheCatalog(t *testing.T) {
	for name, c := range map[string]struct{ text, refused string }{
		"another name": {"name: other\ndeploy: [echo]\n", "ploceus.yaml calls itself other, the catalog says shop: leave name out of it, or make it shop"},
		"no name":      {"deploy: [echo]\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			dir := inAPod(t, f)
			f.write(t, "shop/ploceus.yaml", c.text)
			tree := f.path("tree")
			if err := os.Rename(dir, tree); err != nil {
				t.Fatal(err)
			}
			_, err := PrepareJob(io.Discard, Source{Dir: tree, Name: "shop"}, jobCluster, jobPod)
			got := kube.ParseAttempt(f.entry("shop"))
			if c.refused == "" && (err != nil || got.Ended != "") || c.refused != "" && (err == nil || got.Reason != c.refused) {
				t.Errorf("%v: %+v", err, got)
			}
		})
	}
}

// Catches: a command that outlives the limit of a Job, whose pod Kubernetes then removes with its log.
func TestTheLimitOfAJobEndsTheCommand(t *testing.T) {
	f := fakeCluster(t)
	stops(t)
	dir := inAPod(t, f)
	p := prepared(t, f, dir)
	f.script(t, "bash", `sleep 60 & echo $! > "`+f.path("child")+`"; wait`)
	p.Begun = time.Now().Add(time.Second - jobLimit)
	begun := time.Now()
	err := ApplyJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p)
	record := kube.ParseAttempt(f.entry("shop"))
	if err == nil || time.Since(begun) > 30*time.Second || record.Ended == "" || record.Reason != "it took longer than 45 minutes" {
		t.Errorf("after %v: %v %s", time.Since(begun), err, f.entry("shop"))
	}
	child, err := strconv.Atoi(strings.TrimSpace(f.read("child")))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return syscall.Kill(child, 0) != nil }) // what the command started ends too
}

// Catches: a Job that goes on with the deploy of a laptop, of another Job, or with one that has ended.
func TestOnlyItsOwnJobGoesOnWithAnEntry(t *testing.T) {
	const rest = `"started":"2030-01-01T00:00:00Z","seen":"2030-01-01T00:00:00Z"}`
	for name, c := range map[string]struct{ entry, job string }{
		"another Job":            {`{"id":"two","job":"d1-2",` + rest, "d1-1"},
		"another pod of the Job": {`{"id":"one","job":"d1-1","pod":"d1-1-other",` + rest, "d1-1"},
		"a laptop":               {`{"id":"two",` + rest, ""},
		"it has ended":           {`{"id":"one","job":"d1-1","ended":"2030-01-01T00:00:00Z",` + rest, "d1-1"},
		"no entry":               {"", "d1-1"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			dir := inAPod(t, f)
			f.set("shop", c.entry)
			_, err := PrepareJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, Pod{Job: c.job, Name: jobPod.Name})
			if !errors.Is(err, ErrOvertaken) || f.entry("shop") != c.entry || f.flagged("buildctl-ran") {
				t.Errorf("%v: %s", err, f.entry("shop"))
			}
		})
	}
}

// Catches: a log of a pod that grows until the node drops its first lines, or a cut that also drops where it got to.
func TestWhatAPodPrintsIsCut(t *testing.T) {
	f := fakeCluster(t)
	dir := inAPod(t, f)
	p := prepared(t, f, dir)
	f.script(t, "bash", `yes 0123456789 | head -n 600000; echo "==> 2030-01-01T00:00:00Z Later"; echo "after that"; echo "deployment.apps/shop unchanged"`)
	var said bytes.Buffer
	if err := ApplyJob(&said, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p); err != nil {
		t.Fatal(err)
	}
	text := said.String()
	if len(text) > printLimit+2000 || !strings.Contains(text, "\noutput is cut here\n") || !strings.Contains(text, "==> 2030-01-01T00:00:00Z Later\n") || strings.Contains(text, "after that") {
		t.Errorf("%d bytes, ends in %q", len(text), text[max(0, len(text)-600):])
	}
}

// Catches: a value that shows because stderr came between two halves of it, on a line without an end, on a line of its
// own in a value of more, or in the error that main prints; and masking of what the deploy reads for itself.
func TestValuesOfVariablesAreMasked(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	config.Current.Variables = map[string]string{"TOKEN": "token", "NAME": "name"}
	encoded := func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) }
	f.write(t, "secret", `{"data":{"TOKEN":"`+encoded("hunter22\nsecond-line\n")+`","NAME":"`+encoded("shop")+`"}}`)
	f.write(t, "shop/ploceus.yaml", "name: shop\nbuild: {service: .}\ndeploy: [{name: Use hunter22, command: x}]\n")
	f.script(t, "docker", `case "$*" in *metadata-file*) echo "built with hunter22"; echo "warned about hunter22" >&2
while [ "$1" != --metadata-file ]; do shift; done; echo '{"containerimage.digest":"sha256:`+strings.Repeat("a", 64)+`"}' > "$2";;
*/manifests/*) ;;
*bash*) echo "==> 2030-01-01T00:00:00Z Use hunter22"
printf 'split hunt'; sleep 0.2; echo between >&2; sleep 0.2; echo 'er22 done'; echo second-line; echo "deployment.apps/shop unchanged"; printf 'no end hunter22'
[ ! -e "`+f.path("broken")+`" ] || exit 1;; esac`)
	masked := func(text string) {
		t.Helper()
		if strings.Contains(text, "hunt") || strings.Contains(text, "second-line") || !strings.Contains(text, "split *** done") || !strings.Contains(text, "no end ***") {
			t.Error(text)
		}
	}
	_, said := deployed(t, f, dir, Source{})
	masked(said)
	if !strings.Contains(said, "built with ***\n") || !strings.Contains(said, "warned about ***\n") {
		t.Error("what a build printed:", said)
	}
	repos, err := f.k.Repos()
	if err != nil || !slices.Equal(repos["shop"].Resources, []string{"deployment.apps/shop"}) {
		t.Errorf("recorded %v, %v", repos["shop"].Resources, err)
	}
	f.flag("broken")
	err = Run(Source{Dir: dir}, "alpha")
	fmt.Println() // the command left its last line open, and the result of this test goes on a line of its own
	var exit *exec.ExitError
	if err == nil || strings.Contains(err.Error(), "hunter22") || !errors.As(err, &exit) {
		t.Errorf("%v", err)
	}
	log, _ := os.ReadFile(LogFile("alpha", "shop"))
	masked(string(log))
}

// Catches: a value that stands in the log of a pod, from a build or from the infra, or in the error of one of its halves,
// which the caller prints; and values of the infra that a pod doesn't hand to helm.
func TestAPodMasksWhatItPrintsAndReturns(t *testing.T) {
	f := fakeCluster(t)
	dir := inAPod(t, f)
	config.Current.Variables = map[string]string{"TOKEN": "token"}
	f.write(t, "secret", `{"data":{"TOKEN":"`+base64.StdEncoding.EncodeToString([]byte("hunter22"))+`"}}`)
	f.write(t, "values", "password: ${TOKEN}\n")
	config.Current.InfraValues = f.path("values")
	f.put(kube.InfraState, kube.InfraKey, `{"chart":"oci://x/infra","version":"0.9.0","components":["redis"],"workloads":{"redis":[]}}`)
	f.write(t, "shop/ploceus.yaml", "name: shop\ninfra: {needs: [redis]}\nbuild: {service: {args: [A=$TOKEN]}}\ndeploy: [{name: Use hunter22, command: x}]\n")
	f.script(t, "helm", `case "$*" in *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n';;
*upgrade*) while [ "$1" != -f ]; do shift; done; cat "$2"; [ ! -e "`+f.path("broken-infra")+`" ] || exit 1;; esac`)
	f.script(t, "buildctl", `echo "built with hunter22"; echo "warned about hunter22" >&2
while [ "$1" != --metadata-file ]; do shift; done; echo '{"containerimage.digest":"sha256:`+strings.Repeat("a", 64)+`"}' > "$2"`)
	f.script(t, "bash", `echo "==> 2030-01-01T00:00:00Z Use hunter22"; exit 1`)
	masked := func(err error, said string) {
		t.Helper()
		if err == nil || strings.Contains(err.Error()+said, "hunter22") || !strings.Contains(err.Error(), "***") {
			t.Errorf("%v\n%s", err, said)
		}
	}

	f.flag("broken-infra")
	var said bytes.Buffer
	_, err := PrepareJob(&said, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod)
	masked(err, said.String())

	f.unflag("broken-infra")
	claim(f)
	said.Reset()
	p, err := PrepareJob(&said, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod)
	if err != nil {
		t.Fatal(err, said.String())
	}
	if text := said.String(); strings.Contains(text, "hunter22") || !strings.Contains(text, "built with ***\n") || !strings.Contains(text, "warned about ***\n") {
		t.Error(text)
	}
	said.Reset()
	err = ApplyJob(&said, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p)
	masked(err, said.String())
}

// Catches: a line without an end that piles up, or a value that shows because a long line is printed in pieces.
func TestALongLineIsPrintedInPiecesThatHideAValue(t *testing.T) {
	const value = "hunter22-and-so-on"
	for at := longLine - len(value); at <= longLine+len(value); at++ {
		var said bytes.Buffer
		p := newPrinter(&said, 0)
		p.hide([]string{value})
		line := strings.Repeat("x", at) + value + strings.Repeat("x", longLine)
		_, _ = p.Write([]byte(line[:at+5]))
		_, _ = p.Write([]byte(line[at+5:]))
		early := said.Len()
		p.flush()
		if rest := strings.NewReplacer("x", "", "***", "").Replace(said.String()); rest != "" || early < longLine/2 {
			t.Fatalf("value at %d: %q is left, %d bytes before the end", at, rest, early)
		}
	}
}

// Catches: a removal that waited for its turn and then takes away what was deployed meanwhile, or that runs beside a
// deploy that woke up again.
func TestARemovalInAJobLeavesALaterDeployAlone(t *testing.T) {
	const at = `"started":"2030-01-01T00:00:00Z","seen":"2030-01-01T00:00:00Z"`
	const over = `{"id":"one",` + at + `,"ended":"2030-01-01T00:00:00Z"}`
	for name, c := range map[string]struct {
		entry, seen string
		removed     bool
	}{
		"another deploy since":   {over, "zero", false},
		"none when it was asked": {over, "", false},
		"the same one, running":  {`{"id":"one",` + at + `}`, "one", false},
		"the one it was asked":   {over, "one", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			inAPod(t, f)
			f.put(kube.ReposState, "shop", "{}")
			f.set("shop", c.entry)
			err := DestroyJob(io.Discard, io.Discard, "shop", "alpha", c.seen)
			repos, _ := f.k.Repos()
			_, there := repos["shop"]
			if (err == nil) != c.removed || there == c.removed || !c.removed && f.entry("shop") != c.entry {
				t.Errorf("%v, on record %t: %s", err, there, f.entry("shop"))
			}
		})
	}
}

const chartOnly = `case "$*" in *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n';;`

// soon shortens the moments that a command gets after a cancel.
func soon(t *testing.T) {
	wasTerm, wasKill := termAfter, killAfter
	termAfter, killAfter = 200*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { termAfter, killAfter = wasTerm, wasKill })
}

// cancelAt cancels once the program that runs has made the file.
func cancelAt(t *testing.T, f fake, file string, asked *atomic.Bool) {
	done := make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		for deadline := time.Now().Add(20 * time.Second); !f.flagged(file) && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		asked.Store(true)
	}()
}

// Catches: a cancel that kills without the signal that a command can clean up on, that waits for ever for one that pays
// no attention, or that leaves behind what it started.
func TestACommandThatHangsIsStopped(t *testing.T) {
	for name, script := range map[string]string{
		"pays no attention":     `trap 'touch "$F/told"' TERM; (trap "" TERM; exec sleep 60) & echo $! > "$F/child"; for i in $(seq 300); do sleep 0.1; done`,
		"ends, its child stays": `trap 'touch "$F/told"; exit 1' TERM; (trap "" TERM; exec sleep 60 >/dev/null 2>&1) & echo $! > "$F/child"; wait`,
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			asked := stops(t)
			soon(t)
			dir := inAPod(t, f)
			p := prepared(t, f, dir)
			f.script(t, "bash", strings.ReplaceAll(script, "$F", f.dir))
			cancelAt(t, f, "child", asked)
			begun := time.Now()
			err := ApplyJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p)
			record := kube.ParseAttempt(f.entry("shop"))
			if !errors.Is(err, stop.ErrStopped) || !strings.HasPrefix(err.Error(), "cancelled") || time.Since(begun) > 30*time.Second || record.Reason != StoppedEarly {
				t.Errorf("after %v: %v %s", time.Since(begun), err, f.entry("shop"))
			}
			if !f.flagged("told") {
				t.Error("it was killed without a signal first")
			}
			child, err := strconv.Atoi(strings.TrimSpace(f.read("child")))
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return syscall.Kill(child, 0) != nil })
		})
	}
}

// Catches: deploy commands that still begin after a cancel.
func TestNothingStartsAfterACancel(t *testing.T) {
	f := fakeCluster(t)
	asked := stops(t)
	dir := inAPod(t, f)
	p := prepared(t, f, dir)
	asked.Store(true)
	if err := ApplyJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, p); err == nil || f.flagged("pod-env") {
		t.Errorf("%v, the commands ran: %t", err, f.flagged("pod-env"))
	}
}

// Catches: a cancel that cuts Helm off halfway, which keeps the next deploy out, and an entry that doesn't say that Helm
// is at work, so that the server doesn't wait for it, or that goes on saying so.
func TestACancelWaitsForHelm(t *testing.T) {
	f := fakeCluster(t)
	asked := stops(t)
	soon(t)
	dir := inAPod(t, f)
	f.put(kube.InfraState, kube.InfraKey, `{"chart":"oci://x/infra","version":"0.9.0","components":["redis"],"workloads":{"redis":[]}}`)
	f.script(t, "helm", chartOnly+` *upgrade*) touch "`+f.path("upgrading")+`"; sleep 2; touch "`+f.path("upgraded")+`";; esac`)
	during := make(chan string, 1)
	go func() {
		for deadline := time.Now().Add(20 * time.Second); !f.flagged("upgrading") && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		during <- kube.ParseAttempt(f.entry("shop")).Step
		asked.Store(true)
	}()
	_, err := PrepareJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod)
	step := <-during
	// Without the time Helm was done, the server counts the wait for Helm against the step after it.
	if after := kube.ParseAttempt(f.entry("shop")); err == nil || !f.flagged("upgraded") || step != kube.StepInfra || after.Step != "" || after.Rolled == "" {
		t.Errorf("%v, upgraded %t, step %q, then %+v", err, f.flagged("upgraded"), step, after)
	}
}

// Catches: a deploy that somebody cancelled, and that the limit then ended, called one that took too long.
func TestTheFirstOfCancelAndLimitIsNamed(t *testing.T) {
	f := fakeCluster(t)
	asked := stops(t)
	dir := inAPod(t, f)
	f.put(kube.InfraState, kube.InfraKey, `{"chart":"oci://x/infra","version":"0.9.0","components":["redis"],"workloads":{"redis":[]}}`)
	f.script(t, "helm", chartOnly+` *upgrade*) touch "`+f.path("upgrading")+`"; sleep 60;; esac`)
	was := jobLimit
	jobLimit = 3 * time.Second
	t.Cleanup(func() { jobLimit = was })
	cancelAt(t, f, "upgrading", asked)
	_, err := PrepareJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod)
	if got := kube.ParseAttempt(f.entry("shop")); err == nil || !strings.HasPrefix(err.Error(), "cancelled") || got.Reason != StoppedEarly {
		t.Errorf("%v: %+v", err, got)
	}
}

// Catches: a program that only the limit of a Job ends, so that a cancel does nothing while it hangs, and a delete that is
// cut off without what kubectl said.
func TestACancelEndsWhatTheLimitEnds(t *testing.T) {
	for name, c := range map[string]struct {
		helm string
		says []string
	}{
		"helm show chart":   {`touch "$X"; sleep 60`, []string{"cancelled"}},
		"helm get manifest": {chartOnly + ` *"get manifest"*) touch "$X"; sleep 60;; esac`, nil},
		"delete":            {"", []string{"cancelled", "denied by a webhook", "finalizer"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			asked := stops(t)
			soon(t)
			inAPod(t, f)
			f.set("shop", ended)
			at := "hanging"
			if c.helm == "" {
				f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
				f.flag("slow-delete")
				cancelAt(t, f, "deleting", asked)
			} else {
				f.script(t, "helm", strings.ReplaceAll(c.helm, "$X", f.path(at)))
				cancelAt(t, f, at, asked)
			}
			begun := time.Now()
			err := DestroyJob(io.Discard, io.Discard, "shop", "alpha", "one")
			if time.Since(begun) > 30*time.Second || (err == nil) != (c.says == nil) {
				t.Fatalf("after %v: %v", time.Since(begun), err)
			}
			for _, want := range c.says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%v doesn't say %q", err, want)
				}
			}
		})
	}
}

// Catches: a cancel that isn't named in the record, one that calls a success cancelled or hides why it failed by itself,
// and a pod that is still ending and writes over the end that the server wrote.
func TestTheRecordSaysWhoCancelled(t *testing.T) {
	const rest = `"started":"2030-01-01T00:00:00Z","seen":"2030-01-01T00:00:00Z"`
	const at = `,"ended":"2030-01-01T00:00:00Z"`
	const by = "cancelled by alice (not checked)"
	for name, c := range map[string]struct{ entry, want string }{
		"open":             {`{"id":"one","job":"d1-1",` + rest + `}`, by},
		"stopped":          {`{"id":"one","job":"d1-1",` + rest + at + `,"reason":"` + StoppedEarly + `"}`, by},
		"done":             {`{"id":"one","job":"d1-1",` + rest + at + `}`, ""},
		"failed by itself": {`{"id":"one","job":"d1-1",` + rest + at + `,"reason":"out of memory"}`, "out of memory"},
		"of another Job":   {`{"id":"one","job":"d1-2",` + rest + `}`, ""},
		"of another claim": {`{"id":"two","job":"d1-1",` + rest + `}`, ""},
	} {
		f := fakeCluster(t)
		f.set("shop", c.entry)
		if err := Cancelled(f.k, "shop", "d1-1", "one", by); err != nil || kube.ParseAttempt(f.entry("shop")).Reason != c.want {
			t.Errorf("%s: %v %s", name, err, f.entry("shop"))
		}
	}

	f := fakeCluster(t)
	claim(f)
	a, err := resume(f.k, "shop", "d1-1", "pod", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := Cancelled(f.k, "shop", "d1-1", a.record.ID, by); err != nil {
		t.Fatal(err)
	}
	a.end(stop.ErrStopped)
	if got := kube.ParseAttempt(f.entry("shop")); got.Reason != by {
		t.Errorf("%+v", got)
	}
}

const ended = `{"id":"one","started":"2030-01-01T00:00:00Z","seen":"2030-01-01T00:00:00Z","ended":"2030-01-01T00:00:00Z"}`

// Catches: a value of a variable that stays in the log of a removal, which is kept, or in its error.
func TestARemovalInAJobHidesVariables(t *testing.T) {
	f := fakeCluster(t)
	inAPod(t, f)
	config.Current.Variables = map[string]string{"TOKEN": "token"}
	f.write(t, "secret", `{"data":{"TOKEN":"`+base64.StdEncoding.EncodeToString([]byte("one-value"))+`"}}`)
	f.set("shop", ended)
	f.script(t, "helm", `case "$*" in *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n';; *upgrade*) echo "Error: bad value one-value"; exit 1;; esac`)
	var said, why bytes.Buffer
	err := DestroyJob(&said, &why, "shop", "alpha", "one")
	if err == nil || strings.Contains(err.Error()+said.String(), "one-value") || !strings.Contains(err.Error(), "bad value ***") {
		t.Errorf("%v\n%s", err, said.String())
	}
	// Catches: a removal whose reason the page can't show, or one with output of a command in it.
	if why.String() != "infra: Helm can't roll out the infra" && why.String() != "Helm can't roll out the infra" {
		t.Errorf("why %q", why.String())
	}
}

// Catches: a half of a Job without a limit, or helm that it can't end, so that Kubernetes removes the pod with its log.
func TestTheLimitOfAJobHoldsBeforeTheCommandsAndForARemoval(t *testing.T) {
	destroy := func(string) error { return DestroyJob(io.Discard, io.Discard, "shop", "alpha", "one") }
	for name, c := range map[string]struct {
		program string
		do      func(dir string) error
		says    string
	}{
		"prepare": {"buildctl", func(dir string) error {
			_, err := PrepareJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod)
			return err
		}, ""},
		"destroy":       {"helm", destroy, "it took longer than"},
		"delete, hangs": {"", destroy, "it took longer than"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			stops(t)
			dir := inAPod(t, f)
			if name != "prepare" {
				f.set("shop", ended)
			}
			if c.program == "" { // a finalizer holds the delete
				f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
				f.flag("slow-delete")
			} else {
				f.script(t, c.program, `case "$*" in *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n';; *) sleep 60;; esac`)
			}
			was := jobLimit
			jobLimit = 2 * time.Second
			t.Cleanup(func() { jobLimit = was })
			begun := time.Now()
			if err := c.do(dir); err == nil || !strings.Contains(err.Error(), c.says) || time.Since(begun) > 30*time.Second {
				t.Errorf("after %v: %v", time.Since(begun), err)
			}
		})
	}
}

// Catches: a pod that leaves its name out of the entry, so that another pod of the Job goes on with it, or the commit
// that it fetched, so that nobody sees what was deployed.
func TestAPodPutsItsNameAndCommitInTheEntry(t *testing.T) {
	f := fakeCluster(t)
	dir := inAPod(t, f)
	if _, err := PrepareJob(io.Discard, Source{Dir: dir, Commit: "fetched", Name: "shop"}, jobCluster, jobPod); err != nil {
		t.Fatal(err)
	}
	if got := kube.ParseAttempt(f.entry("shop")); got.Pod != jobPod.Name || got.Commit != "fetched" {
		t.Errorf("%+v", got)
	}
}

// Catches: the server, which read the entry a while ago, renewing or closing that of a later deploy, or writing over the
// end that the Job wrote itself.
func TestOnlyAnOpenEntryOfTheJobIsRewritten(t *testing.T) {
	const rest = `"started":"2030-01-01T00:00:00Z","seen":"2030-01-01T00:00:00Z"}`
	for name, entry := range map[string]string{
		"of another Job": `{"id":"two","job":"d1-2",` + rest,
		"ended":          `{"id":"one","job":"d1-1","ended":"2030-01-01T00:00:00Z",` + rest,
	} {
		f := fakeCluster(t)
		f.set("shop", entry)
		if err := errors.Join(Renew(f.k, "shop", "d1-1"), Close(f.k, "shop", "d1-1", "its job failed")); err != nil || f.entry("shop") != entry {
			t.Errorf("%s: %v %s", name, err, f.entry("shop"))
		}
	}
}

// Catches: the programs of a pod without a file given an empty setting, with which they read the file in their HOME.
func TestACommandInAPodWithoutAFileReadsNoHomeFolder(t *testing.T) {
	if env := (inPod{}).Command(kube.Cluster{}, nil, "", "kubectl").Env; !slices.Contains(env, "KUBECONFIG="+os.DevNull) {
		t.Errorf("%v", env)
	}
}
