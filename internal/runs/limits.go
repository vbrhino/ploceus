package runs

import (
	"fmt"
	"regexp"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	leastMemory    = "128Mi"
	longestTimeout = 6 * time.Hour
	leastCacheSize = "1Gi"
	mostCacheSize  = "100Gi"
)

// quantity is a number that Kubernetes reads, without the ones only Go reads.
var quantity = regexp.MustCompile(`^([0-9]+(\.[0-9]*)?|\.[0-9]+)(Ki|Mi|Gi|Ti|Pi|Ei|m|k|M|G|T|P|E)?$`)

// MemoryLimit checks the memory of a run. An empty memory is not checked: a caller that leaves it out has a default
// of its own.
func MemoryLimit(memory string) error {
	if memory != "" && (!quantity.MatchString(memory) || kube.Quantity(memory) < kube.Quantity(leastMemory)) {
		return fmt.Errorf("memory %q: give at least %s, such as 2Gi", memory, leastMemory)
	}
	return nil
}

// CacheSize checks the size of the volume of a repository. An empty size is not checked: nobody asked for one.
func CacheSize(size string) error {
	if size != "" && (!quantity.MatchString(size) || kube.Quantity(size) < kube.Quantity(leastCacheSize) || kube.Quantity(size) > kube.Quantity(mostCacheSize)) {
		return fmt.Errorf("%q: give a size from %s to %s, such as 20Gi", size, leastCacheSize, mostCacheSize)
	}
	return nil
}

// CPULimit checks the cpu of a run. An empty cpu is not checked: a caller that leaves it out has a default of its
// own.
func CPULimit(cpu string) error {
	if cpu != "" && (!quantity.MatchString(cpu) || kube.Quantity(cpu) <= 0) {
		return fmt.Errorf("cpu %q: give a number of processors, such as 2 or 500m", cpu)
	}
	return nil
}

// Limits checks the memory, cpu and timeout of a run, stopping at the first wrong one.
func Limits(memory, cpu string, timeout time.Duration) error {
	if err := MemoryLimit(memory); err != nil {
		return err
	}
	if err := CPULimit(cpu); err != nil {
		return err
	}
	if timeout != 0 {
		return TimeoutLimit(timeout)
	}
	return nil
}

// TimeoutLimit checks a timeout that is written out: zero is refused as well as one beyond the longest.
func TimeoutLimit(timeout time.Duration) error {
	if timeout <= 0 || timeout > longestTimeout {
		return fmt.Errorf("timeout %s: give more than 0 and at most %s", timeout, longestTimeout)
	}
	return nil
}
