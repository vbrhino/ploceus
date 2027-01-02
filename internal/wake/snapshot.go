package wake

import (
	"slices"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// SnapshotAge is how old a snapshot may be and still say what the cluster looks like now.
const SnapshotAge = 10 * time.Second

// Snapshot is what one round read of the environments and their workloads, with the time of the read.
type Snapshot struct {
	At           time.Time
	Environments []kube.Namespace
	Workloads    []kube.Workload
}

// Latest keeps only the last snapshot. One side puts it there; the other takes it once. The slices are copied on the way
// in, because neither side changes what the other reads.
type Latest struct {
	mu    sync.Mutex
	last  Snapshot
	there bool
	used  bool
}

// Put replaces the last snapshot, also when the one before it was never taken.
func (l *Latest) Put(snapshot Snapshot) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last = Snapshot{At: snapshot.At, Environments: slices.Clone(snapshot.Environments), Workloads: slices.Clone(snapshot.Workloads)}
	l.there, l.used = true, false
}

// Take gives the last snapshot when it hasn't been taken before, and marks it used.
func (l *Latest) Take() (Snapshot, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.there || l.used {
		return Snapshot{}, false
	}
	l.used = true
	return l.last, true
}
