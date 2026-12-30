package wake

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
)

// Catches: a waker that one hanging call stops for good, and a start that is patched a second time, without its memory
// request, because the first patch got no answer.
func TestARoundGoesOnAfterACallThatHangs(t *testing.T) {
	const queued = `{"kind":"Deployment","metadata":{"name":"db","namespace":"alpha","annotations":{"ploceus.dev/replicas":"1","ploceus.dev/wake-requested":"2030-01-01T00:00:00Z","ploceus.dev/measured-memory":"{\"db\":100}"}},"spec":{"replicas":0,"template":{"spec":{"containers":[{"name":"db"}]}}}}`
	for name, hangs := range map[string]string{
		"a read":  `*"json namespaces"*`,
		"a write": `*"patch Deployment"*`,
	} {
		dir := t.TempDir()
		script := `#!/bin/sh
cd "` + dir + `"
case "$*" in ` + hangs + `) if [ ! -e hung ]; then echo "$*" > hung; sleep 300 & echo $! > child; wait; fi;; esac
case "$*" in
  *"json namespaces"*) echo '{"items":[{"metadata":{"name":"alpha"}}]}';;
  *"json deployments,statefulsets"*) cat workloads;;
  *"json jobs "*) echo '{"items":[]}';;
  *"json nodes"*|*--raw*) echo '{"items":[]}';;
  *"patch Deployment"*) echo "$*" >> patches;;
  *) exit 1;;
esac`
		for file, text := range map[string]string{"kubectl": script, "workloads": `{"items":[` + queued + `]}`} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		t.Cleanup(func() {
			raw, _ := os.ReadFile(filepath.Join(dir, "child"))
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				if child, err := os.FindProcess(pid); err == nil {
					_ = child.Kill()
				}
			}
		})
		k, seen := kube.Cluster{Limit: 2 * time.Second}, lease.Sightings{}
		at := time.Date(2030, 1, 1, 0, 0, 1, 0, time.UTC)
		err := Round(k, 4, at, seen, nil)
		patches, _ := os.ReadFile(filepath.Join(dir, "patches"))
		if !kube.TimedOut(err) || len(patches) != 0 {
			t.Errorf("%s: %v, patched %s", name, err, patches)
		}
		err = Round(k, 4, at, seen, nil)
		patches, _ = os.ReadFile(filepath.Join(dir, "patches"))
		if err != nil || !strings.Contains(string(patches), "--type=strategic") || strings.Count(string(patches), "patch Deployment") != 1 {
			t.Errorf("%s, the next round: %v, patched %s", name, err, patches)
		}
	}
}
