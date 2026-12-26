package jobs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// hanging puts a kubectl in front of the fake one, with arms of a case on its arguments. In an arm "stuck" passes the call
// on to the fake one, and never ends then, while hang(true) holds; "exec" $fake passes it on as it is.
func (c cluster) hanging(arms string) (hang func(on bool)) {
	c.t.Helper()
	dir := kubetest.Hanging(c.t, `fake='`+filepath.Join(c.dir, "kubectl")+`'
stuck() { if [ -e hang ]; then "$fake" "$@" > /dev/null; hang; fi; }
case "$*" in
*"config view"*) printf https://127.0.0.1:1; exit;;
`+arms+`
esac
exec "$fake" "$@"`)
	c.t.Setenv("PLOCEUS_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "admin.yaml"), nil, 0o600); err != nil {
		c.t.Fatal(err)
	}
	return func(on bool) {
		var err error
		if on {
			err = os.WriteFile(filepath.Join(dir, "hang"), nil, 0o600)
		} else {
			err = os.Remove(filepath.Join(dir, "hang"))
		}
		if err != nil {
			c.t.Fatal(err)
		}
	}
}

// Catches: a loop of the deploys that stops for good at one call that never ends.
func TestARoundThatHangsEndsAndTheNextOneWorks(t *testing.T) {
	c := fake(t)
	c.environment("1234abcd-0000")
	name, err := start(t, asked)
	if err != nil {
		t.Fatal(err)
	}
	released := func() bool {
		spec, _ := c.get("Job", Namespace, name)["spec"].(stored)
		return spec["suspend"] == false
	}
	hang := c.hanging(`*"get -o json jobs -l"*) stuck "$@";;`)
	hang(true)
	begun := time.Now()
	if err := tendOnce(time.Second); !kube.TimedOut(err) || time.Since(begun) > 10*time.Second || released() {
		t.Error(err, time.Since(begun), released())
	}
	hang(false)
	if err := tendOnce(time.Second); err != nil || !released() {
		t.Error("the next one:", err, released())
	}
}

// Catches: a second Job for a deploy whose create arrived and got no answer, or a Job that may deploy although its entry
// says that it could not be made.
func TestACreateThatHungAfterItArrived(t *testing.T) {
	// The accounts are made with create too: only that of the Job hangs.
	const create = `*"create -f -"*) cat > in; if [ -e hang ] && grep -q '"kind":"Job"' in; then "$fake" "$@" < in > /dev/null; hang; fi; exec "$fake" "$@" < in;;`
	for name, c := range map[string]struct {
		arms string
		told bool // the look for the Job tells that it is there
	}{
		"the create":               {create, true},
		"and the look for the Job": {create + "\n" + `*"get job "*) stuck "$@";;`, false},
	} {
		t.Run(name, func(t *testing.T) {
			cl := fake(t)
			cl.environment("1234abcd-0000")
			hang := cl.hanging(c.arms)
			hang(true)
			k := admin()
			k.Limit = time.Second
			job, err := Start(k, settings, asked)
			if c.told != (err == nil) || !c.told && !kube.TimedOut(err) {
				t.Fatal(job, err)
			}
			hang(false)
			var refused Refused
			if _, err := Start(k, settings, asked); !errors.As(err, &refused) {
				t.Error("again:", err)
			}
			if jobs := cl.names("Job", Namespace); len(jobs) != 1 {
				t.Error(jobs)
			}
			// A Job whose entry has an end deploys nothing.
			if ended := kube.ParseAttempt(cl.entry("shop")).Ended != ""; ended == c.told {
				t.Error("the entry:", cl.entry("shop"))
			}
		})
	}
}
