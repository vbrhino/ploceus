package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: rounding per step, time lost before the first step, and a time before that isn't the total of that deploy.
func TestStepsAddUpToTheTotal(t *testing.T) {
	s := &stopwatch{}
	for i, at := range []time.Duration{70, 149, 251, 1349, 1350} {
		s.begin(fmt.Sprint("step ", i), at*time.Millisecond)
	}
	took := kube.Took{Steps: s.steps(1777 * time.Millisecond)}
	if got := fmt.Sprint(took.Steps); took.Total() != 1800 || got != "[{step 0 100} {step 1 200} {step 2 1000} {step 3 100} {step 4 400}]" {
		t.Error(took.Total(), got)
	}
	var said strings.Builder
	printTimes(&said, took, []kube.Took{{Steps: []kube.Step{{MS: 1200}, {MS: 300}}}, {Steps: []kube.Step{{MS: 9000}}}})
	if !strings.HasPrefix(said.String(), "took 1.8 s, and 1.5 s the time before\n") {
		t.Error(said.String())
	}
}

// Catches: a line that arrives in two pieces, and arrows of Helm that become steps.
func TestStepsOfTheDeployCommandsCount(t *testing.T) {
	s := &stopwatch{begun: time.Now()}
	for _, part := range []string{"==> 2026-01-02T03:04:05Z Set the im", "age\n+ kustomize\n==> v1/Service made\n", "  ==> 2026-01-02T03:04:05Z quoted\n==> 2026-01-02T03:04:06Z Apply\n"} {
		_, _ = s.Write([]byte(part))
	}
	if got := strings.Join(s.names, ","); got != "Set the image,Apply" {
		t.Error(got)
	}
}

// Catches: no limit on steps, names or number of deploys, and time lost by cutting.
func TestWhatIsKeptHasALimit(t *testing.T) {
	s := &stopwatch{}
	for i := range 500 {
		s.begin(strings.Repeat("<", 1000), time.Duration(i)*time.Second)
	}
	var kept []kube.Took
	for range 50 {
		kept = kube.Remember(kept, kube.Took{At: kube.Now(), Steps: s.steps(500 * time.Second)})
	}
	raw, _ := json.Marshal(kept)
	if len(raw) > 30_000 || kept[0].Total() != 500_000 {
		t.Error(len(raw), kept[0].Total())
	}
}

// Catches: a deploy that fails over reading or writing its times, older times that are not kept, a failed one that is kept, and older times wiped after a failed read.
func TestOnlyASuccessfulDeployIsMeasured(t *testing.T) {
	f := fakeCluster(t)
	var said strings.Builder
	output = &said
	run := func(result error) error {
		watch = &stopwatch{begun: time.Now()}
		_, _, err := timed(mustBegin(t, f, "abc"), func() error { step("Read manifest"); return result })
		return err
	}
	kept := func() string { cm, _ := f.load(kube.TimesState); return cm.Data["shop"] }
	for range 2 { // two, so that a list written without the older ones differs
		if err := run(nil); err != nil || !strings.Contains(kept(), "Read manifest") {
			t.Fatal(err, kept())
		}
	}
	first := kept()
	if cm, _ := f.load(kube.TimesState); len(kube.ReadTimes(cm.Data)["shop"]) != 2 {
		t.Error("two deploys, but kept:", first)
	}
	if err := run(errors.New("no luck")); err == nil || kept() != first {
		t.Error(err, kept())
	}
	f.flag("unreadable")
	if err := run(nil); err != nil || kept() != first || !strings.Contains(said.String(), "note: the environment doesn't keep the times of this deploy") {
		t.Error(err, kept(), said.String())
	}
	f.unflag("unreadable")
	f.flag("unwritable")
	said.Reset()
	if err := run(nil); err != nil || kept() != first || !strings.Contains(said.String(), "note: the environment doesn't keep the times of this deploy") {
		t.Error(err, kept(), said.String())
	}
}

// Catches: a deploy that was taken over, or whose repository was destroyed, writes its times over what came after it.
func TestADeployThatLostItsEntryKeepsNoTimes(t *testing.T) {
	f := fakeCluster(t)
	watch = &stopwatch{begun: time.Now()}
	_, _, err := timed(mustBegin(t, f, "abc"), func() error {
		step("Read manifest")
		f.set("shop", `{"id":"another"}`)
		return nil
	})
	if cm, _ := f.load(kube.TimesState); err != nil || cm.Data["shop"] != "" {
		t.Error(err, cm.Data)
	}
}
