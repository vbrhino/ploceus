package lifetime

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

func TestPeriods(t *testing.T) {
	for text, want := range map[string]time.Duration{"8h": 8 * time.Hour, "3d": 3 * kubetest.Day, "90m": 90 * time.Minute, "8h0m0s": 8 * time.Hour, "never": never} {
		got, err := ParsePeriod(text)
		again, _ := ParsePeriod(Period(got))
		if err != nil || got != want || again != want {
			t.Errorf("%s: %s, written as %s, err %v", text, got, Period(got), err)
		}
	}
	for _, text := range []string{"", "3", "d", "3 days", "1.5d", "99999999d", "2000000h", "Never"} {
		if got, err := ParsePeriod(text); err == nil && got < 36500*kubetest.Day {
			t.Errorf("%q was read as %s", text, got)
		}
	}
	// Catches: more days than "never" has read as never, which changes what was typed without a word.
	if got, err := ParsePeriod("36501d"); err == nil {
		t.Errorf("36501d was read as %s", got)
	}
	for d, want := range map[time.Duration]string{8 * time.Hour: "8h", 3 * kubetest.Day: "3d", 90 * time.Minute: "1h30m", 10 * time.Minute: "10m", never: "never"} {
		if got := Period(d); got != want {
			t.Errorf("%s is written as %s", d, got)
		}
	}
}

func TestPolicyRefusesWhatItDoesntKnow(t *testing.T) {
	for _, values := range []map[string]string{{"delete-afer": "3d"}, {"delete-after": ""}, {"delete-after": "59m"}, {"sleep-after": "1s"}, {"warning": "0s"}, {"warning": "never"}} {
		if p, err := DefaultPolicy.with(values); err == nil {
			t.Errorf("%v accepted: %s", values, p)
		}
	}
}

func TestEnvironmentFollowsThePolicyUnlessItHasOwnTimes(t *testing.T) {
	p, err := DefaultPolicy.with(map[string]string{"sleep-after": "2h", "delete-after": "10d"})
	if err != nil {
		t.Fatal(err)
	}
	var n kube.Namespace
	if got, err := p.Of(n); err != nil || got != p {
		t.Errorf("no own times: %s, %v", got, err)
	}
	n.Metadata.Annotations = map[string]string{kube.DeleteAnnotation: "30d"}
	if got, err := p.Of(n); err != nil || got.DeleteAfter != 30*kubetest.Day || got.SleepAfter != 2*time.Hour {
		t.Errorf("own delete-after: %s, %v", got, err)
	}
}

// A policy that is unreadable, or that became longer while the janitor ran, never deletes.
func TestJanitorHoldsBackWithoutAClearPolicy(t *testing.T) {
	due := map[string]string{"last": kubetest.Stamp(time.Now().Add(-9 * kubetest.Day)), kube.DeleteAtKey: kubetest.Stamp(time.Now().Add(-time.Hour))}
	plain := kubetest.Aged(nil, nil)
	plain.Metadata.Annotations = nil
	for name, c := range map[string]struct {
		policy         string
		deleted, fails bool
	}{
		"no policy":    {"", true, false},
		"shorter":      {`{"data":{"delete-after":"1d"}}`, true, false},
		"longer":       {`{"data":{"delete-after":"30d"}}`, false, false},
		"never":        {`{"data":{"delete-after":"never"}}`, false, false},
		"unknown name": {`{"data":{"delete":"1d"}}`, false, true},
		"unreadable":   {`{"data":{"delete-after":"soon"}}`, false, true},
		"no answer":    {`fail`, false, true},
	} {
		calls := kubetest.Expiring(t, plain, "true", due)
		if c.policy != "" {
			if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "policy"), []byte(c.policy), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := Janitor(io.Discard); (err != nil) != c.fails || strings.Contains(calls(), "delete --raw /api/v1/namespaces/alpha ") != c.deleted {
			t.Errorf("%s through the janitor: err %v\n%s", name, err, calls())
		}
		calls = kubetest.Expiring(t, plain, "true", due) // it changes between reading the list and deleting
		if c.policy != "" {
			_ = os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "policy"), []byte(c.policy), 0o600)
		}
		if err := tend(io.Discard, kube.Cluster{NS: "alpha"}, DefaultPolicy, plain); (err != nil) != c.fails || strings.Contains(calls(), "delete --raw /api/v1/namespaces/alpha ") != c.deleted {
			t.Errorf("%s right before deleting: err %v\n%s", name, err, calls())
		}
	}
}

func TestPolicySetKeepsTheOtherSettings(t *testing.T) {
	kubetest.Expiring(t, kubetest.Aged(nil, nil), "true", map[string]string{})
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "policy"), []byte(`{"data":{"sleep-after":"2h","typo":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := SetPolicy(&out, map[string]string{"delete-after": "7d"}); err != nil || out.String() != "sleep after 2h without use, delete after 7d asleep, warn 3d before\n" {
		t.Errorf("%q, %v", out.String(), err)
	}
	for _, wrong := range []map[string]string{nil, {"delete-after": "1s"}, {"sleep-after": "x"}} {
		if err := SetPolicy(io.Discard, wrong); err == nil {
			t.Errorf("%v accepted", wrong)
		}
	}
}
