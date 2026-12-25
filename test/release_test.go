package release_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type step struct {
	If, Uses, Run string
	With          map[string]any
}

type job struct {
	If          string
	Needs       any
	Environment any
	Permissions any
	Steps       []step
}

type workflow struct {
	On          map[string]any `json:"true"` // YAML 1.1 reads the key "on" as true
	Permissions any
	Jobs        map[string]job
}

func release(t *testing.T) (workflow, string) {
	raw, err := os.ReadFile("../.github/workflows/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	return w, string(raw)
}

// A tag publishes by itself: without the switch, the approval or a green build.
func TestOnlyAnApprovedTagPublishesAndOnlyWhenSwitchedOn(t *testing.T) {
	w, _ := release(t)
	p := w.Jobs["publish"]
	want := "github.event_name == 'push' && startsWith(github.ref, 'refs/tags/v') && vars.RELEASES == 'on'"
	if p.If != want || p.Needs != "build" || p.Environment != "release" {
		t.Errorf("publish: if %q, needs %v, environment %v", p.If, p.Needs, p.Environment)
	}
}

// The binaries become downloadable while releases are switched off.
func TestNoArtifactWhileReleasesAreOff(t *testing.T) {
	w, _ := release(t)
	for _, s := range w.Jobs["build"].Steps {
		if strings.HasPrefix(s.Uses, "actions/upload-artifact@") && s.If != "startsWith(github.ref, 'refs/tags/') && vars.RELEASES == 'on'" {
			t.Errorf("upload-artifact: if %q", s.If)
		}
	}
}

// A job that runs for a pull request can write to the repository, its packages or its attestations.
func TestOnlyPublishCanWrite(t *testing.T) {
	w, _ := release(t)
	read := map[string]any{"contents": "read"}
	for name, got := range map[string]any{"the workflow": w.Permissions, "build": w.Jobs["build"].Permissions} {
		if m, ok := got.(map[string]any); !ok || !maps.Equal(m, read) {
			t.Errorf("%s may %v", name, got)
		}
	}
	want := map[string]any{"contents": "write", "packages": "write", "id-token": "write", "attestations": "write"}
	if m, ok := w.Jobs["publish"].Permissions.(map[string]any); !ok || !maps.Equal(m, want) {
		t.Errorf("publish may %v", w.Jobs["publish"].Permissions)
	}
	if len(w.Jobs) != 2 {
		t.Errorf("jobs %v", slices.Sorted(maps.Keys(w.Jobs)))
	}
}

// Code that somebody else can change runs with these rights: a moved action tag, a stored secret, a fork's pull request.
func TestNothingFromOutsideRunsWithOurRights(t *testing.T) {
	w, raw := release(t)
	if got := slices.Sorted(maps.Keys(w.On)); !slices.Equal(got, []string{"pull_request", "push"}) {
		t.Errorf("triggers %v", got)
	}
	if strings.Contains(raw, "secrets.") {
		t.Error("the workflow uses a secret")
	}
	pinned := regexp.MustCompile(`@[0-9a-f]{40}$`)
	for name, j := range w.Jobs {
		for _, s := range j.Steps {
			if s.Uses != "" && !pinned.MatchString(s.Uses) {
				t.Errorf("%s: %s isn't pinned to a commit", name, s.Uses)
			}
		}
	}
}

// A cache that a pull request filled ends up in what is published.
func TestNoCacheReachesARelease(t *testing.T) {
	w, _ := release(t)
	for name, j := range w.Jobs {
		for _, s := range j.Steps {
			goSetup := strings.HasPrefix(s.Uses, "actions/setup-go@")
			if strings.HasPrefix(s.Uses, "actions/cache") || goSetup && (name == "publish" || s.With["cache"] != false) {
				t.Errorf("%s: %s %v", name, s.Uses, s.With)
			}
		}
	}
}

// A run publishes a release at once, or makes its tag, without a person looking.
func TestTheReleaseStaysADraft(t *testing.T) {
	w, _ := release(t)
	var create string
	for _, s := range w.Jobs["publish"].Steps {
		if _, after, ok := strings.Cut(s.Run, "gh release create "); ok {
			create = after
		}
	}
	if args := strings.Fields(create); !slices.Contains(args, "--draft") || !slices.Contains(args, "--verify-tag") {
		t.Errorf("gh release create %s", create)
	}
}

// The image or the binaries are published without a signature and provenance.
func TestImageAndBinariesAreAttested(t *testing.T) {
	w, _ := release(t)
	attested := map[any]bool{}
	for _, s := range w.Jobs["publish"].Steps {
		if strings.HasPrefix(s.Uses, "actions/attest@") {
			attested[s.With["subject-digest"]] = true
			attested[s.With["subject-checksums"]] = true
		}
	}
	if !attested["${{ steps.image.outputs.digest }}"] || !attested["dist/SHA256SUMS"] {
		t.Errorf("attested %v", attested)
	}
}

// write makes a file that can be run.
func write(t *testing.T, path, content string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

// A release lacks the binary of a platform, or has another platform's under its name.
func TestEveryPlatformIsBuilt(t *testing.T) {
	raw, err := os.ReadFile("../.github/release.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir+"/.github/release.sh", string(raw))
	// A fake go: a "binary" is a script that says what it was built for.
	write(t, dir+"/bin/go", `#!/bin/sh
[ "$1" = version ] && { echo vcs.modified=false; exit; }
while [ "$1" != -o ]; do shift; done
printf '#!/bin/sh\necho %s\n' "$GOOS-$GOARCH" > "$2"; chmod +x "$2"
`)
	t.Setenv("PATH", dir+"/bin:"+os.Getenv("PATH"))
	t.Setenv("GITHUB_REF", "")
	if out, err := exec.Command(dir+"/.github/release.sh", "binaries").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	sums, err := os.ReadFile(dir + "/dist/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		built, err := exec.Command(dir + "/dist/ploceus-" + p).Output()
		if string(built) != p+"\n" || !strings.Contains(string(sums), "  ploceus-"+p+"\n") {
			t.Errorf("%s: built %q, err %v\n%s", p, built, err, sums)
		}
	}
}

// A tag on a commit that isn't on main is published.
func TestATagThatIsNotOnMainIsRefused(t *testing.T) {
	w, _ := release(t)
	var check string
	for _, s := range w.Jobs["build"].Steps {
		if s.If == "startsWith(github.ref, 'refs/tags/')" {
			check += s.Run
		}
	}
	dir := t.TempDir()
	// A fake git: the commit of the run isn't on main.
	write(t, dir+"/git", "#!/bin/sh\n[ \"$*\" != 'merge-base --is-ancestor c0ffee origin/main' ]\n")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("GITHUB_REF_NAME", "v1.2.3")
	t.Setenv("GITHUB_SHA", "c0ffee")
	if out, err := exec.Command("bash", "-eo", "pipefail", "-c", check).CombinedOutput(); err == nil || !strings.Contains(string(out), "not on main") {
		t.Errorf("err %v: %s", err, out)
	}
}
