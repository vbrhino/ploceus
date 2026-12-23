package kube

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTroubleNamesTheCause(t *testing.T) {
	for name, c := range map[string]struct {
		status, want string
		hopeless     bool
	}{
		"fine":      {`{"containerStatuses":[{"ready":true,"restartCount":9,"lastState":{"terminated":{"exitCode":1}}}]}`, "", false},
		"starting":  {`{"containerStatuses":[{"ready":false,"state":{"running":{}}}]}`, "", false},
		"memory":    {`{"containerStatuses":[{"restartCount":2,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"reason":"OOMKilled","exitCode":137}}}]}`, "out of memory", false},
		"crashing":  {`{"containerStatuses":[{"restartCount":5,"state":{"running":{}},"lastState":{"terminated":{"reason":"Error","exitCode":1}}}]}`, "crashed 5 times: exit code 1", true},
		"no image":  {`{"containerStatuses":[{"state":{"waiting":{"reason":"ImagePullBackOff","message":"not found"}}}]}`, "ImagePullBackOff not found", false},
		"no node":   {`{"conditions":[{"type":"PodScheduled","status":"False","message":"0/1 nodes: Insufficient memory"}]}`, "Insufficient memory", false},
		"init":      {`{"initContainerStatuses":[{"restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"exitCode":3}}}]}`, "exit code 3", false},
		"completed": {`{"phase":"Succeeded","containerStatuses":[{"ready":false,"state":{"terminated":{"exitCode":0}}}]}`, "", false},
	} {
		var p Pod
		if err := json.Unmarshal([]byte(`{"metadata":{"name":"app-1"},"status":`+c.status+`}`), &p); err != nil {
			t.Fatal(err)
		}
		if got, lost := p.Trouble(); (c.want == "") != (got == "") || !strings.Contains(got, c.want) || lost != c.hopeless {
			t.Errorf("%s: %q, hopeless %v", name, got, lost)
		}
	}
}
