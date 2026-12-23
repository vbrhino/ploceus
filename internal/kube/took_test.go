package kube

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Catches: an older environment where every deploy gives a note, a destroy that fails without the ConfigMap, and one
// damaged entry that breaks a deploy.
func TestTimesMakeTheirConfigMapOnce(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *create*) touch made;;
  *) [ -e made ] || { echo "Error from server (NotFound)" >&2; exit 1; }; echo '{"data":{"shop":"[{\"at\":\"x\",\"steps\":[{\"name\":\"a\",\"ms\":5}]}]","bad":"x"}}';;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	k := Cluster{NS: "alpha"}
	if list, err := k.Times("shop"); err != nil || list != nil { // an environment from before
		t.Error(list, err)
	}
	if err := k.RecordTimes("shop", nil); err != nil {
		t.Error("nothing to forget is fine:", err)
	}
	for range 2 {
		if err := k.RecordTimes("shop", []Took{{Steps: []Step{{"a", 5}}}}); err != nil {
			t.Error(err)
		}
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if n := strings.Count(string(calls), "create"); n != 1 {
		t.Errorf("made %d times", n)
	}
	if list, err := k.Times("shop"); err != nil || len(list) != 1 || list[0].Total() != 5 {
		t.Error(list, err)
	}
	if list, err := k.Times("bad"); err != nil || list != nil {
		t.Error("one damaged entry breaks a deploy:", list, err)
	}
}
