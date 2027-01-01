package offload

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: any change of the pod that nobody looked at, such as a token, a right
// or a volume that a container may write.
func TestTheJobOfARun(t *testing.T) {
	s, err := Settings{Repo: "Shop", Image: "golang:1", Dir: "api", Who: "ada",
		Command: []string{"sh", "-c", "echo $(HOME) $$\ngo test ./..."}}.checked()
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(jobOf(s, "exec-shop-abc123-1", "shop-abc123", "ploceus:1", "", "nonce"), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got)+"\n" != string(want) {
		t.Errorf("the Job changed:\n%s", got)
	}
}

// Catches: a volume that the command can write or sees more of than the chunks, and a start that walks over all files.
func TestTheJobOfARunWithAVolume(t *testing.T) {
	s, err := Settings{Repo: "Shop", Image: "golang:1", Dir: "api", Who: "ada",
		Command: []string{"sh", "-c", "echo $(HOME) $$\ngo test ./..."}}.checked()
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(jobOf(s, "exec-shop-abc123-1", "shop-abc123", "ploceus:1", "exec-shop-abc123-2", "nonce"), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "job-volume.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got)+"\n" != string(want) {
		t.Errorf("the Job changed:\n%s", got)
	}
}

// Catches: a cache that "prepare" doesn't make, that is mounted elsewhere or out of order, or that "io" sees.
func TestTheJobOfARunWithCaches(t *testing.T) {
	s, err := Settings{Repo: "Shop", Image: "golang:1", Dir: "api", Who: "ada",
		Cache:   []string{"/root/.m2/repository", "/home/$node/.npm"},
		Command: []string{"sh", "-c", "echo $(HOME) $$\ngo test ./..."}}.checked()
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(jobOf(s, "exec-shop-abc123-1", "shop-abc123", "ploceus:1", "exec-shop-abc123-2", "nonce"), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "job-caches.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got)+"\n" != string(want) {
		t.Errorf("the Job changed:\n%s", got)
	}
}

// Catches: a mount of a cache, or a folder asked of "prepare", where there is no volume to keep it on.
func TestTheJobOfARunWithoutAVolumeHasNoCaches(t *testing.T) {
	raw, err := json.Marshal(jobOf(Settings{CPU: "1", Memory: "1Gi", Cache: []string{"/root/.kept"}}, "n", "s", "i", "", "x"))
	if err != nil || strings.Contains(string(raw), "/root/.kept") || strings.Contains(string(raw), "--keep") {
		t.Errorf("%v: %s", err, raw)
	}
}

// Catches: report patterns not given to the command before --, or not kept literal.
func TestTheJobOfARunCarriesItsReports(t *testing.T) {
	s, err := Settings{Repo: "Shop", Image: "golang:1", Dir: "api", Who: "ada",
		Reports: []string{"**/*.xml", "out/$x/*.junit"}, Command: []string{"sh", "-c", "go test ./..."}}.checked()
	if err != nil {
		t.Fatal(err)
	}
	job := jobOf(s, "exec-shop-abc123-1", "shop-abc123", "ploceus:1", "", "nonce")
	pod := job["spec"].(object)["template"].(object)["spec"].(object)
	run := pod["containers"].([]object)[0]
	got := run["args"].([]string)
	want := []string{"offload", "run", "--dir=api", "--timeout=1h0m0s", "--report=**/*.xml", "--report=out/$$x/*.junit", "--", "sh", "-c", "go test ./..."}
	if !slices.Equal(got, want) {
		t.Errorf("args = %v, want %v", got, want)
	}
}

// Catches: a request above the limit, which the API server refuses.
func TestASmallCPUIsAskedAsItIs(t *testing.T) {
	for limit, asked := range map[string]string{"50m": "50m", "0.05": "0.05", "100m": "100m", "4": "100m"} {
		raw, err := json.Marshal(jobOf(Settings{CPU: limit, Memory: "1Gi"}, "n", "s", "i", "", "x"))
		if err != nil {
			t.Fatal(err)
		}
		if want := `"requests":{"cpu":"` + asked + `","memory":"1Gi"}`; !strings.Contains(string(raw), want) {
			t.Errorf("cpu %s: no %s in %s", limit, want, raw)
		}
	}
}

// Catches: a name or label that Kubernetes refuses, and two repositories with
// one name.
func TestTheNameOfARun(t *testing.T) {
	label := regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?$`)
	long := strings.Repeat("abcdefghij", 6)
	seen := map[string]string{}
	for repo, start := range map[string]string{
		"shop": "shop-", "Shop": "shop-", "my_app.web": "my-app-web-", long: "abcdefghijabcdefghij-", long + "x": "abcdefghijabcdefghij-",
		".github": "github-", "___": "", "é-b": "b-",
	} {
		short := shortRepo(repo)
		name := jobName(short, 1234567)
		if !strings.HasPrefix(short, start) || !label.MatchString(short) || !kube.NamePattern.MatchString(name) || len(name) > 40 {
			t.Errorf("%q: label %q, name %q", repo, short, name)
		}
		if other, taken := seen[short]; taken {
			t.Errorf("%q and %q share %q", repo, other, short)
		}
		seen[short] = repo
	}
}

// Catches: a program that the image of the run can't execute, half of one, and a
// leftover of one that failed.
func TestPreparePutsTheProgramThere(t *testing.T) {
	dir := t.TempDir()
	if err := Prepare(dir); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(self)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(filepath.Join(dir, "ploceus"))
	if err != nil || got.Size() != want.Size() || got.Mode().Perm() != 0o755 {
		t.Fatalf("the program: %v %v", got, err)
	}
	blocked := t.TempDir()
	if err := os.MkdirAll(filepath.Join(blocked, "ploceus", "full"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(blocked); err == nil {
		t.Error("over a folder")
	}
	if left, _ := filepath.Glob(filepath.Join(blocked, ".new-*")); len(left) > 0 {
		t.Error("left", left)
	}
}

// Catches: an installation that doesn't say it can run these.
func TestTheChartSaysThatItRunsThese(t *testing.T) {
	chart, err := os.ReadFile("../../platform/chart/templates/ploceus.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if want := `data: {image: "{{ .Values.image }}", runs: "` + runsVersion + `"}`; !strings.Contains(string(chart), want) {
		t.Error("the chart lacks", want)
	}
}

// Catches: a deadline that ends a run within its own timeout.
func TestTheDeadlineCoversTheWaitAndTheEnd(t *testing.T) {
	if beside < ioTotal+ioAfter || jobOf(Settings{Timeout: 6 * time.Hour}, "n", "s", "i", "", "x")["spec"].(object)["activeDeadlineSeconds"] != int((beside+6*time.Hour).Seconds()) {
		t.Error("the deadline is too short")
	}
}

// Catches: the mark of an agent missing on the Job, or a Job of a person that has one.
func TestTheJobSaysThatAnAgentStartedTheRun(t *testing.T) {
	for _, agent := range []bool{true, false} {
		job := jobOf(Settings{CPU: "1", Memory: "1Gi", Who: "ada", Agent: agent}, "n", "s", "i", "", "x")
		got, marked := job["metadata"].(object)["annotations"].(map[string]string)[kube.RunAgentKey]
		if marked != agent || agent && got != "true" {
			t.Errorf("agent %t: marked %t with %q", agent, marked, got)
		}
	}
}
