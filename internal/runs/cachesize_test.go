package runs

import "testing"

// Catches: the smallest or the largest size refused, or one just past them accepted.
func TestCacheSizeTakesItsBounds(t *testing.T) {
	for size, good := range map[string]bool{"": true, "1Gi": true, "1024Mi": true, "100Gi": true, "1023Mi": false, "102401Mi": false} {
		if err := CacheSize(size); (err == nil) != good {
			t.Errorf("%q: %v", size, err)
		}
	}
}
