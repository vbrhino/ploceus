package runs

import (
	"strings"
	"testing"
	"time"
)

// Catches: limits that are refused with other words than start says, a value of no quantity, or a missing value
// checked as though it were given.
func TestLimits(t *testing.T) {
	for name, c := range map[string]struct {
		memory, cpu string
		timeout     time.Duration
		want        string
	}{
		"all fine":       {"4Gi", "2", time.Hour, ""},
		"empty left out": {"", "", 0, ""},
		"least memory":   {"128Mi", "2m", 6 * time.Hour, ""},
		"memory small":   {"1Mi", "2", time.Hour, `memory "1Mi": give at least 128Mi, such as 2Gi`},
		"memory word":    {"infG", "2", time.Hour, `memory "infG": give at least 128Mi, such as 2Gi`},
		"cpu zero":       {"4Gi", "0", time.Hour, `cpu "0": give a number of processors, such as 2 or 500m`},
		"cpu negative":   {"4Gi", "-1", time.Hour, `cpu "-1": give a number of processors, such as 2 or 500m`},
		"cpu word":       {"4Gi", "two", time.Hour, `cpu "two": give a number of processors, such as 2 or 500m`},
		"timeout long":   {"4Gi", "2", 7 * time.Hour, "timeout 7h0m0s: give more than 0 and at most 6h0m0s"},
		"timeout below":  {"4Gi", "2", -time.Second, "timeout -1s: give more than 0 and at most 6h0m0s"},
	} {
		err := Limits(c.memory, c.cpu, c.timeout)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

// Catches: a timeout of zero written out being accepted, and a positive timeout refused.
func TestTimeoutLimit(t *testing.T) {
	if err := TimeoutLimit(time.Hour); err != nil {
		t.Error(err)
	}
	for _, d := range []time.Duration{0, -time.Second, 7 * time.Hour} {
		if err := TimeoutLimit(d); err == nil || !strings.Contains(err.Error(), "give more than 0 and at most 6h0m0s") {
			t.Errorf("%s: %v", d, err)
		}
	}
}
