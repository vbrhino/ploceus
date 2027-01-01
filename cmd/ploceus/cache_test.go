package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/offload"
)

// Catches: --cache adding to exec.cache, or either one not reaching the Job.
func TestExecCacheFlagReplacesTheSetting(t *testing.T) {
	for name, row := range map[string]struct {
		flags       []string
		there, gone []string
	}{
		"the setting": {nil, []string{"/set/one"}, nil},
		"the flag":    {[]string{"--cache", "/flag/a", "--cache", "/flag/b"}, []string{"/flag/a", "/flag/b"}, []string{"/set/one"}},
	} {
		t.Run(name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\nexec: {cache: [/set/one]}\ndeploy: [echo]\n", "a.txt": "a"})
			t.Chdir(dir)
			pod := newExecPod(t, "", &offload.End{Why: offload.Ended, Exit: 0})
			c := execCluster(t, pod, "", nil)
			c.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1", "runs": "3"})
			c.Put(execNS, kube.ReposState, nil)
			args := append([]string{"exec", "-n", execNS, "--image", "maven:3"}, row.flags...)
			_, stderr, err := execDispatch(t, append(args, "--", "true")...)
			if got := exitCodeOf(t, err); got != 0 {
				t.Fatalf("exit code %d; stderr:\n%s", got, stderr)
			}
			jobs, err := json.Marshal(execJobs(t))
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range row.there {
				if !strings.Contains(string(jobs), `"mountPath":"`+path+`"`) {
					t.Errorf("no mount at %s in %s", path, jobs)
				}
			}
			for _, path := range row.gone {
				if strings.Contains(string(jobs), path) {
					t.Errorf("%s in %s", path, jobs)
				}
			}
		})
	}
}

// Catches: ploceus.yaml saying another thing than the flag about a path, or either one asking the cluster first.
func TestExecRefusesACacheBeforeTheCluster(t *testing.T) {
	const why = `"~/.m2": write it out in full, such as /root/.m2/repository`
	for name, row := range map[string]struct {
		setting string
		flags   []string
		says    string
	}{
		"ploceus.yaml": {"exec: {cache: [\"~/.m2\"]}\n", nil, "exec.cache: " + why},
		"the flag":     {"", []string{"--cache", "~/.m2"}, "--cache: " + why},
	} {
		t.Run(name, func(t *testing.T) {
			execHome(t)
			dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\ndeploy: [echo]\n" + row.setting, "a.txt": "a"})
			t.Chdir(dir)
			c := execCluster(t, nil, "", nil)
			args := append([]string{"exec", "-n", execNS, "--image", "maven:3"}, row.flags...)
			_, stderr, err := execDispatch(t, append(args, "--", "true")...)
			if got := exitCodeOf(t, err); got != 125 || !strings.Contains(stderr, row.says) {
				t.Errorf("exit code %d; stderr:\n%s", got, stderr)
			}
			if calls := c.Calls(); len(calls) != 0 {
				t.Errorf("asked the cluster: %v", calls)
			}
		})
	}
}

// Catches: ploceus check passing a path that a run refuses.
func TestCheckNamesAWrongCache(t *testing.T) {
	dir := execRepo(t, "shop", map[string]string{"ploceus.yaml": "name: shop\nexec: {cache: [/work/x]}\ndeploy: [echo]\n"})
	execHome(t)
	out, stderr, err := execDispatch(t, "check", dir)
	if said := out + stderr; err == nil || !strings.Contains(said+err.Error(), `exec.cache: "/work/x": the run has /work of its own`) {
		t.Errorf("%v:\n%s", err, said)
	}
}
