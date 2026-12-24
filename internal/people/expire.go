package people

// What nobody decided about, and who was refused, is gone after a while: from the moment it is read, by the clock.

import (
	"maps"
	"slices"
	"time"
)

const (
	openFor       = 14 * 24 * time.Hour // how long a request and a refusal last
	removedAtOnce = 20                  // expired objects, by one who asks
)

// Left is how long a request or a refusal still lasts. ends is false for what stays.
func (p Person) Left(now time.Time) (left time.Duration, ends bool) {
	var stamp string
	switch p.State {
	case Waiting:
		stamp = p.Asked
	case Refused:
		stamp = p.Decided
	default:
		return 0, false
	}
	since, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		// A broken request would fill the list for ever. Who was refused stays refused.
		return 0, p.State == Waiting
	}
	return since.Add(openFor).Sub(now), true
}

// Gone says that this person counts for nothing any more, though their object may still be there.
func (p Person) Gone(now time.Time) bool {
	left, ends := p.Left(now)
	return ends && left <= 0
}

// expired removes some of those who are gone, apart from who has the key.
func (d Directory) expired(key string, now time.Time) []Write {
	var writes []Write
	for _, other := range slices.Sorted(maps.Keys(d.People)) {
		if p := d.People[other]; other != key && p.Gone(now) && len(writes) < removedAtOnce {
			writes = append(writes, Write{Name: "person-" + other, Delete: true, version: p.version})
		}
	}
	return writes
}
