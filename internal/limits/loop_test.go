package limits

import (
	"strings"
	"testing"
)

// Catches: a failure that is printed every round.
func TestWhatIsSaidOnce(t *testing.T) {
	var log strings.Builder
	said := say(&log, nil, []string{"a", "a"})
	said = say(&log, said, []string{"a", "b"})
	say(&log, said, []string{"b"})
	if log.String() != "memory: a\nmemory: b\n" {
		t.Errorf("%q", log.String())
	}
}
