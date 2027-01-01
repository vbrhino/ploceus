package deploy

import (
	"encoding/base64"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// running is an environment in which shop runs with its infra, and a docker that notes its calls beside those of kubectl.
func running(t *testing.T, f fake) (dir string) {
	t.Helper()
	dir = deployable(t, f)
	config.Current = config.Config{InfraChart: "oci://x/infra"}
	f.clock("2030-01-01T00:00:00Z")
	f.put(kube.InfraState, "shop", `{"needs":["redis"]}`)
	f.put(kube.InfraState, kube.InfraKey, `{"chart":"oci://x/infra","version":"1.0.0","components":["redis"],"workloads":{"redis":[]}}`)
	docker := `#!/bin/sh
printf 'docker %s %s\n' "$1" "$2" >> "` + f.path("calls") + `"
[ "$1" != buildx ] || echo "$*" >> "` + f.path("buildx") + `"
case "$*" in *" bash -c "*) env > "` + f.path("laptop-env") + `"; printf '%s\n' "$@" > "` + f.path("laptop-args") + `"; cat > "` + f.path("laptop-stdin") + `";; esac
case "$*" in
  *"show chart"*) printf 'version: 1.0.0\ndependencies: [{name: x, alias: redis, condition: redis.enabled}]\n';;
  *metadata-file*) [ -e "` + f.path("late") + `" ] && touch "` + f.path("shop/late") + `"; while [ "$1" != --metadata-file ]; do shift; done; echo '{"containerimage.digest":"sha256:` + strings.Repeat("a", 64) + `"}' > "$2";;
  */manifests/*) [ ! -e "` + f.path("gone") + `" ] || exit 88;;
  *bash*) echo "==> 2030-01-01T00:00:00Z Apply"; echo "deployment.apps/shop unchanged";;
esac`
	for name, text := range map[string]string{
		"docker":            docker,
		"shop/ploceus.yaml": "name: shop\ninfra: {needs: [redis]}\nbuild: {service: .}\ndeploy: [kubectl apply -k k8s]\n",
		"shop/Dockerfile":   "FROM scratch\n",
		"workloads":         `{"kind":"Deployment","metadata":{"name":"shop","uid":"1","generation":1},"spec":{"replicas":1},"status":{"observedGeneration":1,"replicas":1,"readyReplicas":1,"updatedReplicas":1}}`,
		"pods":              `{"metadata":{"name":"shop-1"},"status":{"containerStatuses":[{"ready":true,"state":{"running":{"startedAt":"2026-01-01T00:00:00Z"}}}]}}`,
	} {
		if err := os.WriteFile(f.path(name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// deployed runs a deploy and gives the processes it started, apart from the beats of its record.
func deployed(t *testing.T, f fake, dir string, o Source) (calls []string, said string) {
	t.Helper()
	_ = os.Remove(f.path("calls"))
	log := LogFile("alpha", "shop")
	o.Dir = dir
	if err := Run(o, "alpha"); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(f.calls()), "\n"), string(text)
}

// Catches: a call that somebody adds later, which makes every deploy slower, or an unchanged one that takes the lock.
func TestAnUnchangedDeployStartsFewProcesses(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	deployed(t, f, dir, Source{})
	calls, said := deployed(t, f, dir, Source{})
	if len(calls) > 19 || !strings.Contains(said, "already run") || !strings.Contains(said, "infra 1.0.0: up to date (redis)") {
		t.Errorf("%d processes. Each one makes every deploy slower: read more in one call, or at the same time\n%s\n%s", len(calls), strings.Join(calls, "\n"), said)
	}
	if strings.Contains(strings.Join(calls, "\n"), "configmap "+kube.LeftoversState) {
		t.Errorf("an unchanged deploy asks for the list:\n%s", strings.Join(calls, "\n"))
	}
}

// Catches: a deploy that skips "they already run" but watches the workloads a moment without saying why, which leaves
// a failing cluster test without a trace; and the same line for a workload that changed, where the wait has its own word.
func TestADeployThatWatchesSaysWhy(t *testing.T) {
	lookFast(t)
	const settled = `"replicas":1,"readyReplicas":1,"updatedReplicas":1`
	shop := func(generation string) string {
		return `{"kind":"Deployment","metadata":{"name":"shop","uid":"1","generation":` + generation + `},"spec":{"replicas":1},"status":{"observedGeneration":` + generation + `,` + settled + `}}`
	}
	stopping := `{"metadata":{"name":"shop-1","deletionTimestamp":"2030-01-01T00:00:00Z"},"status":{"containerStatuses":[{"ready":true,"state":{"running":{"startedAt":"2026-01-01T00:00:00Z"}}}]}}`
	t.Run("a pod that is stopping", func(t *testing.T) {
		f := fakeCluster(t)
		dir := commands(t, f, `echo "deployment.apps/shop configured"`)
		f.write(t, "workloads", shop("1")) // settled at generation 1
		f.write(t, "pods", stopping)
		_, said := deployed(t, f, dir, Source{}) // Run must succeed: the workload is settled
		if !strings.Contains(said, "no deployment or statefulset changed; watching them a moment: pod shop-1 is stopping") {
			t.Errorf("said:\n%s", said)
		}
	})
	t.Run("a changed workload", func(t *testing.T) {
		f := fakeCluster(t)
		// The deploy commands answer a workload of another generation than the one the deploy started with.
		dir := commands(t, f, `printf '%s' '`+shop("2")+`' > "`+f.path("workloads")+`"; echo "deployment.apps/shop configured"`)
		f.write(t, "workloads", shop("1"))
		_, said := deployed(t, f, dir, Source{})
		if strings.Contains(said, "watching them a moment") || strings.Contains(said, "already run") {
			t.Errorf("said:\n%s", said)
		}
	})
}

// Catches: a wait after a failed reading without a word, or a line that says nothing changed when something did or when
// the workloads couldn't be read.
func TestADeployThatCantReadSaysSo(t *testing.T) {
	lookFast(t)
	const unchanged = "no deployment or statefulset changed; watching them a moment: couldn't read the cluster: "
	for name, c := range map[string]struct {
		file, generation, replicas, applied, says string // what the deploy commands break and leave behind, and the start of the line
	}{
		"pods":                                  {"pods", "1", "1", "deployment.apps/shop", unchanged},
		"pods, after a change":                  {"pods", "2", "1", "deployment.apps/shop", ""},
		"pods, only a service":                  {"pods", "1", "1", "service/shop", ""},
		"pods, no replicas":                     {"pods", "1", "0", "deployment.apps/shop", ""},
		"workloads, so no claim about a change": {"workloads", "1", "1", "deployment.apps/shop", "watching the workloads a moment: couldn't read the cluster: "},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			shop := func(generation string) string {
				n := c.replicas
				return `{"kind":"Deployment","metadata":{"name":"shop","uid":"1","generation":` + generation + `},"spec":{"replicas":` + n + `},"status":{"observedGeneration":` + generation + `,"replicas":` + n + `,"readyReplicas":` + n + `,"updatedReplicas":` + n + `}}`
			}
			dir := commands(t, f, `printf '%s' '`+shop(c.generation)+`' > "`+f.path("workloads")+`"; echo broken > "`+f.path(c.file)+`"; echo "`+c.applied+` configured"`)
			f.write(t, "workloads", shop("1"))
			err := Run(Source{Dir: dir}, "alpha") // fails only when awaitReady can't read the workloads either
			if (err != nil) != (c.file == "workloads") {
				t.Fatal(err)
			}
			log, err := os.ReadFile(LogFile("alpha", "shop"))
			if err != nil {
				t.Fatal(err)
			}
			if c.says == "" && strings.Contains(string(log), "a moment") || !strings.Contains(string(log), c.says) {
				t.Errorf("said:\n%s", log)
			}
		})
	}
}

// Catches: pods read beside the clock, so that a slow answer makes them look older and the deploy skips the wait too early.
func TestThePodsAreReadAfterTheClock(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	deployed(t, f, dir, Source{})
	f.flag("slow-clock")
	calls, _ := deployed(t, f, dir, Source{})
	clock := -1 // the last one: the deploy asks the time before this too
	for i, c := range calls {
		if strings.Contains(c, "--dry-run=server") {
			clock = i
		}
	}
	if pods := slices.Index(calls, "get -o json pods"); clock < 0 || pods < clock {
		t.Errorf("clock is call %d, pods call %d:\n%s", clock, pods, strings.Join(calls, "\n"))
	}
}

// Catches: infra that looks up to date while another deploy is changing it, so this one goes on in the middle of that.
func TestInfraThatSomebodyHoldsIsNotTakenAsUpToDate(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	f.put(kube.InfraLock, "since", "2001-01-01T00:00:00Z") // long expired, so this deploy takes it over
	if calls, _ := deployed(t, f, dir, Source{}); !slices.Contains(calls, "delete configmap "+kube.InfraLock+" --ignore-not-found") {
		t.Errorf("the lock was passed by:\n%s", strings.Join(calls, "\n"))
	}
}

// Catches: a broken record of the infra that blocks the deploy of a repository without infra.
func TestABrokenInfraRecordLeavesADeployWithoutInfraAlone(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	f.put(kube.InfraState, kube.InfraKey, "{")
	if err := os.WriteFile(f.path("shop/ploceus.yaml"), []byte("name: shop\ndeploy: [echo]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deployed(t, f, dir, Source{})
}

// Catches: a builder that is asked without the certificate, or cache folders that all environments share.
func TestABuildShowsItsCertificateAndHasItsOwnCacheFolders(t *testing.T) {
	f := fakeCluster(t)
	deployed(t, f, running(t, f), Source{})
	create, build, _ := strings.Cut(f.read("buildx"), "\n")
	certs := f.path("builder")
	want := "buildx create --name ploceus-tls --driver remote --driver-opt cacert=" + certs + "/ca.pem --driver-opt cert=" + certs +
		"/cert.pem --driver-opt key=" + certs + "/key.pem tcp://127.0.0.1:18034"
	if create != want || !strings.HasPrefix(build, "buildx --builder ploceus-tls build ") || !strings.Contains(build, "--build-arg BUILDKIT_CACHE_MOUNT_NS=alpha") {
		t.Errorf("asked:\n%s\n%s", create, build)
	}
}

// Catches: an old frontend that is let in by one of the two kinds of tools, so two environments share a cache folder, or
// a current one that is refused.
func TestAFrontendThatIgnoresTheCacheFoldersIsRefused(t *testing.T) {
	f := fakeCluster(t)
	dir := deployable(t, f)
	f.write(t, "shop/ploceus.yaml", "name: shop\nbuild: {app: .}\ndeploy: [echo]\n")
	t.Cleanup(func() { tools = docker{} })
	for line, refused := range map[string]bool{
		"# syntax=docker/dockerfile:0.9-experimental":               true,
		"# syntax=docker/dockerfile:0.9.0-experimental":             true,
		"# syntax=docker/dockerfile:1.0-experimental":               true,
		"# syntax = docker.io/docker/dockerfile:1.1.1-experimental": true,
		"# syntax=docker/dockerfile:1":                              false,
		"# syntax=docker/dockerfile:1.1.7-experimental":             false,
	} {
		f.write(t, "shop/Dockerfile", "\n"+line+"\nFROM scratch\n")
		m, err := load(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range []Tools{docker{}, inPod{buildctl: f.path("docker")}} { // either way the fake notes that it ran
			f.unflag("ran")
			tools = kind
			err := m.images(f.k, map[string]string{}, nil, &Prepared{})
			if said := fmt.Sprint(err); strings.HasPrefix(said, "build app: line 2 of the Dockerfile: ") != refused || f.flagged("ran") == refused {
				t.Errorf("%s with %T: %s", line, kind, said)
			}
		}
	}
}

// Catches: a checkout without a certificate, or with another one, that isn't told what to do, or any failed build that is.
func TestABuildSaysWhenTheCertificateIsTheProblem(t *testing.T) {
	f := fakeCluster(t)
	dir := deployable(t, f)
	build := func() string {
		_, err := docker{}.Build(f.k, Build{Context: dir, Dockerfile: dir, Repo: "alpha/app"}, output)
		return fmt.Sprint(err)
	}
	const waited = "#1 [internal] waiting for connection\n"
	for printed, want := range map[string]string{
		waited + "#1 ERROR: context deadline exceeded\nERROR: context deadline exceeded":                                                                                         "the builder can't be reached with this certificate: is the cluster up? If so, run local/up.sh: exit status 1",
		waited + "#2 [internal] load build definition from Dockerfile\nERROR: failed to solve: tls: failed to verify certificate: x509: certificate signed by unknown authority": "exit status 1",
		"ERROR: failed to solve: process did not complete successfully":                                                                                                          "exit status 1",
	} {
		f.write(t, "printed", printed+"\n")
		if err := os.WriteFile(f.path("docker"), []byte("#!/bin/sh\ncase \"$*\" in *metadata-file*) cat \""+f.path("printed")+"\" >&2; exit 1;; esac\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if said := build(); said != want {
			t.Errorf("%s: %q", printed, said)
		}
	}
	if err := os.Remove(f.path("builder/cert.pem")); err != nil {
		t.Fatal(err)
	}
	if said, want := build(), "there is no certificate for the builder: local/up.sh makes the folder .state/builder, which belongs beside the credentials"; said != want {
		t.Errorf("%q", said)
	}
}

// built counts the builds of a deploy.
func built(t *testing.T, f fake, dir string, o Source) (n int) {
	t.Helper()
	calls, _ := deployed(t, f, dir, o)
	for _, c := range calls {
		if strings.HasPrefix(c, "docker buildx --builder") {
			n++
		}
	}
	return n
}

// Catches: a source that is never or always taken as the same, --build without effect, and an image that the registry lost
// and is deployed anyway.
func TestTheSameSourceIsBuiltOnce(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	for _, step := range []struct {
		name   string
		change func()
		o      Source
		want   int
	}{
		{"the first deploy", func() {}, Source{}, 1},
		{"the same again", func() {}, Source{}, 0},
		{"the same once more", func() {}, Source{}, 0},
		{"--build", func() {}, Source{Build: true}, 1},
		{"a changed source", func() { f.flag("shop/new") }, Source{}, 1},
		{"a file saved while it was built", func() { f.flag("late") }, Source{Build: true}, 1},
		{"that file taken back", func() { f.unflag("late"); f.unflag("shop/late") }, Source{}, 1},
		{"an image that is gone", func() { f.flag("gone") }, Source{}, 1},
	} {
		step.change()
		if got := built(t, f, dir, step.o); got != step.want {
			t.Errorf("%s: %d builds", step.name, got)
		}
	}
}

// Catches: a build argument, a value behind one, the target or the platform that is left out of the comparison, so that
// another value ships the old image.
func TestWhatTheBuilderIsAskedCounts(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	config.Current.Variables = map[string]string{"TOKEN": "token"}
	secret := func(value string) {
		f.write(t, "secret", `{"data":{"TOKEN":"`+base64.StdEncoding.EncodeToString([]byte(value))+`"}}`)
	}
	manifest := func(more, target string) { // not part of the build's folder, so only what it says counts
		f.write(t, "shop/ploceus.yaml", "name: shop\nbuild: {service: {args: [FROM_ENV, A=$TOKEN"+more+"], target: "+target+"}}\ndeploy: [echo]\n")
	}
	f.write(t, "shop/.dockerignore", "ploceus.yaml\n")
	t.Setenv("FROM_ENV", "1")
	t.Setenv("DOCKER_DEFAULT_PLATFORM", "linux/amd64")
	secret("one")
	manifest("", "one")
	for _, step := range []struct {
		name   string
		change func()
		want   int
	}{
		{"the first deploy", func() {}, 1},
		{"the same again", func() {}, 0},
		{"another argument", func() { manifest(", B=2", "one") }, 1},
		{"another target", func() { manifest(", B=2", "two") }, 1},
		{"another value in the environment", func() { t.Setenv("FROM_ENV", "2") }, 1},
		{"that value set to nothing", func() { t.Setenv("FROM_ENV", "") }, 1},
		{"that value not set at all", func() {
			if err := os.Unsetenv("FROM_ENV"); err != nil {
				t.Fatal(err)
			}
		}, 1},
		{"another value in the vault", func() { secret("two") }, 1},
		{"another platform", func() { t.Setenv("DOCKER_DEFAULT_PLATFORM", "linux/arm64") }, 1},
	} {
		step.change()
		if got := built(t, f, dir, Source{}); got != step.want {
			t.Errorf("%s: %d builds", step.name, got)
		}
	}
}

// Catches: a reuse that renews the age of the image, so that whoever deploys daily never gets a newer base image.
func TestAReusedImageKeepsItsAge(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	deployed(t, f, dir, Source{})
	recorded := func() kube.Repo {
		t.Helper()
		repos, err := f.k.Repos()
		if err != nil {
			t.Fatal(err)
		}
		return repos["shop"]
	}
	repo := recorded()
	build := repo.Builds["service"]
	build.At = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	repo.Builds["service"] = build
	if err := f.k.RecordRepo("shop", &repo); err != nil {
		t.Fatal(err)
	}
	if n, after := built(t, f, dir, Source{}), recorded().Builds["service"]; n != 0 || after != build {
		t.Errorf("%d builds, %+v became %+v", n, build, after)
	}
}

// Catches: "they already run" said when one of what was applied isn't there, and such a deploy ending well.
func TestADeployDoesNotSayTheyAlreadyRunWhenOneIsGone(t *testing.T) {
	f := fakeCluster(t)
	lookFast(t)
	dir := commands(t, f, `echo "deployment.apps/shop created"; echo "statefulset.apps/db configured"`)
	f.write(t, "workloads", workload("StatefulSet", "db", 1))
	err := Run(Source{Dir: dir}, "alpha")
	log, _ := os.ReadFile(LogFile("alpha", "shop"))
	if err == nil || !strings.Contains(err.Error(), "deployed, but not there: shop (Deployment)") ||
		strings.Contains(string(log), "already run") {
		t.Errorf("%v\n%s", err, log)
	}
}

// Catches: the time of unpacking a ref missing from the steps of the deploy.
func TestCheckingOutIsAStepOfTheDeploy(t *testing.T) {
	f := fakeCluster(t)
	_, said := deployed(t, f, running(t, f), Source{CheckingOut: time.Now().Add(-time.Minute)})
	if !regexp.MustCompile(`(?m)^ +6\d\.\d s  Check out$`).MatchString(said) {
		t.Error(said)
	}
}
